package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
)

const maxSkippedWSFrames = 64

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	msg := discovery.Clip(secrets.ScrubText(strings.TrimSpace(e.Message)), maxErrorSnippet)
	if msg == "" {
		return fmt.Sprintf("jsonrpc error %d", e.Code)
	}
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, msg)
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcIDKey normalizes a JSON-RPC id (number or string) into a canonical map key.
// Returns ("", false) for empty or null IDs (such as notifications).
func rpcIDKey(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		if s == "" {
			return "", false
		}
		return "s:" + s, true
	}
	var n int64
	if err := json.Unmarshal(trimmed, &n); err == nil {
		return "n:" + strconv.FormatInt(n, 10), true
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err == nil {
		return "n:" + strconv.FormatInt(int64(f), 10), true
	}
	return "r:" + string(trimmed), true
}

func rpcIntIDKey(id int64) string {
	return "n:" + strconv.FormatInt(id, 10)
}

// JSONRPCClient executes JSON-RPC 2.0 requests over HTTP POST or WebSocket.
//
// JSONRPCClient is safe for concurrent use by multiple goroutines. WebSocket
// exchanges are serialized on an internal mutex so replies never cross between
// concurrent callers. Close is idempotent.
type JSONRPCClient struct {
	targetURL  string
	safeURL    string
	useWS      bool
	httpClient *http.Client
	auth       AuthConfig
	nextID     atomic.Int64

	// callMu serializes WebSocket request/response exchanges so replies never
	// cross between concurrent callers. mu guards only wsClient, dialCancel,
	// and closed and is NEVER held across network I/O so Close() can unblock
	// in-flight Receive/Send/Dial calls immediately. Lock order: callMu -> mu.
	callMu     sync.Mutex
	mu         sync.Mutex
	wsClient   *WSClient
	dialCancel context.CancelFunc
	closed     bool
	closeOnce  sync.Once
}

// NewJSONRPCClient creates a JSON-RPC 2.0 client targeting targetURL over HTTP
// POST (http/https) or WebSocket (when wsClient != nil or targetURL uses ws/wss).
func NewJSONRPCClient(targetURL string, httpClient *http.Client, wsClient *WSClient, auth AuthConfig) (*JSONRPCClient, error) {
	authCopy := cloneAuthConfig(auth)

	if wsClient != nil {
		safeURL := wsClient.safeURL
		if targetURL != "" {
			safeURL = discovery.SafeURL(targetURL)
		}
		return &JSONRPCClient{
			targetURL: targetURL,
			safeURL:   safeURL,
			useWS:     true,
			wsClient:  wsClient,
			auth:      authCopy,
		}, nil
	}

	if _, err := discovery.ParseEndpointOrigin(targetURL); err != nil {
		return nil, fmt.Errorf("jsonrpc target URL: %w", err)
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		return nil, fmt.Errorf("jsonrpc target URL: %w", sanitizeURLError(err))
	}
	switch u.Scheme {
	case "http", "https":
		if httpClient == nil {
			httpClient = newHTTPClientForAuth(authCopy)
		}
		return &JSONRPCClient{
			targetURL:  targetURL,
			safeURL:    discovery.SafeURL(targetURL),
			useWS:      false,
			httpClient: httpClient,
			auth:       authCopy,
		}, nil
	case "ws", "wss":
		return &JSONRPCClient{
			targetURL: targetURL,
			safeURL:   discovery.SafeURL(targetURL),
			useWS:     true,
			auth:      authCopy,
		}, nil
	default:
		return nil, fmt.Errorf("jsonrpc unsupported URL scheme %q", u.Scheme)
	}
}

// Call invokes a single JSON-RPC 2.0 method and returns its CallOutcome.
func (c *JSONRPCClient) Call(ctx context.Context, method string, params any) CallOutcome {
	if c.useWS {
		return c.callWS(ctx, method, params)
	}
	return c.callHTTP(ctx, method, params)
}

func (c *JSONRPCClient) callHTTP(ctx context.Context, method string, params any) CallOutcome {
	start := time.Now()
	out := CallOutcome{
		Protocol:  JSONRPC,
		Operation: method,
		URL:       c.safeURL,
	}
	if ctx == nil {
		out.Err = errors.New("jsonrpc call: nil context")
		out.ErrorKind = "invalid-arg"
		return out
	}

	id := c.nextID.Add(1)
	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		out.Duration = time.Since(start)
		out.Err = fmt.Errorf("jsonrpc marshal %q: %w", method, err)
		out.ErrorKind = "jsonrpc-encode"
		return out
	}
	out.BytesOut = int64(len(payload))

	reqCtx, cancel := withRequestTimeout(ctx, c.auth.Timeout)
	defer cancel()

	trace := newHTTPTraceCollector(start, isMutualTLS(c.auth))
	req, err := http.NewRequestWithContext(
		httptrace.WithClientTrace(reqCtx, trace.clientTrace()),
		http.MethodPost,
		c.targetURL,
		bytes.NewReader(payload),
	)
	if err != nil {
		out.Duration = time.Since(start)
		out.Err = fmt.Errorf("jsonrpc build request: %w", sanitizeURLError(err))
		out.ErrorKind = classifyError(err)
		return out
	}
	req.ContentLength = int64(len(payload))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payload)), nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	ApplyAuthHeaders(req, c.auth)

	client := clientForRequest(c.httpClient, c.targetURL, false)
	resp, err := client.Do(req)
	out.Reused, out.PeerAddr, out.TTFB, out.TLS = trace.snapshot()
	if err != nil {
		out.Duration = time.Since(start)
		out.Err = fmt.Errorf("jsonrpc %s: %w", method, sanitizeURLError(err))
		out.ErrorKind = classifyError(err)
		return out
	}
	defer resp.Body.Close() // read side; close error not material

	if out.TLS == nil && resp.TLS != nil {
		out.TLS = discovery.ExtractTLSInfo(*resp.TLS, isMutualTLS(c.auth))
	}

	out.StatusCode = resp.StatusCode
	out.Headers = resp.Header.Clone()
	out.ContentType = resp.Header.Get("Content-Type")
	out.Backend = ResolveLBBackend(resp.Header, c.auth.LBHeaders, out.PeerAddr)

	body, readErr := readBoundedBody(resp.Body, c.auth.MaxBodyBytes)
	out.BytesIn = int64(len(body))
	out.Body = body
	out.Duration = time.Since(start)
	if readErr != nil {
		out.Err = fmt.Errorf("jsonrpc %s read body: %w", method, readErr)
		out.ErrorKind = classifyError(readErr)
		return out
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var rpcResp rpcResponse
		if json.Unmarshal(body, &rpcResp) == nil && rpcResp.Error != nil {
			out.ErrorKind = "jsonrpc-error"
			out.Err = fmt.Errorf("jsonrpc %s HTTP %d: %w", method, resp.StatusCode, rpcResp.Error)
			return out
		}
		out.ErrorKind = "http-status"
		if text := scrubSnippet(body); text != "" {
			out.Err = fmt.Errorf("jsonrpc %s HTTP %d: %s", method, resp.StatusCode, text)
		} else {
			out.Err = fmt.Errorf("jsonrpc %s HTTP %d", method, resp.StatusCode)
		}
		return out
	}

	var rpcResp rpcResponse
	if err := json.Unmarshal(body, &rpcResp); err != nil {
		out.ErrorKind = "jsonrpc-decode"
		out.Err = fmt.Errorf("jsonrpc %s decode: %w", method, err)
		return out
	}
	if rpcResp.Error != nil {
		out.ErrorKind = "jsonrpc-error"
		out.Err = fmt.Errorf("jsonrpc %s: %w", method, rpcResp.Error)
		return out
	}
	out.ResultJSON = rpcResp.Result
	return out
}

func (c *JSONRPCClient) callWS(ctx context.Context, method string, params any) CallOutcome {
	start := time.Now()
	out := CallOutcome{
		Protocol:  JSONRPC,
		Operation: method,
		URL:       c.safeURL,
	}
	if ctx == nil {
		out.Err = errors.New("jsonrpc call: nil context")
		out.ErrorKind = "invalid-arg"
		return out
	}

	id := c.nextID.Add(1)
	wantKey := rpcIntIDKey(id)
	payload, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		out.Duration = time.Since(start)
		out.Err = fmt.Errorf("jsonrpc marshal %q: %w", method, err)
		out.ErrorKind = "jsonrpc-encode"
		return out
	}
	out.BytesOut = int64(len(payload))

	reqCtx, cancel := withRequestTimeout(ctx, c.auth.Timeout)
	defer cancel()

	c.callMu.Lock()
	defer c.callMu.Unlock()

	ws, err := c.ensureWSClient(reqCtx)
	if err != nil {
		out.Duration = time.Since(start)
		out.Err = err
		out.ErrorKind = classifyError(err)
		return out
	}

	hs := ws.HandshakeOutcome()
	out.PeerAddr = hs.PeerAddr
	out.Backend = hs.Backend
	out.Headers = hs.Headers
	out.TLS = hs.TLS

	sent, err := ws.Send(reqCtx, string(payload))
	if err != nil {
		out.Duration = time.Since(start)
		out.Err = fmt.Errorf("jsonrpc ws send %s: %w", method, err)
		out.ErrorKind = classifyError(err)
		return out
	}
	out.BytesOut = sent
	out.FramesSent = 1

	timeout := effectiveTimeout(c.auth.Timeout)
	for range maxSkippedWSFrames {
		rem := timeout
		if dl, ok := reqCtx.Deadline(); ok {
			rem = time.Until(dl)
			if rem <= 0 {
				out.Duration = time.Since(start)
				out.Err = context.DeadlineExceeded
				out.ErrorKind = "timeout"
				return out
			}
		}
		reply, n, err := ws.Receive(reqCtx, rem)
		if err != nil {
			out.Duration = time.Since(start)
			out.Err = fmt.Errorf("jsonrpc ws receive %s: %w", method, err)
			out.ErrorKind = classifyError(err)
			return out
		}
		out.FramesRecv++
		out.BytesIn += n

		var rpcResp rpcResponse
		if err := json.Unmarshal([]byte(reply), &rpcResp); err != nil {
			out.Duration = time.Since(start)
			out.Body = []byte(reply)
			out.ErrorKind = "jsonrpc-decode"
			out.Err = fmt.Errorf("jsonrpc ws decode %s: %w", method, err)
			return out
		}
		gotKey, hasID := rpcIDKey(rpcResp.ID)
		if hasID && gotKey != wantKey {
			continue
		}
		// Skip server-initiated notifications (no id, no result, no error).
		if !hasID && len(rpcResp.Result) == 0 && rpcResp.Error == nil {
			continue
		}

		out.Duration = time.Since(start)
		out.TTFB = out.Duration
		out.Body = []byte(reply)
		if rpcResp.Error != nil {
			out.ErrorKind = "jsonrpc-error"
			out.Err = fmt.Errorf("jsonrpc %s: %w", method, rpcResp.Error)
			return out
		}
		out.ResultJSON = rpcResp.Result
		return out
	}

	out.Duration = time.Since(start)
	out.ErrorKind = "jsonrpc-protocol"
	out.Err = fmt.Errorf("jsonrpc ws %s: exceeded %d unrelated frames without matching reply", method, maxSkippedWSFrames)
	return out
}

func (c *JSONRPCClient) ensureWSClient(ctx context.Context) (*WSClient, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	if c.wsClient != nil {
		ws := c.wsClient
		c.mu.Unlock()
		return ws, nil
	}
	dialCtx, dialCancel := context.WithCancel(ctx)
	c.dialCancel = dialCancel
	c.mu.Unlock()

	defer dialCancel()

	ws, err := DialWS(dialCtx, c.targetURL, nil, c.auth)

	c.mu.Lock()
	c.dialCancel = nil
	if c.closed {
		c.mu.Unlock()
		if ws != nil {
			_ = ws.Close()
		}
		return nil, ErrClientClosed
	}
	if err != nil {
		c.mu.Unlock()
		return nil, fmt.Errorf("jsonrpc ws dial: %w", err)
	}
	c.wsClient = ws
	c.mu.Unlock()
	return ws, nil
}

// Close closes the underlying WebSocket connection (when using WebSocket
// transport), immediately unblocking any in-flight WebSocket Call. Close is
// idempotent.
func (c *JSONRPCClient) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		ws := c.wsClient
		dialCancel := c.dialCancel
		c.mu.Unlock()
		if dialCancel != nil {
			dialCancel()
		}
		if ws != nil {
			err = ws.Close()
		}
	})
	return err
}
