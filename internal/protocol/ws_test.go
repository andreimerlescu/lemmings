package protocol_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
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

// deadlineOnlyContext exposes a Deadline while keeping Done nil and Err nil,
// deterministically exercising the window where a socket deadline fires before
// Go's runtime timer marks ctx.Err() != nil.
type deadlineOnlyContext struct {
	context.Context
	deadline time.Time
}

func (d deadlineOnlyContext) Deadline() (time.Time, bool) { return d.deadline, true }
func (d deadlineOnlyContext) Done() <-chan struct{}       { return nil }
func (d deadlineOnlyContext) Err() error                  { return nil }

func TestWSClient_DeadlineSemantics(t *testing.T) {
	t.Parallel()

	silentCh := make(chan struct{}, 16)
	wsHandler := websocket.Server{
		Handler: func(conn *websocket.Conn) {
			for {
				var msg string
				if err := websocket.Message.Receive(conn, &msg); err != nil {
					return
				}
				if msg == "silent" {
					select {
					case silentCh <- struct{}{}:
					default:
					}
					continue
				}
				if err := websocket.Message.Send(conn, "echo:"+msg); err != nil {
					return
				}
			}
		},
	}

	srv := httptest.NewServer(wsHandler)
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	c, err := protocol.DialWS(t.Context(), wsURL, nil, protocol.AuthConfig{
		Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	sendSilent := func(t *testing.T) {
		t.Helper()
		if _, err := c.Send(t.Context(), "silent"); err != nil {
			t.Fatalf("Send(silent): %v", err)
		}
		select {
		case <-silentCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for server to receive silent trigger")
		}
	}

	t.Run("ctx deadline expires mid-Receive returns DeadlineExceeded with ctx.Err set", func(t *testing.T) {
		sendSilent(t)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()

		_, _, err := c.Receive(ctx, 2*time.Second)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Receive error = %v, want context.DeadlineExceeded", err)
		}
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("ctx.Err() on return = %v, want context.DeadlineExceeded", ctx.Err())
		}
	})

	t.Run("ctx deadline equal to per-call wait returns DeadlineExceeded consistently", func(t *testing.T) {
		for i := range 5 {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			_, _, err := c.Receive(ctx, 20*time.Millisecond)
			ctxErr := ctx.Err()
			cancel()

			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("iter %d: Receive error = %v, want context.DeadlineExceeded", i, err)
			}
			if !errors.Is(ctxErr, context.DeadlineExceeded) {
				t.Fatalf("iter %d: ctx.Err() on return = %v, want context.DeadlineExceeded", i, ctxErr)
			}
		}
	})

	t.Run("socket deadline firing before ctx.Err still returns DeadlineExceeded", func(t *testing.T) {
		dlCtx := deadlineOnlyContext{
			Context:  t.Context(),
			deadline: time.Now().Add(25 * time.Millisecond),
		}
		_, _, err := c.Receive(dlCtx, 2*time.Second)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Receive(deadlineOnlyContext) error = %v, want context.DeadlineExceeded", err)
		}
	})

	t.Run("per-call wait expires while ctx has plenty of time returns non-context timeout", func(t *testing.T) {
		longCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		_, _, err := c.Receive(longCtx, 30*time.Millisecond)
		if err == nil {
			t.Fatal("Receive error = nil, want timeout error")
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Receive error = %v, must NOT match context.DeadlineExceeded when only per-call wait expired", err)
		}
		if errors.Is(err, context.Canceled) {
			t.Fatalf("Receive error = %v, must NOT match context.Canceled", err)
		}
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("Receive error = %v, want net.Error with Timeout()==true", err)
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("Receive error = %v, want os.ErrDeadlineExceeded", err)
		}
		if longCtx.Err() != nil {
			t.Fatalf("longCtx.Err() = %v, want nil", longCtx.Err())
		}
	})

	t.Run("per-call wait expires with no ctx deadline preserves timeout error and classifies timeout", func(t *testing.T) {
		ex := c.Exchange(t.Context(), "silent", 30*time.Millisecond, "")
		if ex.Err == nil {
			t.Fatal("Exchange error = nil, want timeout error")
		}
		if errors.Is(ex.Err, context.DeadlineExceeded) {
			t.Fatalf("Exchange error = %v, must NOT match context.DeadlineExceeded", ex.Err)
		}
		var netErr net.Error
		if !errors.As(ex.Err, &netErr) || !netErr.Timeout() {
			t.Fatalf("Exchange error = %v, want net.Error with Timeout()==true", ex.Err)
		}
		if ex.ErrorKind != "timeout" {
			t.Fatalf("Exchange ErrorKind = %q, want timeout", ex.ErrorKind)
		}
		select {
		case <-silentCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out draining silent trigger")
		}
	})

	t.Run("explicit ctx cancellation unblocks Receive promptly", func(t *testing.T) {
		cancelCtx, cancel := context.WithCancel(t.Context())
		timer := time.AfterFunc(25*time.Millisecond, cancel)
		defer timer.Stop()
		defer cancel()

		start := time.Now()
		_, _, err := c.Receive(cancelCtx, 5*time.Second)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Receive on cancelled ctx error = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("Receive took %v to unblock after cancel, want < 1s", elapsed)
		}
	})

	t.Run("connection stays usable after Receive deadlines are cleared", func(t *testing.T) {
		ex := c.Exchange(t.Context(), "after-timeouts", time.Second, "echo:after-timeouts")
		if ex.Err != nil {
			t.Fatalf("Exchange after Receive timeouts failed: %v", ex.Err)
		}
	})
}

func TestWSClient_SendTimeoutSemantics(t *testing.T) {
	t.Parallel()

	releaseSrv := make(chan struct{})
	wsHandler := websocket.Server{
		Handler: func(conn *websocket.Conn) {
			// Intentionally never read so client writes eventually block on TCP backpressure.
			<-releaseSrv
		},
	}
	srv := httptest.NewServer(wsHandler)
	t.Cleanup(func() {
		close(releaseSrv)
		srv.Close()
	})
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	chunk := strings.Repeat("A", 64<<10)

	t.Run("socket deadline firing before ctx.Err returns DeadlineExceeded", func(t *testing.T) {
		c, err := protocol.DialWS(t.Context(), wsURL, nil, protocol.AuthConfig{
			Timeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("DialWS: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })

		dlCtx := deadlineOnlyContext{
			Context:  t.Context(),
			deadline: time.Now().Add(-time.Millisecond),
		}
		if _, err := c.Send(dlCtx, "past-deadline"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Send(deadlineOnlyContext) error = %v, want context.DeadlineExceeded", err)
		}
	})

	t.Run("per-call write timeout while ctx active returns non-context timeout", func(t *testing.T) {
		c, err := protocol.DialWS(t.Context(), wsURL, nil, protocol.AuthConfig{
			Timeout: 30 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("DialWS: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })

		longCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		var sendErr error
		for range 512 {
			if _, err := c.Send(longCtx, chunk); err != nil {
				sendErr = err
				break
			}
		}
		if sendErr == nil {
			t.Fatal("expected blocked Send to time out on stalled peer")
		}
		if errors.Is(sendErr, context.DeadlineExceeded) {
			t.Fatalf("Send error = %v, must NOT match context.DeadlineExceeded when only per-call timeout expired", sendErr)
		}
		var netErr net.Error
		if !errors.As(sendErr, &netErr) || !netErr.Timeout() {
			t.Fatalf("Send error = %v, want net.Error with Timeout()==true", sendErr)
		}
		if longCtx.Err() != nil {
			t.Fatalf("longCtx.Err() = %v, want nil", longCtx.Err())
		}
	})

	t.Run("ctx deadline expiring mid-Send returns DeadlineExceeded with ctx.Err set", func(t *testing.T) {
		c, err := protocol.DialWS(t.Context(), wsURL, nil, protocol.AuthConfig{
			Timeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("DialWS: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })

		shortCtx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel()

		var sendErr error
		for range 512 {
			if _, err := c.Send(shortCtx, chunk); err != nil {
				sendErr = err
				break
			}
		}
		if !errors.Is(sendErr, context.DeadlineExceeded) {
			t.Fatalf("Send error = %v, want context.DeadlineExceeded", sendErr)
		}
		if !errors.Is(shortCtx.Err(), context.DeadlineExceeded) {
			t.Fatalf("shortCtx.Err() on return = %v, want context.DeadlineExceeded", shortCtx.Err())
		}
	})
}

func TestDialWS_HandshakeDeadlineSemantics(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	var (
		mu    sync.Mutex
		conns []net.Conn
		wg    sync.WaitGroup
	)
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
		mu.Lock()
		for _, conn := range conns {
			_ = conn.Close()
		}
		mu.Unlock()
	})

	wsURL := "ws://" + ln.Addr().String() + "/ws"

	t.Run("ctx deadline expires during handshake returns DeadlineExceeded", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 35*time.Millisecond)
		defer cancel()

		_, err := protocol.DialWS(ctx, wsURL, nil, protocol.AuthConfig{Timeout: 5 * time.Second})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("DialWS error = %v, want context.DeadlineExceeded", err)
		}
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("ctx.Err() = %v, want context.DeadlineExceeded", ctx.Err())
		}
	})

	t.Run("socket deadline firing before ctx.Err during handshake returns DeadlineExceeded", func(t *testing.T) {
		dlCtx := deadlineOnlyContext{
			Context:  t.Context(),
			deadline: time.Now().Add(35 * time.Millisecond),
		}
		_, err := protocol.DialWS(dlCtx, wsURL, nil, protocol.AuthConfig{Timeout: 5 * time.Second})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("DialWS(deadlineOnlyContext) error = %v, want context.DeadlineExceeded", err)
		}
	})

	t.Run("per-call auth timeout expires during handshake while ctx active returns non-context timeout", func(t *testing.T) {
		longCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		_, err := protocol.DialWS(longCtx, wsURL, nil, protocol.AuthConfig{Timeout: 35 * time.Millisecond})
		if err == nil {
			t.Fatal("DialWS error = nil, want timeout error")
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("DialWS error = %v, must NOT match context.DeadlineExceeded", err)
		}
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("DialWS error = %v, want net.Error with Timeout()==true", err)
		}
		if longCtx.Err() != nil {
			t.Fatalf("longCtx.Err() = %v, want nil", longCtx.Err())
		}
	})
}
