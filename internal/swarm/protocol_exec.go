package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"google.golang.org/protobuf/reflect/protoregistry"
)

func (l *Lemming) authConfig() protocol.AuthConfig {
	auth := l.cfg.AuthConfig()
	if auth.UserAgent == "" {
		auth.UserAgent = l.identity.UserAgent
	}
	return auth
}

func (l *Lemming) authConfigForStep(step *plan.PlanItem) protocol.AuthConfig {
	auth := l.authConfig()
	if step == nil || len(step.WithHeaders) == 0 {
		return auth
	}
	headers := make([]secrets.Header, len(auth.Headers), len(auth.Headers)+len(step.WithHeaders))
	copy(headers, auth.Headers)
	for _, h := range step.WithHeaders {
		key := strings.TrimSpace(h.Key)
		if key == "" || strings.EqualFold(key, "Host") {
			continue
		}
		headers = append(headers, secrets.Header{
			Key:   key,
			Value: secrets.New(h.Value),
		})
	}
	auth.Headers = headers
	return auth
}

func (l *Lemming) targets() []string {
	if len(l.cfg.Targets) > 0 {
		return l.cfg.Targets
	}
	if l.cfg.Hit != "" {
		return []string{l.cfg.Hit}
	}
	return nil
}

func (l *Lemming) firstTarget() string {
	targets := l.targets()
	if len(targets) > 0 {
		return targets[0]
	}
	return l.cfg.Hit
}

func (l *Lemming) pickTarget() string {
	targets := l.targets()
	n := len(targets)
	if n == 0 {
		return l.cfg.Hit
	}
	if n == 1 {
		return targets[0]
	}
	switch l.cfg.TargetStrategy {
	case TargetStrategyRandom:
		return targets[l.rng.Intn(n)]
	case TargetStrategyStickyLemming:
		idx := int((l.identity.Number - 1) % int64(n))
		if idx < 0 {
			idx += n
		}
		return targets[idx]
	default: // TargetStrategyRoundRobin
		var seq int64
		if l.targetCounter != nil {
			seq = l.targetCounter.Add(1) - 1
		} else {
			seq = l.localTargetSeq
			l.localTargetSeq++
		}
		return targets[int(seq%int64(n))]
	}
}

func (l *Lemming) selectBaseTargetForProtocol(proto string) string {
	switch proto {
	case protocol.MCP:
		if l.mcpTarget != "" {
			return l.mcpTarget
		}
		return l.pickTarget()
	case protocol.WS:
		if l.wsTarget != "" {
			return l.wsTarget
		}
		return l.pickTarget()
	case protocol.JSONRPC:
		if isWSURL(l.firstTarget()) && l.wsTarget != "" {
			return l.wsTarget
		}
		return l.pickTarget()
	default:
		return l.pickTarget()
	}
}

// retargetURL maps a URL discovered on firstTarget onto the chosen baseTarget
// while preserving target-specific paths when candidate equals firstTarget.
func retargetURL(candidate, baseTarget, firstTarget string) string {
	if candidate == "" || baseTarget == "" || candidate == firstTarget {
		return baseTarget
	}
	cu, err := url.Parse(candidate)
	if err != nil {
		return baseTarget
	}
	bu, err := url.Parse(baseTarget)
	if err != nil || bu.Scheme == "" || bu.Host == "" {
		return candidate
	}
	out := bu.Clone()
	out.Path = cu.Path
	out.RawPath = cu.RawPath
	out.RawQuery = cu.RawQuery
	out.ForceQuery = cu.ForceQuery
	out.Fragment = ""
	out.RawFragment = ""
	return out.String()
}

func (l *Lemming) effectiveProtocol(step *plan.PlanItem) string {
	defaultProto := strings.ToLower(strings.TrimSpace(l.cfg.Protocol))
	if defaultProto == "" || defaultProto == protocol.Auto {
		defaultProto = protocol.HTTP
	}
	if step != nil {
		planProto := ""
		if l.assignedPlan != nil {
			planProto = l.assignedPlan.Protocol
		}
		return step.EffectiveProtocol(planProto, defaultProto)
	}
	return defaultProto
}

func isWSURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "ws://") || strings.HasPrefix(lower, "wss://")
}

func isStdioURL(raw string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "stdio://")
}

func (l *Lemming) closeClients() {
	l.closeMCP()
	l.closeWS()
	l.closeGRPC()
}

func (l *Lemming) closeGRPC() {
	for target, client := range l.grpcClients {
		if client != nil {
			_ = client.Close()
		}
		delete(l.grpcClients, target)
	}
	l.grpcClients = nil
}

func (l *Lemming) closeGRPCTarget(targetURL string) {
	if client, ok := l.grpcClients[targetURL]; ok {
		if client != nil {
			_ = client.Close()
		}
		delete(l.grpcClients, targetURL)
	}
}

func (l *Lemming) closeMCP() {
	if l.mcpClient != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = l.mcpClient.Close(closeCtx)
		cancel()
		l.mcpClient = nil
		l.mcpTarget = ""
	}
}

func (l *Lemming) closeWS() {
	if l.rpcWSClient != nil {
		_ = l.rpcWSClient.Close()
		l.rpcWSClient = nil
		l.wsClient = nil
		l.wsTarget = ""
		return
	}
	if l.wsClient != nil {
		_ = l.wsClient.Close()
		l.wsClient = nil
		l.wsTarget = ""
	}
}

// interpolateStep produces a fresh PlanItem copy with all {{...}} expressions
// (variables, feeders, and built-in generators) rendered via l.vars.Render /
// RenderAny. Shared *plan.PlanItem templates are never mutated (R1).
func (l *Lemming) interpolateStep(step *plan.PlanItem, evalCtx *plan.EvalContext) (*plan.PlanItem, error) {
	if step == nil {
		return nil, nil
	}
	if l.vars == nil {
		l.vars = plan.NewVarStore()
	}
	if evalCtx == nil {
		evalCtx = l.evalContext(0)
	}
	out := *step

	if strings.Contains(step.Path, "{{") {
		p, err := l.vars.Render(step.Path, evalCtx)
		if err != nil {
			return nil, fmt.Errorf("interpolate path: %w", err)
		}
		out.Path = p
	}

	if len(step.WithHeaders) > 0 {
		hdrs := make([]plan.PlanHeader, len(step.WithHeaders))
		for i, h := range step.WithHeaders {
			k, err := l.vars.Render(h.Key, evalCtx)
			if err != nil {
				return nil, fmt.Errorf("interpolate with-headers[%d] key: %w", i, err)
			}
			v, err := l.vars.Render(h.Value, evalCtx)
			if err != nil {
				return nil, fmt.Errorf("interpolate with-headers[%d] value: %w", i, err)
			}
			if strings.ContainsAny(k, "\r\n\x00") || strings.ContainsAny(v, "\r\n\x00") {
				return nil, fmt.Errorf("interpolated header %q contains forbidden control characters", k)
			}
			hdrs[i] = plan.PlanHeader{Key: k, Value: v}
		}
		out.WithHeaders = hdrs
	}

	if len(step.WithCookies) > 0 {
		cks := make([]plan.PlanCookie, len(step.WithCookies))
		for i, c := range step.WithCookies {
			n, err := l.vars.Render(c.Name, evalCtx)
			if err != nil {
				return nil, fmt.Errorf("interpolate with-cookies[%d] name: %w", i, err)
			}
			v, err := l.vars.Render(c.Value, evalCtx)
			if err != nil {
				return nil, fmt.Errorf("interpolate with-cookies[%d] value: %w", i, err)
			}
			if strings.ContainsAny(n, "\r\n\x00") || strings.ContainsAny(v, "\r\n\x00") {
				return nil, fmt.Errorf("interpolated cookie %q contains forbidden control characters", n)
			}
			cks[i] = plan.PlanCookie{Name: n, Value: v}
		}
		out.WithCookies = cks
	}

	if len(step.WithBody) > 0 {
		bodyPairs := make([]plan.PlanBody, len(step.WithBody))
		for i, b := range step.WithBody {
			k, err := l.vars.Render(b.Key, evalCtx)
			if err != nil {
				return nil, fmt.Errorf("interpolate with-body[%d] key: %w", i, err)
			}
			v, err := l.vars.Render(b.Value, evalCtx)
			if err != nil {
				return nil, fmt.Errorf("interpolate with-body[%d] value: %w", i, err)
			}
			bodyPairs[i] = plan.PlanBody{Key: k, Value: v}
		}
		out.WithBody = bodyPairs
	}

	if strings.Contains(step.Body, "{{") {
		b, err := l.vars.Render(step.Body, evalCtx)
		if err != nil {
			return nil, fmt.Errorf("interpolate body: %w", err)
		}
		out.Body = b
	}

	if len(step.Multipart) > 0 {
		parts := make([]plan.MultipartField, len(step.Multipart))
		for i, mf := range step.Multipart {
			cp := mf
			if strings.Contains(mf.Value, "{{") {
				v, err := l.vars.Render(mf.Value, evalCtx)
				if err != nil {
					return nil, fmt.Errorf("interpolate multipart[%d] value: %w", i, err)
				}
				cp.Value = v
			}
			if strings.Contains(mf.Filename, "{{") {
				fn, err := l.vars.Render(mf.Filename, evalCtx)
				if err != nil {
					return nil, fmt.Errorf("interpolate multipart[%d] filename: %w", i, err)
				}
				if strings.ContainsAny(fn, "\r\n\x00") {
					return nil, fmt.Errorf("interpolated multipart[%d] filename contains forbidden control characters", i)
				}
				cp.Filename = fn
			}
			parts[i] = cp
		}
		out.Multipart = parts
	}

	if step.MCPArgs != nil {
		anyArgs, err := l.vars.RenderAny(step.MCPArgs, evalCtx)
		if err != nil {
			return nil, fmt.Errorf("interpolate mcp-args: %w", err)
		}
		m, ok := anyArgs.(map[string]any)
		if !ok {
			return nil, errors.New("interpolate mcp-args: expected object")
		}
		out.MCPArgs = m
	}

	if step.RPCParams != nil {
		anyParams, err := l.vars.RenderAny(step.RPCParams, evalCtx)
		if err != nil {
			return nil, fmt.Errorf("interpolate rpc-params: %w", err)
		}
		out.RPCParams = anyParams
	}

	if strings.Contains(step.WSSend, "{{") {
		msg, err := l.vars.Render(step.WSSend, evalCtx)
		if err != nil {
			return nil, fmt.Errorf("interpolate ws-send: %w", err)
		}
		out.WSSend = msg
	}

	if strings.Contains(step.GRPCMethod, "{{") {
		m, err := l.vars.Render(step.GRPCMethod, evalCtx)
		if err != nil {
			return nil, fmt.Errorf("interpolate grpc-method: %w", err)
		}
		if strings.ContainsAny(m, "\r\n\x00 \t") {
			return nil, errors.New("interpolated grpc-method contains forbidden whitespace or control characters")
		}
		out.GRPCMethod = m
	}

	if step.GRPCBody != nil {
		anyBody, err := l.vars.RenderAny(step.GRPCBody, evalCtx)
		if err != nil {
			return nil, fmt.Errorf("interpolate grpc-body: %w", err)
		}
		out.GRPCBody = anyBody
	}

	if len(step.GRPCMetadata) > 0 {
		mds := make([]plan.PlanHeader, len(step.GRPCMetadata))
		for i, md := range step.GRPCMetadata {
			k, err := l.vars.Render(md.Key, evalCtx)
			if err != nil {
				return nil, fmt.Errorf("interpolate grpc-metadata[%d] key: %w", i, err)
			}
			v, err := l.vars.Render(md.Value, evalCtx)
			if err != nil {
				return nil, fmt.Errorf("interpolate grpc-metadata[%d] value: %w", i, err)
			}
			if strings.ContainsAny(k, "\r\n\x00") || strings.ContainsAny(v, "\r\n\x00") {
				return nil, fmt.Errorf("interpolated grpc-metadata %q contains forbidden control characters", k)
			}
			if strings.TrimSpace(k) == "" {
				return nil, fmt.Errorf("interpolated grpc-metadata[%d] key must not be empty", i)
			}
			if strings.IndexFunc(k, unicode.IsSpace) >= 0 {
				return nil, fmt.Errorf("interpolated grpc-metadata[%d] key %q contains forbidden whitespace", i, k)
			}
			if strings.HasPrefix(k, ":") || strings.EqualFold(k, "host") {
				return nil, fmt.Errorf("interpolated grpc-metadata key %q is forbidden", k)
			}
			mds[i] = plan.PlanHeader{Key: k, Value: v}
		}
		out.GRPCMetadata = mds
	}

	return &out, nil
}

// resolveStepTargetURL validates and resolves a runtime-interpolated step.Path
// against baseTarget, ensuring runtime extracted variables can never escape the
// configured target origin (S9, defense-in-depth).
func resolveStepTargetURL(baseTarget, interpPath, proto string) (string, error) {
	p := strings.TrimSpace(interpPath)
	if isStdioURL(baseTarget) {
		if p != "" {
			return "", fmt.Errorf("stdio target does not accept step path: %w", ErrOffsiteRedirect)
		}
		return baseTarget, nil
	}
	if proto == protocol.GRPC {
		if p != "" {
			return "", fmt.Errorf("grpc target does not accept step path: %w", ErrOffsiteRedirect)
		}
		return baseTarget, nil
	}

	if p == "" {
		if proto == protocol.HTTP {
			return "", fmt.Errorf("empty step path: %w", ErrOffsiteRedirect)
		}
		resolved := baseTarget
		if proto == protocol.WS {
			return convertHTTPToWSScheme(resolved)
		}
		return resolved, nil
	}

	if strings.ContainsAny(p, "\r\n\x00\\") || strings.HasPrefix(p, "//") {
		return "", fmt.Errorf("interpolated step path rejected: %w", ErrOffsiteRedirect)
	}

	resolved := discovery.ResolveURL(baseTarget, p)
	if resolved == "" || !discovery.SameOrigin(baseTarget, resolved) {
		return "", fmt.Errorf("interpolated step path leaves target origin: %w", ErrOffsiteRedirect)
	}

	if proto == protocol.WS {
		return convertHTTPToWSScheme(resolved)
	}
	return resolved, nil
}

func convertHTTPToWSScheme(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid ws target URL: %w", ErrOffsiteRedirect)
	}
	switch u.Scheme {
	case "ws", "wss":
		return raw, nil
	case "http":
		u.Scheme = "ws"
		return u.String(), nil
	case "https":
		u.Scheme = "wss"
		return u.String(), nil
	default:
		return "", fmt.Errorf("unsupported ws scheme %q: %w", u.Scheme, ErrOffsiteRedirect)
	}
}

func (l *Lemming) failedPreFlightVisit(
	proto, safeURL string,
	step *plan.PlanItem,
	stepIdx int,
	errKind, checkName string,
	err error,
) Visit {
	now := time.Now()
	method := ""
	stepName := ""
	if step != nil {
		stepName = step.Name
		if proto == protocol.HTTP {
			method = step.EffectiveMethod()
		}
	}
	op := proto
	if proto == protocol.HTTP {
		if method == "" {
			method = http.MethodGet
		}
		op = method + " " + discovery.PathOf(safeURL)
	}
	return Visit{
		LemmingID:     l.identity.ID,
		LemmingNumber: l.identity.Number,
		Method:        method,
		Protocol:      proto,
		Operation:     op,
		PlanName:      l.identity.PlanName,
		Step:          stepName,
		StepIndex:     stepIdx,
		Role:          l.identity.Role,
		URL:           safeURL,
		FinalURL:      safeURL,
		Referrer:      l.referrer,
		Error:         err,
		ErrorKind:     errKind,
		Failed:        true,
		Timestamp:     now,
		FinishedAt:    now,
		Page: plan.PageEvidence{
			Checks: []plan.CheckResult{{
				Name:   checkName,
				Passed: false,
				Detail: err.Error(),
			}},
		},
	}
}

func (l *Lemming) ensureMCPClient(ctx context.Context, targetURL string, step *plan.PlanItem) (protocol.CallOutcome, error) {
	if l.mcpClient != nil && l.mcpTarget == targetURL {
		return protocol.CallOutcome{}, nil
	}
	if l.mcpClient != nil {
		l.closeMCP()
	}

	client, err := protocol.NewMCPClient(protocol.MCPClientConfig{
		Transport:     l.cfg.MCPTransport,
		URL:           targetURL,
		Command:       l.cfg.MCPCmd,
		EnvAllow:      l.cfg.MCPEnv,
		HTTPClient:    l.client,
		Auth:          l.authConfigForStep(step),
		ClientName:    "lemmings",
		ClientVersion: l.cfg.Version,
	})
	if err != nil {
		return protocol.CallOutcome{
			Protocol:  protocol.MCP,
			Operation: "initialize",
			URL:       discovery.SafeURL(targetURL),
			ErrorKind: "mcp-init",
			Err:       err,
		}, err
	}

	initOut, initErr := client.Initialize(ctx)
	if initErr != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = client.Close(closeCtx)
		cancel()
		if initOut.Err == nil {
			initOut.Err = initErr
		}
		if initOut.ErrorKind == "" {
			initOut.ErrorKind = "mcp-init"
		}
		return initOut, initErr
	}

	l.mcpClient = client
	l.mcpTarget = targetURL
	return initOut, nil
}

func (l *Lemming) pickMCPToolCall() (protocol.MCPToolCall, bool) {
	if l.cfg.MCPWorkload == nil || len(l.cfg.MCPWorkload.Kept) == 0 {
		return protocol.MCPToolCall{}, false
	}
	kept := l.cfg.MCPWorkload.Kept
	if len(kept) == 1 {
		return kept[0], true
	}
	var total float64
	for _, tc := range kept {
		w := tc.Weight
		if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
			w = 1
		}
		total += w
	}
	r := l.rng.Float64() * total
	var acc float64
	for _, tc := range kept {
		w := tc.Weight
		if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
			w = 1
		}
		acc += w
		if r < acc {
			return tc, true
		}
	}
	return kept[len(kept)-1], true
}

func (l *Lemming) hitMCP(ctx context.Context, targetURL string, step *plan.PlanItem, stepIdx int) (Visit, []string, []byte, http.Header, string) {
	start := time.Now()
	methodLabel := http.MethodPost
	if l.cfg.MCPTransport == protocol.MCPStdio || isStdioURL(targetURL) || strings.TrimSpace(l.cfg.MCPCmd) != "" {
		methodLabel = "STDIO"
	}
	visit := Visit{
		LemmingID:     l.identity.ID,
		LemmingNumber: l.identity.Number,
		Method:        methodLabel,
		Protocol:      protocol.MCP,
		PlanName:      l.identity.PlanName,
		StepIndex:     stepIdx,
		Role:          l.identity.Role,
		URL:           targetURL,
		FinalURL:      targetURL,
		Referrer:      l.referrer,
		Timestamp:     start,
	}
	if step != nil {
		visit.Step = step.Name
	}

	if initOut, initErr := l.ensureMCPClient(ctx, targetURL, step); initErr != nil {
		visit.Operation = "mcp:initialize"
		applyOutcomeToVisit(&visit, initOut, start, ctx)
		return visit, nil, initOut.Body, initOut.Headers, initOut.ContentType
	}

	var (
		out protocol.CallOutcome
		op  string
	)
	switch {
	case step != nil && step.MCPTool != "":
		out = l.mcpClient.CallTool(ctx, step.MCPTool, step.MCPArgs)
		op = "mcp:tools/call:" + step.MCPTool
	case step != nil && step.MCPMethod != "":
		var params any = step.MCPArgs
		if params == nil && step.RPCParams != nil {
			params = step.RPCParams
		}
		if params == nil {
			params = map[string]any{}
		}
		out = l.mcpClient.CallRPC(ctx, step.MCPMethod, params, false)
		op = "mcp:" + step.MCPMethod
	default:
		if tc, ok := l.pickMCPToolCall(); ok {
			switch {
			case tc.Method == "tools/call" || tc.Tool != "":
				out = l.mcpClient.CallTool(ctx, tc.Tool, tc.Args)
				op = "mcp:tools/call:" + tc.Tool
			case tc.Method == "resources/read" && tc.ResourceURI != "":
				out = l.mcpClient.CallRPC(ctx, "resources/read", map[string]any{"uri": tc.ResourceURI}, false)
				op = "mcp:resources/read"
			default:
				m := tc.Method
				if m == "" {
					m = "tools/list"
				}
				out = l.mcpClient.CallRPC(ctx, m, map[string]any{}, false)
				op = "mcp:" + m
			}
		} else {
			out = l.mcpClient.CallRPC(ctx, "tools/list", map[string]any{}, false)
			op = "mcp:tools/list"
		}
	}

	if errors.Is(out.Err, protocol.ErrClientClosed) {
		l.closeMCP()
	}

	visit.Operation = op
	applyOutcomeToVisit(&visit, out, start, ctx, l.cfg.RequestTimeout)

	body := outcomeBody(out)
	l.inspectProtocolVisit(&visit, out, body, out.LastEvent, step, targetURL, protocol.MCP)
	return visit, nil, body, out.Headers, out.ContentType
}

func (l *Lemming) hitJSONRPC(ctx context.Context, targetURL string, step *plan.PlanItem, stepIdx int) (Visit, []string, []byte, http.Header, string) {
	start := time.Now()
	useWS := isWSURL(targetURL)
	methodLabel := http.MethodPost
	if useWS {
		methodLabel = "WS"
	}

	rpcMethod := l.cfg.RPCMethod
	var rpcParams any
	if step != nil && step.RPCMethod != "" {
		rpcMethod = step.RPCMethod
		rpcParams = step.RPCParams
	} else if trimmed := strings.TrimSpace(l.cfg.RPCParams); trimmed != "" {
		rpcParams = json.RawMessage(trimmed)
	}

	visit := Visit{
		LemmingID:     l.identity.ID,
		LemmingNumber: l.identity.Number,
		Method:        methodLabel,
		Protocol:      protocol.JSONRPC,
		Operation:     "rpc:" + rpcMethod,
		PlanName:      l.identity.PlanName,
		StepIndex:     stepIdx,
		Role:          l.identity.Role,
		URL:           targetURL,
		FinalURL:      targetURL,
		Referrer:      l.referrer,
		Timestamp:     start,
	}
	if step != nil {
		visit.Step = step.Name
	}

	if strings.TrimSpace(rpcMethod) == "" {
		err := errors.New("jsonrpc requires a non-empty method")
		visit.Error = err
		visit.ErrorKind = "invalid-config"
		visit.Failed = true
		visit.FinishedAt = time.Now()
		visit.Duration = time.Since(start)
		return visit, nil, nil, nil, ""
	}

	var out protocol.CallOutcome
	if useWS {
		reused, dialErr := l.ensureWSClient(ctx, targetURL, step)
		if dialErr != nil {
			visit.Error = dialErr
			visit.ErrorKind = ErrorKind(dialErr)
			visit.FinishedAt = time.Now()
			visit.Duration = time.Since(start)
			visit.Latency = visit.Duration
			visit.Cancelled = ctx.Err() != nil
			visit.Failed = !visit.Cancelled
			return visit, nil, nil, nil, ""
		}
		if l.rpcWSClient == nil {
			rpcClient, err := protocol.NewJSONRPCClient(targetURL, nil, l.wsClient, l.authConfigForStep(step))
			if err != nil {
				visit.Error = err
				visit.ErrorKind = "jsonrpc-init"
				visit.FinishedAt = time.Now()
				visit.Duration = time.Since(start)
				visit.Failed = true
				return visit, nil, nil, nil, ""
			}
			l.rpcWSClient = rpcClient
		}
		out = l.rpcWSClient.Call(ctx, rpcMethod, rpcParams)
		out.Reused = reused
		if out.Err != nil && out.ErrorKind != "jsonrpc-error" && out.ErrorKind != "jsonrpc-decode" {
			l.closeWS()
		}
	} else {
		rpcClient, err := protocol.NewJSONRPCClient(targetURL, l.client, nil, l.authConfigForStep(step))
		if err != nil {
			visit.Error = err
			visit.ErrorKind = "jsonrpc-init"
			visit.FinishedAt = time.Now()
			visit.Duration = time.Since(start)
			visit.Failed = true
			return visit, nil, nil, nil, ""
		}
		out = rpcClient.Call(ctx, rpcMethod, rpcParams)
	}

	applyOutcomeToVisit(&visit, out, start, ctx, l.cfg.RequestTimeout)
	body := outcomeBody(out)
	l.inspectProtocolVisit(&visit, out, body, "", step, targetURL, protocol.JSONRPC)
	return visit, nil, body, out.Headers, out.ContentType
}

func (l *Lemming) cookiesForWS(targetURL string) []*http.Cookie {
	var cookieJar http.CookieJar
	if l.jar != nil {
		cookieJar = l.jar
	} else if l.client != nil && l.client.Jar != nil {
		cookieJar = l.client.Jar
	}
	if cookieJar == nil {
		return nil
	}
	u, err := url.Parse(targetURL)
	if err != nil || u.Host == "" {
		return nil
	}
	httpURL := u.Clone()
	switch httpURL.Scheme {
	case "ws":
		httpURL.Scheme = "http"
	case "wss":
		httpURL.Scheme = "https"
	}
	return cookieJar.Cookies(httpURL)
}

func (l *Lemming) ensureWSClient(ctx context.Context, targetURL string, step *plan.PlanItem) (reused bool, err error) {
	if l.wsClient != nil && l.wsTarget == targetURL {
		return true, nil
	}
	if l.wsClient != nil {
		l.closeWS()
	}
	ws, err := protocol.DialWS(ctx, targetURL, l.cookiesForWS(targetURL), l.authConfigForStep(step))
	if err != nil {
		return false, err
	}
	l.wsClient = ws
	l.wsTarget = targetURL
	l.rpcWSClient = nil
	return false, nil
}

func (l *Lemming) hitWS(ctx context.Context, targetURL string, step *plan.PlanItem, stepIdx int) (Visit, []string, []byte, http.Header, string) {
	start := time.Now()
	visit := Visit{
		LemmingID:     l.identity.ID,
		LemmingNumber: l.identity.Number,
		Method:        "WS",
		Protocol:      protocol.WS,
		Operation:     "ws:" + discovery.PathOf(targetURL),
		PlanName:      l.identity.PlanName,
		StepIndex:     stepIdx,
		Role:          l.identity.Role,
		URL:           targetURL,
		FinalURL:      targetURL,
		Referrer:      l.referrer,
		Timestamp:     start,
	}
	if step != nil {
		visit.Step = step.Name
	}

	// Pure close step: tear down the existing socket cleanly without dialing a new one.
	if step != nil && step.WSClose && step.WSSend == "" && step.WSExpect == "" && step.WSWait == nil {
		var hdrs http.Header
		if l.wsClient != nil {
			hs := l.wsClient.HandshakeOutcome()
			visit.PeerAddr = hs.PeerAddr
			visit.Backend = hs.Backend
			if hs.TLS != nil {
				cp := *hs.TLS
				visit.TLS = &cp
			}
			hdrs = hs.Headers
			l.closeWS()
		}
		visit.FinishedAt = time.Now()
		visit.Duration = time.Since(start)
		visit.Latency = visit.Duration
		l.inspectProtocolVisit(&visit, protocol.CallOutcome{Headers: hdrs}, nil, "", step, targetURL, protocol.WS)
		return visit, nil, nil, hdrs, ""
	}

	reused, dialErr := l.ensureWSClient(ctx, targetURL, step)
	if dialErr != nil {
		visit.Error = dialErr
		visit.ErrorKind = ErrorKind(dialErr)
		visit.FinishedAt = time.Now()
		visit.Duration = time.Since(start)
		visit.Latency = visit.Duration
		visit.Cancelled = ctx.Err() != nil
		visit.Failed = !visit.Cancelled
		return visit, nil, nil, nil, ""
	}

	msg := l.cfg.WSMessage
	expect := l.cfg.WSExpect
	var wait time.Duration
	closeAfter := false
	if step != nil {
		msg = step.WSSend
		expect = step.WSExpect
		closeAfter = step.WSClose
		if step.WSWait != nil {
			if *step.WSWait == 0 && expect == "" {
				wait = -1
			} else {
				wait = *step.WSWait
			}
		}
	}

	out := l.wsClient.Exchange(ctx, msg, wait, expect)
	out.Reused = reused
	if closeAfter || (out.Err != nil && out.ErrorKind != "ws-expect") {
		l.closeWS()
	}

	applyOutcomeToVisit(&visit, out, start, ctx, l.cfg.RequestTimeout)
	l.inspectProtocolVisit(&visit, out, out.Body, "", step, targetURL, protocol.WS)
	return visit, nil, out.Body, out.Headers, out.ContentType
}

func (l *Lemming) hitSSE(ctx context.Context, targetURL string, step *plan.PlanItem, stepIdx int) (Visit, []string, []byte, http.Header, string) {
	start := time.Now()
	visit := Visit{
		LemmingID:     l.identity.ID,
		LemmingNumber: l.identity.Number,
		Method:        http.MethodGet,
		Protocol:      protocol.SSE,
		Operation:     "sse:" + discovery.PathOf(targetURL),
		PlanName:      l.identity.PlanName,
		StepIndex:     stepIdx,
		Role:          l.identity.Role,
		URL:           targetURL,
		FinalURL:      targetURL,
		Referrer:      l.referrer,
		Timestamp:     start,
	}
	if step != nil {
		visit.Step = step.Name
	}

	var sseClient *protocol.SSEClient
	if step != nil && len(step.WithHeaders) > 0 {
		sseClient = protocol.NewSSEClient(l.client, l.authConfigForStep(step))
	} else {
		if l.sseClient == nil {
			l.sseClient = protocol.NewSSEClient(l.client, l.authConfig())
		}
		sseClient = l.sseClient
	}

	maxEvents := l.cfg.SSEMaxEvents
	maxDuration := l.cfg.SSEDuration
	wantEvent := ""
	if step != nil {
		if step.SSEEvents > 0 {
			maxEvents = step.SSEEvents
		}
		if step.SSEDuration != nil {
			maxDuration = *step.SSEDuration
		}
		if step.WantEvent != "" {
			wantEvent = step.WantEvent
		}
	}

	out, sseEvents := sseClient.Stream(ctx, targetURL, maxEvents, maxDuration, wantEvent, l.lastEventID)
	for i := len(sseEvents) - 1; i >= 0; i-- {
		if sseEvents[i].ID != "" {
			l.lastEventID = sseEvents[i].ID
			break
		}
	}

	applyOutcomeToVisit(&visit, out, start, ctx, l.cfg.RequestTimeout)

	eventName := out.LastEvent
	if wantEvent != "" {
		for _, ev := range sseEvents {
			if ev.Event == wantEvent {
				eventName = wantEvent
				break
			}
		}
	}
	l.inspectProtocolVisit(&visit, out, out.Body, eventName, step, targetURL, protocol.SSE)
	return visit, nil, out.Body, out.Headers, out.ContentType
}

func (l *Lemming) ensureGRPCClient(targetURL string) (*protocol.GRPCClient, error) {
	if client, ok := l.grpcClients[targetURL]; ok && client != nil {
		return client, nil
	}
	var reg *protoregistry.Files
	if l.cfg.GRPCWorkload != nil {
		reg = l.cfg.GRPCWorkload.Registry
	}
	client, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
		Target:    targetURL,
		Plaintext: l.cfg.GRPCPlaintext,
		Auth:      l.authConfig(),
		Registry:  reg,
	})
	if err != nil {
		return nil, err
	}
	maxClients := max(len(l.targets()), 1)
	if l.grpcClients == nil {
		l.grpcClients = make(map[string]*protocol.GRPCClient, maxClients)
	}
	if len(l.grpcClients) >= maxClients {
		// Defensive R3 bound: never cache more gRPC clients than configured targets.
		l.closeGRPC()
		l.grpcClients = make(map[string]*protocol.GRPCClient, maxClients)
	}
	l.grpcClients[targetURL] = client
	return client, nil
}

func grpcExtraMetadata(step *plan.PlanItem) []secrets.Header {
	if step == nil || (len(step.WithHeaders) == 0 && len(step.GRPCMetadata) == 0) {
		return nil
	}
	meta := make([]secrets.Header, 0, len(step.WithHeaders)+len(step.GRPCMetadata))
	appendPairs := func(pairs []plan.PlanHeader) {
		for _, h := range pairs {
			key := strings.TrimSpace(h.Key)
			if key == "" || strings.IndexFunc(key, unicode.IsSpace) >= 0 || strings.EqualFold(key, "Host") || strings.HasPrefix(key, ":") {
				continue
			}
			meta = append(meta, secrets.Header{
				Key:   key,
				Value: secrets.New(h.Value),
			})
		}
	}
	appendPairs(step.WithHeaders)
	appendPairs(step.GRPCMetadata)
	return meta
}

func (l *Lemming) executeGRPC(ctx context.Context, targetURL string, step *plan.PlanItem, stepIdx int) (Visit, []string, []byte, http.Header, string) {
	start := time.Now()
	visit := Visit{
		LemmingID:     l.identity.ID,
		LemmingNumber: l.identity.Number,
		Method:        "GRPC",
		Protocol:      protocol.GRPC,
		PlanName:      l.identity.PlanName,
		StepIndex:     stepIdx,
		Role:          l.identity.Role,
		URL:           targetURL,
		FinalURL:      targetURL,
		Referrer:      l.referrer,
		Timestamp:     start,
	}
	if step != nil {
		visit.Step = step.Name
	}

	var (
		fullMethod string
		jsonBody   []byte
	)
	switch {
	case step != nil && strings.TrimSpace(step.GRPCMethod) != "":
		fullMethod = strings.TrimSpace(step.GRPCMethod)
		if step.GRPCBody != nil {
			switch raw := step.GRPCBody.(type) {
			case string:
				if trimmed := strings.TrimSpace(raw); trimmed != "" {
					jsonBody = []byte(trimmed)
				}
			default:
				encoded, err := json.Marshal(raw)
				if err != nil {
					visit.Operation = "grpc:" + strings.TrimPrefix(fullMethod, "/")
					visit.Error = fmt.Errorf("marshal grpc-body: %w", err)
					visit.ErrorKind = "grpc-encode"
					visit.Failed = true
					visit.FinishedAt = time.Now()
					visit.Duration = time.Since(start)
					return visit, nil, nil, nil, ""
				}
				jsonBody = encoded
			}
		}
	case strings.TrimSpace(l.cfg.GRPCMethod) != "":
		fullMethod = strings.TrimSpace(l.cfg.GRPCMethod)
		if trimmed := strings.TrimSpace(l.cfg.GRPCBody); trimmed != "" {
			jsonBody = []byte(trimmed)
		}
	case l.cfg.GRPCWorkload != nil && len(l.cfg.GRPCWorkload.Kept) > 0:
		kept := l.cfg.GRPCWorkload.Kept
		idx := int(l.grpcSeq % int64(len(kept)))
		l.grpcSeq++
		fullMethod = kept[idx].FullMethod
		if trimmed := strings.TrimSpace(l.cfg.GRPCBody); trimmed != "" {
			jsonBody = []byte(trimmed)
		}
	default:
		err := errors.New("grpc requires -grpc-method, a plan step with grpc-method, or discovered reflection methods")
		visit.Operation = "grpc"
		visit.Error = err
		visit.ErrorKind = "invalid-config"
		visit.Failed = true
		visit.FinishedAt = time.Now()
		visit.Duration = time.Since(start)
		return visit, nil, nil, nil, ""
	}
	visit.Operation = "grpc:" + strings.TrimPrefix(fullMethod, "/")

	client, err := l.ensureGRPCClient(targetURL)
	if err != nil {
		visit.Error = err
		visit.ErrorKind = ErrorKind(err)
		visit.Failed = true
		visit.FinishedAt = time.Now()
		visit.Duration = time.Since(start)
		visit.Latency = visit.Duration
		return visit, nil, nil, nil, ""
	}

	out := client.Call(ctx, fullMethod, jsonBody, grpcExtraMetadata(step))
	if errors.Is(out.Err, protocol.ErrClientClosed) {
		l.closeGRPCTarget(targetURL)
	}

	applyOutcomeToVisit(&visit, out, start, ctx, l.cfg.RequestTimeout)
	body := outcomeBody(out)
	l.inspectGRPCVisit(&visit, out, body, step, targetURL)
	return visit, nil, body, out.Headers, out.ContentType
}

func (l *Lemming) inspectGRPCVisit(
	v *Visit,
	out protocol.CallOutcome,
	body []byte,
	step *plan.PlanItem,
	targetURL string,
) {
	if v.Cancelled {
		return
	}
	if step == nil {
		return
	}

	// Evaluate want-grpc-code (defaulting to OK). When a step explicitly expects
	// a non-OK gRPC status code (e.g. NOT_FOUND) and the server returned that
	// exact gRPC status code (not a transport/blocked/body-limit error), clear
	// the transport error and evaluate remaining header/JSON/extract checks.
	codeCheck := plan.InspectGRPCCode(step.WantGRPCCode, out.GRPCCode)
	expectedNonOK := step.WantGRPCCode != "" &&
		codeCheck.Passed &&
		out.Err != nil &&
		out.GRPCCode != "" &&
		!errors.Is(out.Err, discovery.ErrBlockedAddress) &&
		!errors.Is(out.Err, protocol.ErrBodyTooLarge) &&
		!errors.Is(out.Err, protocol.ErrClientClosed)

	if expectedNonOK {
		v.Error = nil
		v.ErrorKind = ""
		v.Failed = false
		v.Banned = false
	}

	if v.Error != nil {
		if out.GRPCCode != "" {
			v.Page.Checks = append(v.Page.Checks, codeCheck)
		}
		return
	}

	// For gRPC steps with want-grpc-code and no explicit HTTP want-status, pass
	// Status: 0 so InspectResponse skips the default 2xx HTTP status assertion
	// and lets InspectGRPCCode govern status success.
	inspectStatus := out.StatusCode
	if step.WantGRPCCode != "" && step.WantStatus.IsEmpty() {
		inspectStatus = 0
	}
	v.Page, _ = plan.InspectResponse(plan.ResponseInput{
		Method:      v.Method,
		Body:        body,
		ContentType: out.ContentType,
		Status:      inspectStatus,
		Headers:     out.Headers,
		Step:        step,
		Base:        targetURL,
		Protocol:    protocol.GRPC,
	})
	v.Page.Checks = append(v.Page.Checks, codeCheck)

	if len(step.Extract) > 0 {
		if l.vars == nil {
			l.vars = plan.NewVarStore()
		}
		v.Page.Checks = append(v.Page.Checks, l.vars.Extract(step.Extract, out.Headers, body)...)
	}
	v.Failed = !v.Cancelled && (v.Failed || v.Error != nil || v.Page.FailedChecks() > 0)
}

func outcomeBody(out protocol.CallOutcome) []byte {
	if len(out.Body) > 0 {
		return out.Body
	}
	if len(out.ResultJSON) > 0 {
		return out.ResultJSON
	}
	return nil
}

func isLifespanCancelled(ctx context.Context, out protocol.CallOutcome, start time.Time, reqTimeout time.Duration) bool {
	if ctx == nil {
		return false
	}
	if ctx.Err() != nil {
		return true
	}
	// gRPC encodes ctx.Deadline() into the wire grpc-timeout header, so a server
	// can return DEADLINE_EXCEEDED slightly before the client's local runtime
	// timer flips ctx.Err(). Treat that as a lifespan cancellation when the
	// active deadline came from the lemming lifespan (earlier than the
	// per-request timeout) and is at/near expiry.
	if out.Protocol == protocol.GRPC && out.GRPCCode == "DeadlineExceeded" {
		if dl, ok := ctx.Deadline(); ok {
			if reqTimeout <= 0 {
				reqTimeout = DefaultRequestTimeout
			}
			if dl.Before(start.Add(reqTimeout)) && time.Until(dl) <= 50*time.Millisecond {
				return true
			}
		}
	}
	return false
}

func applyOutcomeToVisit(v *Visit, out protocol.CallOutcome, start time.Time, ctx context.Context, reqTimeout ...time.Duration) {
	v.StatusCode = out.StatusCode
	v.GRPCCode = out.GRPCCode
	v.BytesIn = out.BytesIn
	v.FinishedAt = time.Now()
	v.Duration = time.Since(start)
	if out.Duration > 0 {
		v.Latency = out.Duration
	} else {
		v.Latency = v.Duration
	}
	v.Timing = RequestTiming{
		TTFB:   out.TTFB,
		Reused: out.Reused,
	}
	if out.TLS != nil {
		cp := *out.TLS
		v.TLS = &cp
	}
	v.PeerAddr = out.PeerAddr
	v.Backend = out.Backend
	v.FramesSent = out.FramesSent
	v.FramesRecv = out.FramesRecv
	v.SSEEvents = out.SSEEvents
	v.TTFE = out.TTFE
	v.Error = out.Err
	if out.ErrorKind != "" {
		v.ErrorKind = out.ErrorKind
	} else if out.Err != nil {
		v.ErrorKind = ErrorKind(out.Err)
	}
	var timeout time.Duration
	if len(reqTimeout) > 0 {
		timeout = reqTimeout[0]
	}
	v.Cancelled = v.Error != nil && isLifespanCancelled(ctx, out, start, timeout)
	if !v.Cancelled && (v.StatusCode == http.StatusForbidden || v.StatusCode == http.StatusTooManyRequests) {
		v.Banned = true
	}
	v.Failed = !v.Cancelled && v.Error != nil
}

func (l *Lemming) inspectProtocolVisit(
	v *Visit,
	out protocol.CallOutcome,
	body []byte,
	eventName string,
	step *plan.PlanItem,
	targetURL string,
	proto string,
) {
	if v.Cancelled || v.Error != nil {
		return
	}
	v.Page, _ = plan.InspectResponse(plan.ResponseInput{
		Method:      v.Method,
		Body:        body,
		ContentType: out.ContentType,
		Status:      out.StatusCode,
		Headers:     out.Headers,
		Step:        step,
		Base:        targetURL,
		EventName:   eventName,
		Protocol:    proto,
	})
	if step != nil && len(step.Extract) > 0 {
		if l.vars == nil {
			l.vars = plan.NewVarStore()
		}
		v.Page.Checks = append(v.Page.Checks, l.vars.Extract(step.Extract, out.Headers, body)...)
	}
	v.Failed = !v.Cancelled && (v.Failed || v.Error != nil || v.Page.FailedChecks() > 0)
}
