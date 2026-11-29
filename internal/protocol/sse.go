package protocol

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
)

const maxCollectedSSEEvents = 10000

// SSEEvent represents a single Server-Sent Event dispatched on a blank line
// according to W3C SSE framing rules.
type SSEEvent struct {
	ID    string
	Event string
	Data  string
	Retry int
}

// SSEClient streams Server-Sent Events over HTTP(S) with bounded memory,
// per-stream deadlines, origin validation, and backend attribution.
//
// SSEClient is safe for concurrent use by multiple goroutines after
// construction.
type SSEClient struct {
	httpClient *http.Client
	auth       AuthConfig
}

// NewSSEClient constructs an SSEClient using httpClient (or a safe default
// client wired through discovery.SafeDialContext and auth.TLSConfig when nil)
// and auth settings.
func NewSSEClient(httpClient *http.Client, auth AuthConfig) *SSEClient {
	authCopy := cloneAuthConfig(auth)
	if httpClient == nil {
		httpClient = newHTTPClientForAuth(authCopy)
	}
	return &SSEClient{
		httpClient: httpClient,
		auth:       authCopy,
	}
}

// ParseSSEStream reads W3C Server-Sent Events from r, enforcing a hard cap of
// maxBytes total bytes read (defaults to DefaultMaxBodyBytes when <= 0) and
// stopping early after maxEvents dispatched events (when > 0) or when onEvent
// returns false.
//
// Framing supports LF, CRLF, and CR line endings, strips a single leading UTF-8
// BOM, ignores comment lines starting with ':', joins multi-line "data:" fields
// with '\n', persists "id:" across events unless it contains NUL, parses
// non-negative ASCII integer "retry:" fields, and defaults omitted "event:" to
// "message". Returns total bytes read and any error encountered.
func ParseSSEStream(ctx context.Context, r io.Reader, maxBytes int64, maxEvents int, onEvent func(SSEEvent) bool) (int64, error) {
	if ctx == nil {
		return 0, errors.New("sse parse: nil context")
	}
	if r == nil {
		return 0, errors.New("sse parse: nil reader")
	}
	limit := effectiveMaxBody(maxBytes)
	return parseSSELoop(ctx, r, limit, limit, maxEvents, onEvent)
}

// parseSSELoop implements W3C SSE framing with separate total-stream and
// per-event byte budgets. maxTotalBytes == 0 disables the cumulative cap for
// long-lived RPC sessions while maxEventBytes still bounds every line and
// pending event buffer.
func parseSSELoop(
	ctx context.Context,
	r io.Reader,
	maxTotalBytes int64,
	maxEventBytes int64,
	maxEvents int,
	onEvent func(SSEEvent) bool,
) (int64, error) {
	maxEventBytes = effectiveMaxBody(maxEventBytes)
	br := bufio.NewReaderSize(r, 8192)

	var (
		totalRead  int64
		eventBytes int64
		lineBuf    = make([]byte, 0, 256)
		dataBuf    strings.Builder
		eventType  string
		lastID     string
		retry      int
		hasData    bool
		dispatched int
		firstLine  = true
	)

	for {
		if err := ctx.Err(); err != nil {
			return totalRead, err
		}

		lineLimit := maxEventBytes - eventBytes
		if maxTotalBytes > 0 {
			remTotal := maxTotalBytes - totalRead
			if remTotal < lineLimit {
				lineLimit = remTotal
			}
		}
		if lineLimit < 0 {
			return totalRead, ErrBodyTooLarge
		}

		line, n, eof, err := readSSELine(br, lineLimit, &lineBuf)
		totalRead += n
		if err != nil {
			if ctx.Err() != nil {
				return totalRead, ctx.Err()
			}
			return totalRead, err
		}
		if eof && n == 0 {
			return totalRead, nil
		}

		if firstLine {
			firstLine = false
			line = strings.TrimPrefix(line, "\xef\xbb\xbf")
		}

		// Per W3C SSE spec, an unterminated trailing line at EOF is not
		// dispatched because no blank line followed it.
		if eof {
			return totalRead, nil
		}

		if line == "" {
			if hasData {
				evName := eventType
				if evName == "" {
					evName = "message"
				}
				ev := SSEEvent{
					ID:    lastID,
					Event: evName,
					Data:  dataBuf.String(),
					Retry: retry,
				}
				dataBuf.Reset()
				eventType = ""
				retry = 0
				hasData = false
				eventBytes = 0
				dispatched++

				keepGoing := true
				if onEvent != nil {
					keepGoing = onEvent(ev)
				}
				if !keepGoing || (maxEvents > 0 && dispatched >= maxEvents) {
					return totalRead, nil
				}
			} else {
				eventType = ""
				retry = 0
				eventBytes = 0
			}
			continue
		}

		if strings.HasPrefix(line, ":") {
			// Comment line: ignore without growing pending event memory.
			continue
		}

		eventBytes += int64(len(line)) + 1
		if eventBytes > maxEventBytes {
			return totalRead, ErrBodyTooLarge
		}

		field, value, hasColon := strings.Cut(line, ":")
		if hasColon && strings.HasPrefix(value, " ") {
			value = value[1:]
		}

		switch field {
		case "event":
			eventType = value
		case "data":
			if hasData {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(value)
			hasData = true
		case "id":
			if !strings.ContainsRune(value, 0) {
				lastID = value
			}
		case "retry":
			if n, ok := parseSSERetry(value); ok {
				retry = n
			}
		}
	}
}

func readSSELine(br *bufio.Reader, maxBytes int64, buf *[]byte) (string, int64, bool, error) {
	*buf = (*buf)[:0]
	var consumed int64
	for {
		b, err := br.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return string(*buf), consumed, true, nil
			}
			return "", consumed, false, err
		}
		consumed++
		if consumed > maxBytes {
			return "", consumed, false, ErrBodyTooLarge
		}
		if b == '\n' {
			return string(*buf), consumed, false, nil
		}
		if b == '\r' {
			// Peek for CRLF; if next byte is '\n', consume it as part of one line break.
			if next, perr := br.Peek(1); perr == nil && len(next) == 1 && next[0] == '\n' {
				_, _ = br.ReadByte()
				consumed++
				if consumed > maxBytes {
					return "", consumed, false, ErrBodyTooLarge
				}
			}
			return string(*buf), consumed, false, nil
		}
		*buf = append(*buf, b)
	}
}

func parseSSERetry(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// Stream opens an HTTP(S) GET request to rawURL, reads up to maxEvents events
// (when > 0) for up to maxDuration (when > 0), and returns the CallOutcome and
// collected events.
//
// TTFE records the elapsed time from request start to the first dispatched
// event. When wantEvent is non-empty, Stream returns an error with ErrorKind
// "sse-want-event" if no event with Event == wantEvent was observed. When
// maxDuration expires cleanly after the response headers arrived, the stream
// completes without error unless wantEvent was not satisfied or maxEvents > 0
// with zero events received.
func (c *SSEClient) Stream(
	ctx context.Context,
	rawURL string,
	maxEvents int,
	maxDuration time.Duration,
	wantEvent string,
	lastEventID string,
) (CallOutcome, []SSEEvent) {
	start := time.Now()
	out := CallOutcome{
		Protocol:  SSE,
		Operation: "stream",
		URL:       discovery.SafeURL(rawURL),
	}
	if ctx == nil {
		out.Err = errors.New("sse stream: nil context")
		out.ErrorKind = "invalid-arg"
		return out, nil
	}
	if _, err := discovery.ParseEndpointOrigin(rawURL); err != nil {
		out.Err = fmt.Errorf("sse stream: %w", err)
		out.ErrorKind = "invalid-url"
		return out, nil
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		out.Err = errors.New("sse stream: URL must use http or https scheme")
		out.ErrorKind = "invalid-url"
		return out, nil
	}

	streamCtx := ctx
	var cancel context.CancelFunc = func() {}
	explicitDuration := maxDuration > 0
	if explicitDuration {
		streamCtx, cancel = context.WithTimeout(ctx, maxDuration)
	} else {
		streamCtx, cancel = withRequestTimeout(ctx, c.auth.Timeout)
	}
	defer cancel()

	trace := newHTTPTraceCollector(start, isMutualTLS(c.auth))
	req, err := http.NewRequestWithContext(
		httptrace.WithClientTrace(streamCtx, trace.clientTrace()),
		http.MethodGet,
		rawURL,
		nil,
	)
	if err != nil {
		out.Duration = time.Since(start)
		out.Err = fmt.Errorf("sse build request: %w", sanitizeURLError(err))
		out.ErrorKind = classifyError(err)
		return out, nil
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	if lastEventID != "" && !hasHeaderControlChars(lastEventID) {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	ApplyAuthHeaders(req, c.auth)

	client := clientForRequest(c.httpClient, rawURL, true)
	resp, err := client.Do(req)
	out.Reused, out.PeerAddr, out.TTFB, out.TLS = trace.snapshot()
	if err != nil {
		out.Duration = time.Since(start)
		out.Err = fmt.Errorf("sse connect: %w", sanitizeURLError(err))
		out.ErrorKind = classifyError(err)
		return out, nil
	}
	defer resp.Body.Close() // read side; close error not material

	if out.TLS == nil && resp.TLS != nil {
		out.TLS = discovery.ExtractTLSInfo(*resp.TLS, isMutualTLS(c.auth))
	}

	out.StatusCode = resp.StatusCode
	out.Headers = resp.Header.Clone()
	out.ContentType = resp.Header.Get("Content-Type")
	out.Backend = ResolveLBBackend(resp.Header, c.auth.LBHeaders, out.PeerAddr)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		out.BytesIn = int64(len(snippet))
		out.Body = snippet
		out.Duration = time.Since(start)
		out.ErrorKind = "http-status"
		if text := scrubSnippet(snippet); text != "" {
			out.Err = fmt.Errorf("sse stream HTTP %d: %s", resp.StatusCode, text)
		} else {
			out.Err = fmt.Errorf("sse stream HTTP %d", resp.StatusCode)
		}
		return out, nil
	}

	var (
		events      []SSEEvent
		matchedWant bool
		lastData    string
	)
	maxBytes := effectiveMaxBody(c.auth.MaxBodyBytes)
	bytesRead, parseErr := ParseSSEStream(streamCtx, resp.Body, maxBytes, maxEvents, func(ev SSEEvent) bool {
		if out.SSEEvents == 0 {
			out.TTFE = time.Since(start)
		}
		out.SSEEvents++
		out.LastEvent = ev.Event
		lastData = ev.Data
		if wantEvent != "" && ev.Event == wantEvent {
			matchedWant = true
		}
		if len(events) < maxCollectedSSEEvents {
			events = append(events, ev)
		}
		return true
	})

	out.BytesIn = bytesRead
	if lastData != "" {
		out.Body = []byte(lastData)
	}
	out.Duration = time.Since(start)

	if parseErr != nil {
		// Explicit maxDuration expiration is a normal stream stop once we are
		// reading the stream, provided the caller's parent ctx is still active
		// and either events arrived or no minimum count was demanded.
		if explicitDuration && ctx.Err() == nil && errors.Is(parseErr, context.DeadlineExceeded) &&
			(out.SSEEvents > 0 || maxEvents <= 0) {
			parseErr = nil
		} else {
			out.Err = fmt.Errorf("sse stream read: %w", parseErr)
			out.ErrorKind = classifyError(parseErr)
			return out, events
		}
	}

	if wantEvent != "" && !matchedWant {
		out.ErrorKind = "sse-want-event"
		out.Err = fmt.Errorf("sse stream: expected event %q not observed (received %d events)", wantEvent, out.SSEEvents)
		return out, events
	}

	return out, events
}
