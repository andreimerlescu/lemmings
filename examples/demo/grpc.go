package main

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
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

const (
	arcadeGRPCServiceName   = "arcade.v1.ArcadeService"
	arcadeGRPCProtoPath     = "arcade/v1/arcade.proto"
	maxGRPCConcurrentStream = 256
	maxGRPCScores           = 1024
	grpcShutdownTimeout     = 3 * time.Second
)

var arcadeGRPCGames = [4]string{
	"cyber-runner",
	"neon-tetris",
	"synth-racer",
	"laser-pong",
}

// arcadeGRPCDefaultScores is immutable after package init and safe for concurrent reads.
var arcadeGRPCDefaultScores = map[string]int32{
	"cyber-runner": 98500,
	"neon-tetris":  84200,
	"synth-racer":  91400,
	"laser-pong":   76300,
}

type grpcScoreKey struct {
	game   string
	player string
}

type grpcBackendCtxKey struct{}

// arcadeDescriptorResolver resolves the dynamic arcade.v1 descriptors first and
// falls back to protoregistry.GlobalFiles (for grpc.health.v1 and standard
// descriptors) without mutating process-global state.
type arcadeDescriptorResolver struct {
	primary *protoregistry.Files
}

func (r arcadeDescriptorResolver) FindFileByPath(path string) (protoreflect.FileDescriptor, error) {
	if fd, err := r.primary.FindFileByPath(path); err == nil {
		return fd, nil
	}
	return protoregistry.GlobalFiles.FindFileByPath(path)
}

func (r arcadeDescriptorResolver) FindDescriptorByName(name protoreflect.FullName) (protoreflect.Descriptor, error) {
	if d, err := r.primary.FindDescriptorByName(name); err == nil {
		return d, nil
	}
	return protoregistry.GlobalFiles.FindDescriptorByName(name)
}

type arcadeGRPCServerIface interface{}
type arcadeGRPCServerImpl struct{}

type arcadeGRPCDescriptors struct {
	registry        *protoregistry.Files
	statusReq       protoreflect.MessageDescriptor
	statusResp      protoreflect.MessageDescriptor
	listGamesReq    protoreflect.MessageDescriptor
	listGamesResp   protoreflect.MessageDescriptor
	getScoreReq     protoreflect.MessageDescriptor
	getScoreResp    protoreflect.MessageDescriptor
	submitScoreReq  protoreflect.MessageDescriptor
	submitScoreResp protoreflect.MessageDescriptor
}

func buildArcadeGRPCDescriptors() (*arcadeGRPCDescriptors, error) {
	strField := func(name, jsonName string, num int32) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{
			Name:     proto.String(name),
			Number:   proto.Int32(num),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
			JsonName: proto.String(jsonName),
		}
	}
	repStrField := func(name, jsonName string, num int32) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{
			Name:     proto.String(name),
			Number:   proto.Int32(num),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
			JsonName: proto.String(jsonName),
		}
	}
	int32Field := func(name, jsonName string, num int32) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{
			Name:     proto.String(name),
			Number:   proto.Int32(num),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
			JsonName: proto.String(jsonName),
		}
	}
	boolField := func(name, jsonName string, num int32) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{
			Name:     proto.String(name),
			Number:   proto.Int32(num),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
			JsonName: proto.String(jsonName),
		}
	}

	fileProto := &descriptorpb.FileDescriptorProto{
		Name:    proto.String(arcadeGRPCProtoPath),
		Package: proto.String("arcade.v1"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("StatusRequest"),
			},
			{
				Name: proto.String("StatusResponse"),
				Field: []*descriptorpb.FieldDescriptorProto{
					strField("status", "status", 1),
					strField("version", "version", 2),
					int32Field("active_slots", "activeSlots", 3),
					strField("backend", "backend", 4),
				},
			},
			{
				Name: proto.String("ListGamesRequest"),
			},
			{
				Name: proto.String("ListGamesResponse"),
				Field: []*descriptorpb.FieldDescriptorProto{
					repStrField("games", "games", 1),
				},
			},
			{
				Name: proto.String("GetScoreRequest"),
				Field: []*descriptorpb.FieldDescriptorProto{
					strField("game", "game", 1),
					strField("player", "player", 2),
				},
			},
			{
				Name: proto.String("GetScoreResponse"),
				Field: []*descriptorpb.FieldDescriptorProto{
					strField("game", "game", 1),
					strField("player", "player", 2),
					int32Field("score", "score", 3),
					int32Field("rank", "rank", 4),
				},
			},
			{
				Name: proto.String("SubmitScoreRequest"),
				Field: []*descriptorpb.FieldDescriptorProto{
					strField("game", "game", 1),
					strField("player", "player", 2),
					int32Field("score", "score", 3),
				},
			},
			{
				Name: proto.String("SubmitScoreResponse"),
				Field: []*descriptorpb.FieldDescriptorProto{
					boolField("accepted", "accepted", 1),
					int32Field("rank", "rank", 2),
					int32Field("score", "score", 3),
				},
			},
		},
		Service: []*descriptorpb.ServiceDescriptorProto{
			{
				Name: proto.String("ArcadeService"),
				Method: []*descriptorpb.MethodDescriptorProto{
					{
						Name:       proto.String("GetStatus"),
						InputType:  proto.String(".arcade.v1.StatusRequest"),
						OutputType: proto.String(".arcade.v1.StatusResponse"),
					},
					{
						Name:       proto.String("ListGames"),
						InputType:  proto.String(".arcade.v1.ListGamesRequest"),
						OutputType: proto.String(".arcade.v1.ListGamesResponse"),
					},
					{
						Name:       proto.String("GetScore"),
						InputType:  proto.String(".arcade.v1.GetScoreRequest"),
						OutputType: proto.String(".arcade.v1.GetScoreResponse"),
					},
					{
						Name:       proto.String("SubmitScore"),
						InputType:  proto.String(".arcade.v1.SubmitScoreRequest"),
						OutputType: proto.String(".arcade.v1.SubmitScoreResponse"),
					},
				},
			},
		},
	}

	fd, err := protodesc.NewFile(fileProto, nil)
	if err != nil {
		return nil, fmt.Errorf("build arcade.v1 file descriptor: %w", err)
	}
	reg := new(protoregistry.Files)
	if err := reg.RegisterFile(fd); err != nil {
		return nil, fmt.Errorf("register arcade.v1 descriptor: %w", err)
	}

	lookupMsg := func(name protoreflect.Name) (protoreflect.MessageDescriptor, error) {
		md := fd.Messages().ByName(name)
		if md == nil {
			return nil, fmt.Errorf("missing message descriptor %q", name)
		}
		return md, nil
	}

	out := &arcadeGRPCDescriptors{registry: reg}
	if out.statusReq, err = lookupMsg("StatusRequest"); err != nil {
		return nil, err
	}
	if out.statusResp, err = lookupMsg("StatusResponse"); err != nil {
		return nil, err
	}
	if out.listGamesReq, err = lookupMsg("ListGamesRequest"); err != nil {
		return nil, err
	}
	if out.listGamesResp, err = lookupMsg("ListGamesResponse"); err != nil {
		return nil, err
	}
	if out.getScoreReq, err = lookupMsg("GetScoreRequest"); err != nil {
		return nil, err
	}
	if out.getScoreResp, err = lookupMsg("GetScoreResponse"); err != nil {
		return nil, err
	}
	if out.submitScoreReq, err = lookupMsg("SubmitScoreRequest"); err != nil {
		return nil, err
	}
	if out.submitScoreResp, err = lookupMsg("SubmitScoreResponse"); err != nil {
		return nil, err
	}
	return out, nil
}

func (a *arcade) grpcBackendInterceptor(
	ctx context.Context,
	req any,
	_ *grpc.UnaryServerInfo,
	handler grpc.UnaryHandler,
) (any, error) {
	backend := a.pickNode()
	_ = grpc.SetHeader(ctx, metadata.Pairs("x-served-by", backend)) // best-effort metadata attachment
	ctx = context.WithValue(ctx, grpcBackendCtxKey{}, backend)
	return handler(ctx, req)
}

func (a *arcade) grpcBackendFromContext(ctx context.Context) string {
	if backend, ok := ctx.Value(grpcBackendCtxKey{}).(string); ok && backend != "" {
		return backend
	}
	backend := a.pickNode()
	_ = grpc.SetHeader(ctx, metadata.Pairs("x-served-by", backend))
	return backend
}

func (a *arcade) lookupGRPCScore(game, player string) (int32, int32) {
	defaultScore := arcadeGRPCDefaultScores[game]
	a.grpcMu.Lock()
	score, ok := a.grpcScores[grpcScoreKey{game: game, player: player}]
	a.grpcMu.Unlock()
	if !ok {
		return defaultScore, 1
	}
	rank := int32(2)
	if score >= defaultScore {
		rank = 1
	}
	return score, rank
}

func (a *arcade) recordGRPCScore(game, player string, score int32) int32 {
	key := grpcScoreKey{game: game, player: player}
	a.grpcMu.Lock()
	if a.grpcScores == nil {
		a.grpcScores = make(map[grpcScoreKey]int32)
	}
	if _, exists := a.grpcScores[key]; !exists {
		if len(a.grpcScores) >= maxGRPCScores {
			evictKey := a.grpcScoreRing[a.grpcScoreHead]
			delete(a.grpcScores, evictKey)
			a.grpcScoreRing[a.grpcScoreHead] = key
			a.grpcScoreHead = (a.grpcScoreHead + 1) % maxGRPCScores
		} else {
			idx := (a.grpcScoreHead + a.grpcScoreCount) % maxGRPCScores
			a.grpcScoreRing[idx] = key
			a.grpcScoreCount++
		}
	}
	a.grpcScores[key] = score
	a.grpcMu.Unlock()

	rank := int32(2)
	if score >= arcadeGRPCDefaultScores[game] {
		rank = 1
	}
	return rank
}

// newArcadeGRPCServer constructs a pure-Go *grpc.Server exposing
// grpc.health.v1.Health, the dynamic arcade.v1.ArcadeService, and both
// grpc.reflection.v1 and grpc.reflection.v1alpha Server Reflection services.
func newArcadeGRPCServer(a *arcade) (*grpc.Server, error) {
	if a == nil {
		return nil, fmt.Errorf("arcade grpc server: nil arcade")
	}
	a.init()

	descs, err := buildArcadeGRPCDescriptors()
	if err != nil {
		return nil, err
	}

	wrapUnary := func(
		methodName string,
		reqDesc protoreflect.MessageDescriptor,
		fn func(ctx context.Context, req *dynamicpb.Message) (*dynamicpb.Message, error),
	) func(any, context.Context, func(any) error, grpc.UnaryServerInterceptor) (any, error) {
		fullMethod := "/" + arcadeGRPCServiceName + "/" + methodName
		return func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			req := dynamicpb.NewMessage(reqDesc)
			if err := dec(req); err != nil {
				return nil, err
			}
			exec := func(callCtx context.Context, in any) (any, error) {
				release, slotErr := a.acquireWorkSlot(callCtx)
				if slotErr != nil {
					return nil, status.FromContextError(slotErr).Err()
				}
				defer release()
				return fn(callCtx, in.(*dynamicpb.Message))
			}
			if interceptor == nil {
				return exec(ctx, req)
			}
			info := &grpc.UnaryServerInfo{
				Server:     srv,
				FullMethod: fullMethod,
			}
			return interceptor(ctx, req, info, exec)
		}
	}

	getStatusHandler := wrapUnary("GetStatus", descs.statusReq, func(ctx context.Context, _ *dynamicpb.Message) (*dynamicpb.Message, error) {
		backend := a.grpcBackendFromContext(ctx)
		resp := dynamicpb.NewMessage(descs.statusResp)
		resp.Set(descs.statusResp.Fields().ByName("status"), protoreflect.ValueOfString("ok"))
		resp.Set(descs.statusResp.Fields().ByName("version"), protoreflect.ValueOfString(mcpServerVersion))
		resp.Set(descs.statusResp.Fields().ByName("active_slots"), protoreflect.ValueOfInt32(int32(len(a.mcpSem))))
		resp.Set(descs.statusResp.Fields().ByName("backend"), protoreflect.ValueOfString(backend))
		return resp, nil
	})

	listGamesHandler := wrapUnary("ListGames", descs.listGamesReq, func(ctx context.Context, _ *dynamicpb.Message) (*dynamicpb.Message, error) {
		_ = a.grpcBackendFromContext(ctx)
		resp := dynamicpb.NewMessage(descs.listGamesResp)
		list := resp.Mutable(descs.listGamesResp.Fields().ByName("games")).List()
		for _, g := range arcadeGRPCGames {
			list.Append(protoreflect.ValueOfString(g))
		}
		return resp, nil
	})

	getScoreHandler := wrapUnary("GetScore", descs.getScoreReq, func(ctx context.Context, req *dynamicpb.Message) (*dynamicpb.Message, error) {
		_ = a.grpcBackendFromContext(ctx)
		game := strings.TrimSpace(req.Get(descs.getScoreReq.Fields().ByName("game")).String())
		if _, ok := arcadeGRPCDefaultScores[game]; !ok {
			return nil, status.Errorf(codes.InvalidArgument, "unknown or empty game %q", game)
		}
		player := strings.TrimSpace(req.Get(descs.getScoreReq.Fields().ByName("player")).String())
		if player == "" {
			player = "AAA"
		}
		score, rank := a.lookupGRPCScore(game, player)
		resp := dynamicpb.NewMessage(descs.getScoreResp)
		resp.Set(descs.getScoreResp.Fields().ByName("game"), protoreflect.ValueOfString(game))
		resp.Set(descs.getScoreResp.Fields().ByName("player"), protoreflect.ValueOfString(player))
		resp.Set(descs.getScoreResp.Fields().ByName("score"), protoreflect.ValueOfInt32(score))
		resp.Set(descs.getScoreResp.Fields().ByName("rank"), protoreflect.ValueOfInt32(rank))
		return resp, nil
	})

	submitScoreHandler := wrapUnary("SubmitScore", descs.submitScoreReq, func(ctx context.Context, req *dynamicpb.Message) (*dynamicpb.Message, error) {
		_ = a.grpcBackendFromContext(ctx)
		game := strings.TrimSpace(req.Get(descs.submitScoreReq.Fields().ByName("game")).String())
		if _, ok := arcadeGRPCDefaultScores[game]; !ok {
			return nil, status.Errorf(codes.InvalidArgument, "unknown or empty game %q", game)
		}
		score := int32(req.Get(descs.submitScoreReq.Fields().ByName("score")).Int())
		if score < 0 {
			return nil, status.Errorf(codes.InvalidArgument, "score must be non-negative, got %d", score)
		}
		player := strings.TrimSpace(req.Get(descs.submitScoreReq.Fields().ByName("player")).String())
		if player == "" {
			player = "anonymous"
		}
		rank := a.recordGRPCScore(game, player, score)
		resp := dynamicpb.NewMessage(descs.submitScoreResp)
		resp.Set(descs.submitScoreResp.Fields().ByName("accepted"), protoreflect.ValueOfBool(true))
		resp.Set(descs.submitScoreResp.Fields().ByName("rank"), protoreflect.ValueOfInt32(rank))
		resp.Set(descs.submitScoreResp.Fields().ByName("score"), protoreflect.ValueOfInt32(score))
		return resp, nil
	})

	serviceDesc := grpc.ServiceDesc{
		ServiceName: arcadeGRPCServiceName,
		HandlerType: (*arcadeGRPCServerIface)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "GetStatus", Handler: getStatusHandler},
			{MethodName: "ListGames", Handler: listGamesHandler},
			{MethodName: "GetScore", Handler: getScoreHandler},
			{MethodName: "SubmitScore", Handler: submitScoreHandler},
		},
		Metadata: arcadeGRPCProtoPath,
	}

	srv := grpc.NewServer(
		grpc.MaxRecvMsgSize(maxJSONRPCBodyBytes),
		grpc.MaxSendMsgSize(maxJSONRPCBodyBytes),
		grpc.MaxConcurrentStreams(maxGRPCConcurrentStream),
		grpc.UnaryInterceptor(a.grpcBackendInterceptor),
	)

	hs := health.NewServer()
	hs.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	hs.SetServingStatus(arcadeGRPCServiceName, grpc_health_v1.HealthCheckResponse_SERVING)
	grpc_health_v1.RegisterHealthServer(srv, hs)
	srv.RegisterService(&serviceDesc, &arcadeGRPCServerImpl{})

	reflOpts := reflection.ServerOptions{
		Services:           srv,
		DescriptorResolver: arcadeDescriptorResolver{primary: descs.registry},
	}
	grpc_reflection_v1.RegisterServerReflectionServer(srv, reflection.NewServerV1(reflOpts))
	grpc_reflection_v1alpha.RegisterServerReflectionServer(srv, reflection.NewServer(reflOpts))

	return srv, nil
}

// startGRPCServer binds a loopback-only TCP listener on addr, constructs the
// Neon Arcade gRPC server, and begins serving in a single owned goroutine whose
// termination status is delivered on errc.
func startGRPCServer(a *arcade, addr string) (*grpc.Server, net.Listener, <-chan error, error) {
	if err := validateLoopbackAddr(addr); err != nil {
		return nil, nil, nil, fmt.Errorf("-grpc-addr: %w", err)
	}
	srv, err := newArcadeGRPCServer(a)
	if err != nil {
		return nil, nil, nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("listen grpc %q: %w", addr, err)
	}
	errc := make(chan error, 1)
	go func() {
		errc <- srv.Serve(ln)
	}()
	return srv, ln, errc, nil
}

// stopGRPCServer attempts GracefulStop up to timeout and falls back to hard
// Stop, always joining the GracefulStop goroutine before returning (R2).
func stopGRPCServer(srv *grpc.Server, timeout time.Duration) {
	if srv == nil {
		return
	}
	if timeout <= 0 {
		timeout = grpcShutdownTimeout
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.GracefulStop()
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		srv.Stop()
		<-done
	}
}
