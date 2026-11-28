package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"
)

const (
	maxGRPCStreamMsgs = 64
	grpcDialTimeout   = 10 * time.Second
	grpcDialKeepAlive = 30 * time.Second
)

// ErrGRPCPlaintextDisallowed is returned when a plaintext grpc:// target is
// configured without explicitly setting GRPCClientConfig.Plaintext = true.
var ErrGRPCPlaintextDisallowed = errors.New("plaintext grpc:// target requires Plaintext: true (use grpcs:// for TLS)")

// GRPCClientConfig configures a native gRPC client.
type GRPCClientConfig struct {
	Target    string
	Plaintext bool
	Auth      AuthConfig
	Registry  *protoregistry.Files
}

// GRPCMethodSpec describes one discovered gRPC RPC method and its workload
// inclusion/skip disposition.
type GRPCMethodSpec struct {
	FullMethod string `json:"full_method"`
	Service    string `json:"service"`
	Method     string `json:"method"`
	Streaming  bool   `json:"streaming,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// GRPCWorkload summarizes the services and methods discovered via gRPC server
// reflection along with the resolved protobuf descriptor registry.
type GRPCWorkload struct {
	Services []string             `json:"services"`
	Kept     []GRPCMethodSpec     `json:"kept"`
	Skipped  []GRPCMethodSpec     `json:"skipped,omitempty"`
	Registry *protoregistry.Files `json:"-"`
}

// GRPCClient invokes unary and server-streaming gRPC methods using dynamic
// protobuf descriptors resolved from server reflection or an injected registry.
//
// Concurrency model (C2/C4):
//   - GRPCClient is safe for concurrent use by multiple goroutines.
//   - reflectMu serializes lazy reflection discovery without holding mu across
//     network I/O. Lock order: reflectMu -> mu.
//   - mu guards registry (immutable *protoregistry.Files once published) and
//     closed.
//   - Close is idempotent and releases the underlying *grpc.ClientConn.
type GRPCClient struct {
	target   string
	dialAddr string
	conn     *grpc.ClientConn
	auth     AuthConfig
	maxBody  int64
	mutual   bool

	lastBlockedErr atomic.Pointer[error]

	reflectMu sync.Mutex

	mu        sync.Mutex // guards registry and closed
	registry  *protoregistry.Files
	closed    bool
	closeOnce sync.Once
}

// NewGRPCClient validates cfg and creates a gRPC channel wired through
// discovery.SafeDialContext and bounded receive limits without performing
// blocking dial I/O.
//
// Supported schemes:
//   - grpcs://host[:port] (default port 443): always uses TLS via a cloned
//     cfg.Auth.TLSConfig or discovery.MinTLSConfig().
//   - grpc://host[:port] (default port 80): fails closed with
//     ErrGRPCPlaintextDisallowed unless cfg.Plaintext is true.
func NewGRPCClient(cfg GRPCClientConfig) (*GRPCClient, error) {
	if _, err := discovery.ParseEndpointOrigin(cfg.Target); err != nil {
		return nil, fmt.Errorf("grpc target: %w", err)
	}
	u, err := url.Parse(cfg.Target)
	if err != nil {
		return nil, fmt.Errorf("grpc target: %w", sanitizeURLError(err))
	}
	host := u.Hostname()
	if host == "" {
		return nil, errors.New("grpc target: missing host")
	}

	authCopy := cloneAuthConfig(cfg.Auth)
	maxBody := effectiveMaxBody(authCopy.MaxBodyBytes)

	var (
		port   = u.Port()
		creds  credentials.TransportCredentials
		mutual bool
	)
	switch u.Scheme {
	case "grpcs":
		if port == "" {
			port = "443"
		}
		tlsCfg := tlsConfigForAuth(authCopy)
		if tlsCfg.ServerName == "" {
			tlsCfg.ServerName = host
		}
		creds = credentials.NewTLS(tlsCfg)
		mutual = isMutualTLS(authCopy)
	case "grpc":
		if !cfg.Plaintext {
			return nil, fmt.Errorf("grpc target: %w", ErrGRPCPlaintextDisallowed)
		}
		if port == "" {
			port = "80"
		}
		creds = insecure.NewCredentials()
	default:
		return nil, fmt.Errorf("grpc target: unsupported scheme %q (want grpcs or grpc)", u.Scheme)
	}

	dialAddr := net.JoinHostPort(host, port)
	safeDial := discovery.SafeDialContext(&net.Dialer{
		Timeout:   grpcDialTimeout,
		KeepAlive: grpcDialKeepAlive,
	})

	client := &GRPCClient{
		target:   discovery.SafeURL(cfg.Target),
		dialAddr: dialAddr,
		auth:     authCopy,
		maxBody:  maxBody,
		mutual:   mutual,
		registry: cfg.Registry,
	}

	dialOpts := []grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			conn, derr := safeDial(ctx, "tcp", addr)
			if derr != nil {
				if errors.Is(derr, discovery.ErrBlockedAddress) {
					client.lastBlockedErr.Store(&derr)
				}
				return nil, derr
			}
			client.lastBlockedErr.Store(nil)
			return conn, nil
		}),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(int(maxBody))),
	}
	if authCopy.UserAgent != "" && !hasHeaderControlChars(authCopy.UserAgent) {
		dialOpts = append(dialOpts, grpc.WithUserAgent(authCopy.UserAgent))
	}

	// Use the passthrough resolver so gRPC delegates DNS resolution directly to
	// discovery.SafeDialContext, preventing DNS-rebinding TOCTOU windows.
	conn, err := grpc.NewClient("passthrough:///"+dialAddr, dialOpts...)
	if err != nil {
		return nil, fmt.Errorf("grpc client %s: %w", discovery.SafeURL(cfg.Target), err)
	}
	client.conn = conn
	return client, nil
}

// Close closes the underlying gRPC connection. Close is idempotent and safe
// for concurrent callers.
func (c *GRPCClient) Close() error {
	var closeErr error
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		if c.conn != nil {
			closeErr = c.conn.Close()
		}
	})
	return closeErr
}

func (c *GRPCClient) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// ResolveRegistry returns the cached protobuf descriptor registry, lazily
// fetching it via gRPC server reflection if one was not supplied in config.
func (c *GRPCClient) ResolveRegistry(ctx context.Context) (*protoregistry.Files, error) {
	if ctx == nil {
		return nil, errors.New("grpc resolve registry: nil context")
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	if c.registry != nil {
		reg := c.registry
		c.mu.Unlock()
		return reg, nil
	}
	c.mu.Unlock()

	c.reflectMu.Lock()
	defer c.reflectMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	if c.registry != nil {
		reg := c.registry
		c.mu.Unlock()
		return reg, nil
	}
	c.mu.Unlock()

	reqCtx, cancel := withRequestTimeout(ctx, c.auth.Timeout)
	defer cancel()

	mdCtx := c.withOutgoingMetadata(reqCtx, nil)
	reg, _, err := ReflectRegistry(mdCtx, c.conn)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	c.registry = reg
	c.mu.Unlock()
	return reg, nil
}

func (c *GRPCClient) cacheRegistry(reg *protoregistry.Files) {
	if reg == nil {
		return
	}
	c.mu.Lock()
	if !c.closed && c.registry == nil {
		c.registry = reg
	}
	c.mu.Unlock()
}

// Call invokes fullMethod ("pkg.Service/Method" or "/pkg.Service/Method") with
// an optional JSON request body and per-call metadata headers.
//
// Unary and server-streaming RPCs are supported (server-streaming responses are
// bounded to maxGRPCStreamMsgs messages and AuthConfig.MaxBodyBytes total JSON
// bytes). Client-streaming and bidirectional-streaming RPCs fail explicitly.
func (c *GRPCClient) Call(ctx context.Context, fullMethod string, jsonBody []byte, extraMeta []secrets.Header) CallOutcome {
	start := time.Now()
	out := CallOutcome{
		Protocol:    GRPC,
		Operation:   strings.TrimPrefix(strings.TrimSpace(fullMethod), "/"),
		URL:         c.target,
		ContentType: "application/grpc",
	}
	if ctx == nil {
		out.Duration = time.Since(start)
		out.ErrorKind = "invalid-arg"
		out.Err = errors.New("grpc call: nil context")
		return out
	}
	if c.isClosed() {
		out.Duration = time.Since(start)
		out.ErrorKind = classifyError(ErrClientClosed)
		out.Err = ErrClientClosed
		return out
	}

	service, method, err := normalizeGRPCMethod(fullMethod)
	if err != nil {
		out.Duration = time.Since(start)
		out.ErrorKind = "invalid-arg"
		out.Err = err
		return out
	}
	out.Operation = service + "/" + method

	reqCtx, cancel := withRequestTimeout(ctx, c.auth.Timeout)
	defer cancel()

	reg, err := c.ResolveRegistry(reqCtx)
	if err != nil {
		out.Duration = time.Since(start)
		c.applyGRPCError(&out, err)
		return out
	}

	md, err := lookupGRPCMethod(reg, service, method)
	if err != nil {
		out.Duration = time.Since(start)
		out.ErrorKind = "grpc-method-not-found"
		out.Err = err
		return out
	}

	if md.IsStreamingClient() {
		out.Duration = time.Since(start)
		out.ErrorKind = "grpc-unsupported-stream"
		out.Err = fmt.Errorf("grpc call %s: client-streaming and bidirectional-streaming RPCs are not supported", out.Operation)
		return out
	}

	rawJSON := bytes.TrimSpace(jsonBody)
	if len(rawJSON) == 0 {
		rawJSON = []byte("{}")
	}

	resolver := dynamicpb.NewTypes(reg)
	reqMsg := dynamicpb.NewMessage(md.Input())
	unmarshalOpts := protojson.UnmarshalOptions{Resolver: resolver}
	if err := unmarshalOpts.Unmarshal(rawJSON, reqMsg); err != nil {
		out.BytesOut = int64(len(rawJSON))
		out.Duration = time.Since(start)
		out.ErrorKind = "grpc-encode"
		out.Err = fmt.Errorf("grpc call %s: unmarshal JSON request: %s", out.Operation, scrubErrorText(err))
		return out
	}
	out.BytesOut = int64(proto.Size(reqMsg))

	mdCtx := c.withOutgoingMetadata(reqCtx, extraMeta)
	if md.IsStreamingServer() {
		return c.callServerStream(mdCtx, start, method, md, reqMsg, resolver, out)
	}
	return c.callUnary(mdCtx, start, md, reqMsg, resolver, out)
}

func (c *GRPCClient) callUnary(
	ctx context.Context,
	start time.Time,
	md protoreflect.MethodDescriptor,
	reqMsg *dynamicpb.Message,
	resolver *dynamicpb.Types,
	out CallOutcome,
) CallOutcome {
	respMsg := dynamicpb.NewMessage(md.Output())
	var (
		respMD      metadata.MD
		respTrailer metadata.MD
		p           peer.Peer
	)
	err := c.conn.Invoke(
		ctx,
		"/"+out.Operation,
		reqMsg,
		respMsg,
		grpc.Header(&respMD),
		grpc.Trailer(&respTrailer),
		grpc.Peer(&p),
	)
	out.Duration = time.Since(start)
	out.TTFB = out.Duration
	out.FramesSent = 1
	out.Headers = grpcMetadataToHeaders(respMD, respTrailer)
	if ct := out.Headers.Get("Content-Type"); ct != "" {
		out.ContentType = ct
	}
	c.applyPeerInfo(&out, &p)
	out.Backend = ResolveLBBackend(out.Headers, c.auth.LBHeaders, out.PeerAddr)

	if err != nil {
		c.applyGRPCError(&out, err)
		return out
	}

	marshalOpts := protojson.MarshalOptions{Resolver: resolver}
	body, merr := marshalOpts.Marshal(respMsg)
	if merr != nil {
		out.ErrorKind = "grpc-decode"
		out.Err = fmt.Errorf("grpc call %s: marshal JSON response: %s", out.Operation, scrubErrorText(merr))
		return out
	}
	if int64(len(body)) > c.maxBody {
		out.BytesIn = int64(len(body))
		out.ErrorKind = classifyError(ErrBodyTooLarge)
		out.Err = ErrBodyTooLarge
		return out
	}

	out.GRPCCode = codes.OK.String()
	out.StatusCode = http.StatusOK
	out.FramesRecv = 1
	out.BytesIn = int64(len(body))
	out.Body = body
	out.ResultJSON = json.RawMessage(body)
	return out
}

func (c *GRPCClient) callServerStream(
	ctx context.Context,
	start time.Time,
	method string,
	md protoreflect.MethodDescriptor,
	reqMsg *dynamicpb.Message,
	resolver *dynamicpb.Types,
	out CallOutcome,
) CallOutcome {
	// Child context guarantees the ClientStream is always released when we stop
	// early at maxGRPCStreamMsgs or hit a size/decode bound (R2/E2).
	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()

	var p peer.Peer
	streamDesc := &grpc.StreamDesc{
		StreamName:    method,
		ServerStreams: true,
		ClientStreams: false,
	}
	stream, err := c.conn.NewStream(streamCtx, streamDesc, "/"+out.Operation, grpc.Peer(&p))
	if err != nil {
		out.Duration = time.Since(start)
		c.applyPeerInfo(&out, &p)
		out.Backend = ResolveLBBackend(out.Headers, c.auth.LBHeaders, out.PeerAddr)
		c.applyGRPCError(&out, err)
		return out
	}

	if err := stream.SendMsg(reqMsg); err != nil {
		if errors.Is(err, io.EOF) {
			err = stream.RecvMsg(dynamicpb.NewMessage(md.Output()))
		}
		out.Duration = time.Since(start)
		out.Headers = grpcMetadataToHeaders(nil, stream.Trailer())
		c.applyStreamPeerInfo(&out, stream, &p)
		out.Backend = ResolveLBBackend(out.Headers, c.auth.LBHeaders, out.PeerAddr)
		c.applyGRPCError(&out, err)
		return out
	}
	out.FramesSent = 1
	_ = stream.CloseSend() // CloseSend always returns nil per gRPC ClientStream contract

	respMD, hdrErr := stream.Header()
	if hdrErr != nil {
		out.Duration = time.Since(start)
		out.Headers = grpcMetadataToHeaders(respMD, stream.Trailer())
		if ct := out.Headers.Get("Content-Type"); ct != "" {
			out.ContentType = ct
		}
		c.applyStreamPeerInfo(&out, stream, &p)
		out.Backend = ResolveLBBackend(out.Headers, c.auth.LBHeaders, out.PeerAddr)
		c.applyGRPCError(&out, hdrErr)
		return out
	}
	out.TTFB = time.Since(start)

	var (
		items             = make([]json.RawMessage, 0, 8)
		totalBytes  int64 = 2 // "[" + "]"
		streamErr   error
		streamEnded bool
	)
	marshalOpts := protojson.MarshalOptions{Resolver: resolver}

	for range maxGRPCStreamMsgs {
		respMsg := dynamicpb.NewMessage(md.Output())
		recvErr := stream.RecvMsg(respMsg)
		if errors.Is(recvErr, io.EOF) {
			streamEnded = true
			break
		}
		if recvErr != nil {
			streamEnded = true
			streamErr = recvErr
			break
		}
		if out.FramesRecv == 0 {
			out.TTFE = time.Since(start)
			if out.TTFB == 0 {
				out.TTFB = out.TTFE
			}
		}

		encoded, merr := marshalOpts.Marshal(respMsg)
		if merr != nil {
			streamErr = fmt.Errorf("grpc stream %s: marshal JSON message: %s", out.Operation, scrubErrorText(merr))
			break
		}
		added := int64(len(encoded))
		if len(items) > 0 {
			added++ // comma separator
		}
		if totalBytes+added > c.maxBody {
			streamErr = ErrBodyTooLarge
			break
		}
		totalBytes += added
		items = append(items, json.RawMessage(encoded))
		out.FramesRecv++
	}

	out.Duration = time.Since(start)

	var respTrailer metadata.MD
	if streamEnded {
		respTrailer = stream.Trailer()
	}
	out.Headers = grpcMetadataToHeaders(respMD, respTrailer)
	if ct := out.Headers.Get("Content-Type"); ct != "" {
		out.ContentType = ct
	}
	c.applyStreamPeerInfo(&out, stream, &p)
	out.Backend = ResolveLBBackend(out.Headers, c.auth.LBHeaders, out.PeerAddr)

	var buf bytes.Buffer
	buf.Grow(int(totalBytes))
	buf.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(item)
	}
	buf.WriteByte(']')
	body := buf.Bytes()
	out.Body = body
	out.ResultJSON = json.RawMessage(body)
	out.BytesIn = int64(len(body))

	if streamErr != nil {
		if errors.Is(streamErr, ErrBodyTooLarge) {
			out.ErrorKind = classifyError(ErrBodyTooLarge)
			out.Err = streamErr
			return out
		}
		c.applyGRPCError(&out, streamErr)
		return out
	}

	out.GRPCCode = codes.OK.String()
	out.StatusCode = http.StatusOK
	return out
}

func (c *GRPCClient) applyPeerInfo(out *CallOutcome, p *peer.Peer) {
	if p == nil {
		return
	}
	if p.Addr != nil {
		out.PeerAddr = p.Addr.String()
	}
	if p.AuthInfo != nil {
		switch info := p.AuthInfo.(type) {
		case credentials.TLSInfo:
			out.TLS = discovery.ExtractTLSInfo(info.State, c.mutual)
		case *credentials.TLSInfo:
			if info != nil {
				out.TLS = discovery.ExtractTLSInfo(info.State, c.mutual)
			}
		}
	}
}

func (c *GRPCClient) applyStreamPeerInfo(out *CallOutcome, stream grpc.ClientStream, fallback *peer.Peer) {
	if stream != nil {
		if sp, ok := peer.FromContext(stream.Context()); ok && sp != nil {
			c.applyPeerInfo(out, sp)
			return
		}
	}
	c.applyPeerInfo(out, fallback)
}

func (c *GRPCClient) withOutgoingMetadata(ctx context.Context, extraMeta []secrets.Header) context.Context {
	md := buildGRPCOutgoingMetadata(ctx, c.auth, extraMeta)
	if md.Len() == 0 {
		return ctx
	}
	return metadata.NewOutgoingContext(ctx, md)
}

func buildGRPCOutgoingMetadata(ctx context.Context, auth AuthConfig, extraMeta []secrets.Header) metadata.MD {
	var md metadata.MD
	if existing, ok := metadata.FromOutgoingContext(ctx); ok && existing.Len() > 0 {
		md = existing.Copy()
	} else {
		md = metadata.MD{}
	}

	authSet := len(md.Get("authorization")) > 0
	applyList := func(list []secrets.Header) {
		for _, h := range list {
			key := strings.ToLower(strings.TrimSpace(h.Key))
			if !isValidGRPCMetaKey(key) {
				continue
			}
			val := h.Value.Reveal()
			if val == "" || hasHeaderControlChars(val) {
				continue
			}
			md.Set(key, val)
			if key == "authorization" {
				authSet = true
			}
		}
	}

	applyList(auth.Headers)
	applyList(extraMeta)

	if !authSet && !auth.Bearer.IsZero() {
		tok := auth.Bearer.Reveal()
		if tok != "" && !hasHeaderControlChars(tok) {
			md.Set("authorization", "Bearer "+tok)
		}
	}
	return md
}

func isValidGRPCMetaKey(key string) bool {
	if key == "" || key == "host" || strings.HasPrefix(key, ":") || hasHeaderControlChars(key) {
		return false
	}
	for i := 0; i < len(key); i++ {
		ch := key[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.' {
			continue
		}
		return false
	}
	return true
}

func grpcMetadataToHeaders(headerMD, trailerMD metadata.MD) http.Header {
	hdr := make(http.Header)
	appendMD := func(md metadata.MD) {
		for k, vals := range md {
			if k == "" || strings.HasPrefix(k, ":") || hasHeaderControlChars(k) {
				continue
			}
			for _, v := range vals {
				if hasHeaderControlChars(v) {
					continue
				}
				hdr.Add(k, v)
			}
		}
	}
	appendMD(headerMD)
	appendMD(trailerMD)
	return hdr
}

func normalizeGRPCMethod(fullMethod string) (service, method string, err error) {
	trimmed := strings.TrimSpace(fullMethod)
	trimmed = strings.TrimPrefix(trimmed, "/")
	if trimmed == "" || hasHeaderControlChars(trimmed) || strings.ContainsAny(trimmed, " \t") {
		return "", "", fmt.Errorf("grpc call: invalid method %q (want pkg.Service/Method)", fullMethod)
	}
	svc, meth, ok := strings.Cut(trimmed, "/")
	if !ok || svc == "" || meth == "" || strings.Contains(meth, "/") {
		return "", "", fmt.Errorf("grpc call: invalid method %q (want pkg.Service/Method)", fullMethod)
	}
	return svc, meth, nil
}

func lookupGRPCMethod(reg *protoregistry.Files, service, method string) (protoreflect.MethodDescriptor, error) {
	desc, err := reg.FindDescriptorByName(protoreflect.FullName(service))
	if err != nil {
		return nil, fmt.Errorf("grpc service %q not found in descriptor registry: %w", service, err)
	}
	sd, ok := desc.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil, fmt.Errorf("grpc descriptor %q is not a service", service)
	}
	md := sd.Methods().ByName(protoreflect.Name(method))
	if md == nil {
		return nil, fmt.Errorf("grpc method %s/%s not found in service descriptor", service, method)
	}
	return md, nil
}

func grpcCodeToHTTPStatus(code codes.Code) int {
	switch code {
	case codes.OK:
		return http.StatusOK
	case codes.InvalidArgument:
		return http.StatusBadRequest
	case codes.Unauthenticated:
		return http.StatusUnauthorized
	case codes.PermissionDenied:
		return http.StatusForbidden
	case codes.NotFound:
		return http.StatusNotFound
	case codes.AlreadyExists:
		return http.StatusConflict
	case codes.ResourceExhausted:
		return http.StatusTooManyRequests
	case codes.FailedPrecondition:
		return http.StatusPreconditionFailed
	case codes.Unimplemented:
		return http.StatusNotImplemented
	case codes.Unavailable:
		return http.StatusServiceUnavailable
	case codes.DeadlineExceeded:
		return http.StatusGatewayTimeout
	default:
		return http.StatusInternalServerError
	}
}

func scrubErrorText(err error) string {
	if err == nil {
		return ""
	}
	return scrubStatusMessage(err.Error())
}

func scrubStatusMessage(msg string) string {
	clean := strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimSpace(msg))
	if clean == "" {
		return ""
	}
	return discovery.Clip(secrets.ScrubText(clean), maxErrorSnippet)
}

func (c *GRPCClient) applyGRPCError(out *CallOutcome, err error) {
	if err == nil {
		return
	}
	st, ok := status.FromError(err)
	if ok {
		code := st.Code()
		out.GRPCCode = code.String()
		out.StatusCode = grpcCodeToHTTPStatus(code)
		sanitized := status.Error(code, scrubStatusMessage(st.Message()))

		var blockedErr error
		if errors.Is(err, discovery.ErrBlockedAddress) {
			blockedErr = discovery.ErrBlockedAddress
		} else if code == codes.Unavailable &&
			strings.Contains(st.Message(), discovery.ErrBlockedAddress.Error()) {
			if blockedPtr := c.lastBlockedErr.Load(); blockedPtr != nil && *blockedPtr != nil {
				blockedErr = *blockedPtr
			}
		}

		switch {
		case blockedErr != nil:
			out.ErrorKind = "blocked-address"
			sanitized = errors.Join(sanitized, blockedErr)
		case errors.Is(err, ErrBodyTooLarge):
			out.ErrorKind = "body-too-large"
			sanitized = errors.Join(sanitized, ErrBodyTooLarge)
		case errors.Is(err, ErrClientClosed):
			out.ErrorKind = "closed"
			sanitized = errors.Join(sanitized, ErrClientClosed)
		default:
			out.ErrorKind = "grpc-" + strings.ToLower(code.String())
		}
		out.Err = sanitized
		return
	}

	out.GRPCCode = codes.Unknown.String()
	out.StatusCode = grpcCodeToHTTPStatus(codes.Unknown)
	out.ErrorKind = classifyError(err)
	if errors.Is(err, ErrClientClosed) || errors.Is(err, ErrBodyTooLarge) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, discovery.ErrBlockedAddress) {
		out.Err = err
	} else {
		out.Err = errors.New(scrubErrorText(err))
	}
}
