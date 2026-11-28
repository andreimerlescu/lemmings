package protocol

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/reflection/grpc_reflection_v1alpha"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

const (
	maxReflectionFiles    = 128
	maxReflectionBytes    = 4 << 20
	maxReflectionRequests = maxReflectionFiles * 2
	maxReflectionServices = maxReflectionFiles * 4
)

var grpcReadOnlyPrefixes = []string{
	"get",
	"list",
	"describe",
	"health",
	"check",
	"ping",
	"status",
	"version",
	"info",
	"search",
	"query",
	"read",
	"find",
	"fetch",
	"lookup",
	"count",
	"echo",
	"sayhello",
}

// DiscoverGRPCWorkload queries server reflection on client, builds the
// descriptor registry (caching it on client for subsequent calls), and filters
// discovered RPC methods into Kept and Skipped lists.
//
// Streaming methods are always placed in Skipped. Unary methods matching the
// read-only prefix allowlist (or all unary methods when allowWrites is true)
// are placed in Kept.
func DiscoverGRPCWorkload(ctx context.Context, client *GRPCClient, allowWrites bool) (*GRPCWorkload, error) {
	if ctx == nil {
		return nil, errors.New("grpc discover: nil context")
	}
	if client == nil {
		return nil, errors.New("grpc discover: nil client")
	}
	if client.isClosed() {
		return nil, ErrClientClosed
	}

	reqCtx, cancel := withRequestTimeout(ctx, client.auth.Timeout)
	defer cancel()

	mdCtx := client.withOutgoingMetadata(reqCtx, nil)
	reg, services, err := ReflectRegistry(mdCtx, client.conn)
	if err != nil {
		return nil, fmt.Errorf("grpc discover: %w", err)
	}
	client.cacheRegistry(reg)

	wl := &GRPCWorkload{
		Services: services,
		Kept:     make([]GRPCMethodSpec, 0),
		Registry: reg,
	}

	for _, svc := range services {
		desc, derr := reg.FindDescriptorByName(protoreflect.FullName(svc))
		if derr != nil {
			continue
		}
		sd, ok := desc.(protoreflect.ServiceDescriptor)
		if !ok {
			continue
		}
		methods := sd.Methods()
		specs := make([]GRPCMethodSpec, 0, methods.Len())
		for i := 0; i < methods.Len(); i++ {
			md := methods.Get(i)
			name := string(md.Name())
			specs = append(specs, GRPCMethodSpec{
				FullMethod: svc + "/" + name,
				Service:    svc,
				Method:     name,
				Streaming:  md.IsStreamingClient() || md.IsStreamingServer(),
			})
		}
		slices.SortFunc(specs, func(a, b GRPCMethodSpec) int {
			return strings.Compare(a.FullMethod, b.FullMethod)
		})

		for _, spec := range specs {
			if spec.Streaming {
				spec.Reason = "streaming RPC skipped during auto-discovery"
				wl.Skipped = append(wl.Skipped, spec)
				continue
			}
			if allowWrites || isReadOnlyGRPCMethod(spec.Method) {
				wl.Kept = append(wl.Kept, spec)
				continue
			}
			spec.Reason = "non-read-only method skipped (enable allow-writes to include)"
			wl.Skipped = append(wl.Skipped, spec)
		}
	}

	return wl, nil
}

// ReflectRegistry queries gRPC server reflection on conn (trying v1 first and
// automatically falling back to v1alpha on codes.Unimplemented), resolves all
// non-reflection services and their transitive FileDescriptorProto dependencies
// within strict file-count and byte budgets, and returns the compiled
// *protoregistry.Files registry and sorted list of discovered service names.
func ReflectRegistry(ctx context.Context, conn *grpc.ClientConn) (*protoregistry.Files, []string, error) {
	if ctx == nil {
		return nil, nil, errors.New("grpc reflect: nil context")
	}
	if conn == nil {
		return nil, nil, errors.New("grpc reflect: nil connection")
	}

	reg, services, err := reflectWithV1(ctx, conn)
	if err == nil {
		return reg, services, nil
	}
	if status.Code(err) != codes.Unimplemented {
		return nil, nil, err
	}
	return reflectWithV1Alpha(ctx, conn)
}

type reflectionSession interface {
	listServices() ([]string, error)
	fileContainingSymbol(symbol string) ([][]byte, error)
	fileByFilename(filename string) ([][]byte, error)
	close()
}

func reflectWithV1(ctx context.Context, conn *grpc.ClientConn) (*protoregistry.Files, []string, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := grpc_reflection_v1.NewServerReflectionClient(conn).ServerReflectionInfo(
		streamCtx,
		grpc.MaxCallRecvMsgSize(maxReflectionBytes),
	)
	if err != nil {
		return nil, nil, err
	}
	sess := &v1ReflectionSession{stream: stream, cancel: cancel}
	defer sess.close()
	return reflectDescriptors(sess)
}

func reflectWithV1Alpha(ctx context.Context, conn *grpc.ClientConn) (*protoregistry.Files, []string, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := grpc_reflection_v1alpha.NewServerReflectionClient(conn).ServerReflectionInfo(
		streamCtx,
		grpc.MaxCallRecvMsgSize(maxReflectionBytes),
	)
	if err != nil {
		return nil, nil, err
	}
	sess := &v1AlphaReflectionSession{stream: stream, cancel: cancel}
	defer sess.close()
	return reflectDescriptors(sess)
}

func reflectDescriptors(sess reflectionSession) (*protoregistry.Files, []string, error) {
	requests := 0
	consumeRequest := func() error {
		if requests >= maxReflectionRequests {
			return fmt.Errorf("grpc reflection exceeded max requests (%d)", maxReflectionRequests)
		}
		requests++
		return nil
	}

	if err := consumeRequest(); err != nil {
		return nil, nil, err
	}
	rawServices, err := sess.listServices()
	if err != nil {
		return nil, nil, err
	}

	capHint := min(len(rawServices), maxReflectionServices)
	seenSvc := make(map[string]bool, capHint)
	services := make([]string, 0, capHint)
	for _, svc := range rawServices {
		svc = strings.TrimSpace(svc)
		if svc == "" || isReflectionService(svc) || seenSvc[svc] {
			continue
		}
		if len(services) >= maxReflectionServices {
			return nil, nil, fmt.Errorf("grpc reflection exceeded max services (%d)", maxReflectionServices)
		}
		seenSvc[svc] = true
		services = append(services, svc)
	}
	slices.Sort(services)

	filesByName := make(map[string]*descriptorpb.FileDescriptorProto)
	queued := make(map[string]bool)
	queue := make([]string, 0, min(len(services), maxReflectionFiles))
	var totalBytes int64

	addRawDescriptors := func(rawList [][]byte) error {
		for _, raw := range rawList {
			totalBytes += int64(len(raw))
			if totalBytes > maxReflectionBytes {
				return fmt.Errorf("grpc reflection exceeded max descriptor bytes (%d)", maxReflectionBytes)
			}
			fdp := &descriptorpb.FileDescriptorProto{}
			if err := proto.Unmarshal(raw, fdp); err != nil {
				return fmt.Errorf("grpc reflection unmarshal FileDescriptorProto: %w", err)
			}
			name := fdp.GetName()
			if name == "" {
				return errors.New("grpc reflection returned FileDescriptorProto with empty name")
			}
			if _, exists := filesByName[name]; exists {
				continue
			}
			if len(filesByName) >= maxReflectionFiles {
				return fmt.Errorf("grpc reflection exceeded max descriptor files (%d)", maxReflectionFiles)
			}
			if !queued[name] {
				if len(queued) >= maxReflectionFiles {
					return fmt.Errorf("grpc reflection exceeded max queued descriptor files (%d)", maxReflectionFiles)
				}
				queued[name] = true
			}
			filesByName[name] = fdp
			for _, dep := range fdp.GetDependency() {
				if dep == "" || queued[dep] || filesByName[dep] != nil {
					continue
				}
				if len(queued) >= maxReflectionFiles {
					return fmt.Errorf("grpc reflection exceeded max queued descriptor files (%d)", maxReflectionFiles)
				}
				queued[dep] = true
				queue = append(queue, dep)
			}
		}
		return nil
	}

	for _, svc := range services {
		if err := consumeRequest(); err != nil {
			return nil, nil, err
		}
		rawFiles, err := sess.fileContainingSymbol(svc)
		if err != nil {
			return nil, nil, fmt.Errorf("grpc reflection file for service %q: %w", svc, err)
		}
		if err := addRawDescriptors(rawFiles); err != nil {
			return nil, nil, err
		}
	}

	for len(queue) > 0 {
		dep := queue[0]
		queue = queue[1:]
		if filesByName[dep] != nil {
			continue
		}
		if err := consumeRequest(); err != nil {
			return nil, nil, err
		}
		rawFiles, err := sess.fileByFilename(dep)
		if err != nil {
			// Fall back to compiled-in well-known descriptors when the server
			// omits standard protobuf imports from reflection responses.
			if fd, gerr := protoregistry.GlobalFiles.FindFileByPath(dep); gerr == nil && fd != nil {
				raw, merr := proto.Marshal(protodesc.ToFileDescriptorProto(fd))
				if merr != nil {
					return nil, nil, fmt.Errorf("grpc reflection marshal local dependency %q: %w", dep, merr)
				}
				if aerr := addRawDescriptors([][]byte{raw}); aerr != nil {
					return nil, nil, aerr
				}
				continue
			}
			return nil, nil, fmt.Errorf("grpc reflection dependency %q: %w", dep, err)
		}
		if err := addRawDescriptors(rawFiles); err != nil {
			return nil, nil, err
		}
	}

	names := make([]string, 0, len(filesByName))
	for name := range filesByName {
		names = append(names, name)
	}
	slices.Sort(names)

	fds := &descriptorpb.FileDescriptorSet{
		File: make([]*descriptorpb.FileDescriptorProto, 0, len(names)),
	}
	for _, name := range names {
		fds.File = append(fds.File, filesByName[name])
	}

	reg, err := protodesc.NewFiles(fds)
	if err != nil {
		return nil, nil, fmt.Errorf("grpc reflection build descriptor registry: %w", err)
	}
	return reg, services, nil
}

func isReflectionService(name string) bool {
	return strings.HasPrefix(name, "grpc.reflection.v1.") ||
		strings.HasPrefix(name, "grpc.reflection.v1alpha.")
}

func isReadOnlyGRPCMethod(method string) bool {
	lower := strings.ToLower(strings.TrimSpace(method))
	for _, prefix := range grpcReadOnlyPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func formatReflectionError(code int32, msg string) error {
	clean := discovery.Clip(secrets.ScrubText(strings.TrimSpace(msg)), maxErrorSnippet)
	c := codes.Code(code)
	if clean == "" {
		return status.Errorf(c, "reflection error")
	}
	return status.Errorf(c, "reflection error: %s", clean)
}

type v1ReflectionSession struct {
	stream   grpc_reflection_v1.ServerReflection_ServerReflectionInfoClient
	cancel   context.CancelFunc
	requests int
}

func (s *v1ReflectionSession) roundTrip(req *grpc_reflection_v1.ServerReflectionRequest) (*grpc_reflection_v1.ServerReflectionResponse, error) {
	if s.requests >= maxReflectionRequests {
		return nil, fmt.Errorf("grpc reflection exceeded max requests (%d)", maxReflectionRequests)
	}
	s.requests++
	if err := s.stream.Send(req); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	resp, err := s.stream.Recv()
	if err != nil {
		return nil, err
	}
	if errResp := resp.GetErrorResponse(); errResp != nil {
		return nil, formatReflectionError(errResp.GetErrorCode(), errResp.GetErrorMessage())
	}
	return resp, nil
}

func (s *v1ReflectionSession) listServices() ([]string, error) {
	resp, err := s.roundTrip(&grpc_reflection_v1.ServerReflectionRequest{
		MessageRequest: &grpc_reflection_v1.ServerReflectionRequest_ListServices{
			ListServices: "*",
		},
	})
	if err != nil {
		return nil, err
	}
	list := resp.GetListServicesResponse()
	if list == nil {
		return nil, errors.New("grpc reflection v1 returned empty list_services_response")
	}
	svcs := list.GetService()
	// Allow a small margin for reflection meta-services; reflectDescriptors
	// enforces the strict maxReflectionServices limit on non-reflection services.
	if len(svcs) > maxReflectionServices+4 {
		return nil, fmt.Errorf("grpc reflection exceeded max services (%d)", maxReflectionServices)
	}
	out := make([]string, 0, len(svcs))
	for _, svc := range svcs {
		out = append(out, svc.GetName())
	}
	return out, nil
}

func (s *v1ReflectionSession) fileContainingSymbol(symbol string) ([][]byte, error) {
	resp, err := s.roundTrip(&grpc_reflection_v1.ServerReflectionRequest{
		MessageRequest: &grpc_reflection_v1.ServerReflectionRequest_FileContainingSymbol{
			FileContainingSymbol: symbol,
		},
	})
	if err != nil {
		return nil, err
	}
	fdr := resp.GetFileDescriptorResponse()
	if fdr == nil {
		return nil, fmt.Errorf("grpc reflection v1 returned empty file_descriptor_response for %q", symbol)
	}
	return fdr.GetFileDescriptorProto(), nil
}

func (s *v1ReflectionSession) fileByFilename(filename string) ([][]byte, error) {
	resp, err := s.roundTrip(&grpc_reflection_v1.ServerReflectionRequest{
		MessageRequest: &grpc_reflection_v1.ServerReflectionRequest_FileByFilename{
			FileByFilename: filename,
		},
	})
	if err != nil {
		return nil, err
	}
	fdr := resp.GetFileDescriptorResponse()
	if fdr == nil {
		return nil, fmt.Errorf("grpc reflection v1 returned empty file_descriptor_response for %q", filename)
	}
	return fdr.GetFileDescriptorProto(), nil
}

func (s *v1ReflectionSession) close() {
	if s.stream != nil {
		_ = s.stream.CloseSend() // CloseSend always returns nil per gRPC contract
	}
	if s.cancel != nil {
		s.cancel()
	}
}

type v1AlphaReflectionSession struct {
	stream   grpc_reflection_v1alpha.ServerReflection_ServerReflectionInfoClient
	cancel   context.CancelFunc
	requests int
}

func (s *v1AlphaReflectionSession) roundTrip(req *grpc_reflection_v1alpha.ServerReflectionRequest) (*grpc_reflection_v1alpha.ServerReflectionResponse, error) {
	if s.requests >= maxReflectionRequests {
		return nil, fmt.Errorf("grpc reflection exceeded max requests (%d)", maxReflectionRequests)
	}
	s.requests++
	if err := s.stream.Send(req); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	resp, err := s.stream.Recv()
	if err != nil {
		return nil, err
	}
	if errResp := resp.GetErrorResponse(); errResp != nil {
		return nil, formatReflectionError(errResp.GetErrorCode(), errResp.GetErrorMessage())
	}
	return resp, nil
}

func (s *v1AlphaReflectionSession) listServices() ([]string, error) {
	resp, err := s.roundTrip(&grpc_reflection_v1alpha.ServerReflectionRequest{
		MessageRequest: &grpc_reflection_v1alpha.ServerReflectionRequest_ListServices{
			ListServices: "*",
		},
	})
	if err != nil {
		return nil, err
	}
	list := resp.GetListServicesResponse()
	if list == nil {
		return nil, errors.New("grpc reflection v1alpha returned empty list_services_response")
	}
	svcs := list.GetService()
	if len(svcs) > maxReflectionServices+4 {
		return nil, fmt.Errorf("grpc reflection exceeded max services (%d)", maxReflectionServices)
	}
	out := make([]string, 0, len(svcs))
	for _, svc := range svcs {
		out = append(out, svc.GetName())
	}
	return out, nil
}

func (s *v1AlphaReflectionSession) fileContainingSymbol(symbol string) ([][]byte, error) {
	resp, err := s.roundTrip(&grpc_reflection_v1alpha.ServerReflectionRequest{
		MessageRequest: &grpc_reflection_v1alpha.ServerReflectionRequest_FileContainingSymbol{
			FileContainingSymbol: symbol,
		},
	})
	if err != nil {
		return nil, err
	}
	fdr := resp.GetFileDescriptorResponse()
	if fdr == nil {
		return nil, fmt.Errorf("grpc reflection v1alpha returned empty file_descriptor_response for %q", symbol)
	}
	return fdr.GetFileDescriptorProto(), nil
}

func (s *v1AlphaReflectionSession) fileByFilename(filename string) ([][]byte, error) {
	resp, err := s.roundTrip(&grpc_reflection_v1alpha.ServerReflectionRequest{
		MessageRequest: &grpc_reflection_v1alpha.ServerReflectionRequest_FileByFilename{
			FileByFilename: filename,
		},
	})
	if err != nil {
		return nil, err
	}
	fdr := resp.GetFileDescriptorResponse()
	if fdr == nil {
		return nil, fmt.Errorf("grpc reflection v1alpha returned empty file_descriptor_response for %q", filename)
	}
	return fdr.GetFileDescriptorProto(), nil
}

func (s *v1AlphaReflectionSession) close() {
	if s.stream != nil {
		_ = s.stream.CloseSend() // CloseSend always returns nil per gRPC contract
	}
	if s.cancel != nil {
		s.cancel()
	}
}
