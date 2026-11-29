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
	"strings"
	"sync"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
)

type sseRPCResult struct {
	resp rpcResponse
	raw  []byte
	err  error
}

type sseEndpointResult struct {
	url string
	err error
}

// mcpSSESession owns one long-lived Legacy MCP HTTP+SSE stream and its single
// reader goroutine.
//
// Concurrency model (C1/C2/R2):
//   - Owner: MCPClient.
//   - Goroutines: exactly one (readLoop), started in openLegacySSE and joined
//     in close() via wg.Wait().
//   - Stop trigger: cancel() + body.Close().
//   - Shared state: mu guards pending (bounded at maxPendingRPC), closed, and
//     closeErr. Each pending channel has capacity 1 so failAll and readLoop
//     never block while delivering a result.
type mcpSSESession struct {
	originURL   string
	postURL     string
	maxEventLen int64
	peerAddr    string
	backend     string
	tlsInfo     *discovery.TLSInfo
	headers     http.Header

	ctx    context.Context
	cancel context.CancelFunc
	body   io.ReadCloser

	endpointCh chan sseEndpointResult
	closedCh   chan struct{}

	mu       sync.Mutex
	pending  map[string]chan sseRPCResult
	closed   bool
	closeErr error

	wg        sync.WaitGroup
	closeOnce sync.Once
}

func (c *MCPClient) ensureLegacySSE(ctx context.Context) (*mcpSSESession, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	if c.sseSession != nil {
		sess := c.sseSession
		c.mu.Unlock()
		return sess, nil
	}
	c.mu.Unlock()

	c.connectMu.Lock()
	defer c.connectMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	if c.sseSession != nil {
		sess := c.sseSession
		c.mu.Unlock()
		return sess, nil
	}
	c.mu.Unlock()

	sess, err := c.openLegacySSE(ctx)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = sess.close()
		return nil, ErrClientClosed
	}
	c.sseSession = sess
	c.mu.Unlock()
	return sess, nil
}

func (c *MCPClient) openLegacySSE(ctx context.Context) (*mcpSSESession, error) {
	handshakeCtx, handshakeCancel := withRequestTimeout(ctx, c.auth.Timeout)
	defer handshakeCancel()

	// Service-owned context for the long-lived SSE stream (C7). While the
	// initial connect + endpoint discovery is in progress, link handshakeCtx
	// cancellation to sessCancel so an aborted connect never leaks a stream.
	sessCtx, sessCancel := context.WithCancel(context.Background())
	stopHandshake := context.AfterFunc(handshakeCtx, sessCancel)

	start := time.Now()
	trace := newHTTPTraceCollector(start, isMutualTLS(c.auth))
	req, err := http.NewRequestWithContext(
		httptrace.WithClientTrace(sessCtx, trace.clientTrace()),
		http.MethodGet,
		c.targetURL,
		nil,
	)
	if err != nil {
		stopHandshake()
		sessCancel()
		return nil, fmt.Errorf("mcp legacy-sse build request: %w", sanitizeURLError(err))
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	ApplyAuthHeaders(req, c.auth)

	client := clientForRequest(c.httpClient, c.targetURL, true)
	resp, err := client.Do(req)
	_, peerAddr, _, tlsInfo := trace.snapshot()
	if err != nil {
		stopped := stopHandshake()
		sessCancel()
		if !stopped && handshakeCtx.Err() != nil {
			return nil, fmt.Errorf("mcp legacy-sse connect: %w", handshakeCtx.Err())
		}
		return nil, fmt.Errorf("mcp legacy-sse connect: %w", sanitizeURLError(err))
	}
	if tlsInfo == nil && resp.TLS != nil {
		tlsInfo = discovery.ExtractTLSInfo(*resp.TLS, isMutualTLS(c.auth))
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		stopHandshake()
		sessCancel()
		if text := scrubSnippet(snippet); text != "" {
			return nil, fmt.Errorf("mcp legacy-sse HTTP %d: %s", resp.StatusCode, text)
		}
		return nil, fmt.Errorf("mcp legacy-sse HTTP %d", resp.StatusCode)
	}

	sess := &mcpSSESession{
		originURL:   c.targetURL,
		maxEventLen: effectiveMaxBody(c.auth.MaxBodyBytes),
		peerAddr:    peerAddr,
		backend:     ResolveLBBackend(resp.Header, c.auth.LBHeaders, peerAddr),
		tlsInfo:     tlsInfo,
		headers:     resp.Header.Clone(),
		ctx:         sessCtx,
		cancel:      sessCancel,
		body:        resp.Body,
		endpointCh:  make(chan sseEndpointResult, 1),
		closedCh:    make(chan struct{}),
		pending:     make(map[string]chan sseRPCResult),
	}

	sess.wg.Go(sess.readLoop)

	select {
	case ep := <-sess.endpointCh:
		if !stopHandshake() && handshakeCtx.Err() != nil {
			_ = sess.close()
			return nil, fmt.Errorf("mcp legacy-sse endpoint handshake: %w", handshakeCtx.Err())
		}
		if ep.err != nil {
			_ = sess.close()
			return nil, ep.err
		}
		sess.postURL = ep.url
		return sess, nil
	case <-sess.closedCh:
		stopHandshake()
		err := sess.lastError()
		_ = sess.close()
		if err == nil {
			err = errors.New("mcp legacy-sse stream closed before endpoint event")
		}
		return nil, err
	case <-handshakeCtx.Done():
		stopHandshake()
		_ = sess.close()
		return nil, fmt.Errorf("mcp legacy-sse waiting for endpoint: %w", handshakeCtx.Err())
	}
}

func (s *mcpSSESession) readLoop() {
	var endpointSent bool
	_, err := parseSSELoop(s.ctx, s.body, 0, s.maxEventLen, 0, func(ev SSEEvent) bool {
		switch ev.Event {
		case "endpoint":
			if endpointSent {
				return true
			}
			endpointSent = true
			rawTarget := strings.TrimSpace(ev.Data)
			resolved := discovery.ResolveURL(s.originURL, rawTarget)
			if resolved == "" || !discovery.SameOrigin(s.originURL, resolved) {
				s.sendEndpoint(sseEndpointResult{
					err: fmt.Errorf("%w: legacy SSE endpoint rejected", ErrOffsiteEndpoint),
				})
				return false
			}
			s.sendEndpoint(sseEndpointResult{url: resolved})
			return true

		case "message", "":
			raw := bytes.TrimSpace([]byte(ev.Data))
			if len(raw) == 0 {
				return true
			}
			var msg rpcResponse
			if json.Unmarshal(raw, &msg) != nil {
				return true
			}
			key, ok := rpcIDKey(msg.ID)
			if !ok {
				return true
			}
			s.mu.Lock()
			ch := s.pending[key]
			delete(s.pending, key)
			s.mu.Unlock()
			if ch != nil {
				ch <- sseRPCResult{resp: msg, raw: bytes.Clone(raw)}
			}
			return true
		default:
			return true
		}
	})

	if !endpointSent {
		epErr := err
		if epErr == nil {
			epErr = errors.New("mcp legacy-sse stream ended before endpoint event")
		}
		s.sendEndpoint(sseEndpointResult{err: epErr})
	}
	if err == nil {
		err = io.EOF
	}
	s.failAll(err)
}

func (s *mcpSSESession) sendEndpoint(res sseEndpointResult) {
	select {
	case s.endpointCh <- res:
	default:
	}
}

func (s *mcpSSESession) failAll(err error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.closeErr = err
	for id, ch := range s.pending {
		ch <- sseRPCResult{err: err}
		delete(s.pending, id)
	}
	close(s.closedCh)
	s.mu.Unlock()
}

func (s *mcpSSESession) lastError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeErr
}

func (s *mcpSSESession) registerPending(idKey string) (<-chan sseRPCResult, error) {
	ch := make(chan sseRPCResult, 1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		if s.closeErr != nil {
			return nil, s.closeErr
		}
		return nil, ErrClientClosed
	}
	if len(s.pending) >= maxPendingRPC {
		return nil, ErrPendingLimitExceeded
	}
	s.pending[idKey] = ch
	return ch, nil
}

func (s *mcpSSESession) deletePending(idKey string) {
	s.mu.Lock()
	delete(s.pending, idKey)
	s.mu.Unlock()
}

func (s *mcpSSESession) close() error {
	var err error
	s.closeOnce.Do(func() {
		s.cancel()
		if s.body != nil {
			err = s.body.Close()
		}
		s.wg.Wait()
	})
	return err
}

func (c *MCPClient) callLegacySSE(ctx context.Context, method string, params any, notify bool) CallOutcome {
	start := time.Now()
	out := CallOutcome{
		Protocol:  MCP,
		Operation: method,
		URL:       c.safeURL,
	}

	sess, err := c.ensureLegacySSE(ctx)
	if err != nil {
		out.Duration = time.Since(start)
		out.ErrorKind = classifyError(err)
		out.Err = err
		return out
	}

	reqMsg := rpcRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	var (
		idKey  string
		respCh <-chan sseRPCResult
	)
	if !notify {
		id := c.nextID.Add(1)
		reqMsg.ID = id
		idKey = rpcIntIDKey(id)
		respCh, err = sess.registerPending(idKey)
		if err != nil {
			out.Duration = time.Since(start)
			out.ErrorKind = classifyError(err)
			out.Err = fmt.Errorf("mcp legacy-sse %s: %w", method, err)
			return out
		}
	}

	payload, err := json.Marshal(reqMsg)
	if err != nil {
		if idKey != "" {
			sess.deletePending(idKey)
		}
		out.Duration = time.Since(start)
		out.ErrorKind = "mcp-encode"
		out.Err = fmt.Errorf("mcp legacy-sse marshal %q: %w", method, err)
		return out
	}
	out.BytesOut = int64(len(payload))

	reqCtx, cancel := withRequestTimeout(ctx, c.auth.Timeout)
	defer cancel()

	trace := newHTTPTraceCollector(start, isMutualTLS(c.auth))
	req, err := http.NewRequestWithContext(
		httptrace.WithClientTrace(reqCtx, trace.clientTrace()),
		http.MethodPost,
		sess.postURL,
		bytes.NewReader(payload),
	)
	if err != nil {
		if idKey != "" {
			sess.deletePending(idKey)
		}
		out.Duration = time.Since(start)
		out.ErrorKind = classifyError(err)
		out.Err = fmt.Errorf("mcp legacy-sse build post: %w", sanitizeURLError(err))
		return out
	}
	req.ContentLength = int64(len(payload))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payload)), nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if sid := c.SessionID(); sid != "" && !hasHeaderControlChars(sid) {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	ApplyAuthHeaders(req, c.auth)

	client := clientForRequest(c.httpClient, sess.originURL, false)
	resp, err := client.Do(req)
	out.Reused, out.PeerAddr, out.TTFB, out.TLS = trace.snapshot()
	if err != nil {
		if idKey != "" {
			sess.deletePending(idKey)
		}
		out.Duration = time.Since(start)
		out.ErrorKind = classifyError(err)
		out.Err = fmt.Errorf("mcp legacy-sse post %s: %w", method, sanitizeURLError(err))
		return out
	}
	if out.TLS == nil && resp.TLS != nil {
		out.TLS = discovery.ExtractTLSInfo(*resp.TLS, isMutualTLS(c.auth))
	}
	if out.TLS == nil && sess.tlsInfo != nil {
		out.TLS = cloneTLSInfo(sess.tlsInfo)
	}
	postBody, readErr := readBoundedBody(resp.Body, c.auth.MaxBodyBytes)
	_ = resp.Body.Close() // read side

	out.StatusCode = resp.StatusCode
	out.Headers = resp.Header.Clone()
	out.ContentType = resp.Header.Get("Content-Type")
	if out.PeerAddr == "" {
		out.PeerAddr = sess.peerAddr
	}
	out.Backend = ResolveLBBackend(resp.Header, c.auth.LBHeaders, out.PeerAddr)
	if out.Backend == "" {
		out.Backend = sess.backend
	}

	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" && !hasHeaderControlChars(sid) {
		c.mu.Lock()
		c.sessionID = sid
		c.mu.Unlock()
	}

	if readErr != nil {
		if idKey != "" {
			sess.deletePending(idKey)
		}
		out.Duration = time.Since(start)
		out.ErrorKind = classifyError(readErr)
		out.Err = fmt.Errorf("mcp legacy-sse post %s read body: %w", method, readErr)
		return out
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if idKey != "" {
			sess.deletePending(idKey)
		}
		out.BytesIn = int64(len(postBody))
		out.Body = postBody
		out.Duration = time.Since(start)
		out.ErrorKind = "http-status"
		if text := scrubSnippet(postBody); text != "" {
			out.Err = fmt.Errorf("mcp legacy-sse post %s HTTP %d: %s", method, resp.StatusCode, text)
		} else {
			out.Err = fmt.Errorf("mcp legacy-sse post %s HTTP %d", method, resp.StatusCode)
		}
		return out
	}

	if notify {
		out.BytesIn = int64(len(postBody))
		out.Body = postBody
		out.Duration = time.Since(start)
		return out
	}

	// Some legacy servers reply inline on HTTP 200 instead of 202 + SSE.
	if resp.StatusCode == http.StatusOK && len(bytes.TrimSpace(postBody)) > 0 {
		var inline rpcResponse
		if json.Unmarshal(postBody, &inline) == nil {
			if gotKey, ok := rpcIDKey(inline.ID); ok && gotKey == idKey {
				sess.deletePending(idKey)
				out.BytesIn = int64(len(postBody))
				out.Body = postBody
				out.Duration = time.Since(start)
				if inline.Error != nil {
					out.ErrorKind = "mcp-rpc-error"
					out.Err = fmt.Errorf("mcp %s: %w", method, inline.Error)
					return out
				}
				out.ResultJSON = inline.Result
				return out
			}
		}
	}

	select {
	case res := <-respCh:
		return finishLegacySSEReply(out, start, method, res)
	case <-reqCtx.Done():
		sess.deletePending(idKey)
		out.Duration = time.Since(start)
		out.ErrorKind = classifyError(reqCtx.Err())
		out.Err = fmt.Errorf("mcp legacy-sse %s: %w", method, reqCtx.Err())
		return out
	case <-sess.closedCh:
		// Prioritize an already-delivered reply when the server closes the SSE
		// stream immediately after emitting the JSON-RPC response.
		select {
		case res := <-respCh:
			return finishLegacySSEReply(out, start, method, res)
		default:
		}
		sess.deletePending(idKey)
		out.Duration = time.Since(start)
		err := sess.lastError()
		if err == nil {
			err = ErrClientClosed
		}
		out.ErrorKind = classifyError(err)
		out.Err = fmt.Errorf("mcp legacy-sse %s: %w", method, err)
		return out
	}
}

func finishLegacySSEReply(out CallOutcome, start time.Time, method string, res sseRPCResult) CallOutcome {
	out.Duration = time.Since(start)
	if res.err != nil {
		out.ErrorKind = classifyError(res.err)
		out.Err = fmt.Errorf("mcp legacy-sse %s: %w", method, res.err)
		return out
	}
	out.TTFE = out.Duration
	out.SSEEvents = 1
	out.LastEvent = "message"
	out.BytesIn = int64(len(res.raw))
	out.Body = res.raw
	if res.resp.Error != nil {
		out.ErrorKind = "mcp-rpc-error"
		out.Err = fmt.Errorf("mcp %s: %w", method, res.resp.Error)
		return out
	}
	out.ResultJSON = res.resp.Result
	return out
}
