package protocol_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"golang.org/x/net/websocket"
)

func TestJSONRPCClient_HTTP(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Served-By", "rpc-node-1")

		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}

		switch req.Method {
		case "arcade.ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"pong": true},
			})
		case "arcade.fail":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error": map[string]any{
					"code":    -32000,
					"message": "fault Bearer unit-secret-token-should-scrub",
				},
			})
		case "arcade.huge":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  strings.Repeat("A", 4096),
			})
		case "arcade.http500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("internal crash"))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": -32601, "message": "method not found"},
			})
		}
	}))
	t.Cleanup(srv.Close)

	auth := protocol.AuthConfig{
		Bearer:       secrets.New("unit-rpc-bearer"),
		LBHeaders:    []string{"X-Served-By"},
		MaxBodyBytes: 1024,
		Timeout:      2 * time.Second,
	}
	client, err := protocol.NewJSONRPCClient(srv.URL+"/rpc", srv.Client(), nil, auth)
	if err != nil {
		t.Fatalf("NewJSONRPCClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	out := client.Call(t.Context(), "arcade.ping", map[string]any{"x": 1})
	if out.Err != nil {
		t.Fatalf("arcade.ping error: %v", out.Err)
	}
	if out.Protocol != protocol.JSONRPC || out.Operation != "arcade.ping" {
		t.Errorf("Protocol=%q Operation=%q", out.Protocol, out.Operation)
	}
	if out.Backend != "rpc-node-1" || out.PeerAddr == "" {
		t.Errorf("Backend=%q PeerAddr=%q", out.Backend, out.PeerAddr)
	}
	if !strings.Contains(string(out.ResultJSON), `"pong":true`) {
		t.Errorf("ResultJSON = %s", string(out.ResultJSON))
	}

	// JSON-RPC error + scrubbing
	failOut := client.Call(t.Context(), "arcade.fail", nil)
	if failOut.Err == nil || failOut.ErrorKind != "jsonrpc-error" {
		t.Fatalf("arcade.fail = (err=%v, kind=%q), want jsonrpc-error", failOut.Err, failOut.ErrorKind)
	}
	if strings.Contains(failOut.Err.Error(), "unit-secret-token-should-scrub") {
		t.Errorf("error leaked bearer token: %v", failOut.Err)
	}

	// HTTP 500 error
	httpErrOut := client.Call(t.Context(), "arcade.http500", nil)
	if httpErrOut.Err == nil || httpErrOut.StatusCode != 500 || httpErrOut.ErrorKind != "http-status" {
		t.Fatalf("arcade.http500 = (status=%d kind=%q err=%v)", httpErrOut.StatusCode, httpErrOut.ErrorKind, httpErrOut.Err)
	}

	// MaxBodyBytes enforcement
	hugeOut := client.Call(t.Context(), "arcade.huge", nil)
	if !errors.Is(hugeOut.Err, protocol.ErrBodyTooLarge) || hugeOut.ErrorKind != "body-too-large" {
		t.Fatalf("arcade.huge = (kind=%q err=%v), want ErrBodyTooLarge", hugeOut.ErrorKind, hugeOut.Err)
	}

	// Concurrent calls under -race
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			res := client.Call(t.Context(), "arcade.ping", nil)
			if res.Err != nil {
				t.Errorf("concurrent ping error: %v", res.Err)
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestJSONRPCClient_WS(t *testing.T) {
	t.Parallel()

	wsSrv := websocket.Server{
		Handshake: func(cfg *websocket.Config, req *http.Request) error {
			if cfg.Header == nil {
				cfg.Header = make(http.Header)
			}
			cfg.Header.Set("X-Served-By", "rpc-ws-node-2")
			return nil
		},
		Handler: func(conn *websocket.Conn) {
			for {
				var raw string
				if err := websocket.Message.Receive(conn, &raw); err != nil {
					return
				}
				var req struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
					Params any             `json:"params"`
				}
				if err := json.Unmarshal([]byte(raw), &req); err != nil {
					return
				}
				// Send an interleaved server notification first to verify ID correlation.
				_ = websocket.Message.Send(conn, `{"jsonrpc":"2.0","method":"notifications/tick","params":{}}`)
				if req.Method == "arcade.fail" {
					resp, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"error":   map[string]any{"code": -32000, "message": "ws rpc fault"},
					})
					_ = websocket.Message.Send(conn, string(resp))
					continue
				}
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"method": req.Method, "echo": req.Params},
				})
				_ = websocket.Message.Send(conn, string(resp))
			}
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Served-By", "rpc-ws-node-2")
		wsSrv.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	auth := protocol.AuthConfig{
		LBHeaders: []string{"X-Served-By"},
		Timeout:   2 * time.Second,
	}

	wsClient, err := protocol.DialWS(t.Context(), wsURL, nil, auth)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	rpcClient, err := protocol.NewJSONRPCClient(wsURL, nil, wsClient, auth)
	if err != nil {
		t.Fatalf("NewJSONRPCClient: %v", err)
	}
	t.Cleanup(func() { _ = rpcClient.Close() })

	out := rpcClient.Call(t.Context(), "arcade.echo", map[string]any{"msg": "hi"})
	if out.Err != nil {
		t.Fatalf("ws Call error: %v", out.Err)
	}
	if out.Backend != "rpc-ws-node-2" || out.PeerAddr == "" {
		t.Errorf("Backend=%q PeerAddr=%q", out.Backend, out.PeerAddr)
	}
	if out.FramesSent != 1 || out.FramesRecv != 2 {
		t.Errorf("FramesSent=%d FramesRecv=%d, want 1 and 2 (1 notification + 1 reply)", out.FramesSent, out.FramesRecv)
	}
	if !strings.Contains(string(out.ResultJSON), `"msg":"hi"`) {
		t.Errorf("ResultJSON = %s", string(out.ResultJSON))
	}

	// Concurrent calls over shared WS serialize cleanly.
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 6 {
		wg.Go(func() {
			<-start
			res := rpcClient.Call(t.Context(), "arcade.echo", map[string]any{"worker": i})
			if res.Err != nil {
				t.Errorf("concurrent ws rpc error: %v", res.Err)
			}
		})
	}
	close(start)
	wg.Wait()

	// JSON-RPC error over WS.
	failOut := rpcClient.Call(t.Context(), "arcade.fail", nil)
	if failOut.Err == nil || failOut.ErrorKind != "jsonrpc-error" {
		t.Fatalf("ws fail = (err=%v, kind=%q), want jsonrpc-error", failOut.Err, failOut.ErrorKind)
	}

	// Lazy-dialed ws:// JSONRPCClient (wsClient == nil).
	lazyRPC, err := protocol.NewJSONRPCClient(wsURL, nil, nil, auth)
	if err != nil {
		t.Fatalf("NewJSONRPCClient lazy ws: %v", err)
	}
	lazyOut := lazyRPC.Call(t.Context(), "arcade.echo", "lazy")
	if lazyOut.Err != nil {
		t.Fatalf("lazy ws Call error: %v", lazyOut.Err)
	}
	if err := lazyRPC.Close(); err != nil {
		t.Fatalf("lazy Close: %v", err)
	}
	if err := lazyRPC.Close(); err != nil {
		t.Fatalf("lazy second Close: %v", err)
	}
}

func TestJSONRPCClient_WS_CloseUnblocksBlockedCall(t *testing.T) {
	t.Parallel()

	reqArrived := make(chan struct{})
	releaseSrv := make(chan struct{})
	wsSrv := websocket.Server{
		Handler: func(conn *websocket.Conn) {
			var raw string
			if err := websocket.Message.Receive(conn, &raw); err != nil {
				return
			}
			close(reqArrived)
			// Hold connection open without replying until test finishes.
			<-releaseSrv
		},
	}

	srv := httptest.NewServer(wsSrv)
	t.Cleanup(func() {
		close(releaseSrv)
		srv.Close()
	})

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	rpcClient, err := protocol.NewJSONRPCClient(wsURL, nil, nil, protocol.AuthConfig{
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewJSONRPCClient: %v", err)
	}

	callDone := make(chan protocol.CallOutcome, 1)
	go func() {
		callDone <- rpcClient.Call(t.Context(), "arcade.hang", nil)
	}()

	select {
	case <-reqArrived:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server to receive WS request")
	}

	closeStart := time.Now()
	if err := rpcClient.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(closeStart); elapsed > time.Second {
		t.Fatalf("Close took %v, expected immediate return without waiting for blocked Call", elapsed)
	}

	select {
	case out := <-callDone:
		if out.Err == nil {
			t.Fatal("expected Call to fail after Close")
		}
		if !errors.Is(out.Err, protocol.ErrClientClosed) {
			t.Fatalf("Call error = %v, want ErrClientClosed", out.Err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked WS Call did not unblock promptly after Close")
	}
}
