package protocol_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
)

func TestNewMCPClient_TransportResolution(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     protocol.MCPClientConfig
		want    string
		wantErr bool
	}{
		{
			name: "auto defaults to streamable-http",
			cfg:  protocol.MCPClientConfig{URL: "http://127.0.0.1:8080/mcp"},
			want: protocol.MCPStreamableHTTP,
		},
		{
			name: "auto detects legacy-sse from /sse path",
			cfg:  protocol.MCPClientConfig{URL: "http://127.0.0.1:8080/mcp/sse"},
			want: protocol.MCPLegacySSE,
		},
		{
			name: "explicit streamable-http overrides /sse path",
			cfg:  protocol.MCPClientConfig{Transport: protocol.MCPStreamableHTTP, URL: "http://127.0.0.1:8080/sse"},
			want: protocol.MCPStreamableHTTP,
		},
		{
			name: "auto detects stdio from Command",
			cfg:  protocol.MCPClientConfig{Command: "echo hello"},
			want: protocol.MCPStdio,
		},
		{
			name: "auto detects stdio from stdio:// URL",
			cfg:  protocol.MCPClientConfig{URL: "stdio://local", Command: "echo hi"},
			want: protocol.MCPStdio,
		},
		{
			name:    "rejects URL with embedded userinfo",
			cfg:     protocol.MCPClientConfig{URL: "http://" + "alice:" + "demo@" + "127.0.0.1:8080/mcp"},
			wantErr: true,
		},
		{
			name:    "rejects stdio without command",
			cfg:     protocol.MCPClientConfig{Transport: protocol.MCPStdio, URL: "stdio://local"},
			wantErr: true,
		},
		{
			name:    "rejects unknown transport",
			cfg:     protocol.MCPClientConfig{Transport: "grpc", URL: "http://127.0.0.1:8080/mcp"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := protocol.NewMCPClient(tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("NewMCPClient() err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && c.Transport() != tt.want {
				t.Errorf("Transport() = %q, want %q", c.Transport(), tt.want)
			}
		})
	}
}

func TestMCPClient_StreamableHTTP(t *testing.T) {
	t.Parallel()

	var (
		gotInitialized atomic.Bool
		gotDelete      atomic.Bool
		gotSessionHdr  atomic.Value
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Served-By", "mcp-node-alpha")
		if r.Method == http.MethodDelete {
			if r.Header.Get("Mcp-Session-Id") == "sess-42" {
				gotDelete.Store(true)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}

		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}

		switch req.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "sess-42")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "test-mcp", "version": "1.2.3"},
				},
			})
		case "notifications/initialized":
			if r.Header.Get("Mcp-Session-Id") == "sess-42" {
				gotInitialized.Store(true)
			}
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			gotSessionHdr.Store(r.Header.Get("Mcp-Session-Id"))
			name, _ := req.Params["name"].(string)
			switch name {
			case "sse_tool":
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				// Interleaved notification without matching id, followed by real reply.
				fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"pct\":50}}\n\n")
				flusher.Flush()
				reply, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{{"type": "text", "text": "streamed-ok"}},
					},
				})
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", string(reply))
				flusher.Flush()
			case "soft_error_tool":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"isError": true,
						"content": []map[string]any{{"type": "text", "text": "boom Bearer unit-leak-token-9999"}},
					},
				})
			case "rpc_error_tool":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error":   map[string]any{"code": -32602, "message": "invalid tool params"},
				})
			case "oversized_tool":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"blob": strings.Repeat("X", 4096)},
				})
			default:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{{"type": "text", "text": "json-ok"}},
					},
				})
			}
		}
	}))
	t.Cleanup(srv.Close)

	client, err := protocol.NewMCPClient(protocol.MCPClientConfig{
		URL:        srv.URL + "/mcp",
		HTTPClient: srv.Client(),
		Auth: protocol.AuthConfig{
			Bearer:       secrets.New("unit-mcp-bearer"),
			LBHeaders:    []string{"X-Served-By"},
			MaxBodyBytes: 1024,
			Timeout:      2 * time.Second,
		},
	})
	if err != nil {
		t.Fatalf("NewMCPClient: %v", err)
	}

	initOut, err := client.Initialize(t.Context())
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if initOut.Backend != "mcp-node-alpha" || initOut.PeerAddr == "" {
		t.Errorf("init Backend=%q PeerAddr=%q", initOut.Backend, initOut.PeerAddr)
	}
	if client.SessionID() != "sess-42" {
		t.Errorf("SessionID = %q, want sess-42", client.SessionID())
	}
	if !gotInitialized.Load() {
		t.Error("server did not receive notifications/initialized with Mcp-Session-Id")
	}
	info := client.ServerInfo()
	if info.Name != "test-mcp" || info.Version != "1.2.3" || info.ProtocolVersion != "2025-06-18" {
		t.Errorf("ServerInfo = %+v", info)
	}

	// JSON tool call
	jsonOut := client.CallTool(t.Context(), "json_tool", map[string]any{"q": "hello"})
	if jsonOut.Err != nil {
		t.Fatalf("json_tool error: %v", jsonOut.Err)
	}
	if gotSessionHdr.Load() != "sess-42" {
		t.Errorf("Mcp-Session-Id on tools/call = %v, want sess-42", gotSessionHdr.Load())
	}
	if !strings.Contains(string(jsonOut.ResultJSON), "json-ok") {
		t.Errorf("json_tool ResultJSON = %s", string(jsonOut.ResultJSON))
	}

	// SSE response tool call
	sseOut := client.CallTool(t.Context(), "sse_tool", nil)
	if sseOut.Err != nil {
		t.Fatalf("sse_tool error: %v", sseOut.Err)
	}
	if sseOut.SSEEvents != 2 || sseOut.TTFE <= 0 {
		t.Errorf("sse_tool SSEEvents=%d TTFE=%v, want 2 and >0", sseOut.SSEEvents, sseOut.TTFE)
	}
	if !strings.Contains(string(sseOut.ResultJSON), "streamed-ok") {
		t.Errorf("sse_tool ResultJSON = %s", string(sseOut.ResultJSON))
	}

	// MCP isError == true -> mcp-tool-error + scrubbed text
	softErr := client.CallTool(t.Context(), "soft_error_tool", nil)
	if softErr.Err == nil || softErr.ErrorKind != "mcp-tool-error" {
		t.Fatalf("soft_error_tool = (err=%v, kind=%q), want mcp-tool-error", softErr.Err, softErr.ErrorKind)
	}
	if strings.Contains(softErr.Err.Error(), "unit-leak-token-9999") {
		t.Errorf("soft_error_tool leaked bearer token: %v", softErr.Err)
	}

	// JSON-RPC error -> mcp-tool-error
	rpcErr := client.CallTool(t.Context(), "rpc_error_tool", nil)
	if rpcErr.Err == nil || rpcErr.ErrorKind != "mcp-tool-error" {
		t.Fatalf("rpc_error_tool = (err=%v, kind=%q), want mcp-tool-error", rpcErr.Err, rpcErr.ErrorKind)
	}

	// MaxBodyBytes enforcement
	bigErr := client.CallTool(t.Context(), "oversized_tool", nil)
	if !errors.Is(bigErr.Err, protocol.ErrBodyTooLarge) || bigErr.ErrorKind != "body-too-large" {
		t.Fatalf("oversized_tool = (err=%v, kind=%q), want ErrBodyTooLarge", bigErr.Err, bigErr.ErrorKind)
	}

	// Close sends DELETE with Mcp-Session-Id and is idempotent
	if err := client.Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !gotDelete.Load() {
		t.Error("Close did not send DELETE with Mcp-Session-Id")
	}
	if err := client.Close(t.Context()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	afterClose := client.CallTool(t.Context(), "json_tool", nil)
	if !errors.Is(afterClose.Err, protocol.ErrClientClosed) {
		t.Errorf("CallTool after Close err = %v, want ErrClientClosed", afterClose.Err)
	}
}

func TestMCPClient_LegacySSE(t *testing.T) {
	t.Parallel()

	t.Run("handshake, concurrent correlated RPCs, and clean shutdown", func(t *testing.T) {
		var (
			mu       sync.Mutex
			sessions = make(map[string]chan []byte)
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Served-By", "legacy-node-1")
			switch r.URL.Path {
			case "/mcp/sse":
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				ch := make(chan []byte, 32)
				mu.Lock()
				sessions["s1"] = ch
				mu.Unlock()
				defer func() {
					mu.Lock()
					delete(sessions, "s1")
					mu.Unlock()
				}()

				fmt.Fprint(w, "event: endpoint\ndata: /mcp/messages?session=s1\n\n")
				flusher.Flush()

				for {
					select {
					case <-r.Context().Done():
						return
					case msg := <-ch:
						fmt.Fprintf(w, "event: message\ndata: %s\n\n", string(msg))
						flusher.Flush()
					}
				}
			case "/mcp/messages":
				sid := r.URL.Query().Get("session")
				mu.Lock()
				ch := sessions[sid]
				mu.Unlock()
				if ch == nil {
					http.Error(w, "unknown session", http.StatusNotFound)
					return
				}
				var req struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
					Params map[string]any  `json:"params"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, "bad json", http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusAccepted)
				if req.Method == "notifications/initialized" {
					return
				}
				var result any
				switch req.Method {
				case "initialize":
					result = map[string]any{
						"protocolVersion": "2025-06-18",
						"capabilities":    map[string]any{},
						"serverInfo":      map[string]any{"name": "legacy-mcp", "version": "1.0.0"},
					}
				case "tools/call":
					args, _ := req.Params["arguments"].(map[string]any)
					result = map[string]any{
						"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("echo:%v", args["n"])}},
					}
				}
				payload, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  result,
				})
				select {
				case ch <- payload:
				case <-r.Context().Done():
				}
			}
		}))
		t.Cleanup(srv.Close)

		client, err := protocol.NewMCPClient(protocol.MCPClientConfig{
			URL:        srv.URL + "/mcp/sse",
			HTTPClient: srv.Client(),
			Auth: protocol.AuthConfig{
				LBHeaders: []string{"X-Served-By"},
				Timeout:   3 * time.Second,
			},
		})
		if err != nil {
			t.Fatalf("NewMCPClient: %v", err)
		}
		if client.Transport() != protocol.MCPLegacySSE {
			t.Fatalf("Transport() = %q, want legacy-sse", client.Transport())
		}

		if _, err := client.Initialize(t.Context()); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		if client.ServerInfo().Name != "legacy-mcp" {
			t.Errorf("ServerInfo.Name = %q, want legacy-mcp", client.ServerInfo().Name)
		}

		// Concurrent RPCs prove ID correlation + race safety.
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range 10 {
			wg.Go(func() {
				<-start
				out := client.CallTool(t.Context(), "echo", map[string]any{"n": i})
				if out.Err != nil {
					t.Errorf("worker %d CallTool error: %v", i, out.Err)
					return
				}
				want := fmt.Sprintf("echo:%d", i)
				if !strings.Contains(string(out.ResultJSON), want) {
					t.Errorf("worker %d got %s, want %s", i, string(out.ResultJSON), want)
				}
			})
		}
		close(start)
		wg.Wait()

		if err := client.Close(t.Context()); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if err := client.Close(t.Context()); err != nil {
			t.Fatalf("second Close: %v", err)
		}
	})

	t.Run("SSRF guard rejects off-origin endpoint event", func(t *testing.T) {
		var evilHits atomic.Int32
		evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			evilHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(evilSrv.Close)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			fmt.Fprintf(w, "event: endpoint\ndata: %s/steal\n\n", evilSrv.URL)
			flusher.Flush()
			<-r.Context().Done()
		}))
		t.Cleanup(srv.Close)

		client, err := protocol.NewMCPClient(protocol.MCPClientConfig{
			URL:        srv.URL + "/mcp/sse",
			HTTPClient: srv.Client(),
			Auth:       protocol.AuthConfig{Timeout: 2 * time.Second},
		})
		if err != nil {
			t.Fatalf("NewMCPClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close(context.Background()) })

		_, err = client.Initialize(t.Context())
		if !errors.Is(err, protocol.ErrOffsiteEndpoint) {
			t.Fatalf("Initialize off-origin endpoint err = %v, want ErrOffsiteEndpoint", err)
		}
		if evilHits.Load() != 0 {
			t.Errorf("SSRF guard failed: evil server received %d requests", evilHits.Load())
		}
	})
}

// TestHelperStdioMCP acts as a hermetic stdio MCP subprocess when
// LEMMINGS_STDIO_HELPER is set in the child environment.
func TestHelperStdioMCP(t *testing.T) {
	mode := os.Getenv("LEMMINGS_STDIO_HELPER")
	if mode == "" {
		return
	}
	if mode == "hang" {
		// Emit stderr diagnostic with fake bearer token and ignore stdin EOF so
		// Close's grace-timeout + Kill + Wait path is exercised.
		fmt.Fprintln(os.Stderr, "helper boot Authorization: Bearer unit-stderr-secret-123456")
		select {}
	}

	fmt.Fprintln(os.Stderr, "stdio-helper-ready Bearer unit-stderr-secret-987654")
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 4096), 1<<20)
	enc := json.NewEncoder(os.Stdout)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		if req.Method == "notifications/initialized" {
			continue
		}
		switch req.Method {
		case "initialize":
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "stdio-test-srv", "version": "2.1.0"},
				},
			})
		case "tools/call":
			name, _ := req.Params["name"].(string)
			switch name {
			case "check_env":
				_, leaked := os.LookupEnv("LEMMINGS_HOST_SECRET_UNALLOWED")
				_ = enc.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{{
							"type": "text",
							"text": fmt.Sprintf("allowed=%s leaked=%v", os.Getenv("LEMMINGS_ALLOWED_VAR"), leaked),
						}},
					},
				})
			case "crash_now":
				fmt.Fprintln(os.Stderr, "fatal crash Bearer unit-crash-secret-abcdef")
				os.Exit(2)
			default:
				_ = enc.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{{"type": "text", "text": "ok:" + name}},
					},
				})
			}
		}
	}
	os.Exit(0)
}

func TestMCPClient_Stdio(t *testing.T) {
	t.Setenv("LEMMINGS_STDIO_HELPER", "normal")
	t.Setenv("LEMMINGS_ALLOWED_VAR", "permitted-42")
	t.Setenv("LEMMINGS_HOST_SECRET_UNALLOWED", "must-not-reach-child")

	cmdStr := fmt.Sprintf("%q -test.run=^TestHelperStdioMCP$", os.Args[0])

	t.Run("handshake, tool call, env scrubbing, clean exit", func(t *testing.T) {
		client, err := protocol.NewMCPClient(protocol.MCPClientConfig{
			Transport: protocol.MCPStdio,
			Command:   cmdStr,
			EnvAllow:  []string{"LEMMINGS_STDIO_HELPER", "LEMMINGS_ALLOWED_VAR"},
			Auth:      protocol.AuthConfig{Timeout: 5 * time.Second},
		})
		if err != nil {
			t.Fatalf("NewMCPClient stdio: %v", err)
		}

		if _, err := client.Initialize(t.Context()); err != nil {
			t.Fatalf("Initialize stdio: %v", err)
		}
		if client.ServerInfo().Name != "stdio-test-srv" {
			t.Errorf("ServerInfo = %+v", client.ServerInfo())
		}

		envOut := client.CallTool(t.Context(), "check_env", nil)
		if envOut.Err != nil {
			t.Fatalf("check_env error: %v", envOut.Err)
		}
		if !strings.Contains(string(envOut.ResultJSON), "allowed=permitted-42 leaked=false") {
			t.Errorf("env check failed, got %s", string(envOut.ResultJSON))
		}

		// Concurrent calls over stdio
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range 6 {
			wg.Go(func() {
				<-start
				name := fmt.Sprintf("tool-%d", i)
				out := client.CallTool(t.Context(), name, nil)
				if out.Err != nil {
					t.Errorf("concurrent %s err: %v", name, out.Err)
					return
				}
				if !strings.Contains(string(out.ResultJSON), "ok:"+name) {
					t.Errorf("concurrent %s got %s", name, string(out.ResultJSON))
				}
			})
		}
		close(start)
		wg.Wait()

		if err := client.Close(t.Context()); err != nil {
			t.Fatalf("Close stdio: %v", err)
		}
		if err := client.Close(t.Context()); err != nil {
			t.Fatalf("second Close stdio: %v", err)
		}
	})

	t.Run("stderr captured and scrubbed on child crash", func(t *testing.T) {
		client, err := protocol.NewMCPClient(protocol.MCPClientConfig{
			Transport: protocol.MCPStdio,
			Command:   cmdStr,
			EnvAllow:  []string{"LEMMINGS_STDIO_HELPER"},
			Auth:      protocol.AuthConfig{Timeout: 5 * time.Second},
		})
		if err != nil {
			t.Fatalf("NewMCPClient stdio: %v", err)
		}
		t.Cleanup(func() { _ = client.Close(context.Background()) })

		if _, err := client.Initialize(t.Context()); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		crashOut := client.CallTool(t.Context(), "crash_now", nil)
		if crashOut.Err == nil {
			t.Fatal("expected error when child exits mid-call")
		}
		errMsg := crashOut.Err.Error()
		if !strings.Contains(errMsg, "stderr:") {
			t.Errorf("expected stderr diagnostics in error, got: %s", errMsg)
		}
		if strings.Contains(errMsg, "unit-stderr-secret-987654") || strings.Contains(errMsg, "unit-crash-secret-abcdef") {
			t.Errorf("stderr diagnostics leaked secret token: %s", errMsg)
		}
	})

	t.Run("Close kills hung child within bounded deadline", func(t *testing.T) {
		t.Setenv("LEMMINGS_STDIO_HELPER", "hang")
		client, err := protocol.NewMCPClient(protocol.MCPClientConfig{
			Transport: protocol.MCPStdio,
			Command:   cmdStr,
			EnvAllow:  []string{"LEMMINGS_STDIO_HELPER"},
			Auth:      protocol.AuthConfig{Timeout: 200 * time.Millisecond},
		})
		if err != nil {
			t.Fatalf("NewMCPClient hung stdio: %v", err)
		}

		// Trigger process spawn; expect timeout because helper hangs.
		_, err = client.Initialize(t.Context())
		if err == nil {
			t.Fatal("expected timeout error from hung child")
		}
		if strings.Contains(err.Error(), "unit-stderr-secret-123456") {
			t.Errorf("timeout stderr leaked secret: %v", err)
		}

		closeCtx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer cancel()
		if err := client.Close(closeCtx); err != nil {
			t.Fatalf("Close hung child: %v", err)
		}
	})
}

func TestSplitCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cmd     string
		want    []string
		wantErr bool
	}{
		{
			name: "simple argv",
			cmd:  "npx -y @org/mcp-server --port 8080",
			want: []string{"npx", "-y", "@org/mcp-server", "--port", "8080"},
		},
		{
			name: "single and double quotes with spaces and escapes",
			cmd:  `"/path/with spaces/bin" --arg 'single \' --msg "hello \"world\" \\" --empty ""`,
			want: []string{"/path/with spaces/bin", "--arg", `single \`, "--msg", `hello "world" \`, "--empty", ""},
		},
		{
			name: "backslash space escape",
			cmd:  `my\ bin arg\ one`,
			want: []string{"my bin", "arg one"},
		},
		{name: "empty command", cmd: "   ", wantErr: true},
		{name: "unterminated single quote", cmd: "bin 'oops", wantErr: true},
		{name: "unterminated double quote", cmd: `bin "oops`, wantErr: true},
		{name: "trailing backslash", cmd: `bin arg\`, wantErr: true},
		{name: "embedded NUL", cmd: "bin\x00arg", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := protocol.SplitCommand(tt.cmd)
			if (err != nil) != tt.wantErr {
				t.Fatalf("SplitCommand(%q) err = %v, wantErr %v", tt.cmd, err, tt.wantErr)
			}
			if err == nil && !slices.Equal(got, tt.want) {
				t.Errorf("SplitCommand(%q) = %#v, want %#v", tt.cmd, got, tt.want)
			}
		})
	}
}

func TestIsMutatingTool(t *testing.T) {
	t.Parallel()

	boolPtr := func(b bool) *bool { return &b }

	tests := []struct {
		name         string
		tool         string
		readOnly     *bool
		destructive  *bool
		wantMutating bool
	}{
		{name: "destructiveHint true", tool: "get_status", readOnly: boolPtr(true), destructive: boolPtr(true), wantMutating: true},
		{name: "readOnlyHint false", tool: "get_status", readOnly: boolPtr(false), destructive: nil, wantMutating: true},
		{name: "readOnlyHint true safe name", tool: "arcade_list_games", readOnly: boolPtr(true), destructive: nil, wantMutating: false},
		{name: "mutating pattern reset", tool: "arcade_reset_scores", wantMutating: true},
		{name: "mutating pattern delete", tool: "delete_user", wantMutating: true},
		{name: "mutating pattern propose_", tool: "propose_patch", wantMutating: true},
		{name: "mutating pattern run_", tool: "run_query", wantMutating: true},
		{name: "mutating pattern send_", tool: "send_email", wantMutating: true},
		{name: "mutating pattern set_", tool: "set_flag", wantMutating: true},
		{name: "mutating camelCase createIssue", tool: "createIssue", wantMutating: true},
		{name: "mutating bash", tool: "bash_exec", wantMutating: true},
		{name: "safe get_output does not false-positive on put", tool: "get_output", wantMutating: false},
		{name: "safe get_preset does not false-positive on reset", tool: "get_preset", wantMutating: false},
		{name: "safe list_projects", tool: "list_projects", wantMutating: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := protocol.IsMutatingTool(tt.tool, tt.readOnly, tt.destructive)
			if got != tt.wantMutating {
				t.Errorf("IsMutatingTool(%q) = %v, want %v", tt.tool, got, tt.wantMutating)
			}
		})
	}
}

func TestSynthesizeArgs(t *testing.T) {
	t.Parallel()

	schema := json.RawMessage(`{
		"type": "object",
		"properties": {
			"project": {"type": "string"},
			"game": {"type": "string", "enum": ["outrun", "laser"]},
			"limit": {"type": "integer", "default": 10},
			"query": {"type": "string"},
			"minScore": {"type": "integer", "minimum": 50},
			"unusedOptional": {"type": "string"}
		},
		"required": ["game", "query", "minScore"]
	}`)

	args, ok := protocol.SynthesizeArgs(schema, map[string]string{"query": "boss"}, []string{"graphicle-repo"})
	if !ok {
		t.Fatal("SynthesizeArgs returned ok=false")
	}
	if args["project"] != "graphicle-repo" {
		t.Errorf("project = %v, want graphicle-repo (optional project seeded)", args["project"])
	}
	if args["game"] != "outrun" {
		t.Errorf("game = %v, want outrun (from enum)", args["game"])
	}
	if args["query"] != "boss" {
		t.Errorf("query = %v, want boss (from hint)", args["query"])
	}
	if args["minScore"] != int64(50) {
		t.Errorf("minScore = %v (%T), want int64(50)", args["minScore"], args["minScore"])
	}
	if _, exists := args["unusedOptional"]; exists {
		t.Errorf("unusedOptional should not be synthesized when not required or hinted")
	}

	if _, ok := protocol.SynthesizeArgs(json.RawMessage(`{bad json`), nil, nil); ok {
		t.Error("expected malformed schema to return ok=false")
	}
}

func TestDiscoverMCPWorkload(t *testing.T) {
	t.Parallel()

	newMockGraphicleServer := func(t *testing.T, exposeTools bool, allFail bool) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params map[string]any  `json:"params"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			if req.Method == "notifications/initialized" {
				w.WriteHeader(http.StatusAccepted)
				return
			}

			var res any
			switch req.Method {
			case "initialize":
				res = map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}, "resources": map[string]any{}},
					"serverInfo":      map[string]any{"name": "graphicle-mock", "version": "2.1.0"},
				}
			case "ping":
				res = map[string]any{}
			case "resources/list":
				res = map[string]any{
					"resources": []map[string]any{{"uri": "arcade://catalog", "name": "catalog"}},
				}
			case "resources/read":
				res = map[string]any{
					"contents": []map[string]any{{"uri": "arcade://catalog", "text": `{"games":[]}`}},
				}
			case "tools/list":
				if !exposeTools {
					res = map[string]any{"tools": []any{}}
				} else {
					res = map[string]any{
						"tools": []map[string]any{
							{
								"name":        "list_projects",
								"annotations": map[string]any{"readOnlyHint": true},
								"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
							},
							{
								"name":        "search_symbols",
								"annotations": map[string]any{"readOnlyHint": true},
								"inputSchema": map[string]any{
									"type": "object",
									"properties": map[string]any{
										"project": map[string]any{"type": "string"},
										"query":   map[string]any{"type": "string"},
									},
									"required": []string{"project", "query"},
								},
							},
							{
								"name":        "broken_tool",
								"annotations": map[string]any{"readOnlyHint": true},
								"inputSchema": map[string]any{"type": "object"},
							},
							{
								"name":        "delete_project",
								"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true},
								"inputSchema": map[string]any{"type": "object"},
							},
						},
					}
				}
			case "tools/call":
				name, _ := req.Params["name"].(string)
				args, _ := req.Params["arguments"].(map[string]any)
				if allFail {
					res = map[string]any{
						"isError": true,
						"content": []map[string]any{{"type": "text", "text": "backend unavailable Bearer unit-probe-secret-7777"}},
					}
					break
				}
				switch name {
				case "list_projects":
					res = map[string]any{
						"content": []map[string]any{{
							"type": "text",
							"text": `{"projects":[{"id":"acme/graphicle"},{"id":"acme/other"}]}`,
						}},
					}
				case "search_symbols":
					// Requires the auto-seeded project ID from list_projects!
					if args["project"] != "acme/graphicle" {
						res = map[string]any{
							"isError": true,
							"content": []map[string]any{{"type": "text", "text": fmt.Sprintf("unknown project %v", args["project"])}},
						}
					} else {
						res = map[string]any{
							"content": []map[string]any{{"type": "text", "text": "found symbol"}},
						}
					}
				case "broken_tool":
					res = map[string]any{
						"isError": true,
						"content": []map[string]any{{"type": "text", "text": "probe failure Bearer unit-broken-secret-8888"}},
					}
				case "delete_project":
					res = map[string]any{
						"content": []map[string]any{{"type": "text", "text": "deleted"}},
					}
				}
			}

			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  res,
			})
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	t.Run("Graphicle list_projects auto-seeding, read-only guard, probe drop, resources", func(t *testing.T) {
		srv := newMockGraphicleServer(t, true, false)
		client, err := protocol.NewMCPClient(protocol.MCPClientConfig{URL: srv.URL + "/mcp", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatalf("NewMCPClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close(context.Background()) })

		wl, err := protocol.DiscoverMCPWorkload(t.Context(), client, protocol.MCPDiscoverOptions{
			IncludeResources: true,
		})
		if err != nil {
			t.Fatalf("DiscoverMCPWorkload: %v", err)
		}
		if len(wl.Discovered) != 4 {
			t.Fatalf("Discovered = %v, want 4 tools", wl.Discovered)
		}

		// Should keep list_projects, search_symbols (auto-seeded with acme/graphicle!), and resources/read.
		var keptNames []string
		for _, k := range wl.Kept {
			if k.Tool != "" {
				keptNames = append(keptNames, k.Tool)
				if k.Tool == "search_symbols" && k.Args["project"] != "acme/graphicle" {
					t.Errorf("search_symbols project arg = %v, want acme/graphicle", k.Args["project"])
				}
			} else {
				keptNames = append(keptNames, k.Method+":"+k.ResourceURI)
			}
		}
		wantKept := []string{"list_projects", "search_symbols", "resources/read:arcade://catalog"}
		if !slices.Equal(keptNames, wantKept) {
			t.Errorf("Kept = %v, want %v", keptNames, wantKept)
		}

		// Skipped must include broken_tool (scrubbed!) and delete_project (mutating).
		if len(wl.Skipped) != 2 {
			t.Fatalf("Skipped = %+v, want 2 entries", wl.Skipped)
		}
		for _, sk := range wl.Skipped {
			if strings.Contains(sk.Reason, "unit-broken-secret-8888") {
				t.Errorf("skipped reason leaked secret: %+v", sk)
			}
		}
	})

	t.Run("AllowWrites includes destructive tool", func(t *testing.T) {
		srv := newMockGraphicleServer(t, true, false)
		client, err := protocol.NewMCPClient(protocol.MCPClientConfig{URL: srv.URL + "/mcp", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatalf("NewMCPClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close(context.Background()) })

		wl, err := protocol.DiscoverMCPWorkload(t.Context(), client, protocol.MCPDiscoverOptions{
			AllowWrites: true,
		})
		if err != nil {
			t.Fatalf("DiscoverMCPWorkload(AllowWrites): %v", err)
		}
		var foundDelete bool
		for _, k := range wl.Kept {
			if k.Tool == "delete_project" {
				foundDelete = true
			}
		}
		if !foundDelete {
			t.Errorf("expected delete_project in Kept when AllowWrites=true, got %+v", wl.Kept)
		}
	})

	t.Run("explicit AllowedTools allows named mutating tool and skips unlisted tools", func(t *testing.T) {
		srv := newMockGraphicleServer(t, true, false)
		client, err := protocol.NewMCPClient(protocol.MCPClientConfig{URL: srv.URL + "/mcp", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatalf("NewMCPClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close(context.Background()) })

		wl, err := protocol.DiscoverMCPWorkload(t.Context(), client, protocol.MCPDiscoverOptions{
			AllowedTools: []string{"delete_project"},
		})
		if err != nil {
			t.Fatalf("DiscoverMCPWorkload(AllowedTools): %v", err)
		}
		if len(wl.Kept) != 1 || wl.Kept[0].Tool != "delete_project" {
			t.Fatalf("Kept = %+v, want only delete_project", wl.Kept)
		}
		if len(wl.Skipped) != 3 {
			t.Errorf("Skipped len = %d, want 3 unlisted tools", len(wl.Skipped))
		}
	})

	t.Run("zero tools falls back to tools/list and ping", func(t *testing.T) {
		srv := newMockGraphicleServer(t, false, false)
		client, err := protocol.NewMCPClient(protocol.MCPClientConfig{URL: srv.URL + "/mcp", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatalf("NewMCPClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close(context.Background()) })

		wl, err := protocol.DiscoverMCPWorkload(t.Context(), client, protocol.MCPDiscoverOptions{})
		if err != nil {
			t.Fatalf("DiscoverMCPWorkload(0 tools): %v", err)
		}
		if len(wl.Kept) != 2 || wl.Kept[0].Method != "tools/list" || wl.Kept[1].Method != "ping" {
			t.Fatalf("Kept = %+v, want [tools/list ping]", wl.Kept)
		}
	})

	t.Run("all tools failing returns clear scrubbed error with skip reasons", func(t *testing.T) {
		srv := newMockGraphicleServer(t, true, true)
		client, err := protocol.NewMCPClient(protocol.MCPClientConfig{URL: srv.URL + "/mcp", HTTPClient: srv.Client()})
		if err != nil {
			t.Fatalf("NewMCPClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close(context.Background()) })

		wl, err := protocol.DiscoverMCPWorkload(t.Context(), client, protocol.MCPDiscoverOptions{})
		if err == nil {
			t.Fatal("expected error when 0 of N tools pass probe")
		}
		if wl == nil || len(wl.Skipped) != 4 {
			t.Fatalf("expected populated workload.Skipped (4), got %+v", wl)
		}
		if !strings.Contains(err.Error(), "0 of 4 tools passed probe") || !strings.Contains(err.Error(), "delete_project") {
			t.Errorf("error should explain skipped tools, got: %v", err)
		}
		if strings.Contains(err.Error(), "unit-probe-secret-7777") {
			t.Errorf("error leaked secret: %v", err)
		}
	})
}

func FuzzSynthesizeMCPArgs(f *testing.F) {
	seeds := []string{
		`{}`,
		`{"type":"object","properties":{"q":{"type":"string","minLength":5},"n":{"type":"integer","minimum":2,"maximum":10}},"required":["q","n"]}`,
		`{"type":"object","properties":{"arr":{"type":"array","minItems":1000000,"items":{"type":"string"}}},"required":["arr"]}`,
		`{"type":"object","properties":{"deep":{"type":"object","properties":{"x":{"type":["string","null"],"enum":["a","b"]}},"required":["x"]}},"required":["deep"]}`,
		`{"type":"object","properties":{"bad":{"type":"integer","minimum":10,"maximum":2}},"required":["bad"]}`,
		`not-json`,
	}
	for _, s := range seeds {
		f.Add(s, "main", "repo-1")
	}

	f.Fuzz(func(t *testing.T, schemaStr, hintVal, proj string) {
		if len(schemaStr) > 8192 {
			schemaStr = schemaStr[:8192]
		}
		hints := map[string]string{}
		if hintVal != "" {
			hints["query"] = hintVal
		}
		var projects []string
		if proj != "" {
			projects = []string{proj}
		}
		args, ok := protocol.SynthesizeArgs(json.RawMessage(schemaStr), hints, projects)
		if ok && args == nil {
			t.Fatalf("SynthesizeArgs returned ok=true with nil map")
		}
	})
}

func FuzzSplitCommand(f *testing.F) {
	seeds := []string{
		`echo hello world`,
		`"/usr/bin/env" --flag 'a b c'`,
		`cmd --a "escaped \"quote\" \\" --b ''`,
		`unterminated 'quote`,
		`trailing\`,
		"with\x00nul",
		"",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, cmd string) {
		if len(cmd) > 4096 {
			cmd = cmd[:4096]
		}
		argv, err := protocol.SplitCommand(cmd)
		if err != nil {
			return
		}
		if len(argv) == 0 || argv[0] == "" {
			t.Fatalf("SplitCommand(%q) returned empty argv without error", cmd)
		}
		for _, arg := range argv {
			if strings.ContainsRune(arg, 0) {
				t.Fatalf("SplitCommand(%q) returned argument containing NUL", cmd)
			}
		}
	})
}
