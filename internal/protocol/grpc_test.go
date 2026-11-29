package protocol_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/reflection/grpc_reflection_v1alpha"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

type reflectionMode int

const (
	reflectionBoth reflectionMode = iota
	reflectionV1AlphaOnly
	reflectionNone
)

// multiDescriptorResolver resolves custom dynamic descriptors first and falls
// back to protoregistry.GlobalFiles (for grpc.health.v1, etc.) without mutating
// process-global state.
type multiDescriptorResolver struct {
	primary *protoregistry.Files
}

func (r multiDescriptorResolver) FindFileByPath(path string) (protoreflect.FileDescriptor, error) {
	if fd, err := r.primary.FindFileByPath(path); err == nil {
		return fd, nil
	}
	return protoregistry.GlobalFiles.FindFileByPath(path)
}

func (r multiDescriptorResolver) FindDescriptorByName(name protoreflect.FullName) (protoreflect.Descriptor, error) {
	if d, err := r.primary.FindDescriptorByName(name); err == nil {
		return d, nil
	}
	return protoregistry.GlobalFiles.FindDescriptorByName(name)
}

// buildCatalogRegistry builds a two-file dynamic protobuf schema in pure Go:
//   - demo/common.proto: message Meta { string tag = 1; }
//   - demo/catalog.proto (imports demo/common.proto): service Catalog with
//     GetItem (unary), Echo (unary), DeleteItem (unary mutating),
//     StreamItems (server-streaming), and UploadItems (client-streaming).
func buildCatalogRegistry(t *testing.T) *protoregistry.Files {
	t.Helper()

	commonFile := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("demo/common.proto"),
		Package: proto.String("demo"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Meta"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("tag"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("tag"),
					},
				},
			},
		},
	}

	catalogFile := &descriptorpb.FileDescriptorProto{
		Name:       proto.String("demo/catalog.proto"),
		Package:    proto.String("demo"),
		Syntax:     proto.String("proto3"),
		Dependency: []string{"demo/common.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("ItemRequest"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("id"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("id"),
					},
					{
						Name:     proto.String("count"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
						JsonName: proto.String("count"),
					},
					{
						Name:     proto.String("fail_code"),
						Number:   proto.Int32(3),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("failCode"),
					},
					{
						Name:     proto.String("payload_size"),
						Number:   proto.Int32(4),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
						JsonName: proto.String("payloadSize"),
					},
				},
			},
			{
				Name: proto.String("ItemResponse"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("id"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("id"),
					},
					{
						Name:     proto.String("value"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("value"),
					},
					{
						Name:     proto.String("auth_header"),
						Number:   proto.Int32(3),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("authHeader"),
					},
					{
						Name:     proto.String("custom_header"),
						Number:   proto.Int32(4),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("customHeader"),
					},
					{
						Name:     proto.String("meta"),
						Number:   proto.Int32(5),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".demo.Meta"),
						JsonName: proto.String("meta"),
					},
				},
			},
		},
		Service: []*descriptorpb.ServiceDescriptorProto{
			{
				Name: proto.String("Catalog"),
				Method: []*descriptorpb.MethodDescriptorProto{
					{
						Name:       proto.String("GetItem"),
						InputType:  proto.String(".demo.ItemRequest"),
						OutputType: proto.String(".demo.ItemResponse"),
					},
					{
						Name:       proto.String("Echo"),
						InputType:  proto.String(".demo.ItemRequest"),
						OutputType: proto.String(".demo.ItemResponse"),
					},
					{
						Name:       proto.String("DeleteItem"),
						InputType:  proto.String(".demo.ItemRequest"),
						OutputType: proto.String(".demo.ItemResponse"),
					},
					{
						Name:            proto.String("StreamItems"),
						InputType:       proto.String(".demo.ItemRequest"),
						OutputType:      proto.String(".demo.ItemResponse"),
						ServerStreaming: proto.Bool(true),
					},
					{
						Name:            proto.String("UploadItems"),
						InputType:       proto.String(".demo.ItemRequest"),
						OutputType:      proto.String(".demo.ItemResponse"),
						ClientStreaming: proto.Bool(true),
					},
				},
			},
		},
	}

	files, err := protodesc.NewFiles(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{commonFile, catalogFile},
	})
	if err != nil {
		t.Fatalf("protodesc.NewFiles: %v", err)
	}
	return files
}

type testGRPCServerOpts struct {
	reflMode reflectionMode
	tlsCfg   *tls.Config
	backend  string
}

type catalogServerIface interface{}
type catalogServerImpl struct{}

func startTestGRPCServer(t *testing.T, opts testGRPCServerOpts) (addr string, reg *protoregistry.Files) {
	t.Helper()

	if opts.backend == "" {
		opts.backend = "grpc-edge-9"
	}
	reg = buildCatalogRegistry(t)

	reqDesc := mustMessageDesc(t, reg, "demo.ItemRequest")
	respDesc := mustMessageDesc(t, reg, "demo.ItemResponse")
	metaDesc := mustMessageDesc(t, reg, "demo.Meta")

	buildResp := func(ctx context.Context, id, value, tag string) *dynamicpb.Message {
		inMD, _ := metadata.FromIncomingContext(ctx)
		authVal := firstMD(inMD, "authorization")
		customVal := firstMD(inMD, "x-client-key")

		metaMsg := dynamicpb.NewMessage(metaDesc)
		metaMsg.Set(metaDesc.Fields().ByName("tag"), protoreflect.ValueOfString(tag))

		resp := dynamicpb.NewMessage(respDesc)
		resp.Set(respDesc.Fields().ByName("id"), protoreflect.ValueOfString(id))
		resp.Set(respDesc.Fields().ByName("value"), protoreflect.ValueOfString(value))
		resp.Set(respDesc.Fields().ByName("auth_header"), protoreflect.ValueOfString(authVal))
		resp.Set(respDesc.Fields().ByName("custom_header"), protoreflect.ValueOfString(customVal))
		resp.Set(respDesc.Fields().ByName("meta"), protoreflect.ValueOfMessage(metaMsg))
		return resp
	}

	unaryHandler := func(op string) func(any, context.Context, func(any) error, grpc.UnaryServerInterceptor) (any, error) {
		return func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
			req := dynamicpb.NewMessage(reqDesc)
			if err := dec(req); err != nil {
				return nil, err
			}
			_ = grpc.SetHeader(ctx, metadata.Pairs("x-served-by", opts.backend))
			_ = grpc.SetTrailer(ctx, metadata.Pairs("x-grpc-trailer", "ok"))

			failCode := req.Get(reqDesc.Fields().ByName("fail_code")).String()
			if failCode != "" {
				return nil, statusForName(failCode)
			}

			id := req.Get(reqDesc.Fields().ByName("id")).String()
			val := op + ":" + id
			if padSize := int(req.Get(reqDesc.Fields().ByName("payload_size")).Int()); padSize > 0 {
				val = strings.Repeat("x", padSize)
			}
			return buildResp(ctx, id, val, "catalog-v1"), nil
		}
	}

	streamItemsHandler := func(_ any, stream grpc.ServerStream) error {
		req := dynamicpb.NewMessage(reqDesc)
		if err := stream.RecvMsg(req); err != nil {
			return err
		}
		_ = stream.SendHeader(metadata.Pairs("x-served-by", opts.backend))

		failCode := req.Get(reqDesc.Fields().ByName("fail_code")).String()
		if failCode != "" {
			return statusForName(failCode)
		}

		count := int(req.Get(reqDesc.Fields().ByName("count")).Int())
		if count <= 0 {
			count = 3
		}
		padSize := int(req.Get(reqDesc.Fields().ByName("payload_size")).Int())
		id := req.Get(reqDesc.Fields().ByName("id")).String()
		for i := range count {
			val := fmt.Sprintf("item-%d", i)
			if padSize > 0 {
				val = strings.Repeat("x", padSize)
			}
			msg := buildResp(stream.Context(), fmt.Sprintf("%s-%d", id, i), val, "stream")
			if err := stream.SendMsg(msg); err != nil {
				return err
			}
		}
		return nil
	}

	uploadItemsHandler := func(_ any, stream grpc.ServerStream) error {
		for {
			req := dynamicpb.NewMessage(reqDesc)
			err := stream.RecvMsg(req)
			if errors.Is(err, io.EOF) {
				return stream.SendMsg(buildResp(stream.Context(), "upload", "done", "upload"))
			}
			if err != nil {
				return err
			}
		}
	}

	catalogDesc := grpc.ServiceDesc{
		ServiceName: "demo.Catalog",
		HandlerType: (*catalogServerIface)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "GetItem", Handler: unaryHandler("get")},
			{MethodName: "Echo", Handler: unaryHandler("echo")},
			{MethodName: "DeleteItem", Handler: unaryHandler("delete")},
		},
		Streams: []grpc.StreamDesc{
			{StreamName: "StreamItems", Handler: streamItemsHandler, ServerStreams: true},
			{StreamName: "UploadItems", Handler: uploadItemsHandler, ClientStreams: true},
		},
		Metadata: "demo/catalog.proto",
	}

	var srvOpts []grpc.ServerOption
	if opts.tlsCfg != nil {
		srvOpts = append(srvOpts, grpc.Creds(credentials.NewTLS(opts.tlsCfg)))
	}
	srv := grpc.NewServer(srvOpts...)

	hs := health.NewServer()
	hs.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	hs.SetServingStatus("demo.Catalog", grpc_health_v1.HealthCheckResponse_SERVING)
	grpc_health_v1.RegisterHealthServer(srv, hs)
	srv.RegisterService(&catalogDesc, &catalogServerImpl{})

	resolver := multiDescriptorResolver{primary: reg}
	reflOpts := reflection.ServerOptions{
		Services:           srv,
		DescriptorResolver: resolver,
	}
	switch opts.reflMode {
	case reflectionBoth:
		grpc_reflection_v1.RegisterServerReflectionServer(srv, reflection.NewServerV1(reflOpts))
		grpc_reflection_v1alpha.RegisterServerReflectionServer(srv, reflection.NewServer(reflOpts))
	case reflectionV1AlphaOnly:
		grpc_reflection_v1alpha.RegisterServerReflectionServer(srv, reflection.NewServer(reflOpts))
	case reflectionNone:
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		_ = srv.Serve(ln)
	})
	t.Cleanup(func() {
		srv.Stop()
		wg.Wait()
	})
	return ln.Addr().String(), reg
}

func mustMessageDesc(t *testing.T, reg *protoregistry.Files, name protoreflect.FullName) protoreflect.MessageDescriptor {
	t.Helper()
	d, err := reg.FindDescriptorByName(name)
	if err != nil {
		t.Fatalf("FindDescriptorByName(%q): %v", name, err)
	}
	md, ok := d.(protoreflect.MessageDescriptor)
	if !ok {
		t.Fatalf("descriptor %q is not a MessageDescriptor", name)
	}
	return md
}

func firstMD(md metadata.MD, key string) string {
	vals := md.Get(key)
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

func statusForName(name string) error {
	if msg, ok := strings.CutPrefix(name, "UnauthenticatedDetail:"); ok {
		return status.Error(codes.Unauthenticated, msg)
	}
	switch name {
	case "InvalidArgument":
		return status.Error(codes.InvalidArgument, "bad arg")
	case "Unauthenticated":
		return status.Error(codes.Unauthenticated, "missing auth")
	case "PermissionDenied":
		return status.Error(codes.PermissionDenied, "forbidden")
	case "NotFound":
		return status.Error(codes.NotFound, "missing item")
	case "AlreadyExists":
		return status.Error(codes.AlreadyExists, "duplicate")
	case "FailedPrecondition":
		return status.Error(codes.FailedPrecondition, "precondition")
	case "ResourceExhausted":
		return status.Error(codes.ResourceExhausted, "rate limited")
	case "Unimplemented":
		return status.Error(codes.Unimplemented, "not implemented")
	case "Unavailable":
		return status.Error(codes.Unavailable, "backend overloaded")
	case "DeadlineExceeded":
		return status.Error(codes.DeadlineExceeded, "timed out")
	default:
		return status.Error(codes.Internal, "internal failure")
	}
}

func methodNames(specs []protocol.GRPCMethodSpec) []string {
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.FullMethod)
	}
	return out
}

func TestGRPC_ReflectionDiscoveryAndFilter(t *testing.T) {
	t.Parallel()

	addr, _ := startTestGRPCServer(t, testGRPCServerOpts{reflMode: reflectionBoth})
	client, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
		Target:    "grpc://" + addr,
		Plaintext: true,
		Auth:      protocol.AuthConfig{Timeout: 3 * time.Second},
	})
	if err != nil {
		t.Fatalf("NewGRPCClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	wlRO, err := protocol.DiscoverGRPCWorkload(t.Context(), client, false)
	if err != nil {
		t.Fatalf("DiscoverGRPCWorkload(allowWrites=false): %v", err)
	}

	wantServices := []string{"demo.Catalog", "grpc.health.v1.Health"}
	if !slices.Equal(wlRO.Services, wantServices) {
		t.Fatalf("Services = %v, want %v (reflection services must be excluded)", wlRO.Services, wantServices)
	}
	if wlRO.Registry == nil {
		t.Fatal("Workload Registry is nil")
	}
	// Verify transitive dependency demo/common.proto was resolved.
	if _, err := wlRO.Registry.FindFileByPath("demo/common.proto"); err != nil {
		t.Fatalf("transitive dependency demo/common.proto missing from registry: %v", err)
	}

	keptRO := methodNames(wlRO.Kept)
	for _, want := range []string{"demo.Catalog/Echo", "demo.Catalog/GetItem", "grpc.health.v1.Health/Check"} {
		if !slices.Contains(keptRO, want) {
			t.Errorf("allowWrites=false Kept = %v, missing %q", keptRO, want)
		}
	}
	if slices.Contains(keptRO, "demo.Catalog/DeleteItem") {
		t.Errorf("allowWrites=false must NOT include mutating method DeleteItem; Kept = %v", keptRO)
	}

	skippedRO := methodNames(wlRO.Skipped)
	for _, wantSkip := range []string{
		"demo.Catalog/DeleteItem",
		"demo.Catalog/StreamItems",
		"demo.Catalog/UploadItems",
		"grpc.health.v1.Health/Watch",
	} {
		if !slices.Contains(skippedRO, wantSkip) {
			t.Errorf("allowWrites=false Skipped = %v, missing %q", skippedRO, wantSkip)
		}
	}

	// allowWrites == true includes mutating unary methods, still skips streaming.
	wlRW, err := protocol.DiscoverGRPCWorkload(t.Context(), client, true)
	if err != nil {
		t.Fatalf("DiscoverGRPCWorkload(allowWrites=true): %v", err)
	}
	keptRW := methodNames(wlRW.Kept)
	if !slices.Contains(keptRW, "demo.Catalog/DeleteItem") {
		t.Errorf("allowWrites=true Kept = %v, want DeleteItem included", keptRW)
	}
	for _, streamMethod := range []string{"demo.Catalog/StreamItems", "demo.Catalog/UploadItems", "grpc.health.v1.Health/Watch"} {
		if slices.Contains(keptRW, streamMethod) {
			t.Errorf("allowWrites=true must still skip streaming method %q; Kept = %v", streamMethod, keptRW)
		}
	}
}

func TestGRPC_ReflectionV1AlphaFallback(t *testing.T) {
	t.Parallel()

	addr, _ := startTestGRPCServer(t, testGRPCServerOpts{reflMode: reflectionV1AlphaOnly})
	client, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
		Target:    "grpc://" + addr,
		Plaintext: true,
		Auth:      protocol.AuthConfig{Timeout: 3 * time.Second},
	})
	if err != nil {
		t.Fatalf("NewGRPCClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	wl, err := protocol.DiscoverGRPCWorkload(t.Context(), client, false)
	if err != nil {
		t.Fatalf("DiscoverGRPCWorkload on v1alpha-only server failed: %v", err)
	}
	if !slices.Contains(wl.Services, "demo.Catalog") {
		t.Fatalf("v1alpha discovery Services = %v, missing demo.Catalog", wl.Services)
	}

	out := client.Call(t.Context(), "demo.Catalog/GetItem", []byte(`{"id":"alpha-7"}`), nil)
	if out.Err != nil {
		t.Fatalf("Call after v1alpha reflection failed: %v", out.Err)
	}
	if out.GRPCCode != "OK" || out.StatusCode != http.StatusOK {
		t.Errorf("outcome code/status = (%q, %d), want (OK, 200)", out.GRPCCode, out.StatusCode)
	}
}

func TestGRPC_UnaryMetadataAndHealth(t *testing.T) {
	t.Parallel()

	addr, _ := startTestGRPCServer(t, testGRPCServerOpts{
		reflMode: reflectionBoth,
		backend:  "grpc-canary-4",
	})

	client, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
		Target:    "grpc://" + addr,
		Plaintext: true,
		Auth: protocol.AuthConfig{
			Bearer: secrets.New("dummy-grpc-bearer-token"),
			Headers: []secrets.Header{
				{Key: "X-Client-Key", Value: secrets.New("dummy-client-header-val")},
				{Key: "Host", Value: secrets.New("spoofed.example")},
				{Key: ":authority", Value: secrets.New("spoofed.example")},
				{Key: "x-bad\r\nkey", Value: secrets.New("ignored")},
			},
			LBHeaders: []string{"X-Served-By"},
			Timeout:   3 * time.Second,
			UserAgent: "lemmings-grpc-test/2.1.0",
		},
	})
	if err != nil {
		t.Fatalf("NewGRPCClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	// Leading slash normalization + Auth.Bearer + Auth.Headers + response metadata -> Backend.
	out := client.Call(t.Context(), "/demo.Catalog/GetItem", []byte(`{"id":"item-42"}`), nil)
	if out.Err != nil {
		t.Fatalf("Call(GetItem) error: %v", out.Err)
	}
	if out.Protocol != protocol.GRPC {
		t.Errorf("Protocol = %q, want %q", out.Protocol, protocol.GRPC)
	}
	if out.Operation != "demo.Catalog/GetItem" {
		t.Errorf("Operation = %q, want demo.Catalog/GetItem", out.Operation)
	}
	if out.GRPCCode != "OK" || out.StatusCode != http.StatusOK {
		t.Errorf("GRPCCode/StatusCode = (%q, %d), want (OK, 200)", out.GRPCCode, out.StatusCode)
	}
	if out.Backend != "grpc-canary-4" {
		t.Errorf("Backend = %q, want grpc-canary-4", out.Backend)
	}
	if out.Headers.Get("X-Served-By") != "grpc-canary-4" {
		t.Errorf("Headers X-Served-By = %q, want grpc-canary-4", out.Headers.Get("X-Served-By"))
	}
	if out.Headers.Get("X-Grpc-Trailer") != "ok" {
		t.Errorf("Headers X-Grpc-Trailer = %q, want ok", out.Headers.Get("X-Grpc-Trailer"))
	}
	if out.PeerAddr == "" {
		t.Error("PeerAddr should be non-empty")
	}

	var decoded struct {
		ID           string `json:"id"`
		Value        string `json:"value"`
		AuthHeader   string `json:"authHeader"`
		CustomHeader string `json:"customHeader"`
		Meta         struct {
			Tag string `json:"tag"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(out.ResultJSON, &decoded); err != nil {
		t.Fatalf("unmarshal ResultJSON %q: %v", string(out.ResultJSON), err)
	}
	if decoded.ID != "item-42" || decoded.Value != "get:item-42" || decoded.Meta.Tag != "catalog-v1" {
		t.Errorf("decoded response = %+v, unexpected fields", decoded)
	}
	if decoded.AuthHeader != "Bearer dummy-grpc-bearer-token" {
		t.Errorf("server saw authHeader = %q, want Bearer token", decoded.AuthHeader)
	}
	if decoded.CustomHeader != "dummy-client-header-val" {
		t.Errorf("server saw customHeader = %q, want dummy-client-header-val", decoded.CustomHeader)
	}

	// extraMeta overrides per-call header cleanly.
	outOverride := client.Call(t.Context(), "demo.Catalog/Echo", []byte(`{"id":"override"}`), []secrets.Header{
		{Key: "X-Client-Key", Value: secrets.New("dummy-override-val")},
	})
	if outOverride.Err != nil {
		t.Fatalf("Call(Echo override) error: %v", outOverride.Err)
	}
	if err := json.Unmarshal(outOverride.ResultJSON, &decoded); err != nil {
		t.Fatalf("unmarshal override ResultJSON: %v", err)
	}
	if decoded.CustomHeader != "dummy-override-val" {
		t.Errorf("extraMeta override customHeader = %q, want dummy-override-val", decoded.CustomHeader)
	}

	// Empty jsonBody defaults to "{}" on grpc.health.v1.Health/Check.
	healthOut := client.Call(t.Context(), "grpc.health.v1.Health/Check", nil, nil)
	if healthOut.Err != nil {
		t.Fatalf("Call(Health/Check) error: %v", healthOut.Err)
	}
	if !strings.Contains(string(healthOut.Body), `"SERVING"`) {
		t.Errorf("Health/Check Body = %s, want SERVING status", string(healthOut.Body))
	}
}

func TestGRPC_ServerStreamingAndUnsupported(t *testing.T) {
	t.Parallel()

	addr, _ := startTestGRPCServer(t, testGRPCServerOpts{reflMode: reflectionBoth})
	client, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
		Target:    "grpc://" + addr,
		Plaintext: true,
		Auth:      protocol.AuthConfig{Timeout: 3 * time.Second},
	})
	if err != nil {
		t.Fatalf("NewGRPCClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	t.Run("normal server-streaming RPC returns JSON array", func(t *testing.T) {
		out := client.Call(t.Context(), "demo.Catalog/StreamItems", []byte(`{"id":"s","count":5}`), nil)
		if out.Err != nil {
			t.Fatalf("StreamItems failed: %v", out.Err)
		}
		if out.GRPCCode != "OK" || out.StatusCode != http.StatusOK {
			t.Errorf("GRPCCode/StatusCode = (%q, %d), want (OK, 200)", out.GRPCCode, out.StatusCode)
		}
		if out.FramesRecv != 5 {
			t.Errorf("FramesRecv = %d, want 5", out.FramesRecv)
		}
		if out.Backend != "grpc-edge-9" {
			t.Errorf("Backend = %q, want grpc-edge-9", out.Backend)
		}
		var items []map[string]any
		if err := json.Unmarshal(out.ResultJSON, &items); err != nil {
			t.Fatalf("unmarshal stream JSON array: %v", err)
		}
		if len(items) != 5 {
			t.Fatalf("len(items) = %d, want 5", len(items))
		}
	})

	t.Run("server-streaming caps at 64 messages without leaking", func(t *testing.T) {
		out := client.Call(t.Context(), "demo.Catalog/StreamItems", []byte(`{"id":"cap","count":100}`), nil)
		if out.Err != nil {
			t.Fatalf("StreamItems(100) failed: %v", out.Err)
		}
		if out.FramesRecv != 64 {
			t.Errorf("FramesRecv = %d, want 64", out.FramesRecv)
		}
		var items []json.RawMessage
		if err := json.Unmarshal(out.ResultJSON, &items); err != nil {
			t.Fatalf("unmarshal capped stream array: %v", err)
		}
		if len(items) != 64 {
			t.Fatalf("len(items) = %d, want 64", len(items))
		}
	})

	t.Run("server-streaming enforces MaxBodyBytes", func(t *testing.T) {
		smallClient, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
			Target:    "grpc://" + addr,
			Plaintext: true,
			Auth: protocol.AuthConfig{
				MaxBodyBytes: 256,
				Timeout:      3 * time.Second,
			},
		})
		if err != nil {
			t.Fatalf("NewGRPCClient(small): %v", err)
		}
		t.Cleanup(func() { _ = smallClient.Close() })

		out := smallClient.Call(t.Context(), "demo.Catalog/StreamItems", []byte(`{"id":"big","count":5,"payloadSize":128}`), nil)
		if !errors.Is(out.Err, protocol.ErrBodyTooLarge) {
			t.Fatalf("StreamItems oversized error = %v, want ErrBodyTooLarge", out.Err)
		}
		if out.ErrorKind != "body-too-large" {
			t.Errorf("ErrorKind = %q, want body-too-large", out.ErrorKind)
		}

		// Unary response exceeding gRPC MaxCallRecvMsgSize is rejected on the wire.
		unaryBig := smallClient.Call(t.Context(), "demo.Catalog/GetItem", []byte(`{"id":"big-u","payloadSize":512}`), nil)
		if unaryBig.Err == nil || unaryBig.GRPCCode != "ResourceExhausted" {
			t.Fatalf("GetItem oversized = (err=%v, code=%q), want ResourceExhausted", unaryBig.Err, unaryBig.GRPCCode)
		}
	})

	t.Run("client-streaming RPC returns explicit unsupported error", func(t *testing.T) {
		out := client.Call(t.Context(), "demo.Catalog/UploadItems", []byte(`{}`), nil)
		if out.Err == nil {
			t.Fatal("UploadItems unexpectedly succeeded")
		}
		if out.ErrorKind != "grpc-unsupported-stream" {
			t.Errorf("ErrorKind = %q, want grpc-unsupported-stream", out.ErrorKind)
		}
	})
}

func TestGRPC_ErrorCodeMapping(t *testing.T) {
	t.Parallel()

	addr, reg := startTestGRPCServer(t, testGRPCServerOpts{reflMode: reflectionBoth})
	client, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
		Target:    "grpc://" + addr,
		Plaintext: true,
		Registry:  reg,
		Auth:      protocol.AuthConfig{Timeout: 3 * time.Second},
	})
	if err != nil {
		t.Fatalf("NewGRPCClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	tests := []struct {
		code       string
		wantStatus int
		wantKind   string
	}{
		{"InvalidArgument", http.StatusBadRequest, "grpc-invalidargument"},
		{"Unauthenticated", http.StatusUnauthorized, "grpc-unauthenticated"},
		{"PermissionDenied", http.StatusForbidden, "grpc-permissiondenied"},
		{"NotFound", http.StatusNotFound, "grpc-notfound"},
		{"AlreadyExists", http.StatusConflict, "grpc-alreadyexists"},
		{"FailedPrecondition", http.StatusPreconditionFailed, "grpc-failedprecondition"},
		{"ResourceExhausted", http.StatusTooManyRequests, "grpc-resourceexhausted"},
		{"Unimplemented", http.StatusNotImplemented, "grpc-unimplemented"},
		{"Unavailable", http.StatusServiceUnavailable, "grpc-unavailable"},
		{"DeadlineExceeded", http.StatusGatewayTimeout, "grpc-deadlineexceeded"},
		{"Internal", http.StatusInternalServerError, "grpc-internal"},
	}

	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			payload := fmt.Sprintf(`{"failCode":%q}`, tt.code)
			out := client.Call(t.Context(), "demo.Catalog/GetItem", []byte(payload), nil)
			if out.Err == nil {
				t.Fatalf("Call(%s) unexpectedly succeeded", tt.code)
			}
			if out.GRPCCode != tt.code {
				t.Errorf("GRPCCode = %q, want %q", out.GRPCCode, tt.code)
			}
			if out.StatusCode != tt.wantStatus {
				t.Errorf("StatusCode = %d, want %d", out.StatusCode, tt.wantStatus)
			}
			if out.ErrorKind != tt.wantKind {
				t.Errorf("ErrorKind = %q, want %q", out.ErrorKind, tt.wantKind)
			}
		})
	}
}

func TestGRPC_PlaintextAndSecurityGuards(t *testing.T) {
	t.Parallel()

	addr, reg := startTestGRPCServer(t, testGRPCServerOpts{reflMode: reflectionBoth})

	t.Run("plaintext grpc:// fails closed when Plaintext is false", func(t *testing.T) {
		_, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
			Target:    "grpc://" + addr,
			Plaintext: false,
		})
		if !errors.Is(err, protocol.ErrGRPCPlaintextDisallowed) {
			t.Fatalf("NewGRPCClient(plaintext=false) error = %v, want ErrGRPCPlaintextDisallowed", err)
		}
	})

	t.Run("plaintext grpc:// works when Plaintext is true", func(t *testing.T) {
		c, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
			Target:    "grpc://" + addr,
			Plaintext: true,
			Registry:  reg,
			Auth:      protocol.AuthConfig{Timeout: 3 * time.Second},
		})
		if err != nil {
			t.Fatalf("NewGRPCClient(plaintext=true): %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })

		out := c.Call(t.Context(), "demo.Catalog/Echo", []byte(`{"id":"plain"}`), nil)
		if out.Err != nil {
			t.Fatalf("plaintext Call failed: %v", out.Err)
		}
		if out.TLS != nil {
			t.Errorf("plaintext Call TLS = %+v, want nil", out.TLS)
		}
	})

	t.Run("rejects unsupported schemes and embedded userinfo", func(t *testing.T) {
		badTargets := []string{
			"http://127.0.0.1:8080",
			"https://127.0.0.1:8443",
			"ws://127.0.0.1:8080/ws",
			"grpcs://" + "alice:" + "demo@" + "127.0.0.1:443",
			"grpcs://",
		}
		for _, target := range badTargets {
			if _, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{Target: target, Plaintext: true}); err == nil {
				t.Errorf("NewGRPCClient(%q) unexpectedly succeeded", target)
			}
		}
	})

	t.Run("blocks cloud metadata IP via SafeDialContext", func(t *testing.T) {
		c, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
			Target:    "grpc://169.254.169.254:80",
			Plaintext: true,
			Registry:  reg,
			Auth:      protocol.AuthConfig{Timeout: 2 * time.Second},
		})
		if err != nil {
			t.Fatalf("NewGRPCClient(IMDS): %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })

		out := c.Call(t.Context(), "demo.Catalog/Echo", []byte(`{"id":"ssrf"}`), nil)
		if out.Err == nil {
			t.Fatal("IMDS gRPC call unexpectedly succeeded")
		}
		if !errors.Is(out.Err, discovery.ErrBlockedAddress) {
			t.Errorf("IMDS error = %v, want ErrBlockedAddress", out.Err)
		}
		if out.ErrorKind != "blocked-address" {
			t.Errorf("IMDS ErrorKind = %q, want blocked-address", out.ErrorKind)
		}
	})
}

func TestGRPC_TLS13AndMTLS(t *testing.T) {
	t.Parallel()

	pki := newProtocolTestPKI(t, "grpc-mtls-server")
	srvTLSCfg := &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    pki.caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS13,
	}
	addr, _ := startTestGRPCServer(t, testGRPCServerOpts{
		reflMode: reflectionBoth,
		tlsCfg:   srvTLSCfg,
		backend:  "grpc-mtls-node",
	})

	mtlsCfg, err := discovery.BuildTLSConfig(discovery.TLSOptions{
		CAFile:     pki.caCertPath,
		CertFile:   pki.clientCertPath,
		KeyFile:    pki.clientKeyPath,
		MinVersion: discovery.TLSVersion13,
	})
	if err != nil {
		t.Fatalf("BuildTLSConfig(mTLS): %v", err)
	}
	caOnlyCfg, err := discovery.BuildTLSConfig(discovery.TLSOptions{
		CAFile:     pki.caCertPath,
		MinVersion: discovery.TLSVersion13,
	})
	if err != nil {
		t.Fatalf("BuildTLSConfig(CA-only): %v", err)
	}

	t.Run("valid mTLS succeeds and populates CallOutcome.TLS", func(t *testing.T) {
		c, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
			Target: "grpcs://" + addr,
			Auth: protocol.AuthConfig{
				TLSConfig: mtlsCfg.Clone(),
				Timeout:   3 * time.Second,
			},
		})
		if err != nil {
			t.Fatalf("NewGRPCClient(grpcs mTLS): %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })

		wl, err := protocol.DiscoverGRPCWorkload(t.Context(), c, false)
		if err != nil {
			t.Fatalf("DiscoverGRPCWorkload(grpcs mTLS): %v", err)
		}
		if !slices.Contains(wl.Services, "demo.Catalog") {
			t.Fatalf("Services = %v, missing demo.Catalog", wl.Services)
		}

		out := c.Call(t.Context(), "demo.Catalog/GetItem", []byte(`{"id":"secure-1"}`), nil)
		if out.Err != nil {
			t.Fatalf("Unary Call(grpcs mTLS) failed: %v", out.Err)
		}
		assertMTLS13Info(t, "grpc-unary", out.TLS, "grpc-mtls-server")
		if out.TLS.ALPN != "h2" {
			t.Errorf("grpc-unary TLS.ALPN = %q, want %q", out.TLS.ALPN, "h2")
		}
		if out.Backend != "grpc-mtls-node" {
			t.Errorf("Backend = %q, want grpc-mtls-node", out.Backend)
		}

		streamOut := c.Call(t.Context(), "demo.Catalog/StreamItems", []byte(`{"id":"sec-s","count":2}`), nil)
		if streamOut.Err != nil {
			t.Fatalf("Stream Call(grpcs mTLS) failed: %v", streamOut.Err)
		}
		assertMTLS13Info(t, "grpc-stream", streamOut.TLS, "grpc-mtls-server")
	})

	t.Run("missing client cert fails closed", func(t *testing.T) {
		c, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
			Target: "grpcs://" + addr,
			Auth: protocol.AuthConfig{
				TLSConfig: caOnlyCfg.Clone(),
				Timeout:   2 * time.Second,
			},
		})
		if err != nil {
			t.Fatalf("NewGRPCClient(ca-only): %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })

		out := c.Call(t.Context(), "demo.Catalog/GetItem", []byte(`{"id":"no-cert"}`), nil)
		if out.Err == nil {
			t.Fatal("gRPC mTLS call without client certificate unexpectedly succeeded")
		}
	})

	t.Run("untrusted CA fails closed", func(t *testing.T) {
		c, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
			Target: "grpcs://" + addr,
			Auth: protocol.AuthConfig{
				Timeout: 2 * time.Second,
			},
		})
		if err != nil {
			t.Fatalf("NewGRPCClient(untrusted): %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })

		out := c.Call(t.Context(), "demo.Catalog/GetItem", []byte(`{"id":"untrusted"}`), nil)
		if out.Err == nil {
			t.Fatal("gRPC call with untrusted CA unexpectedly succeeded")
		}
	})
}

func TestGRPC_ConcurrencyAndIdempotentClose(t *testing.T) {
	t.Parallel()

	addr, _ := startTestGRPCServer(t, testGRPCServerOpts{reflMode: reflectionBoth})
	c, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
		Target:    "grpc://" + addr,
		Plaintext: true,
		Auth:      protocol.AuthConfig{Timeout: 5 * time.Second},
	})
	if err != nil {
		t.Fatalf("NewGRPCClient: %v", err)
	}

	const workers = 16
	start := make(chan struct{})
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			<-start
			out := c.Call(t.Context(), "demo.Catalog/GetItem", fmt.Appendf(nil, `{"id":"w-%d"}`, i), nil)
			if out.Err != nil {
				errCh <- fmt.Errorf("worker %d: %w", i, out.Err)
			}
		})
	}
	close(start)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("concurrent call error: %v", err)
	}

	// Concurrent idempotent Close.
	var closeWG sync.WaitGroup
	for range 8 {
		closeWG.Go(func() {
			_ = c.Close()
		})
	}
	closeWG.Wait()

	if _, err := c.ResolveRegistry(t.Context()); !errors.Is(err, protocol.ErrClientClosed) {
		t.Errorf("ResolveRegistry after Close = %v, want ErrClientClosed", err)
	}
	out := c.Call(t.Context(), "demo.Catalog/GetItem", []byte(`{}`), nil)
	if !errors.Is(out.Err, protocol.ErrClientClosed) || out.ErrorKind != "closed" {
		t.Errorf("Call after Close = (err=%v, kind=%q), want (ErrClientClosed, closed)", out.Err, out.ErrorKind)
	}
}

type boundedReflectionServer struct {
	grpc_reflection_v1.UnimplementedServerReflectionServer
	mode     string // "cycle", "too-many-files", "too-many-services", "too-many-queued-deps", "too-many-requests"
	rpcCount atomic.Int64
}

func (s *boundedReflectionServer) ServerReflectionInfo(stream grpc_reflection_v1.ServerReflection_ServerReflectionInfoServer) error {
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		s.rpcCount.Add(1)
		switch r := req.MessageRequest.(type) {
		case *grpc_reflection_v1.ServerReflectionRequest_ListServices:
			var svcs []*grpc_reflection_v1.ServiceResponse
			switch s.mode {
			case "too-many-services":
				svcs = make([]*grpc_reflection_v1.ServiceResponse, 600)
				for i := range svcs {
					svcs[i] = &grpc_reflection_v1.ServiceResponse{Name: fmt.Sprintf("evil.Svc%04d", i)}
				}
			case "too-many-requests":
				svcs = make([]*grpc_reflection_v1.ServiceResponse, 300)
				for i := range svcs {
					svcs[i] = &grpc_reflection_v1.ServiceResponse{Name: fmt.Sprintf("evil.ReqSvc%04d", i)}
				}
			default:
				svcs = []*grpc_reflection_v1.ServiceResponse{{Name: "evil.Svc"}}
			}
			if err := stream.Send(&grpc_reflection_v1.ServerReflectionResponse{
				MessageResponse: &grpc_reflection_v1.ServerReflectionResponse_ListServicesResponse{
					ListServicesResponse: &grpc_reflection_v1.ListServiceResponse{
						Service: svcs,
					},
				},
			}); err != nil {
				return err
			}
		case *grpc_reflection_v1.ServerReflectionRequest_FileContainingSymbol:
			if s.mode == "too-many-requests" {
				// Return an empty descriptor list so file and queue counts stay 0 while
				// driving sequential reflection RPCs toward maxReflectionRequests.
				if err := stream.Send(&grpc_reflection_v1.ServerReflectionResponse{
					MessageResponse: &grpc_reflection_v1.ServerReflectionResponse_FileDescriptorResponse{
						FileDescriptorResponse: &grpc_reflection_v1.FileDescriptorResponse{},
					},
				}); err != nil {
					return err
				}
				continue
			}
			if s.mode == "too-many-files-direct" {
				rawList := make([][]byte, 129)
				for i := range rawList {
					fdp := &descriptorpb.FileDescriptorProto{
						Name:    proto.String(fmt.Sprintf("direct-%03d.proto", i)),
						Package: proto.String("evil"),
						Syntax:  proto.String("proto3"),
					}
					rawList[i], _ = proto.Marshal(fdp)
				}
				if err := stream.Send(&grpc_reflection_v1.ServerReflectionResponse{
					MessageResponse: &grpc_reflection_v1.ServerReflectionResponse_FileDescriptorResponse{
						FileDescriptorResponse: &grpc_reflection_v1.FileDescriptorResponse{
							FileDescriptorProto: rawList,
						},
					},
				}); err != nil {
					return err
				}
				continue
			}
			deps := []string{"f1.proto"}
			if s.mode == "too-many-queued-deps" {
				deps = make([]string, 200)
				for i := range deps {
					deps[i] = fmt.Sprintf("fake-missing-dep-%03d.proto", i)
				}
			}
			fdp := &descriptorpb.FileDescriptorProto{
				Name:       proto.String("f0.proto"),
				Package:    proto.String("evil"),
				Syntax:     proto.String("proto3"),
				Dependency: deps,
			}
			raw, _ := proto.Marshal(fdp)
			if err := stream.Send(&grpc_reflection_v1.ServerReflectionResponse{
				MessageResponse: &grpc_reflection_v1.ServerReflectionResponse_FileDescriptorResponse{
					FileDescriptorResponse: &grpc_reflection_v1.FileDescriptorResponse{
						FileDescriptorProto: [][]byte{raw},
					},
				},
			}); err != nil {
				return err
			}
		case *grpc_reflection_v1.ServerReflectionRequest_FileByFilename:
			name := r.FileByFilename
			var nextDep string
			if s.mode == "cycle" {
				if name == "f1.proto" {
					nextDep = "f0.proto"
				}
			} else {
				var idx int
				_, _ = fmt.Sscanf(name, "f%d.proto", &idx)
				nextDep = fmt.Sprintf("f%d.proto", idx+1)
			}
			fdp := &descriptorpb.FileDescriptorProto{
				Name:    proto.String(name),
				Package: proto.String("evil"),
				Syntax:  proto.String("proto3"),
			}
			if nextDep != "" {
				fdp.Dependency = []string{nextDep}
			}
			raw, _ := proto.Marshal(fdp)
			if err := stream.Send(&grpc_reflection_v1.ServerReflectionResponse{
				MessageResponse: &grpc_reflection_v1.ServerReflectionResponse_FileDescriptorResponse{
					FileDescriptorResponse: &grpc_reflection_v1.FileDescriptorResponse{
						FileDescriptorProto: [][]byte{raw},
					},
				},
			}); err != nil {
				return err
			}
		}
	}
}

func TestGRPC_ReflectionCycleAndBounds(t *testing.T) {
	t.Parallel()

	cases := []struct {
		mode    string
		wantSub string
		maxRPCs int64
	}{
		{mode: "cycle", wantSub: "", maxRPCs: 16},
		{mode: "too-many-files", wantSub: "max queued descriptor files", maxRPCs: 129},
		{mode: "too-many-files-direct", wantSub: "max descriptor files", maxRPCs: 2},
		{mode: "too-many-services", wantSub: "max services", maxRPCs: 1},
		{mode: "too-many-queued-deps", wantSub: "max queued descriptor files", maxRPCs: 2},
		{mode: "too-many-requests", wantSub: "max requests", maxRPCs: 256},
	}

	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			reflSrv := &boundedReflectionServer{mode: tc.mode}
			srv := grpc.NewServer()
			grpc_reflection_v1.RegisterServerReflectionServer(srv, reflSrv)
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("net.Listen: %v", err)
			}
			var wg sync.WaitGroup
			wg.Go(func() { _ = srv.Serve(ln) })
			t.Cleanup(func() {
				srv.Stop()
				wg.Wait()
			})

			c, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
				Target:    "grpc://" + ln.Addr().String(),
				Plaintext: true,
				Auth:      protocol.AuthConfig{Timeout: 3 * time.Second},
			})
			if err != nil {
				t.Fatalf("NewGRPCClient: %v", err)
			}
			t.Cleanup(func() { _ = c.Close() })

			_, err = protocol.DiscoverGRPCWorkload(t.Context(), c, false)
			if err == nil {
				t.Fatalf("DiscoverGRPCWorkload(%s) unexpectedly succeeded", tc.mode)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("DiscoverGRPCWorkload(%s) error = %q, want substring %q", tc.mode, err.Error(), tc.wantSub)
			}
			if gotRPCs := reflSrv.rpcCount.Load(); gotRPCs > tc.maxRPCs {
				t.Errorf("DiscoverGRPCWorkload(%s) made %d reflection RPCs, want <= %d", tc.mode, gotRPCs, tc.maxRPCs)
			}
		})
	}
}

func TestGRPC_ErrorScrubbingAndClipping(t *testing.T) {
	t.Parallel()

	addr, reg := startTestGRPCServer(t, testGRPCServerOpts{reflMode: reflectionBoth})
	client, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
		Target:    "grpc://" + addr,
		Plaintext: true,
		Registry:  reg,
		Auth:      protocol.AuthConfig{Timeout: 3 * time.Second},
	})
	if err != nil {
		t.Fatalf("NewGRPCClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	t.Run("protojson.Unmarshal errors scrub bearer-like tokens and clip length", func(t *testing.T) {
		syntheticTok := "dummy-req-tok-" + "0123456789abcdef"
		// Passing a string to int32 field "count" forces protojson.Unmarshal to
		// include the invalid token value in its error text.
		badJSON := fmt.Sprintf(`{"count":"Bearer %s %s"}`, syntheticTok, strings.Repeat("x", 1024))
		out := client.Call(t.Context(), "demo.Catalog/GetItem", []byte(badJSON), nil)
		if out.Err == nil {
			t.Fatal("Call with malformed JSON unexpectedly succeeded")
		}
		if out.ErrorKind != "grpc-encode" {
			t.Errorf("ErrorKind = %q, want grpc-encode", out.ErrorKind)
		}
		errMsg := out.Err.Error()
		if strings.Contains(errMsg, syntheticTok) {
			t.Errorf("unmarshal error leaked bearer-like token: %q", errMsg)
		}
		if !strings.Contains(errMsg, secrets.Placeholder) {
			t.Errorf("unmarshal error = %q, expected %q placeholder", errMsg, secrets.Placeholder)
		}
		if len(errMsg) > 640 {
			t.Errorf("unmarshal error length = %d, want bounded snippet (<= 640)", len(errMsg))
		}
	})

	t.Run("server gRPC status errors scrub tokens, clip length, and preserve status.Code", func(t *testing.T) {
		syntheticTok := "dummy-srv-tok-" + "fedcba9876543210"
		detail := fmt.Sprintf("UnauthenticatedDetail:upstream rejected Bearer %s detail=%s", syntheticTok, strings.Repeat("z", 1024))
		payload, err := json.Marshal(map[string]string{"failCode": detail})
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}

		out := client.Call(t.Context(), "demo.Catalog/GetItem", payload, nil)
		if out.Err == nil {
			t.Fatal("Call with server Unauthenticated error unexpectedly succeeded")
		}
		if out.GRPCCode != "Unauthenticated" {
			t.Errorf("GRPCCode = %q, want Unauthenticated", out.GRPCCode)
		}
		if out.StatusCode != http.StatusUnauthorized {
			t.Errorf("StatusCode = %d, want %d", out.StatusCode, http.StatusUnauthorized)
		}
		if out.ErrorKind != "grpc-unauthenticated" {
			t.Errorf("ErrorKind = %q, want grpc-unauthenticated", out.ErrorKind)
		}
		if gotCode := status.Code(out.Err); gotCode != codes.Unauthenticated {
			t.Errorf("status.Code(out.Err) = %v, want %v", gotCode, codes.Unauthenticated)
		}
		errMsg := out.Err.Error()
		if strings.Contains(errMsg, syntheticTok) {
			t.Errorf("gRPC status error leaked bearer-like token: %q", errMsg)
		}
		if !strings.Contains(errMsg, secrets.Placeholder) {
			t.Errorf("gRPC status error = %q, expected %q placeholder", errMsg, secrets.Placeholder)
		}
		if len(errMsg) > 640 {
			t.Errorf("gRPC status error length = %d, want bounded snippet (<= 640)", len(errMsg))
		}
	})
}
