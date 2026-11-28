package protocol_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"golang.org/x/net/websocket"
)

func TestWSClient_LifecycleAndHeaders(t *testing.T) {
	t.Parallel()

	var (
		gotAuth   string
		gotCustom string
		gotCookie string
	)
	wsHandler := websocket.Server{
		Handshake: func(cfg *websocket.Config, req *http.Request) error {
			gotAuth = req.Header.Get("Authorization")
			gotCustom = req.Header.Get("X-Client-Key")
			gotCookie = req.Header.Get("Cookie")
			if cfg.Header == nil {
				cfg.Header = make(http.Header)
			}
			cfg.Header.Set("X-Served-By", "ws-edge-3")
			return nil
		},
		Handler: func(conn *websocket.Conn) {
			for {
				var msg string
				if err := websocket.Message.Receive(conn, &msg); err != nil {
					return
				}
				switch msg {
				case "oversized":
					_ = websocket.Message.Send(conn, strings.Repeat("Z", 2048))
				case "silent":
					// Intentionally do not reply so Receive timeout/cancel is tested.
					continue
				default:
					_ = websocket.Message.Send(conn, "echo:"+msg)
				}
			}
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Served-By", "ws-edge-3")
		wsHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	auth := protocol.AuthConfig{
		Bearer: secrets.New("unit-ws-bearer-token"),
		Headers: []secrets.Header{
			{Key: "X-Client-Key", Value: secrets.New("unit-ws-custom-key")},
			{Key: "Host", Value: secrets.New("spoofed.example")},
		},
		LBHeaders:    []string{"X-Served-By"},
		MaxBodyBytes: 512,
		Timeout:      2 * time.Second,
	}
	cookies := []*http.Cookie{{Name: "session", Value: "abc123"}}

	c, err := protocol.DialWS(t.Context(), wsURL, cookies, auth)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	hs := c.HandshakeOutcome()
	if hs.StatusCode != http.StatusSwitchingProtocols {
		t.Errorf("Handshake StatusCode = %d, want 101", hs.StatusCode)
	}
	if hs.Backend != "ws-edge-3" {
		t.Errorf("Handshake Backend = %q, want ws-edge-3", hs.Backend)
	}
	if hs.PeerAddr == "" {
		t.Error("Handshake PeerAddr should be non-empty")
	}
	if hs.Headers.Get("X-Served-By") != "ws-edge-3" {
		t.Errorf("Handshake Headers X-Served-By = %q, want ws-edge-3", hs.Headers.Get("X-Served-By"))
	}
	if gotAuth != "Bearer unit-ws-bearer-token" {
		t.Errorf("server Authorization = %q, want Bearer token", gotAuth)
	}
	if gotCustom != "unit-ws-custom-key" {
		t.Errorf("server X-Client-Key = %q, want custom key", gotCustom)
	}
	if !strings.Contains(gotCookie, "session=abc123") {
		t.Errorf("server Cookie = %q, want session=abc123", gotCookie)
	}

	// Send + Receive
	sent, err := c.Send(t.Context(), "hello")
	if err != nil || sent != 5 {
		t.Fatalf("Send = (%d, %v), want (5, nil)", sent, err)
	}
	reply, recvd, err := c.Receive(t.Context(), time.Second)
	if err != nil || reply != "echo:hello" || recvd != int64(len("echo:hello")) {
		t.Fatalf("Receive = (%q, %d, %v), want (echo:hello, 10, nil)", reply, recvd, err)
	}

	// Exchange match
	ex := c.Exchange(t.Context(), "ping", time.Second, "echo:ping")
	if ex.Err != nil {
		t.Fatalf("Exchange error: %v", ex.Err)
	}
	if ex.FramesSent != 1 || ex.FramesRecv != 1 || ex.Backend != "ws-edge-3" {
		t.Errorf("Exchange outcome unexpected: %+v", ex)
	}

	// Exchange expect mismatch
	exBad := c.Exchange(t.Context(), "ping", time.Second, "does-not-match")
	if exBad.Err == nil || exBad.ErrorKind != "ws-expect" {
		t.Fatalf("Exchange mismatch = (err=%v, kind=%q), want ws-expect", exBad.Err, exBad.ErrorKind)
	}

	// Receive respects cancellation
	cancelCtx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, _, err = c.Receive(cancelCtx, time.Second)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Receive on silent peer error = %v, want DeadlineExceeded", err)
	}

	// MaxBodyBytes enforced on oversized server frame
	if _, err := c.Send(t.Context(), "oversized"); err != nil {
		t.Fatalf("Send oversized trigger: %v", err)
	}
	_, _, err = c.Receive(t.Context(), time.Second)
	if !errors.Is(err, protocol.ErrBodyTooLarge) {
		t.Fatalf("Receive oversized error = %v, want ErrBodyTooLarge", err)
	}

	// Idempotent Close and post-close rejection
	if err := c.Close(); err != nil {
		t.Fatalf("first Close error: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second Close error: %v", err)
	}
	if _, err := c.Send(t.Context(), "after-close"); !errors.Is(err, protocol.ErrClientClosed) {
		t.Errorf("Send after Close error = %v, want ErrClientClosed", err)
	}
}

func TestDialWS_SecurityGuards(t *testing.T) {
	t.Parallel()

	t.Run("rejects embedded userinfo", func(t *testing.T) {
		raw := "ws://" + "alice:" + "demo@" + "127.0.0.1:9999/ws"
		if _, err := protocol.DialWS(t.Context(), raw, nil, protocol.AuthConfig{}); err == nil {
			t.Fatal("expected error for URL with userinfo")
		}
	})

	t.Run("rejects non-ws scheme", func(t *testing.T) {
		if _, err := protocol.DialWS(t.Context(), "http://127.0.0.1:9999/ws", nil, protocol.AuthConfig{}); err == nil {
			t.Fatal("expected error for http scheme")
		}
	})

	t.Run("blocks cloud metadata IP via SafeDialContext", func(t *testing.T) {
		_, err := protocol.DialWS(t.Context(), "ws://169.254.169.254:80/ws", nil, protocol.AuthConfig{Timeout: time.Second})
		if !errors.Is(err, discovery.ErrBlockedAddress) {
			t.Fatalf("DialWS IMDS error = %v, want ErrBlockedAddress", err)
		}
	})
}
