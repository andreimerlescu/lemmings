package protocol

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"golang.org/x/net/websocket"
)

const maxWSHandshakeSniffBytes = 64 << 10

// aLongTimeAgo is a non-zero time in the past used to unblock in-flight
// net.Conn I/O immediately when a caller context is cancelled or expires.
var aLongTimeAgo = time.Unix(1, 0)

// wsOperationDeadline computes the effective deadline for a WebSocket operation
// bounded by ctx and timeout (defaulting to DefaultTimeout when timeout <= 0).
// deadlineFromCtx is true when ctx carries a deadline earlier than or equal to
// the per-call deadline.
func wsOperationDeadline(ctx context.Context, timeout time.Duration) (dl time.Time, ctxDeadline time.Time, deadlineFromCtx bool) {
	callDeadline := time.Now().Add(effectiveTimeout(timeout))
	if cdl, ok := ctx.Deadline(); ok && !cdl.After(callDeadline) {
		return cdl, cdl, true
	}
	return callDeadline, time.Time{}, false
}

func isTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func normalizeWSDialErr(ctx context.Context, err error, ctxDeadline time.Time, deadlineFromCtx bool) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if deadlineFromCtx && isTimeout(err) && !time.Now().Before(ctxDeadline) {
		return context.DeadlineExceeded
	}
	if !deadlineFromCtx && errors.Is(err, context.DeadlineExceeded) {
		return os.ErrDeadlineExceeded
	}
	return sanitizeURLError(err)
}

// WSClient is a bounded WebSocket client dialed through discovery.SafeDialContext
// and discovery.MinTLSConfig.
//
// Send and Receive are safe for concurrent use (serialized on separate write
// and read mutexes). Close is idempotent and unblocks in-flight I/O.
type WSClient struct {
	ws             *websocket.Conn
	safeURL        string
	auth           AuthConfig
	maxBodyBytes   int64
	handshake      CallOutcome
	upgradeHeaders http.Header
	peerAddr       string
	backend        string
	tlsInfo        *discovery.TLSInfo

	writeMu   sync.Mutex
	readMu    sync.Mutex
	closed    atomic.Bool
	closeOnce sync.Once
}

// DialWS opens a WebSocket connection to rawURL (ws:// or wss://) strictly
// through discovery.SafeDialContext and discovery.MinTLSConfig, attaches auth
// headers and optional cookies, and captures handshake latency, remote PeerAddr,
// and HTTP 101 upgrade headers for backend resolution.
func DialWS(ctx context.Context, rawURL string, cookies []*http.Cookie, auth AuthConfig) (*WSClient, error) {
	if ctx == nil {
		return nil, errors.New("ws dial: nil context")
	}
	if _, err := discovery.ParseEndpointOrigin(rawURL); err != nil {
		return nil, fmt.Errorf("ws dial: %w", err)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "ws" && parsed.Scheme != "wss") {
		return nil, errors.New("ws dial: URL must use ws or wss scheme")
	}
	host := parsed.Hostname()
	if host == "" {
		return nil, errors.New("ws dial: missing host")
	}
	port := parsed.Port()
	if port == "" {
		if parsed.Scheme == "wss" {
			port = "443"
		} else {
			port = "80"
		}
	}

	httpOriginScheme := "http"
	if parsed.Scheme == "wss" {
		httpOriginScheme = "https"
	}
	originURL := httpOriginScheme + "://" + parsed.Host

	cfg, err := websocket.NewConfig(rawURL, originURL)
	if err != nil {
		return nil, fmt.Errorf("ws config: %w", sanitizeURLError(err))
	}
	if cfg.Header == nil {
		cfg.Header = make(http.Header)
	}
	authCopy := cloneAuthConfig(auth)
	applyAuthToHeaderMap(cfg.Header, authCopy)
	attachCookiesToHeader(cfg.Header, cookies)

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ws dial %s: %w", discovery.SafeURL(rawURL), err)
	}

	timeout := effectiveTimeout(authCopy.Timeout)
	dl, ctxDeadline, deadlineFromCtx := wsOperationDeadline(ctx, timeout)
	var (
		dialCtx context.Context
		cancel  context.CancelFunc
	)
	if deadlineFromCtx {
		dialCtx, cancel = ctx, func() {}
	} else {
		dialCtx, cancel = context.WithDeadline(ctx, dl)
	}
	defer cancel()

	start := time.Now()
	safeDial := discovery.SafeDialContext(&net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	})
	rawConn, err := safeDial(dialCtx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, fmt.Errorf("ws dial %s: %w", discovery.SafeURL(rawURL), normalizeWSDialErr(ctx, err, ctxDeadline, deadlineFromCtx))
	}

	peerAddr := ""
	if rawConn.RemoteAddr() != nil {
		peerAddr = rawConn.RemoteAddr().String()
	}

	var (
		netConn net.Conn = rawConn
		tlsInfo *discovery.TLSInfo
	)
	if parsed.Scheme == "wss" {
		tlsCfg := tlsConfigForAuth(authCopy)
		if tlsCfg.ServerName == "" {
			tlsCfg.ServerName = host
		}
		tlsConn := tls.Client(rawConn, tlsCfg)
		if err := tlsConn.HandshakeContext(dialCtx); err != nil {
			_ = rawConn.Close() // best-effort cleanup on TLS handshake failure
			return nil, fmt.Errorf("ws tls handshake %s: %w", discovery.SafeURL(rawURL), normalizeWSDialErr(ctx, err, ctxDeadline, deadlineFromCtx))
		}
		tlsInfo = discovery.ExtractTLSInfo(tlsConn.ConnectionState(), isMutualTLS(authCopy))
		cfg.TlsConfig = tlsCfg
		netConn = tlsConn
	}

	// Only arm a socket deadline directly when the per-call timeout governs
	// (or when ctx has no Done channel). When ctx's deadline governs, letting
	// context.AfterFunc unblock netConn ensures ctx.Err() is already marked
	// before websocket.NewClient returns, avoiding a netpoll-vs-context timer race.
	if !deadlineFromCtx || ctx.Done() == nil {
		_ = netConn.SetDeadline(dl)
	}
	afterDone := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		defer close(afterDone)
		_ = netConn.SetDeadline(aLongTimeAgo)
	})

	sniffer := newHandshakeSniffConn(netConn, maxWSHandshakeSniffBytes)
	ws, err := websocket.NewClient(cfg, sniffer)
	sniffer.stop()
	stopped := stopCancel()
	if !stopped {
		<-afterDone
	}
	if !stopped || err != nil {
		if ws != nil {
			_ = ws.Close()
		} else {
			_ = netConn.Close()
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("ws handshake %s: %w", discovery.SafeURL(rawURL), ctxErr)
		}
		if deadlineFromCtx && isTimeout(err) && !time.Now().Before(ctxDeadline) {
			return nil, fmt.Errorf("ws handshake %s: %w", discovery.SafeURL(rawURL), context.DeadlineExceeded)
		}
		if err != nil {
			return nil, fmt.Errorf("ws handshake %s: %w", discovery.SafeURL(rawURL), sanitizeURLError(err))
		}
		return nil, fmt.Errorf("ws handshake %s: cancelled", discovery.SafeURL(rawURL))
	}
	_ = netConn.SetDeadline(time.Time{})

	maxBody := effectiveMaxBody(authCopy.MaxBodyBytes)
	ws.MaxPayloadBytes = int(maxBody)

	statusCode, upgradeHeaders := sniffer.parsedUpgradeResponse()
	if statusCode == 0 {
		statusCode = http.StatusSwitchingProtocols
	}
	backend := ResolveLBBackend(upgradeHeaders, authCopy.LBHeaders, peerAddr)
	elapsed := time.Since(start)
	safeURL := discovery.SafeURL(rawURL)

	return &WSClient{
		ws:             ws,
		safeURL:        safeURL,
		auth:           authCopy,
		maxBodyBytes:   maxBody,
		upgradeHeaders: upgradeHeaders,
		peerAddr:       peerAddr,
		backend:        backend,
		tlsInfo:        cloneTLSInfo(tlsInfo),
		handshake: CallOutcome{
			Protocol:   WS,
			Operation:  "handshake",
			URL:        safeURL,
			StatusCode: statusCode,
			Duration:   elapsed,
			TTFB:       elapsed,
			PeerAddr:   peerAddr,
			Backend:    backend,
			TLS:        cloneTLSInfo(tlsInfo),
			Headers:    upgradeHeaders.Clone(),
		},
	}, nil
}

func attachCookiesToHeader(hdr http.Header, cookies []*http.Cookie) {
	if len(cookies) == 0 {
		return
	}
	dummy := &http.Request{Header: make(http.Header)}
	for _, ck := range cookies {
		if ck == nil || ck.Name == "" || hasHeaderControlChars(ck.Name) || hasHeaderControlChars(ck.Value) {
			continue
		}
		dummy.AddCookie(ck)
	}
	encoded := dummy.Header.Get("Cookie")
	if encoded == "" {
		return
	}
	if existing := hdr.Get("Cookie"); existing != "" {
		hdr.Set("Cookie", existing+"; "+encoded)
	} else {
		hdr.Set("Cookie", encoded)
	}
}

// HandshakeOutcome returns an independent copy of the WebSocket upgrade
// handshake outcome, including captured upgrade headers and backend attribution.
func (c *WSClient) HandshakeOutcome() CallOutcome {
	out := c.handshake
	if c.handshake.Headers != nil {
		out.Headers = c.handshake.Headers.Clone()
	}
	out.TLS = cloneTLSInfo(c.handshake.TLS)
	return out
}

// Send writes a single text frame to the WebSocket connection, honoring ctx
// cancellation and deadlines. Returns bytes written on success. When ctx is
// cancelled or its deadline expires, Send returns ctx.Err() (or
// context.DeadlineExceeded); when only the per-call write timeout expires while
// ctx remains active, Send preserves the underlying timeout net.Error.
func (c *WSClient) Send(ctx context.Context, msg string) (int64, error) {
	if ctx == nil {
		return 0, errors.New("ws send: nil context")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if c.closed.Load() {
		return 0, ErrClientClosed
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if c.closed.Load() {
		return 0, ErrClientClosed
	}

	dl, ctxDeadline, deadlineFromCtx := wsOperationDeadline(ctx, effectiveTimeout(c.auth.Timeout))
	if !deadlineFromCtx || ctx.Done() == nil {
		_ = c.ws.SetWriteDeadline(dl)
	}
	afterDone := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		defer close(afterDone)
		_ = c.ws.SetWriteDeadline(aLongTimeAgo)
	})

	err := websocket.Message.Send(c.ws, msg)
	if !stopCancel() {
		<-afterDone
	}
	_ = c.ws.SetWriteDeadline(time.Time{})

	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, ctxErr
		}
		if deadlineFromCtx && isTimeout(err) && !time.Now().Before(ctxDeadline) {
			return 0, context.DeadlineExceeded
		}
		if c.closed.Load() {
			return 0, ErrClientClosed
		}
		return 0, fmt.Errorf("ws send: %w", err)
	}
	return int64(len(msg)), nil
}

// Receive reads a single WebSocket message frame bounded by AuthConfig.MaxBodyBytes
// and timeout (or ctx deadline if earlier; defaults to AuthConfig.Timeout when
// timeout <= 0). Returns the decoded payload string and byte count. When ctx is
// cancelled or its deadline expires, Receive returns ctx.Err() (or
// context.DeadlineExceeded); when only the per-call timeout expires while ctx
// remains active, Receive preserves the underlying timeout net.Error.
func (c *WSClient) Receive(ctx context.Context, timeout time.Duration) (string, int64, error) {
	if ctx == nil {
		return "", 0, errors.New("ws receive: nil context")
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	if c.closed.Load() {
		return "", 0, ErrClientClosed
	}

	c.readMu.Lock()
	defer c.readMu.Unlock()

	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	if c.closed.Load() {
		return "", 0, ErrClientClosed
	}

	wait := timeout
	if wait <= 0 {
		wait = effectiveTimeout(c.auth.Timeout)
	}
	dl, ctxDeadline, deadlineFromCtx := wsOperationDeadline(ctx, wait)
	if !deadlineFromCtx || ctx.Done() == nil {
		_ = c.ws.SetReadDeadline(dl)
	}
	afterDone := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		defer close(afterDone)
		_ = c.ws.SetReadDeadline(aLongTimeAgo)
	})

	var payload []byte
	err := websocket.Message.Receive(c.ws, &payload)
	if !stopCancel() {
		<-afterDone
	}
	_ = c.ws.SetReadDeadline(time.Time{})

	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", 0, ctxErr
		}
		if deadlineFromCtx && isTimeout(err) && !time.Now().Before(ctxDeadline) {
			return "", 0, context.DeadlineExceeded
		}
		if errors.Is(err, websocket.ErrFrameTooLarge) {
			return "", 0, fmt.Errorf("%w: %w", ErrBodyTooLarge, err)
		}
		if c.closed.Load() {
			return "", 0, ErrClientClosed
		}
		return "", 0, fmt.Errorf("ws receive: %w", err)
	}
	if int64(len(payload)) > c.maxBodyBytes {
		return "", int64(len(payload)), ErrBodyTooLarge
	}
	return string(payload), int64(len(payload)), nil
}

// Exchange performs a request/response WebSocket frame exchange.
//
// When msg is non-empty, Exchange sends msg first. Unless wait < 0, Exchange
// then waits for one response frame (using wait, or AuthConfig.Timeout when
// wait == 0). When expect is non-empty, the received frame must contain expect
// or Exchange fails with ErrorKind "ws-expect".
func (c *WSClient) Exchange(ctx context.Context, msg string, wait time.Duration, expect string) CallOutcome {
	start := time.Now()
	out := CallOutcome{
		Protocol:  WS,
		Operation: "exchange",
		URL:       c.safeURL,
		PeerAddr:  c.peerAddr,
		Backend:   c.backend,
		TLS:       cloneTLSInfo(c.tlsInfo),
		Headers:   c.upgradeHeaders.Clone(),
	}

	if msg != "" {
		sent, err := c.Send(ctx, msg)
		if err != nil {
			out.Duration = time.Since(start)
			out.Err = err
			out.ErrorKind = classifyError(err)
			return out
		}
		out.BytesOut = sent
		out.FramesSent = 1
	}

	if wait < 0 && expect == "" {
		out.Duration = time.Since(start)
		return out
	}

	reply, recvd, err := c.Receive(ctx, wait)
	out.Duration = time.Since(start)
	if err != nil {
		out.Err = err
		out.ErrorKind = classifyError(err)
		return out
	}

	out.TTFB = out.Duration
	out.BytesIn = recvd
	out.FramesRecv = 1
	out.Body = []byte(reply)

	if expect != "" && !strings.Contains(reply, expect) {
		out.ErrorKind = "ws-expect"
		out.Err = fmt.Errorf("ws exchange: reply did not contain expected substring %q", expect)
		return out
	}
	return out
}

// Close closes the underlying WebSocket connection. Close is idempotent.
func (c *WSClient) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		if c.ws != nil {
			err = c.ws.Close()
		}
	})
	return err
}

// handshakeSniffConn captures the initial HTTP 101 Switching Protocols response
// header block during websocket.NewClient so upgrade headers (such as
// X-Served-By) are available for load-balancer backend attribution. Once
// stopped, Read passes directly through with zero buffering.
type handshakeSniffConn struct {
	net.Conn
	done     atomic.Bool
	mu       sync.Mutex
	buf      []byte
	maxBytes int
	foundEnd bool
}

func newHandshakeSniffConn(conn net.Conn, maxBytes int) *handshakeSniffConn {
	return &handshakeSniffConn{
		Conn:     conn,
		maxBytes: maxBytes,
		buf:      make([]byte, 0, 1024),
	}
}

func (s *handshakeSniffConn) Read(p []byte) (int, error) {
	n, err := s.Conn.Read(p)
	if n > 0 && !s.done.Load() {
		s.mu.Lock()
		if !s.foundEnd && len(s.buf) < s.maxBytes {
			take := min(n, s.maxBytes-len(s.buf))
			s.buf = append(s.buf, p[:take]...)
			if idx := bytes.Index(s.buf, []byte("\r\n\r\n")); idx >= 0 {
				s.buf = s.buf[:idx+4]
				s.foundEnd = true
			}
		}
		s.mu.Unlock()
	}
	return n, err
}

func (s *handshakeSniffConn) stop() {
	s.done.Store(true)
}

func (s *handshakeSniffConn) parsedUpgradeResponse() (int, http.Header) {
	s.mu.Lock()
	raw := bytes.Clone(s.buf)
	s.buf = nil
	s.mu.Unlock()

	if len(raw) == 0 {
		return 0, make(http.Header)
	}
	idx := bytes.Index(raw, []byte("\r\n\r\n"))
	if idx < 0 {
		return 0, make(http.Header)
	}
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw[:idx+4])), &http.Request{Method: http.MethodGet})
	if err != nil || resp == nil {
		return 0, make(http.Header)
	}
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Clone()
}
