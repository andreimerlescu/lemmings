package swarm

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
)

const (
	// DefaultRequestTimeout bounds a single HTTP visit when unset.
	DefaultRequestTimeout = 10 * time.Second

	// DefaultMaxBodyBytes bounds the decoded body read per response when unset.
	DefaultMaxBodyBytes = 2 << 20

	// maxRedirects bounds the redirect chain a lemming will follow.
	maxRedirects = 10

	// maxHops bounds the redirect and waiting-room hops retained per visit.
	maxHops = 32
)

var (
	// ErrOffsiteRedirect is returned when a redirect leaves the target origin.
	ErrOffsiteRedirect = errors.New("redirect leaves the target origin")
	// ErrTooManyRedirects is returned when a redirect chain exceeds maxRedirects.
	ErrTooManyRedirects = fmt.Errorf("stopped after %d redirects", maxRedirects)
	// ErrBodyTooLarge is returned when a decoded response body exceeds MaxBodyBytes.
	ErrBodyTooLarge = errors.New("response body exceeds -max-body-bytes")
	// ErrTruncatedBody is returned when fewer bytes are read than declared by Content-Length.
	ErrTruncatedBody = errors.New("response body truncated before Content-Length")
)

// RequestTiming breaks down where time went on a visit's final HTTP request.
type RequestTiming struct {
	DNS     time.Duration `json:"dns_ns"`
	Connect time.Duration `json:"connect_ns"`
	TLS     time.Duration `json:"tls_ns"`
	TTFB    time.Duration `json:"ttfb_ns"`
	Reused  bool          `json:"connection_reused"`
}

// ResponseHop records one intermediate redirect or queue-poll response.
type ResponseHop struct {
	URL    string `json:"url"`
	Status int    `json:"status"`
}

type fetchResponse struct {
	method      string
	body        []byte
	status      int
	bytes       int64
	finalURL    string
	contentType string
	headers     http.Header
	cookieNames []string
	hops        []ResponseHop
	timing      RequestTiming
	tlsInfo     *discovery.TLSInfo
	peerAddr    string
	backend     string
	retryAfter  time.Duration
	elapsed     time.Duration
	finishedAt  time.Time
	err         error
}

func (r *fetchResponse) applyTo(v *Visit) {
	v.Method = r.method
	v.StatusCode = r.status
	v.FinalURL = r.finalURL
	v.CookieNames = r.cookieNames
	v.Timing = r.timing
	if r.tlsInfo != nil {
		cp := *r.tlsInfo
		v.TLS = &cp
	}
	v.PeerAddr = r.peerAddr
	v.Backend = r.backend
	v.RetryAfter = r.retryAfter
	v.Error = r.err
}

var multipartQuoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, `\"`)

var syntheticMultipartChunk = bytes.Repeat([]byte("LEMMINGS"), 512) // 4 KiB immutable chunk

func createMultipartPart(mw *multipart.Writer, name, filename, contentType string) (io.Writer, error) {
	h := make(textproto.MIMEHeader)
	disp := fmt.Sprintf(`form-data; name="%s"`, multipartQuoteEscaper.Replace(name))
	if filename != "" {
		disp += fmt.Sprintf(`; filename="%s"`, multipartQuoteEscaper.Replace(filename))
	}
	h.Set("Content-Disposition", disp)
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	return mw.CreatePart(h)
}

func encodeMultipartBody(fields []plan.MultipartField) ([]byte, string, error) {
	if len(fields) > plan.MaxMultipartFields {
		return nil, "", fmt.Errorf("multipart fields exceed maximum of %d", plan.MaxMultipartFields)
	}
	var (
		buf        bytes.Buffer
		mw         = multipart.NewWriter(&buf)
		totalBytes int64
	)
	for i, mf := range fields {
		if strings.TrimSpace(mf.Name) == "" {
			return nil, "", fmt.Errorf("multipart[%d] name must not be empty", i)
		}
		if strings.ContainsAny(mf.Name, "\r\n\x00") ||
			strings.ContainsAny(mf.Filename, "\r\n\x00") ||
			strings.ContainsAny(mf.ContentType, "\r\n\x00") {
			return nil, "", fmt.Errorf("multipart[%d] %q contains forbidden control characters", i, mf.Name)
		}
		if mf.Bytes < 0 {
			return nil, "", fmt.Errorf("multipart[%d] %q bytes must be >= 0", i, mf.Name)
		}
		if mf.File != "" && mf.Bytes > 0 {
			return nil, "", fmt.Errorf("multipart[%d] %q cannot specify both file and bytes", i, mf.Name)
		}

		switch {
		case mf.File != "":
			data, err := readMultipartFileBounded(mf.File, plan.MaxMultipartFileBytes)
			if err != nil {
				return nil, "", fmt.Errorf("multipart[%d] %q: %w", i, mf.Name, err)
			}
			n := int64(len(data))
			if n > plan.MaxMultipartBodyBytes-totalBytes {
				return nil, "", fmt.Errorf("multipart body exceeds maximum of %d bytes", plan.MaxMultipartBodyBytes)
			}
			totalBytes += n

			filename := mf.Filename
			if filename == "" {
				filename = filepath.Base(mf.File)
			}
			var part io.Writer
			if mf.ContentType != "" {
				part, err = createMultipartPart(mw, mf.Name, filename, mf.ContentType)
			} else {
				part, err = mw.CreateFormFile(mf.Name, filename)
			}
			if err != nil {
				return nil, "", fmt.Errorf("multipart[%d] %q create file part: %w", i, mf.Name, err)
			}
			if _, err := part.Write(data); err != nil {
				return nil, "", fmt.Errorf("multipart[%d] %q write file part: %w", i, mf.Name, err)
			}

		case mf.Bytes > 0:
			if mf.Bytes > plan.MaxMultipartFileBytes {
				return nil, "", fmt.Errorf("multipart[%d] %q bytes exceeds maximum of %d", i, mf.Name, plan.MaxMultipartFileBytes)
			}
			if mf.Bytes > plan.MaxMultipartBodyBytes-totalBytes {
				return nil, "", fmt.Errorf("multipart body exceeds maximum of %d bytes", plan.MaxMultipartBodyBytes)
			}
			totalBytes += mf.Bytes

			filename := mf.Filename
			if filename == "" {
				filename = mf.Name + ".bin"
			}
			ct := mf.ContentType
			if ct == "" {
				ct = "application/octet-stream"
			}
			part, err := createMultipartPart(mw, mf.Name, filename, ct)
			if err != nil {
				return nil, "", fmt.Errorf("multipart[%d] %q create bytes part: %w", i, mf.Name, err)
			}
			rem := mf.Bytes
			for rem > 0 {
				chunk := syntheticMultipartChunk
				if rem < int64(len(chunk)) {
					chunk = chunk[:rem]
				}
				if _, err := part.Write(chunk); err != nil {
					return nil, "", fmt.Errorf("multipart[%d] %q write bytes part: %w", i, mf.Name, err)
				}
				rem -= int64(len(chunk))
			}

		default:
			valBytes := int64(len(mf.Value))
			if valBytes > plan.MaxMultipartBodyBytes-totalBytes {
				return nil, "", fmt.Errorf("multipart body exceeds maximum of %d bytes", plan.MaxMultipartBodyBytes)
			}
			totalBytes += valBytes

			if mf.ContentType != "" {
				part, err := createMultipartPart(mw, mf.Name, mf.Filename, mf.ContentType)
				if err != nil {
					return nil, "", fmt.Errorf("multipart[%d] %q create text part: %w", i, mf.Name, err)
				}
				if _, err := io.WriteString(part, mf.Value); err != nil {
					return nil, "", fmt.Errorf("multipart[%d] %q write text part: %w", i, mf.Name, err)
				}
			} else if err := mw.WriteField(mf.Name, mf.Value); err != nil {
				return nil, "", fmt.Errorf("multipart[%d] %q write field: %w", i, mf.Name, err)
			}
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", fmt.Errorf("finalize multipart body: %w", err)
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

func readMultipartFileBounded(path string, maxBytes int64) ([]byte, error) {
	if strings.ContainsAny(path, "\r\n\x00") {
		return nil, errors.New("file path must not contain CR, LF, or NUL")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open file %q: %w", path, err)
	}
	defer f.Close() // read-only handle

	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat file %q: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", path)
	}
	if fi.Size() > maxBytes {
		return nil, fmt.Errorf("%q exceeds maximum size of %d bytes", path, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read file %q: %w", path, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%q exceeds maximum size of %d bytes", path, maxBytes)
	}
	return data, nil
}

func hasJSONContentType(headers []plan.PlanHeader) bool {
	ct := ""
	for _, h := range headers {
		if strings.EqualFold(strings.TrimSpace(h.Key), "Content-Type") {
			ct = h.Value
		}
	}
	if strings.TrimSpace(ct) == "" {
		return false
	}
	media, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	media = strings.ToLower(strings.TrimSpace(media))
	return media == "application/json" || (strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json"))
}

func (l *Lemming) fetch(ctx context.Context, rawURL string, step *plan.PlanItem) fetchResponse {
	method := http.MethodGet
	if step != nil {
		method = step.EffectiveMethod()
	}
	r := fetchResponse{finalURL: rawURL, method: method}

	timeout := l.cfg.RequestTimeout
	if timeout <= 0 {
		timeout = DefaultRequestTimeout
	}
	limit := l.cfg.MaxBodyBytes
	if limit <= 0 {
		limit = DefaultMaxBodyBytes
	}

	var bodyBytes []byte
	var defaultCT string
	var isMultipart bool
	if step != nil && len(step.Multipart) > 0 {
		encoded, ct, err := encodeMultipartBody(step.Multipart)
		if err != nil {
			r.err = fmt.Errorf("encode multipart body: %w", err)
			return r
		}
		bodyBytes = encoded
		defaultCT = ct
		isMultipart = true
	} else if step != nil && step.Body != "" {
		bodyBytes = []byte(step.Body)
		defaultCT = "text/plain; charset=utf-8"
	} else if step != nil && len(step.WithBody) > 0 {
		if hasJSONContentType(step.WithHeaders) {
			payload := make(map[string]string, len(step.WithBody))
			for _, b := range step.WithBody {
				payload[b.Key] = b.Value
			}
			encoded, err := json.Marshal(payload)
			if err != nil {
				r.err = fmt.Errorf("marshal request body: %w", err)
				return r
			}
			bodyBytes = encoded
			defaultCT = "application/json"
		} else {
			vals := url.Values{}
			for _, b := range step.WithBody {
				vals.Add(b.Key, b.Value)
			}
			bodyBytes = []byte(vals.Encode())
			defaultCT = "application/x-www-form-urlencoded"
		}
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	mutual := l.cfg.TLSConfig != nil && len(l.cfg.TLSConfig.Certificates) > 0
	tr := &timingTrace{start: start, mutual: mutual}
	var bodyReader io.Reader
	if len(bodyBytes) > 0 {
		bodyReader = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, tr.trace()), method, rawURL, bodyReader)
	if err != nil {
		r.err = fmt.Errorf("build request: %w", err)
		return r
	}
	if len(bodyBytes) > 0 {
		req.ContentLength = int64(len(bodyBytes))
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bodyBytes)), nil
		}
	}

	client := *l.client
	if client.Jar == nil && l.jar != nil {
		client.Jar = l.jar
	}

	if step != nil && len(step.WithCookies) > 0 && req.URL != nil && req.URL.Scheme != "" && req.URL.Host != "" {
		var targetJar http.CookieJar
		if l.jar != nil {
			targetJar = l.jar
		} else if client.Jar != nil {
			targetJar = client.Jar
		}
		if targetJar != nil {
			originRoot := &url.URL{
				Scheme: req.URL.Scheme,
				Host:   req.URL.Host,
				Path:   "/",
			}
			cookies := make([]*http.Cookie, 0, len(step.WithCookies))
			for _, c := range step.WithCookies {
				cookies = append(cookies, &http.Cookie{
					Name:  c.Name,
					Value: c.Value,
					Path:  "/",
				})
			}
			targetJar.SetCookies(originRoot, cookies)
		}
	}

	req.Header.Set("User-Agent", l.identity.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", l.identity.Language)
	if l.referrer != "" {
		req.Header.Set("Referer", discovery.SafeURL(l.referrer))
	}
	if len(bodyBytes) > 0 && defaultCT != "" {
		req.Header.Set("Content-Type", defaultCT)
	}
	protocol.ApplyAuthHeaders(req, l.authConfig())
	if isMultipart && defaultCT != "" {
		req.Header.Set("Content-Type", defaultCT)
	}
	if step != nil {
		for _, h := range step.WithHeaders {
			if strings.EqualFold(strings.TrimSpace(h.Key), "Host") {
				continue
			}
			if isMultipart && strings.EqualFold(strings.TrimSpace(h.Key), "Content-Type") {
				continue
			}
			req.Header.Set(h.Key, h.Value)
		}
	}

	if step != nil && !step.ShouldFollowRedirects() {
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	} else {
		client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
			if next.Response != nil {
				r.hops = AppendHops(r.hops, ResponseHop{
					URL:    discovery.SafeURL(via[len(via)-1].URL.String()),
					Status: next.Response.StatusCode,
				})
			}
			if !discovery.SameOrigin(rawURL, next.URL.String()) {
				return ErrOffsiteRedirect
			}
			if len(via) >= maxRedirects {
				return ErrTooManyRedirects
			}
			return nil
		}
	}

	resp, err := client.Do(req)
	if resp != nil {
		r.status = resp.StatusCode
		r.finalURL = resp.Request.URL.String()
		r.contentType = resp.Header.Get("Content-Type")
		r.headers = resp.Header.Clone()
		r.retryAfter = ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		if err == nil {
			r.body, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
			r.bytes = int64(len(r.body))
			if r.bytes > limit {
				r.body = r.body[:limit]
				r.bytes = limit
				if err == nil {
					err = ErrBodyTooLarge
				}
			} else if (err == nil || errors.Is(err, io.ErrUnexpectedEOF)) &&
				resp.ContentLength >= 0 && !resp.Uncompressed && r.bytes < resp.ContentLength &&
				req.Method != http.MethodHead {
				err = fmt.Errorf("%w: read %d of %d bytes", ErrTruncatedBody, r.bytes, resp.ContentLength)
			}
			if err != nil && !errors.Is(err, ErrBodyTooLarge) && !errors.Is(err, ErrTruncatedBody) {
				err = fmt.Errorf("read body: %w", err)
			}
		}
		_ = resp.Body.Close() // read side
		if len(r.hops) > 0 {
			r.hops = AppendHops(r.hops, ResponseHop{URL: discovery.SafeURL(r.finalURL), Status: r.status})
		}
		if client.Jar != nil {
			for _, c := range client.Jar.Cookies(resp.Request.URL) {
				r.cookieNames = append(r.cookieNames, c.Name)
			}
		}
	} else if err != nil {
		err = fmt.Errorf("do request: %w", err)
	}

	r.timing, r.peerAddr, r.tlsInfo = tr.result()
	if r.tlsInfo == nil && resp != nil && resp.TLS != nil {
		r.tlsInfo = discovery.ExtractTLSInfo(*resp.TLS, mutual)
	}
	r.backend = protocol.ResolveLBBackend(r.headers, l.cfg.LBHeaders, r.peerAddr)
	r.finishedAt = time.Now()
	r.elapsed = time.Since(start)
	r.err = err
	return r
}

type timingTrace struct {
	mu                          sync.Mutex
	start                       time.Time
	mutual                      bool
	dnsStart, connStart, tlsBeg time.Time
	t                           RequestTiming
	tlsInfo                     *discovery.TLSInfo
	peerAddr                    string
}

func (tt *timingTrace) trace() *httptrace.ClientTrace {
	since := func(from *time.Time, into *time.Duration) {
		tt.mu.Lock()
		if !from.IsZero() {
			*into += time.Since(*from)
		}
		tt.mu.Unlock()
	}
	mark := func(at *time.Time) {
		tt.mu.Lock()
		*at = time.Now()
		tt.mu.Unlock()
	}
	return &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { mark(&tt.dnsStart) },
		DNSDone:           func(httptrace.DNSDoneInfo) { since(&tt.dnsStart, &tt.t.DNS) },
		ConnectStart:      func(string, string) { mark(&tt.connStart) },
		ConnectDone:       func(string, string, error) { since(&tt.connStart, &tt.t.Connect) },
		TLSHandshakeStart: func() { mark(&tt.tlsBeg) },
		TLSHandshakeDone: func(state tls.ConnectionState, err error) {
			since(&tt.tlsBeg, &tt.t.TLS)
			if err != nil {
				return
			}
			if info := discovery.ExtractTLSInfo(state, tt.mutual); info != nil {
				tt.mu.Lock()
				tt.tlsInfo = info
				tt.mu.Unlock()
			}
		},
		GotConn: func(info httptrace.GotConnInfo) {
			tt.mu.Lock()
			tt.t.Reused = info.Reused
			if info.Conn != nil && info.Conn.RemoteAddr() != nil {
				tt.peerAddr = info.Conn.RemoteAddr().String()
			}
			tt.mu.Unlock()
		},
		GotFirstResponseByte: func() {
			tt.mu.Lock()
			tt.t.TTFB = time.Since(tt.start)
			tt.mu.Unlock()
		},
	}
}

func (tt *timingTrace) result() (RequestTiming, string, *discovery.TLSInfo) {
	tt.mu.Lock()
	defer tt.mu.Unlock()
	var infoCopy *discovery.TLSInfo
	if tt.tlsInfo != nil {
		cp := *tt.tlsInfo
		infoCopy = &cp
	}
	return tt.t, tt.peerAddr, infoCopy
}

// AppendHops appends response hops up to maxHops.
func AppendHops(hops []ResponseHop, more ...ResponseHop) []ResponseHop {
	for _, h := range more {
		if len(hops) >= maxHops {
			break
		}
		hops = append(hops, h)
	}
	return hops
}

// ErrorKind classifies a transport or request error into a stable report label.
func ErrorKind(err error) string {
	if err == nil {
		return ""
	}
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrOffsiteRedirect):
		return "offsite-redirect"
	case errors.Is(err, ErrTooManyRedirects):
		return "redirect-loop"
	case errors.Is(err, ErrBodyTooLarge):
		return "body-too-large"
	case errors.Is(err, ErrTruncatedBody):
		return "truncated"
	case errors.Is(err, errQueueCookiesRequired):
		return "queue-cookies"
	case errors.Is(err, errQueueExpired):
		return "queue-expired"
	case errors.Is(err, errQueueNotAdmitted):
		return "queue-not-admitted"
	case errors.Is(err, errQueueTimeout):
		return "queue-timeout"
	case errors.As(err, &dnsErr):
		return "dns"
	case errors.As(err, &certErr), errors.As(err, &unknownAuthority), errors.As(err, &hostnameErr):
		return "tls"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "reset"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	}
	return "request"
}

// ParseRetryAfter parses an HTTP Retry-After header (delay-seconds or HTTP-date)
// relative to now, returning 0 on absent/invalid input and capping at maxRetryAfter.
func ParseRetryAfter(s string, now time.Time) time.Duration {
	var d time.Duration
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n <= 0 {
			return 0
		}
		if n > int64(maxRetryAfter/time.Second) {
			return maxRetryAfter
		}
		d = time.Duration(n) * time.Second
	} else if t, err := http.ParseTime(s); err == nil {
		d = t.Sub(now)
	}
	if d <= 0 {
		return 0
	}
	if d > maxRetryAfter {
		return maxRetryAfter
	}
	return d
}
