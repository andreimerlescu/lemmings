// Package protocol implements bounded, security-hardened protocol clients for
// Lemmings v2.1.0: MCP (Streamable HTTP, Legacy HTTP+SSE, and stdio),
// JSON-RPC 2.0 (HTTP and WebSocket), WebSocket, Server-Sent Events (SSE), and
// native gRPC with dynamic server reflection.
//
// Every network client validates endpoint origins, enforces same-origin
// redirects, dials through discovery.SafeDialContext with discovery.MinTLSConfig
// (or a cloned caller-supplied AuthConfig.TLSConfig), bounds response/frame/line
// sizes, and keeps credentials inside secrets.Secret and secrets.Header until
// the single header-injection boundary.
package protocol

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
)

// Protocol identifiers used across CallOutcome, plans, and engine routing.
const (
	Auto    = "auto"
	HTTP    = "http"
	MCP     = "mcp"
	JSONRPC = "jsonrpc"
	WS      = "ws"
	SSE     = "sse"
	GRPC    = "grpc"

	MCPAuto           = "auto"
	MCPStreamableHTTP = "streamable-http"
	MCPLegacySSE      = "legacy-sse"
	MCPStdio          = "stdio"
)

const (
	// DefaultMaxBodyBytes bounds response bodies, SSE payloads, and frames when
	// AuthConfig.MaxBodyBytes is zero or negative.
	DefaultMaxBodyBytes int64 = 2 << 20

	// DefaultTimeout bounds individual network operations when AuthConfig.Timeout
	// is zero or negative.
	DefaultTimeout = 10 * time.Second

	// maxHardBodyBytes caps frame/buffer allocations even if a caller passes a
	// very large MaxBodyBytes.
	maxHardBodyBytes int64 = 64 << 20

	maxRedirects    = 10
	maxPendingRPC   = 1024
	maxErrorSnippet = 512
	maxBackendLen   = 128
)

// Sentinel errors returned by protocol clients. Callers should match with
// errors.Is rather than inspecting error text.
var (
	ErrBodyTooLarge         = errors.New("protocol payload exceeds max body bytes")
	ErrOffsiteRedirect      = errors.New("protocol redirect leaves target origin")
	ErrTooManyRedirects     = fmt.Errorf("protocol stopped after %d redirects", maxRedirects)
	ErrOffsiteEndpoint      = errors.New("protocol endpoint leaves target origin")
	ErrClientClosed         = errors.New("protocol client closed")
	ErrPendingLimitExceeded = errors.New("too many in-flight RPC requests")
)

var defaultLBHeaders = []string{
	"X-Served-By",
	"X-Backend",
	"X-Backend-Server",
	"X-Upstream",
	"Fly-Machine-ID",
	"X-Served-From",
	"Server-Id",
}

// AuthConfig holds optional runtime authentication headers, load-balancer
// backend header names, and safety bounds shared across protocol clients.
//
// Credential fields are marked json:"-" and use redacting secret types so they
// never leak into JSON serialization, formatting, or logs.
type AuthConfig struct {
	Bearer       secrets.Secret   `json:"-"`
	Headers      []secrets.Header `json:"-"`
	LBHeaders    []string         `json:"-"`
	TLSConfig    *tls.Config      `json:"-"`
	MaxBodyBytes int64
	Timeout      time.Duration
	UserAgent    string
}

func cloneAuthConfig(auth AuthConfig) AuthConfig {
	out := auth
	if len(auth.Headers) > 0 {
		out.Headers = slices.Clone(auth.Headers)
	}
	if len(auth.LBHeaders) > 0 {
		out.LBHeaders = slices.Clone(auth.LBHeaders)
	}
	if auth.TLSConfig != nil {
		out.TLSConfig = auth.TLSConfig.Clone()
	}
	return out
}

func isMutualTLS(auth AuthConfig) bool {
	return auth.TLSConfig != nil && len(auth.TLSConfig.Certificates) > 0
}

func tlsConfigForAuth(auth AuthConfig) *tls.Config {
	if auth.TLSConfig != nil {
		cfg := auth.TLSConfig.Clone()
		// Always enforce certificate verification and at least TLS 1.2.
		cfg.InsecureSkipVerify = false
		if cfg.MinVersion < tls.VersionTLS12 {
			cfg.MinVersion = tls.VersionTLS12
		}
		if cfg.MinVersion == tls.VersionTLS12 && len(cfg.CipherSuites) == 0 {
			cfg.CipherSuites = discovery.MinTLSConfig().CipherSuites
		}
		return cfg
	}
	return discovery.MinTLSConfig()
}

func cloneTLSInfo(in *discovery.TLSInfo) *discovery.TLSInfo {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func effectiveMaxBody(n int64) int64 {
	if n <= 0 {
		return DefaultMaxBodyBytes
	}
	if n > maxHardBodyBytes {
		return maxHardBodyBytes
	}
	return n
}

func effectiveTimeout(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultTimeout
	}
	return d
}

// CallOutcome summarizes one completed or failed protocol operation, including
// wire latency, streaming counters, backend attribution, and decoded payloads.
type CallOutcome struct {
	Protocol    string
	Operation   string
	URL         string
	StatusCode  int
	GRPCCode    string
	BytesIn     int64
	BytesOut    int64
	Duration    time.Duration
	TTFB        time.Duration
	TTFE        time.Duration
	Reused      bool
	PeerAddr    string
	Backend     string
	TLS         *discovery.TLSInfo
	Headers     http.Header
	ContentType string
	Body        []byte
	ResultJSON  json.RawMessage
	FramesSent  int64
	FramesRecv  int64
	SSEEvents   int64
	LastEvent   string
	ErrorKind   string
	Err         error
}

// ResolveLBBackend determines the backend identifier that served a request.
//
// When lbHeaders is non-empty, each configured header name is checked in order
// and the first non-empty value wins. When lbHeaders is empty, common load-
// balancer headers (such as X-Served-By and X-Backend) are checked in order.
// If no header matches, peerAddr is returned. Returned values are trimmed,
// stripped of CR/LF, scrubbed of known credential shapes, and bounded in length.
func ResolveLBBackend(headers http.Header, lbHeaders []string, peerAddr string) string {
	candidates := lbHeaders
	if len(candidates) == 0 {
		candidates = defaultLBHeaders
	}
	if headers != nil {
		for _, name := range candidates {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			if val := sanitizeBackendValue(headers.Get(name)); val != "" {
				return val
			}
		}
	}
	return sanitizeBackendValue(peerAddr)
}

func sanitizeBackendValue(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	v = strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(v)
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	return discovery.Clip(secrets.ScrubText(v), maxBackendLen)
}

// ApplyAuthHeaders attaches configured custom headers, Bearer authentication,
// and User-Agent to req.
//
// Any Host header in auth.Headers is skipped case-insensitively to prevent host
// spoofing. Header names or values containing CR, LF, or NUL are skipped.
// auth.Bearer is applied as "Bearer <token>" only if Authorization was not
// already set via auth.Headers or already present on req.
func ApplyAuthHeaders(req *http.Request, auth AuthConfig) {
	if req == nil {
		return
	}
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	applyAuthToHeaderMap(req.Header, auth)
}

func applyAuthToHeaderMap(hdr http.Header, auth AuthConfig) {
	if hdr == nil {
		return
	}
	authSet := hdr.Get("Authorization") != ""
	for _, h := range auth.Headers {
		key := strings.TrimSpace(h.Key)
		if key == "" || strings.EqualFold(key, "Host") || hasHeaderControlChars(key) {
			continue
		}
		val := h.Value.Reveal()
		if val == "" || hasHeaderControlChars(val) {
			continue
		}
		hdr.Set(key, val)
		if strings.EqualFold(key, "Authorization") {
			authSet = true
		}
	}
	if !authSet && !auth.Bearer.IsZero() {
		tok := auth.Bearer.Reveal()
		if tok != "" && !hasHeaderControlChars(tok) {
			hdr.Set("Authorization", "Bearer "+tok)
		}
	}
	if auth.UserAgent != "" && hdr.Get("User-Agent") == "" && !hasHeaderControlChars(auth.UserAgent) {
		hdr.Set("User-Agent", auth.UserAgent)
	}
}

func hasHeaderControlChars(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

// newHTTPClientForAuth builds a reusable HTTP client wired through
// discovery.SafeDialContext and auth.TLSConfig (cloned when non-nil, else
// discovery.MinTLSConfig). Callers own its lifetime and reuse it across
// requests; per-request contexts enforce timeouts.
func newHTTPClientForAuth(auth AuthConfig) *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         discovery.SafeDialContext(dialer),
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     tlsConfigForAuth(auth),
	}
	return &http.Client{
		Transport: transport,
	}
}

// clientForRequest returns a shallow copy of base with same-origin redirect
// protection so credentials cannot leak cross-origin. The underlying Transport
// is shared and reused. When streaming is true, Client.Timeout is cleared so
// the request context alone bounds the stream lifetime.
func clientForRequest(base *http.Client, originURL string, streaming bool) *http.Client {
	c := *base
	if streaming {
		c.Timeout = 0
	}
	origCheck := base.CheckRedirect
	c.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if !discovery.SameOrigin(originURL, next.URL.String()) {
			return ErrOffsiteRedirect
		}
		if len(via) >= maxRedirects {
			return ErrTooManyRedirects
		}
		if origCheck != nil {
			return origCheck(next, via)
		}
		return nil
	}
	return &c
}

// withRequestTimeout wraps ctx with timeout when ctx does not already carry an
// earlier deadline.
func withRequestTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	d := effectiveTimeout(timeout)
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= d {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

type httpTraceCollector struct {
	mu       sync.Mutex
	start    time.Time
	mutual   bool
	reused   bool
	peerAddr string
	ttfb     time.Duration
	tlsInfo  *discovery.TLSInfo
}

func newHTTPTraceCollector(start time.Time, mutual bool) *httpTraceCollector {
	return &httpTraceCollector{start: start, mutual: mutual}
}

func (tc *httpTraceCollector) clientTrace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			tc.mu.Lock()
			tc.reused = info.Reused
			if info.Conn != nil && info.Conn.RemoteAddr() != nil {
				tc.peerAddr = info.Conn.RemoteAddr().String()
			}
			tc.mu.Unlock()
		},
		TLSHandshakeDone: func(state tls.ConnectionState, err error) {
			if err != nil {
				return
			}
			info := discovery.ExtractTLSInfo(state, tc.mutual)
			if info == nil {
				return
			}
			tc.mu.Lock()
			tc.tlsInfo = info
			tc.mu.Unlock()
		},
		GotFirstResponseByte: func() {
			tc.mu.Lock()
			if tc.ttfb == 0 {
				tc.ttfb = time.Since(tc.start)
			}
			tc.mu.Unlock()
		},
	}
}

func (tc *httpTraceCollector) snapshot() (reused bool, peerAddr string, ttfb time.Duration, tlsInfo *discovery.TLSInfo) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.reused, tc.peerAddr, tc.ttfb, cloneTLSInfo(tc.tlsInfo)
}

func readBoundedBody(r io.Reader, limit int64) ([]byte, error) {
	limit = effectiveMaxBody(limit)
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return data, err
	}
	if int64(len(data)) > limit {
		return data[:limit], ErrBodyTooLarge
	}
	return data, nil
}

func scrubSnippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if s == "" {
		return ""
	}
	s = strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
	return discovery.Clip(secrets.ScrubText(s), maxErrorSnippet)
}

// sanitizeURLError prevents raw query strings or embedded credentials inside
// *url.Error from leaking into returned error messages while preserving %w
// unwrapping for errors.Is/errors.As.
func sanitizeURLError(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s %s: %w", ue.Op, discovery.SafeURL(ue.URL), ue.Err)
	}
	return err
}

func classifyError(err error) string {
	if err == nil {
		return ""
	}
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var alertErr tls.AlertError
	var recordHdrErr tls.RecordHeaderError
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrBodyTooLarge):
		return "body-too-large"
	case errors.Is(err, ErrOffsiteRedirect):
		return "offsite-redirect"
	case errors.Is(err, ErrTooManyRedirects):
		return "redirect-loop"
	case errors.Is(err, ErrOffsiteEndpoint):
		return "offsite-endpoint"
	case errors.Is(err, ErrClientClosed):
		return "closed"
	case errors.Is(err, ErrPendingLimitExceeded):
		return "overload"
	case errors.Is(err, discovery.ErrBlockedAddress):
		return "blocked-address"
	case errors.As(err, &dnsErr):
		return "dns"
	case errors.As(err, &certErr), errors.As(err, &alertErr), errors.As(err, &recordHdrErr), errors.As(err, &unknownAuthority), errors.As(err, &hostnameErr):
		return "tls"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "reset"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	default:
		return "transport"
	}
}
