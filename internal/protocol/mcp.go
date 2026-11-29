package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
)

const (
	mcpProtocolVersion   = "2025-06-18"
	defaultMCPClientName = "lemmings"
	defaultMCPClientVer  = "2.1.0"
)

// MCPServerInfo holds metadata reported by an MCP server during initialize.
type MCPServerInfo struct {
	Name            string `json:"name,omitempty"`
	Version         string `json:"version,omitempty"`
	ProtocolVersion string `json:"protocol_version,omitempty"`
}

// MCPClientConfig configures an MCPClient across Streamable HTTP, Legacy
// HTTP+SSE, and stdio transports.
type MCPClientConfig struct {
	Transport     string
	URL           string
	Command       string
	EnvAllow      []string
	HTTPClient    *http.Client
	Auth          AuthConfig
	ClientName    string
	ClientVersion string
}

// MCPClient communicates with a Model Context Protocol server over Streamable
// HTTP, Legacy HTTP+SSE, or stdio.
//
// MCPClient is safe for concurrent use by multiple goroutines. Call Close to
// release session state, join background reader goroutines, and reap any stdio
// subprocess. Close is idempotent.
type MCPClient struct {
	transport     string
	targetURL     string
	safeURL       string
	argv          []string
	envAllow      []string
	httpClient    *http.Client
	auth          AuthConfig
	clientName    string
	clientVersion string

	nextID atomic.Int64

	// connectMu serializes lazy legacy-SSE / stdio initialization without
	// holding mu across network or exec I/O (C4).
	connectMu sync.Mutex

	mu         sync.Mutex // guards sessionID, serverInfo, closed, sseSession, stdioProc
	sessionID  string
	serverInfo MCPServerInfo
	closed     bool
	sseSession *mcpSSESession
	stdioProc  *mcpStdioProcess

	closeOnce sync.Once
}

// NewMCPClient validates cfg, resolves the MCP transport, and constructs a
// ready-to-initialize MCPClient without performing network or process I/O.
//
// When cfg.Transport is empty or MCPAuto ("auto"):
//   - MCPStdio is selected if cfg.Command is non-empty or cfg.URL starts with "stdio://".
//   - MCPLegacySSE is selected if the URL path ends with "/sse".
//   - MCPStreamableHTTP is selected otherwise.
func NewMCPClient(cfg MCPClientConfig) (*MCPClient, error) {
	transport, err := resolveMCPTransport(cfg)
	if err != nil {
		return nil, err
	}

	authCopy := cloneAuthConfig(cfg.Auth)
	clientName := strings.TrimSpace(cfg.ClientName)
	if clientName == "" {
		clientName = defaultMCPClientName
	}
	clientVersion := strings.TrimSpace(cfg.ClientVersion)
	if clientVersion == "" {
		clientVersion = defaultMCPClientVer
	}

	c := &MCPClient{
		transport:     transport,
		auth:          authCopy,
		clientName:    clientName,
		clientVersion: clientVersion,
	}

	switch transport {
	case MCPStreamableHTTP, MCPLegacySSE:
		if _, err := discovery.ParseEndpointOrigin(cfg.URL); err != nil {
			return nil, fmt.Errorf("mcp %s URL: %w", transport, err)
		}
		u, err := url.Parse(cfg.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, fmt.Errorf("mcp %s requires http or https URL", transport)
		}
		c.targetURL = cfg.URL
		c.safeURL = discovery.SafeURL(cfg.URL)
		if cfg.HTTPClient != nil {
			c.httpClient = cfg.HTTPClient
		} else {
			c.httpClient = newHTTPClientForAuth(authCopy)
		}
	case MCPStdio:
		cmdStr := strings.TrimSpace(cfg.Command)
		if cmdStr == "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.URL)), "stdio://") {
			raw := strings.TrimSpace(cfg.URL)[len("stdio://"):]
			if raw != "" && !strings.EqualFold(raw, "local") {
				cmdStr = raw
			}
		}
		if cmdStr == "" {
			return nil, errors.New("mcp stdio transport requires a non-empty Command")
		}
		argv, err := SplitCommand(cmdStr)
		if err != nil {
			return nil, fmt.Errorf("mcp stdio command: %w", err)
		}
		c.argv = argv
		if len(cfg.EnvAllow) > 0 {
			c.envAllow = slices.Clone(cfg.EnvAllow)
		}
		if cfg.URL != "" {
			c.safeURL = discovery.SafeURL(cfg.URL)
		} else {
			c.safeURL = "stdio://local"
		}
	default:
		return nil, fmt.Errorf("mcp unsupported transport %q", transport)
	}

	return c, nil
}

func resolveMCPTransport(cfg MCPClientConfig) (string, error) {
	t := strings.ToLower(strings.TrimSpace(cfg.Transport))
	if t == "" {
		t = MCPAuto
	}
	switch t {
	case MCPStreamableHTTP, MCPLegacySSE, MCPStdio:
		return t, nil
	case MCPAuto:
		if strings.TrimSpace(cfg.Command) != "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.URL)), "stdio://") {
			return MCPStdio, nil
		}
		u, err := url.Parse(strings.TrimSpace(cfg.URL))
		if err == nil && strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/sse") {
			return MCPLegacySSE, nil
		}
		return MCPStreamableHTTP, nil
	default:
		return "", fmt.Errorf("mcp unknown transport %q (want auto, streamable-http, legacy-sse, or stdio)", cfg.Transport)
	}
}

// Initialize performs the MCP initialization handshake: sends "initialize"
// with protocolVersion "2025-06-18", captures Mcp-Session-Id and ServerInfo,
// and sends the "notifications/initialized" notification.
func (c *MCPClient) Initialize(ctx context.Context) (CallOutcome, error) {
	params := map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    c.clientName,
			"version": c.clientVersion,
		},
	}
	out := c.CallRPC(ctx, "initialize", params, false)
	if out.Err != nil {
		return out, out.Err
	}

	var initRes struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	if len(out.ResultJSON) > 0 {
		if err := json.Unmarshal(out.ResultJSON, &initRes); err != nil {
			out.ErrorKind = "mcp-decode"
			out.Err = fmt.Errorf("mcp initialize decode result: %w", err)
			return out, out.Err
		}
	}

	c.mu.Lock()
	c.serverInfo = MCPServerInfo{
		Name:            initRes.ServerInfo.Name,
		Version:         initRes.ServerInfo.Version,
		ProtocolVersion: initRes.ProtocolVersion,
	}
	c.mu.Unlock()

	notifOut := c.CallRPC(ctx, "notifications/initialized", map[string]any{}, true)
	if notifOut.Err != nil {
		return out, fmt.Errorf("mcp notifications/initialized: %w", notifOut.Err)
	}
	return out, nil
}

// CallRPC executes an MCP JSON-RPC 2.0 request (or notification when notify is
// true) over the configured transport.
func (c *MCPClient) CallRPC(ctx context.Context, method string, params any, notify bool) CallOutcome {
	if ctx == nil {
		return CallOutcome{
			Protocol:  MCP,
			Operation: method,
			URL:       c.safeURL,
			ErrorKind: "invalid-arg",
			Err:       errors.New("mcp call: nil context"),
		}
	}

	c.mu.Lock()
	isClosed := c.closed
	c.mu.Unlock()
	if isClosed {
		return CallOutcome{
			Protocol:  MCP,
			Operation: method,
			URL:       c.safeURL,
			ErrorKind: classifyError(ErrClientClosed),
			Err:       ErrClientClosed,
		}
	}

	switch c.transport {
	case MCPStreamableHTTP:
		return c.callStreamableHTTP(ctx, method, params, notify)
	case MCPLegacySSE:
		return c.callLegacySSE(ctx, method, params, notify)
	case MCPStdio:
		return c.callStdio(ctx, method, params, notify)
	default:
		return CallOutcome{
			Protocol:  MCP,
			Operation: method,
			URL:       c.safeURL,
			ErrorKind: "invalid-transport",
			Err:       fmt.Errorf("mcp unsupported transport %q", c.transport),
		}
	}
}

// CallTool invokes MCP "tools/call" for tool name with args. Both JSON-RPC
// error responses and MCP tool results with result.isError == true are treated
// as failures with ErrorKind "mcp-tool-error" and a non-nil Err.
func (c *MCPClient) CallTool(ctx context.Context, name string, args map[string]any) CallOutcome {
	if args == nil {
		args = map[string]any{}
	}
	out := c.CallRPC(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	}, false)
	out.Operation = "tools/call:" + name

	if out.Err != nil {
		if out.ErrorKind == "mcp-rpc-error" {
			out.ErrorKind = "mcp-tool-error"
		}
		return out
	}

	if len(out.ResultJSON) > 0 {
		var toolRes struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(out.ResultJSON, &toolRes); err == nil && toolRes.IsError {
			var parts []string
			for _, item := range toolRes.Content {
				if strings.TrimSpace(item.Text) != "" {
					parts = append(parts, strings.TrimSpace(item.Text))
				}
			}
			detail := scrubSnippet([]byte(strings.Join(parts, "; ")))
			out.ErrorKind = "mcp-tool-error"
			if detail != "" {
				out.Err = fmt.Errorf("mcp tool %q returned error: %s", name, detail)
			} else {
				out.Err = fmt.Errorf("mcp tool %q returned isError=true", name)
			}
		}
	}
	return out
}

// SessionID returns the current Mcp-Session-Id captured from server responses.
func (c *MCPClient) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}

// ServerInfo returns a copy of the MCPServerInfo captured during Initialize.
func (c *MCPClient) ServerInfo() MCPServerInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.serverInfo
}

// Transport returns the resolved transport identifier ("streamable-http",
// "legacy-sse", or "stdio").
func (c *MCPClient) Transport() string {
	return c.transport
}

// Close shuts down the MCPClient idempotently: joins all owned goroutines,
// closes any legacy SSE stream, terminates and reaps any stdio child process,
// and sends an optional best-effort HTTP DELETE with Mcp-Session-Id for
// Streamable HTTP sessions.
func (c *MCPClient) Close(ctx context.Context) error {
	var closeErr error
	c.closeOnce.Do(func() {
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
		}

		c.mu.Lock()
		c.closed = true
		sse := c.sseSession
		stdio := c.stdioProc
		sid := c.sessionID
		c.mu.Unlock()

		// Also synchronize with any in-flight lazy connect attempt so Close
		// cannot race past a freshly opened session or subprocess.
		c.connectMu.Lock()
		c.mu.Lock()
		if sse == nil {
			sse = c.sseSession
		}
		if stdio == nil {
			stdio = c.stdioProc
		}
		c.sseSession = nil
		c.stdioProc = nil
		c.mu.Unlock()
		c.connectMu.Unlock()

		if sse != nil {
			closeErr = errors.Join(closeErr, sse.close())
		}
		if stdio != nil {
			closeErr = errors.Join(closeErr, stdio.close(ctx))
		}
		if c.transport == MCPStreamableHTTP && sid != "" && c.httpClient != nil {
			c.deleteStreamableSession(ctx, sid)
		}
	})
	return closeErr
}

func (c *MCPClient) deleteStreamableSession(ctx context.Context, sessionID string) {
	delCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(delCtx, http.MethodDelete, c.targetURL, nil)
	if err != nil {
		return
	}
	if !hasHeaderControlChars(sessionID) {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	req.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	ApplyAuthHeaders(req, c.auth)

	client := clientForRequest(c.httpClient, c.targetURL, false)
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}

func (c *MCPClient) callStreamableHTTP(ctx context.Context, method string, params any, notify bool) CallOutcome {
	start := time.Now()
	out := CallOutcome{
		Protocol:  MCP,
		Operation: method,
		URL:       c.safeURL,
	}

	reqMsg := rpcRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	var wantKey string
	if !notify {
		id := c.nextID.Add(1)
		reqMsg.ID = id
		wantKey = rpcIntIDKey(id)
	}

	payload, err := json.Marshal(reqMsg)
	if err != nil {
		out.Duration = time.Since(start)
		out.ErrorKind = "mcp-encode"
		out.Err = fmt.Errorf("mcp marshal %q: %w", method, err)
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
		out.ErrorKind = classifyError(err)
		out.Err = fmt.Errorf("mcp build request: %w", sanitizeURLError(err))
		return out
	}
	req.ContentLength = int64(len(payload))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payload)), nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	if sid := c.SessionID(); sid != "" && !hasHeaderControlChars(sid) {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	ApplyAuthHeaders(req, c.auth)

	client := clientForRequest(c.httpClient, c.targetURL, false)
	resp, err := client.Do(req)
	out.Reused, out.PeerAddr, out.TTFB, out.TLS = trace.snapshot()
	if err != nil {
		out.Duration = time.Since(start)
		out.ErrorKind = classifyError(err)
		out.Err = fmt.Errorf("mcp %s: %w", method, sanitizeURLError(err))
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

	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" && !hasHeaderControlChars(sid) {
		c.mu.Lock()
		c.sessionID = sid
		c.mu.Unlock()
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := readBoundedBody(resp.Body, min(effectiveMaxBody(c.auth.MaxBodyBytes), 8192))
		out.BytesIn = int64(len(snippet))
		out.Body = snippet
		out.Duration = time.Since(start)
		var rpcResp rpcResponse
		if json.Unmarshal(snippet, &rpcResp) == nil && rpcResp.Error != nil {
			out.ErrorKind = "mcp-rpc-error"
			out.Err = fmt.Errorf("mcp %s HTTP %d: %w", method, resp.StatusCode, rpcResp.Error)
			return out
		}
		out.ErrorKind = "http-status"
		if text := scrubSnippet(snippet); text != "" {
			out.Err = fmt.Errorf("mcp %s HTTP %d: %s", method, resp.StatusCode, text)
		} else {
			out.Err = fmt.Errorf("mcp %s HTTP %d", method, resp.StatusCode)
		}
		return out
	}

	if notify {
		body, readErr := readBoundedBody(resp.Body, c.auth.MaxBodyBytes)
		out.BytesIn = int64(len(body))
		out.Body = body
		out.Duration = time.Since(start)
		if readErr != nil {
			out.ErrorKind = classifyError(readErr)
			out.Err = fmt.Errorf("mcp notify %s read body: %w", method, readErr)
		}
		return out
	}

	mediaType := ""
	if out.ContentType != "" {
		if mt, _, perr := mime.ParseMediaType(out.ContentType); perr == nil {
			mediaType = strings.ToLower(strings.TrimSpace(mt))
		}
	}

	if mediaType == "text/event-stream" {
		return c.parseStreamableHTTPSSE(reqCtx, resp.Body, start, method, wantKey, out)
	}

	body, readErr := readBoundedBody(resp.Body, c.auth.MaxBodyBytes)
	out.BytesIn = int64(len(body))
	out.Body = body
	out.Duration = time.Since(start)
	if readErr != nil {
		out.ErrorKind = classifyError(readErr)
		out.Err = fmt.Errorf("mcp %s read body: %w", method, readErr)
		return out
	}

	var rpcResp rpcResponse
	if err := json.Unmarshal(body, &rpcResp); err != nil {
		out.ErrorKind = "mcp-decode"
		out.Err = fmt.Errorf("mcp %s decode: %w", method, err)
		return out
	}
	if rpcResp.Error != nil {
		out.ErrorKind = "mcp-rpc-error"
		out.Err = fmt.Errorf("mcp %s: %w", method, rpcResp.Error)
		return out
	}
	out.ResultJSON = rpcResp.Result
	return out
}

func (c *MCPClient) parseStreamableHTTPSSE(
	ctx context.Context,
	body io.Reader,
	start time.Time,
	method string,
	wantKey string,
	out CallOutcome,
) CallOutcome {
	var (
		matched   bool
		matchedRP rpcResponse
		matchedB  []byte
	)
	bytesRead, err := ParseSSEStream(ctx, body, effectiveMaxBody(c.auth.MaxBodyBytes), 0, func(ev SSEEvent) bool {
		if out.SSEEvents == 0 {
			out.TTFE = time.Since(start)
		}
		out.SSEEvents++
		out.LastEvent = ev.Event

		raw := bytes.TrimSpace([]byte(ev.Data))
		if len(raw) == 0 {
			return true
		}
		var cand rpcResponse
		if json.Unmarshal(raw, &cand) != nil {
			return true
		}
		gotKey, hasID := rpcIDKey(cand.ID)
		if hasID && gotKey == wantKey {
			matched = true
			matchedRP = cand
			matchedB = bytes.Clone(raw)
			return false
		}
		// If server omitted ID on an error response, accept it as the response.
		if !hasID && cand.Error != nil {
			matched = true
			matchedRP = cand
			matchedB = bytes.Clone(raw)
			return false
		}
		return true
	})

	out.BytesIn = bytesRead
	out.Body = matchedB
	out.Duration = time.Since(start)

	if err != nil {
		out.ErrorKind = classifyError(err)
		out.Err = fmt.Errorf("mcp %s sse read: %w", method, err)
		return out
	}
	if !matched {
		out.ErrorKind = "mcp-protocol"
		out.Err = fmt.Errorf("mcp %s sse response ended without matching JSON-RPC payload", method)
		return out
	}
	if matchedRP.Error != nil {
		out.ErrorKind = "mcp-rpc-error"
		out.Err = fmt.Errorf("mcp %s: %w", method, matchedRP.Error)
		return out
	}
	out.ResultJSON = matchedRP.Result
	return out
}
