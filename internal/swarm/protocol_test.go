package swarm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/events"
	"github.com/andreimerlescu/lemmings/v2/internal/forensics"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"golang.org/x/net/websocket"
)

type sliceLifeSink struct {
	mu   sync.Mutex
	logs []LifeLog
}

func (s *sliceLifeSink) Ingest(ll LifeLog) {
	s.mu.Lock()
	s.logs = append(s.logs, ll)
	s.mu.Unlock()
}

func (s *sliceLifeSink) snapshot() []LifeLog {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]LifeLog, len(s.logs))
	copy(out, s.logs)
	return out
}

func TestConfig_Validate_V21ProtocolsAndRedaction(t *testing.T) {
	def := DefaultConfig()
	if def.TargetStrategy != TargetStrategyRoundRobin || def.ConnMode != ConnModeReuse ||
		def.Protocol != protocol.Auto || def.MCPTransport != protocol.MCPAuto {
		t.Fatalf("unexpected v2.1 defaults: %+v", def)
	}

	base := func() Config {
		c := DefaultConfig()
		c.Hit = "http://127.0.0.1:8080/api"
		c.Until = 2 * time.Second
		return c
	}

	t.Run("MCPCmd without Hit defaults to stdio://local", func(t *testing.T) {
		c := base()
		c.Hit = ""
		c.MCPCmd = "/bin/echo hello"
		if err := c.Validate(); err != nil {
			t.Fatalf("Validate failed: %v", err)
		}
		if c.Hit != "stdio://local" || c.Protocol != protocol.MCP || c.MCPTransport != protocol.MCPStdio {
			t.Fatalf("got Hit=%q Protocol=%q MCPTransport=%q", c.Hit, c.Protocol, c.MCPTransport)
		}
		if !c.IsNonHTTP() {
			t.Error("expected IsNonHTTP() == true for mcp")
		}
		if c.RogueRate != 0 {
			t.Errorf("expected RogueRate == 0 for non-HTTP, got %v", c.RogueRate)
		}
	})

	t.Run("ws scheme auto-resolves to ws or jsonrpc", func(t *testing.T) {
		c := base()
		c.Hit = "ws://127.0.0.1:8080/ws"
		if err := c.Validate(); err != nil {
			t.Fatalf("ws Validate failed: %v", err)
		}
		if c.Protocol != protocol.WS {
			t.Errorf("Protocol = %q, want %q", c.Protocol, protocol.WS)
		}

		c2 := base()
		c2.Hit = "wss://127.0.0.1:8443/rpc"
		c2.RPCMethod = "eth_blockNumber"
		if err := c2.Validate(); err != nil {
			t.Fatalf("wss jsonrpc Validate failed: %v", err)
		}
		if c2.Protocol != protocol.JSONRPC {
			t.Errorf("Protocol = %q, want %q", c2.Protocol, protocol.JSONRPC)
		}
	})

	t.Run("flag auto-resolution for mcp, jsonrpc, sse, and plan protocol", func(t *testing.T) {
		cMCP := base()
		cMCP.MCPTools = []string{"list_items"}
		if err := cMCP.Validate(); err != nil || cMCP.Protocol != protocol.MCP {
			t.Fatalf("MCP auto-resolve: proto=%q err=%v", cMCP.Protocol, err)
		}

		cRPC := base()
		cRPC.RPCMethod = "system.ping"
		cRPC.RPCParams = `{"ok":true}`
		if err := cRPC.Validate(); err != nil || cRPC.Protocol != protocol.JSONRPC {
			t.Fatalf("JSONRPC auto-resolve: proto=%q err=%v", cRPC.Protocol, err)
		}

		cSSE := base()
		cSSE.SSEMaxEvents = 5
		if err := cSSE.Validate(); err != nil || cSSE.Protocol != protocol.SSE {
			t.Fatalf("SSE auto-resolve: proto=%q err=%v", cSSE.Protocol, err)
		}

		plans, err := plan.ParsePlanYAML(strings.NewReader("name: sse-plan\nprotocol: sse\nplan:\n  - name: stream\n    path: /events\n"), "sse", "http://127.0.0.1:8080", 10)
		if err != nil {
			t.Fatalf("ParsePlanYAML: %v", err)
		}
		suite, err := plan.NewSuite(plans)
		if err != nil {
			t.Fatalf("NewSuite: %v", err)
		}
		cPlan := base()
		cPlan.Plan = suite
		cPlan.RogueRate = -1
		if err := cPlan.Validate(); err != nil {
			t.Fatalf("plan protocol Validate failed: %v", err)
		}
		if cPlan.Protocol != protocol.SSE {
			t.Errorf("Protocol = %q, want sse", cPlan.Protocol)
		}
		if cPlan.RogueRate != 0 {
			t.Errorf("RogueRate for non-HTTP plan = %v, want 0", cPlan.RogueRate)
		}
	})

	t.Run("rejects invalid fields", func(t *testing.T) {
		badCases := []struct {
			name string
			mod  func(*Config)
		}{
			{"bad target strategy", func(c *Config) { c.TargetStrategy = "least-conn" }},
			{"bad conn mode", func(c *Config) { c.ConnMode = "http3" }},
			{"lb header CRLF", func(c *Config) { c.LBHeaders = []string{"X-Node\r\nEvil: 1"} }},
			{"bad protocol", func(c *Config) { c.Protocol = "grpc" }},
			{"bad mcp transport", func(c *Config) { c.MCPTransport = "tcp" }},
			{"bad rpc params json", func(c *Config) { c.RPCMethod = "ping"; c.RPCParams = "{not-json" }},
			{"negative sse events", func(c *Config) { c.SSEMaxEvents = -1 }},
			{"negative sse duration", func(c *Config) { c.SSEDuration = -time.Second }},
			{"capacity max below start", func(c *Config) { c.CapacityStart = 10; c.CapacityMax = 5 }},
			{"negative capacity cooldown", func(c *Config) { c.CapacityCooldown = -time.Second }},
			{"http proto with ws url", func(c *Config) { c.Hit = "ws://127.0.0.1:8080/ws"; c.Protocol = protocol.HTTP }},
			{"ws proto with http url", func(c *Config) { c.Hit = "http://127.0.0.1:8080/"; c.Protocol = protocol.WS }},
			{"stdio without cmd", func(c *Config) { c.Hit = "stdio://local"; c.Protocol = protocol.MCP }},
		}
		for _, tc := range badCases {
			c := base()
			tc.mod(&c)
			if err := c.Validate(); err == nil {
				t.Errorf("%s: expected validation error, got nil", tc.name)
			}
		}
	})

	t.Run("sensitive fields never serialize to JSON", func(t *testing.T) {
		c := base()
		c.AuthBearer = secrets.New("fake-bearer-canary-9988")
		c.ExtraHeaders = []secrets.Header{{Key: "X-Custom-Key", Value: secrets.New("fake-hdr-canary-7766")}}
		c.MCPCmd = "/usr/local/bin/mcp-canary-cmd"
		c.MCPEnv = []string{"CANARY_ENV_VAR"}
		c.MCPArgs = map[string]string{"repo": "canary-arg-repo"}
		c.RPCParams = `{"canary_param":"canary-rpc-val"}`
		c.WSMessage = "canary-ws-payload"
		c.LBHeaders = []string{"  X-Served-By  ", ""}
		if err := c.Validate(); err != nil {
			t.Fatalf("Validate: %v", err)
		}
		if len(c.LBHeaders) != 1 || c.LBHeaders[0] != "X-Served-By" {
			t.Errorf("LBHeaders not trimmed/cleaned: %v", c.LBHeaders)
		}
		auth := c.AuthConfig()
		if auth.Bearer.Reveal() != "fake-bearer-canary-9988" || len(auth.Headers) != 1 {
			t.Fatalf("AuthConfig missing expected credentials")
		}
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		out := string(raw)
		for _, forbidden := range []string{
			"fake-bearer-canary-9988",
			"fake-hdr-canary-7766",
			"mcp-canary-cmd",
			"CANARY_ENV_VAR",
			"canary-arg-repo",
			"canary-rpc-val",
			"canary-ws-payload",
		} {
			if strings.Contains(out, forbidden) {
				t.Errorf("sensitive value %q leaked into marshaled Config JSON: %s", forbidden, out)
			}
		}
	})
}

func TestSwarm_AutoMCP_StreamableHTTP(t *testing.T) {
	var (
		initCount     atomic.Int64
		deleteCount   atomic.Int64
		mutatingCalls atomic.Int64
		safeCalls     atomic.Int64
		missingAuth   atomic.Int64
		missingSess   atomic.Int64
		sessSeq       atomic.Int64
	)

	var sessions sync.Map
	expectedBearer := "Bearer fake-mcp-test-tok"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Served-By", "mcp-node-a")
		if r.Header.Get("Authorization") != expectedBearer {
			missingAuth.Add(1)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodDelete {
			if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
				deleteCount.Add(1)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}

		writeRPC := func(result any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  result,
			})
		}

		switch req.Method {
		case "initialize":
			initCount.Add(1)
			sid := fmt.Sprintf("mcp-sess-%d", sessSeq.Add(1))
			sessions.Store(sid, true)
			w.Header().Set("Mcp-Session-Id", sid)
			writeRPC(map[string]any{
				"protocolVersion": "2025-06-18",
				"serverInfo":      map[string]any{"name": "test-mcp", "version": "1.0.0"},
				"capabilities":    map[string]any{"tools": map[string]any{}},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			if sid := r.Header.Get("Mcp-Session-Id"); sid == "" {
				missingSess.Add(1)
			}
			readOnly := true
			notReadOnly := false
			writeRPC(map[string]any{
				"tools": []map[string]any{
					{
						"name":        "get_status",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
						"annotations": map[string]any{"readOnlyHint": readOnly},
					},
					{
						"name":        "delete_everything",
						"inputSchema": map[string]any{"type": "object"},
					},
					{
						"name":        "write_record",
						"inputSchema": map[string]any{"type": "object"},
						"annotations": map[string]any{"readOnlyHint": notReadOnly},
					},
				},
			})
		case "tools/call":
			sid := r.Header.Get("Mcp-Session-Id")
			if sid == "" {
				missingSess.Add(1)
			}
			var p struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.Name == "delete_everything" || p.Name == "write_record" {
				mutatingCalls.Add(1)
			}
			if p.Name == "get_status" {
				safeCalls.Add(1)
			}
			writeRPC(map[string]any{
				"content": []map[string]any{{"type": "text", "text": `{"ok":true}`}},
			})
		default:
			http.Error(w, "unknown method", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	bus := events.NewBus()
	evLog := events.NewLog(256)
	bus.Subscribe(evLog.AsSubscriber())
	sink := &sliceLifeSink{}

	var progressMsgs []string
	cfg := DefaultConfig()
	cfg.Hit = srv.URL + "/mcp"
	cfg.Protocol = protocol.MCP
	cfg.Terrain = 1
	cfg.Pack = 3
	cfg.Limit = 3
	cfg.MaxPages = 4
	cfg.Until = 5 * time.Second
	cfg.AuthBearer = secrets.New("fake-mcp-test-tok")
	cfg.LBHeaders = []string{"X-Served-By"}
	cfg.Scouts = 1 // must NOT launch browser scouts in non-HTTP mode

	sw, err := New(context.Background(), cfg, Options{
		Bus:      bus,
		LifeSink: sink,
		OnProgress: func(msg string) {
			progressMsgs = append(progressMsgs, msg)
		},
	})
	if err != nil {
		t.Fatalf("swarm.New auto-MCP failed: %v", err)
	}

	wl := sw.MCPWorkload()
	if wl == nil {
		t.Fatal("expected non-nil MCPWorkload()")
	}
	if wl.Server.Name != "test-mcp" || wl.Transport != protocol.MCPStreamableHTTP {
		t.Fatalf("unexpected workload server/transport: %+v", wl)
	}
	if len(wl.Kept) != 1 || wl.Kept[0].Tool != "get_status" {
		t.Fatalf("expected only get_status kept, got %+v", wl.Kept)
	}
	if len(wl.Skipped) != 2 {
		t.Fatalf("expected 2 mutating tools skipped, got %+v", wl.Skipped)
	}
	if len(progressMsgs) == 0 {
		t.Error("expected OnProgress notifications during MCP discovery")
	}

	if err := sw.Run(context.Background()); err != nil {
		t.Fatalf("sw.Run failed: %v", err)
	}

	if missingAuth.Load() != 0 {
		t.Errorf("missing Authorization header on %d requests", missingAuth.Load())
	}
	if missingSess.Load() != 0 {
		t.Errorf("missing Mcp-Session-Id on %d requests", missingSess.Load())
	}
	if mutatingCalls.Load() != 0 {
		t.Errorf("mutating tools must never be called, got %d", mutatingCalls.Load())
	}
	// 1 probe init + 3 lemming inits = 4 total initializations (session reused across all 4 calls per lemming).
	if got := initCount.Load(); got != 4 {
		t.Errorf("initialize calls = %d, want 4 (1 probe + 3 persistent lemming sessions)", got)
	}
	// 1 probe call + 3 lemmings * 4 visits = 13 safe calls.
	if got := safeCalls.Load(); got != 13 {
		t.Errorf("get_status calls = %d, want 13", got)
	}
	if got := deleteCount.Load(); got != 4 {
		t.Errorf("session DELETE teardowns = %d, want 4", got)
	}
	if got := sw.Metrics().TotalVisits.Load(); got != 12 {
		t.Errorf("TotalVisits = %d, want 12", got)
	}
	if got := sw.Metrics().FailedVisits.Load(); got != 0 {
		t.Errorf("FailedVisits = %d, want 0", got)
	}

	var mcpEvents int
	for _, ev := range evLog.Snapshot() {
		if ev.Kind == events.VisitComplete {
			mcpEvents++
			if ev.Protocol != protocol.MCP {
				t.Errorf("event Protocol = %q, want mcp", ev.Protocol)
			}
			if ev.Operation != "mcp:tools/call:get_status" {
				t.Errorf("event Operation = %q, want mcp:tools/call:get_status", ev.Operation)
			}
			if ev.Backend != "mcp-node-a" {
				t.Errorf("event Backend = %q, want mcp-node-a", ev.Backend)
			}
		}
	}
	if mcpEvents != 12 {
		t.Errorf("VisitComplete events = %d, want 12", mcpEvents)
	}
}

func TestMCP_ToolFailureForcesHTTPOnlyForensics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "s1")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"protocolVersion": "2025-06-18", "serverInfo": map[string]any{"name": "err-mcp"}},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": "boom"}},
				},
			})
		}
	}))
	defer srv.Close()

	store := forensics.NewStore(10, 5)
	capStub := &recordingCapturer{}
	coord := forensics.NewCoordinator(context.Background(), store, capStub, nil, forensics.CoordinatorConfig{Workers: 1})

	cfg := DefaultConfig()
	cfg.Hit = srv.URL + "/mcp"
	cfg.Protocol = protocol.MCP
	cfg.Terrain = 1
	cfg.Pack = 1
	cfg.Limit = 1
	cfg.MaxPages = 1
	cfg.Until = 3 * time.Second
	cfg.MCPWorkload = &protocol.MCPWorkload{
		Transport: protocol.MCPStreamableHTTP,
		Kept:      []protocol.MCPToolCall{{Method: "tools/call", Tool: "broken_tool", Weight: 1}},
	}

	sw, err := New(context.Background(), cfg, Options{Forensics: coord})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := sw.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDrain()
	_ = coord.DrainAndClose(drainCtx)

	capStub.mu.Lock()
	reqs := append([]forensics.CaptureRequest(nil), capStub.reqs...)
	capStub.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("forensics captures = %d, want 1", len(reqs))
	}
	if !reqs[0].SkipBrowserReplay {
		t.Errorf("expected SkipBrowserReplay=true for MCP failure, got false (reason=%q)", reqs[0].SkipBrowserReason)
	}
}

func TestPlan_ExtractInterpolateChainAndOriginEscapeRejection(t *testing.T) {
	t.Run("concurrent extract and {{var}} chaining without mutation or leakage", func(t *testing.T) {
		var loginSeq atomic.Int64
		var step2Matched atomic.Int64

		mux := http.NewServeMux()
		mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
			n := loginSeq.Add(1)
			tok := fmt.Sprintf("tok-session-%d", n)
			uid := fmt.Sprintf("usr-%d", n)
			csrf := fmt.Sprintf("csrf-%d", n)
			w.Header().Set("X-Session-Token", tok)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"user":{"id":%q},"meta":"csrf=%s;end"}`, uid, csrf)
		})
		mux.HandleFunc("/items/", func(w http.ResponseWriter, r *http.Request) {
			uid := strings.TrimPrefix(r.URL.Path, "/items/")
			num := strings.TrimPrefix(uid, "usr-")
			wantAuth := "Bearer tok-session-" + num
			wantCSRF := "csrf-" + num
			if r.Header.Get("Authorization") != wantAuth {
				http.Error(w, "auth mismatch", http.StatusUnauthorized)
				return
			}
			ck, err := r.Cookie("csrf")
			if err != nil || ck.Value != wantCSRF {
				http.Error(w, "csrf cookie mismatch", http.StatusForbidden)
				return
			}
			var body struct {
				UID string `json:"uid"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.UID != uid {
				http.Error(w, "body mismatch", http.StatusBadRequest)
				return
			}
			step2Matched.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"status":"ok","owner":%q}`, uid)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		yamlDoc := `
name: chain-test
stop-on-fail: true
plan:
  - name: login
    path: /login
    method: POST
    extract:
      - name: tok
        header: X-Session-Token
      - name: uid
        json: user.id
      - name: csrf
        regex: "csrf=([^;]+);"
  - name: fetch-item
    path: /items/{{uid}}
    method: POST
    with-headers:
      - key: Authorization
        value: "Bearer {{tok}}"
      - key: Content-Type
        value: application/json
    with-cookies:
      - name: csrf
        value: "{{csrf}}"
    body: '{"uid":"{{uid}}"}'
    want-json:
      - path: status
        is: ok
`
		plans, err := plan.ParsePlanYAML(strings.NewReader(yamlDoc), "chain", srv.URL, 10)
		if err != nil {
			t.Fatalf("ParsePlanYAML: %v", err)
		}
		suite, err := plan.NewSuite(plans)
		if err != nil {
			t.Fatalf("NewSuite: %v", err)
		}

		sink := &sliceLifeSink{}
		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/"
		cfg.Terrain = 1
		cfg.Pack = 4
		cfg.Limit = 4
		cfg.Until = 5 * time.Second
		cfg.Plan = suite
		cfg.RogueRate = 0

		sw, err := New(context.Background(), cfg, Options{
			LifeSink: sink,
			Pool:     &discovery.URLPool{Origin: srv.URL, URLs: []string{srv.URL + "/"}},
		})
		if err != nil {
			t.Fatalf("swarm.New: %v", err)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("sw.Run: %v", err)
		}

		if got := step2Matched.Load(); got != 4 {
			t.Fatalf("step2 matched = %d, want 4", got)
		}
		if got := sw.Metrics().PlanLemmingsPassed.Load(); got != 4 {
			t.Fatalf("PlanLemmingsPassed = %d, want 4", got)
		}
		// Shared plan template must remain completely untouched (R1).
		if suite.Plans[0].Items[1].Path != "/items/{{uid}}" {
			t.Errorf("shared PlanItem.Path mutated to %q", suite.Plans[0].Items[1].Path)
		}
		if suite.Plans[0].Items[1].WithHeaders[0].Value != "Bearer {{tok}}" {
			t.Errorf("shared PlanItem.WithHeaders mutated to %q", suite.Plans[0].Items[1].WithHeaders[0].Value)
		}
		// CheckResult.Detail must never leak raw extracted secret values (S5).
		for _, ll := range sink.snapshot() {
			for _, v := range ll.Visits {
				for _, chk := range v.Page.Checks {
					if strings.Contains(chk.Detail, "tok-session-") || strings.Contains(chk.Detail, "csrf-") {
						t.Errorf("raw extracted value leaked into CheckResult.Detail: %+v", chk)
					}
				}
			}
		}
	})

	t.Run("runtime origin-escape via extracted variable is rejected", func(t *testing.T) {
		var step2Hits atomic.Int64
		mux := http.NewServeMux()
		mux.HandleFunc("/seed", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			// When interpolated into "/{{slug}}", produces "//evil.example.com/pwn".
			fmt.Fprint(w, `{"slug":"/evil.example.com/pwn"}`)
		})
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			step2Hits.Add(1)
			w.WriteHeader(http.StatusOK)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		yamlDoc := `
name: escape-test
stop-on-fail: true
plan:
  - name: seed
    path: /seed
    extract:
      - name: slug
        json: slug
  - name: escape
    path: /{{slug}}
`
		plans, err := plan.ParsePlanYAML(strings.NewReader(yamlDoc), "escape", srv.URL, 10)
		if err != nil {
			t.Fatalf("ParsePlanYAML: %v", err)
		}
		suite, err := plan.NewSuite(plans)
		if err != nil {
			t.Fatalf("NewSuite: %v", err)
		}

		sink := &sliceLifeSink{}
		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/"
		cfg.Terrain = 1
		cfg.Pack = 1
		cfg.Limit = 1
		cfg.Until = 3 * time.Second
		cfg.Plan = suite
		cfg.RogueRate = 0

		sw, err := New(context.Background(), cfg, Options{
			LifeSink: sink,
			Pool:     &discovery.URLPool{Origin: srv.URL, URLs: []string{srv.URL + "/"}},
		})
		if err != nil {
			t.Fatalf("swarm.New: %v", err)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("sw.Run: %v", err)
		}

		if step2Hits.Load() != 0 {
			t.Errorf("off-origin step should not make any HTTP call, got %d hits", step2Hits.Load())
		}
		logs := sink.snapshot()
		if len(logs) != 1 || len(logs[0].Visits) != 2 {
			t.Fatalf("unexpected lifelogs: %+v", logs)
		}
		v2 := logs[0].Visits[1]
		if !v2.Failed || !errors.Is(v2.Error, ErrOffsiteRedirect) || v2.ErrorKind != "offsite-redirect" {
			t.Fatalf("expected offsite-redirect failure on step 2, got Failed=%v Kind=%q Err=%v", v2.Failed, v2.ErrorKind, v2.Error)
		}
		if logs[0].PlanPassed {
			t.Error("expected PlanPassed == false after origin escape rejection")
		}
	})

	t.Run("runtime origin-escape via scheme construction is rejected", func(t *testing.T) {
		var step2Hits atomic.Int64
		mux := http.NewServeMux()
		mux.HandleFunc("/seed", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"rest":"://evil.example.com/pwn"}`)
		})
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			step2Hits.Add(1)
			w.WriteHeader(http.StatusOK)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		suite, err := plan.NewSuite([]*plan.Plan{{
			Name:       "scheme-escape",
			Weight:     1,
			StopOnFail: true,
			Items: []plan.PlanItem{
				{
					Name: "seed",
					Path: "/seed",
					Extract: []plan.PlanExtract{
						{Name: "rest", JSON: "rest"},
					},
				},
				{
					Name: "escape-scheme",
					Path: "http{{rest}}",
				},
			},
		}})
		if err != nil {
			t.Fatalf("NewSuite: %v", err)
		}

		sink := &sliceLifeSink{}
		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/"
		cfg.Terrain = 1
		cfg.Pack = 1
		cfg.Limit = 1
		cfg.Until = 3 * time.Second
		cfg.Plan = suite
		cfg.RogueRate = 0

		sw, err := New(context.Background(), cfg, Options{
			LifeSink: sink,
			Pool:     &discovery.URLPool{Origin: srv.URL, URLs: []string{srv.URL + "/"}},
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if step2Hits.Load() != 0 {
			t.Errorf("expected 0 off-origin requests, got %d", step2Hits.Load())
		}
		logs := sink.snapshot()
		if len(logs) != 1 || len(logs[0].Visits) != 2 {
			t.Fatalf("unexpected logs: %+v", logs)
		}
		if v2 := logs[0].Visits[1]; !v2.Failed || !errors.Is(v2.Error, ErrOffsiteRedirect) {
			t.Fatalf("expected ErrOffsiteRedirect, got Failed=%v Err=%v", v2.Failed, v2.Error)
		}
	})

	t.Run("missing variable fails closed without network request", func(t *testing.T) {
		var hits atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		yamlDoc := `
name: missing-var
stop-on-fail: true
plan:
  - name: uses-unset
    path: /items/{{does_not_exist}}
`
		plans, err := plan.ParsePlanYAML(strings.NewReader(yamlDoc), "missing", srv.URL, 10)
		if err != nil {
			t.Fatalf("ParsePlanYAML: %v", err)
		}
		suite, err := plan.NewSuite(plans)
		if err != nil {
			t.Fatalf("NewSuite: %v", err)
		}

		sink := &sliceLifeSink{}
		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/"
		cfg.Terrain = 1
		cfg.Pack = 1
		cfg.Limit = 1
		cfg.Until = 3 * time.Second
		cfg.Plan = suite
		cfg.RogueRate = 0

		sw, err := New(context.Background(), cfg, Options{
			LifeSink: sink,
			Pool:     &discovery.URLPool{Origin: srv.URL, URLs: []string{srv.URL + "/"}},
		})
		if err != nil {
			t.Fatalf("swarm.New: %v", err)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("sw.Run: %v", err)
		}
		if hits.Load() != 0 {
			t.Errorf("expected 0 hits on missing variable, got %d", hits.Load())
		}
		logs := sink.snapshot()
		if len(logs) != 1 || len(logs[0].Visits) != 1 {
			t.Fatalf("unexpected logs: %+v", logs)
		}
		v := logs[0].Visits[0]
		if !v.Failed || v.ErrorKind != "var-interpolate" {
			t.Fatalf("expected var-interpolate failure, got Failed=%v ErrorKind=%q Err=%v", v.Failed, v.ErrorKind, v.Error)
		}
	})
}

func TestSwarm_WebSocket_PersistentExchangeAndFrameCounters(t *testing.T) {
	var (
		handshakes atomic.Int64
		exchanges  atomic.Int64
	)

	wsServer := websocket.Server{
		Handshake: func(cfg *websocket.Config, req *http.Request) error {
			if cfg.Header == nil {
				cfg.Header = make(http.Header)
			}
			cfg.Header.Set("X-Backend", "ws-edge-1")
			return nil
		},
		Handler: func(conn *websocket.Conn) {
			connID := handshakes.Add(1)
			defer conn.Close()
			for {
				var msg string
				if err := websocket.Message.Receive(conn, &msg); err != nil {
					return
				}
				exchanges.Add(1)
				reply := fmt.Sprintf(`{"echo":%q,"conn":%d}`, msg, connID)
				if err := websocket.Message.Send(conn, reply); err != nil {
					return
				}
			}
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Backend", "ws-edge-1")
		wsServer.ServeHTTP(w, r)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"

	t.Run("CLI persistent WS per lemming and frame counters", func(t *testing.T) {
		handshakes.Store(0)
		exchanges.Store(0)

		bus := events.NewBus()
		evLog := events.NewLog(128)
		bus.Subscribe(evLog.AsSubscriber())
		sink := &sliceLifeSink{}

		cfg := DefaultConfig()
		cfg.Hit = wsURL
		cfg.WSMessage = "ping"
		cfg.WSExpect = `"echo":"ping"`
		cfg.Terrain = 1
		cfg.Pack = 2
		cfg.Limit = 2
		cfg.MaxPages = 3
		cfg.Until = 5 * time.Second
		cfg.LBHeaders = []string{"X-Backend"}

		sw, err := New(context.Background(), cfg, Options{Bus: bus, LifeSink: sink})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if sw.Config().Protocol != protocol.WS {
			t.Fatalf("Protocol = %q, want ws", sw.Config().Protocol)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("Run: %v", err)
		}

		// 2 lemmings, 3 exchanges each = 6 exchanges on only 2 persistent connections!
		if got := handshakes.Load(); got != 2 {
			t.Errorf("WS handshakes = %d, want 2 (persistent per lemming)", got)
		}
		if got := exchanges.Load(); got != 6 {
			t.Errorf("WS exchanges = %d, want 6", got)
		}
		if got := sw.Metrics().WSFramesSent.Load(); got != 6 {
			t.Errorf("Metrics.WSFramesSent = %d, want 6", got)
		}
		if got := sw.Metrics().WSFramesRecv.Load(); got != 6 {
			t.Errorf("Metrics.WSFramesRecv = %d, want 6", got)
		}
		if got := sw.Metrics().FailedVisits.Load(); got != 0 {
			t.Errorf("Metrics.FailedVisits = %d, want 0", got)
		}

		for _, ll := range sink.snapshot() {
			for i := range ll.Visits {
				v := &ll.Visits[i]
				if FailedVisit(v) {
					t.Errorf("expected FailedVisit == false for successful WS visit: %+v", v)
				}
				if v.Protocol != protocol.WS || v.Operation != "ws:/ws" || v.Backend != "ws-edge-1" {
					t.Errorf("unexpected WS visit metadata: proto=%q op=%q backend=%q", v.Protocol, v.Operation, v.Backend)
				}
			}
		}

		var evCount int
		for _, ev := range evLog.Snapshot() {
			if ev.Kind == events.VisitComplete {
				evCount++
				if ev.Protocol != protocol.WS || ev.FramesSent != 1 || ev.FramesRecv != 1 || ev.Backend != "ws-edge-1" {
					t.Errorf("unexpected WS event: %+v", ev)
				}
			}
		}
		if evCount != 6 {
			t.Errorf("VisitComplete events = %d, want 6", evCount)
		}
	})

	t.Run("YAML WS plan with extract, interpolation, and ws-close", func(t *testing.T) {
		handshakes.Store(0)
		yamlDoc := `
name: ws-plan
protocol: ws
stop-on-fail: true
plan:
  - name: hello
    ws-send: "hello"
    ws-expect: "hello"
    extract:
      - name: cid
        json: conn
  - name: followup
    ws-send: "conn-{{cid}}"
    ws-expect: "conn-{{cid}}"
    ws-close: true
`
		plans, err := plan.ParsePlanYAML(strings.NewReader(yamlDoc), "ws", wsURL, 10)
		if err != nil {
			t.Fatalf("ParsePlanYAML: %v", err)
		}
		suite, err := plan.NewSuite(plans)
		if err != nil {
			t.Fatalf("NewSuite: %v", err)
		}

		cfg := DefaultConfig()
		cfg.Hit = wsURL
		cfg.Terrain = 1
		cfg.Pack = 1
		cfg.Limit = 1
		cfg.Until = 5 * time.Second
		cfg.Plan = suite
		cfg.RogueRate = 0

		// Step 2 ws-expect contains literal "{{cid}}", while ws-send interpolates it.
		// Verify ws-send interpolated conn id and ws-close cleanly closed after step 2.
		suite.Plans[0].Items[1].WSExpect = "conn-1"

		sw, err := New(context.Background(), cfg, Options{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := handshakes.Load(); got != 1 {
			t.Errorf("WS handshakes = %d, want 1", got)
		}
		if got := sw.Metrics().PlanLemmingsPassed.Load(); got != 1 {
			t.Errorf("PlanLemmingsPassed = %d, want 1", got)
		}
		if got := sw.Metrics().WSFramesSent.Load(); got != 2 {
			t.Errorf("WSFramesSent = %d, want 2", got)
		}
	})
}

func TestSwarm_SSE_StreamingTTFEAndCounters(t *testing.T) {
	var (
		mu              sync.Mutex
		seenLastEventID []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenLastEventID = append(seenLastEventID, r.Header.Get("Last-Event-ID"))
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Backend", "sse-node-7")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		eventsToSend := []struct {
			id, ev, data string
		}{
			{"1", "ready", `{"seq":1,"status":"up"}`},
			{"2", "tick", `{"seq":2}`},
			{"3", "done", `{"seq":3,"final":"yes"}`},
		}
		for _, item := range eventsToSend {
			fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", item.id, item.ev, item.data)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	t.Run("CLI SSE stream counts events, TTFE, and Last-Event-ID", func(t *testing.T) {
		mu.Lock()
		seenLastEventID = nil
		mu.Unlock()

		bus := events.NewBus()
		evLog := events.NewLog(128)
		bus.Subscribe(evLog.AsSubscriber())
		sink := &sliceLifeSink{}

		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/events"
		cfg.SSEMaxEvents = 3
		cfg.Terrain = 1
		cfg.Pack = 2
		cfg.Limit = 2
		cfg.MaxPages = 2
		cfg.Until = 5 * time.Second
		cfg.LBHeaders = []string{"X-Backend"}

		sw, err := New(context.Background(), cfg, Options{Bus: bus, LifeSink: sink})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if sw.Config().Protocol != protocol.SSE {
			t.Fatalf("Protocol = %q, want sse", sw.Config().Protocol)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("Run: %v", err)
		}

		if got := sw.Metrics().SSEEvents.Load(); got != 12 {
			t.Errorf("Metrics.SSEEvents = %d, want 12 (2 lemmings * 2 visits * 3 events)", got)
		}
		if got := sw.Metrics().FailedVisits.Load(); got != 0 {
			t.Errorf("Metrics.FailedVisits = %d, want 0", got)
		}

		for _, ll := range sink.snapshot() {
			for _, v := range ll.Visits {
				if v.Protocol != protocol.SSE || v.Operation != "sse:/events" || v.Backend != "sse-node-7" {
					t.Errorf("unexpected SSE visit metadata: proto=%q op=%q backend=%q", v.Protocol, v.Operation, v.Backend)
				}
				if v.SSEEvents != 3 {
					t.Errorf("visit SSEEvents = %d, want 3", v.SSEEvents)
				}
				if v.TTFE <= 0 {
					t.Errorf("expected TTFE > 0, got %s", v.TTFE)
				}
			}
		}

		// Each of the 2 lemmings visits twice: first with "", second with "3".
		mu.Lock()
		gotIDs := append([]string(nil), seenLastEventID...)
		mu.Unlock()
		resumed := 0
		for _, id := range gotIDs {
			if id == "3" {
				resumed++
			}
		}
		if resumed != 2 {
			t.Errorf("expected 2 resumed visits with Last-Event-ID=3, got %d (%v)", resumed, gotIDs)
		}

		var evCount int
		for _, ev := range evLog.Snapshot() {
			if ev.Kind == events.VisitComplete {
				evCount++
				if ev.Protocol != protocol.SSE || ev.SSEEvents != 3 || ev.Backend != "sse-node-7" {
					t.Errorf("unexpected SSE event: %+v", ev)
				}
			}
		}
		if evCount != 4 {
			t.Errorf("VisitComplete events = %d, want 4", evCount)
		}
	})

	t.Run("YAML SSE plan with want-event (non-last) and extract", func(t *testing.T) {
		yamlDoc := `
name: sse-plan
protocol: sse
stop-on-fail: true
plan:
  - name: watch
    path: /events
    sse-events: 3
    want-event: ready
    want-json:
      - path: final
        is: "yes"
    extract:
      - name: last_seq
        json: seq
`
		plans, err := plan.ParsePlanYAML(strings.NewReader(yamlDoc), "sse", srv.URL, 10)
		if err != nil {
			t.Fatalf("ParsePlanYAML: %v", err)
		}
		suite, err := plan.NewSuite(plans)
		if err != nil {
			t.Fatalf("NewSuite: %v", err)
		}

		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/events"
		cfg.Terrain = 1
		cfg.Pack = 1
		cfg.Limit = 1
		cfg.Until = 5 * time.Second
		cfg.Plan = suite
		cfg.RogueRate = 0

		sw, err := New(context.Background(), cfg, Options{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := sw.Metrics().PlanLemmingsPassed.Load(); got != 1 {
			t.Errorf("PlanLemmingsPassed = %d, want 1", got)
		}
	})

	t.Run("SSE cancellation mid-stream exits cleanly", func(t *testing.T) {
		started := make(chan struct{})
		blockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, "id: 1\nevent: tick\ndata: ok\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-started:
			default:
				close(started)
			}
			<-r.Context().Done()
		}))
		defer blockSrv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		cfg := DefaultConfig()
		cfg.Hit = blockSrv.URL + "/stream"
		cfg.Protocol = protocol.SSE
		cfg.SSEMaxEvents = 10
		cfg.Terrain = 1
		cfg.Pack = 1
		cfg.Limit = 1
		cfg.MaxPages = 1
		cfg.Until = 5 * time.Second

		sw, err := New(ctx, cfg, Options{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		done := make(chan error, 1)
		go func() {
			done <- sw.Run(ctx)
		}()

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("SSE stream did not start")
		}
		cancel()

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Run after cancel: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Swarm.Run did not exit promptly after context cancellation")
		}
		if got := sw.Metrics().CancelledVisits.Load(); got != 1 {
			t.Errorf("CancelledVisits = %d, want 1", got)
		}
		if got := sw.Metrics().FailedVisits.Load(); got != 0 {
			t.Errorf("FailedVisits = %d, want 0 (cancelled visit must not count as failed)", got)
		}
	})
}

func TestPlan_MCP_ExtractAndInterpolateArgs(t *testing.T) {
	var seenQueries sync.Map
	var seq atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Served-By", "mcp-plan-node")
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", fmt.Sprintf("ps-%d", seq.Add(1)))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"protocolVersion": "2025-06-18", "serverInfo": map[string]any{"name": "plan-mcp"}},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			if req.Params.Name == "list_projects" {
				proj := fmt.Sprintf("proj-%d", seq.Add(1))
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"result": map[string]any{"projects": []string{proj}},
				})
				return
			}
			if req.Params.Name == "search_project" {
				p, _ := req.Params.Arguments["project"].(string)
				seenQueries.Store(p, true)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"result": map[string]any{"found": p},
				})
				return
			}
			http.Error(w, "unknown tool", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	yamlDoc := `
name: mcp-chain
protocol: mcp
stop-on-fail: true
plan:
  - name: list
    mcp-tool: list_projects
    extract:
      - name: proj
        json: result.projects.0
  - name: search
    mcp-tool: search_project
    mcp-args:
      project: "{{proj}}"
    want-json:
      - path: result.found
        begins-with: "proj-"
`
	plans, err := plan.ParsePlanYAML(strings.NewReader(yamlDoc), "mcp", srv.URL+"/mcp", 10)
	if err != nil {
		t.Fatalf("ParsePlanYAML: %v", err)
	}
	suite, err := plan.NewSuite(plans)
	if err != nil {
		t.Fatalf("NewSuite: %v", err)
	}

	cfg := DefaultConfig()
	cfg.Hit = srv.URL + "/mcp"
	cfg.Terrain = 1
	cfg.Pack = 3
	cfg.Limit = 3
	cfg.Until = 5 * time.Second
	cfg.Plan = suite
	cfg.RogueRate = 0

	sw, err := New(context.Background(), cfg, Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := sw.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := sw.Metrics().PlanLemmingsPassed.Load(); got != 3 {
		t.Errorf("PlanLemmingsPassed = %d, want 3", got)
	}
	// Shared MCPArgs template must never be mutated (R1).
	if got := suite.Plans[0].Items[1].MCPArgs["project"]; got != "{{proj}}" {
		t.Errorf("shared MCPArgs mutated to %v, want {{proj}}", got)
	}
	count := 0
	seenQueries.Range(func(_, _ any) bool { count++; return true })
	if count != 3 {
		t.Errorf("expected 3 distinct interpolated project queries, got %d", count)
	}
}
