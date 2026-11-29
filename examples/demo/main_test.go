package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/reflection/grpc_reflection_v1alpha"

	"github.com/andreimerlescu/lemmings/v2/internal/plan"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/swarm"
)

func TestArcadeAuthEndpoints(t *testing.T) {
	a := &arcade{chaos: 0, capacity: 0}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()

	// 1. Unauthenticated /profile tells visitor to sign in.
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	resp, err := client.Get(srv.URL + "/profile")
	if err != nil {
		t.Fatal(err)
	}
	body := readAllStr(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "You must be signed in to perform this action.") {
		t.Fatalf("unauth /profile: status=%d body=%q", resp.StatusCode, body)
	}

	// 2. Missing credentials on POST /login return 401.
	resp, err = client.PostForm(srv.URL+"/login", url.Values{"username": {"player1"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = readAllStr(t, resp)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing password status=%d, want 401", resp.StatusCode)
	}

	// 3. Form POST /login sets cookies + X-Arcade-Session and returns 200.
	resp, err = client.PostForm(srv.URL+"/login", url.Values{"username": {"player1"}, "password": {"secret"}})
	if err != nil {
		t.Fatal(err)
	}
	body = readAllStr(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Welcome player1!") {
		t.Fatalf("form POST /login: status=%d body=%q", resp.StatusCode, body)
	}
	if got := resp.Header.Get("X-Arcade-Session"); got != "arcade-player1" {
		t.Fatalf("X-Arcade-Session = %q, want arcade-player1", got)
	}

	// 4. Authenticated /profile greets user.
	resp, err = client.Get(srv.URL + "/profile")
	if err != nil {
		t.Fatal(err)
	}
	body = readAllStr(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Welcome player1!") {
		t.Fatalf("auth /profile: status=%d body=%q", resp.StatusCode, body)
	}

	// 5. GET /logout clears auth cookies and redirects 303 to /.
	noRedir := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err = noRedir.Get(srv.URL + "/logout")
	if err != nil {
		t.Fatal(err)
	}
	_ = readAllStr(t, resp)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("GET /logout: status=%d location=%q", resp.StatusCode, resp.Header.Get("Location"))
	}

	resp, err = client.Get(srv.URL + "/profile")
	if err != nil {
		t.Fatal(err)
	}
	body = readAllStr(t, resp)
	if !strings.Contains(body, "You must be signed in to perform this action.") {
		t.Fatalf("/profile after logout should be unauthenticated: %q", body)
	}

	// 6. JSON POST /login also succeeds.
	jsonJar, _ := cookiejar.New(nil)
	jsonClient := &http.Client{Jar: jsonJar}
	resp, err = jsonClient.Post(srv.URL+"/login", "application/json", strings.NewReader(`{"username":"jsonuser","password":"pw"}`))
	if err != nil {
		t.Fatal(err)
	}
	body = readAllStr(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Welcome jsonuser!") || resp.Header.Get("X-Arcade-Session") != "arcade-jsonuser" {
		t.Fatalf("JSON POST /login: status=%d header=%q body=%q", resp.StatusCode, resp.Header.Get("X-Arcade-Session"), body)
	}

	// 7. POST /magic-unicorn-pixie-dust returns 404.
	resp, err = jsonClient.Post(srv.URL+"/magic-unicorn-pixie-dust", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = readAllStr(t, resp)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /magic-unicorn-pixie-dust status=%d, want 404", resp.StatusCode)
	}
}

func TestExamplePlansParseAndRunAgainstArcade(t *testing.T) {
	a := &arcade{chaos: 0, capacity: 0, eventInterval: 5 * time.Millisecond}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	defer a.closeAllWS()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", srv.URL, err)
	}
	wsBaseURL := "ws://" + u.Host

	planFiles, err := filepath.Glob(filepath.Join("..", "plans", "*.yaml"))
	if err != nil || len(planFiles) < 9 {
		t.Fatalf("expected >= 9 example YAML plans, got %v (err=%v)", planFiles, err)
	}
	for _, f := range planFiles {
		base := filepath.Base(f)
		hit := srv.URL + "/"
		switch {
		case strings.HasPrefix(base, "grpc-"):
			hit = "grpc://127.0.0.1:9095"
		case base == "graphicle-mcp.yaml":
			hit = srv.URL + "/mcp"
		case base == "rpc-loadbalancer.yaml":
			hit = srv.URL + "/rpc"
		case base == "websocket-arcade.yaml":
			hit = wsBaseURL + "/ws"
		case base == "sse-telemetry.yaml":
			hit = srv.URL + "/events"
		}
		suite, err := plan.LoadSuite(f, hit, plan.DefaultMaxPlanItems)
		if err != nil {
			t.Errorf("plan %s failed LoadSuite(%q): %v", f, hit, err)
		} else if suite == nil || len(suite.Plans) == 0 {
			t.Errorf("plan %s returned empty suite", f)
		}
	}

	// Verify all Neon Arcade example plans pass 100% against Neon Arcade (chaos=0),
	// covering HTTP auth/personas plus v2.1 JSON-RPC, WebSocket, and SSE workflows.
	livePlans := []struct {
		name      string
		hit       string
		pack      int64
		maxPages  int
		connMode  string
		lbHeaders []string
	}{
		{name: "neon-arcade-auth.yaml", hit: srv.URL + "/", pack: 10},
		{name: "neon-arcade-personas.yaml", hit: srv.URL + "/", pack: 10},
		{
			name:      "rpc-loadbalancer.yaml",
			hit:       srv.URL + "/rpc",
			pack:      6,
			maxPages:  6, // 2 full loops of the 3-step looping plan
			connMode:  swarm.ConnModeFresh,
			lbHeaders: []string{"X-Served-By"},
		},
		{
			name:      "websocket-arcade.yaml",
			hit:       wsBaseURL + "/ws",
			pack:      6,
			maxPages:  6, // 2 full loops of the 3-step looping plan (including ws-close)
			lbHeaders: []string{"X-Served-By"},
		},
		{
			name:      "sse-telemetry.yaml",
			hit:       srv.URL + "/events",
			pack:      4,
			maxPages:  4, // 2 full loops of the 2-step looping plan
			lbHeaders: []string{"X-Served-By"},
		},
	}
	for _, tc := range livePlans {
		t.Run(tc.name, func(t *testing.T) {
			cfg := swarm.DefaultConfig()
			cfg.Hit = tc.hit
			cfg.Terrain = 1
			cfg.Pack = tc.pack
			cfg.Limit = int(tc.pack)
			cfg.Until = 5 * time.Second
			cfg.Ramp = 20 * time.Millisecond
			cfg.ThinkMin = 1 * time.Millisecond
			cfg.ThinkMax = 5 * time.Millisecond
			cfg.MaxPages = tc.maxPages
			cfg.PlanFile = filepath.Join("..", "plans", tc.name)
			cfg.RogueRate = 0
			if tc.connMode != "" {
				cfg.ConnMode = tc.connMode
			}
			if len(tc.lbHeaders) > 0 {
				cfg.LBHeaders = tc.lbHeaders
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate %s: %v", tc.name, err)
			}
			sw, err := swarm.New(t.Context(), cfg, swarm.Options{})
			if err != nil {
				t.Fatalf("swarm.New %s: %v", tc.name, err)
			}
			if err := sw.Run(t.Context()); err != nil {
				t.Fatalf("swarm.Run %s: %v", tc.name, err)
			}
			passed := sw.Metrics().PlanLemmingsPassed.Load()
			failed := sw.Metrics().PlanLemmingsFailed.Load()
			if passed != tc.pack || failed != 0 {
				t.Fatalf("%s: passed=%d failed=%d, want %d/0", tc.name, passed, failed, tc.pack)
			}
		})
	}
}

func readAllStr(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			sb.Write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	return sb.String()
}

type sseEvent struct {
	ID    string
	Event string
	Data  string
}

func readSSEEvent(r *bufio.Reader) (sseEvent, error) {
	var ev sseEvent
	var dataLines []string
	gotField := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) && (gotField || len(dataLines) > 0) {
				ev.Data = strings.Join(dataLines, "\n")
				return ev, nil
			}
			return sseEvent{}, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if gotField || len(dataLines) > 0 {
				ev.Data = strings.Join(dataLines, "\n")
				return ev, nil
			}
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val = strings.TrimPrefix(val, " ")
		switch key {
		case "id":
			ev.ID = val
			gotField = true
		case "event":
			ev.Event = val
			gotField = true
		case "data":
			dataLines = append(dataLines, val)
			gotField = true
		}
	}
}

func postJSON(t *testing.T, client *http.Client, targetURL, body string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, targetURL, strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest POST %s: %v", targetURL, err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do POST %s: %v", targetURL, err)
	}
	return resp, readAllStr(t, resp)
}

func TestParseFlagsValidation(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		cfg, err := parseFlags(nil)
		if err != nil {
			t.Fatalf("parseFlags(nil) err = %v", err)
		}
		if cfg.addr != "127.0.0.1:8080" || cfg.grpcAddr != "" || cfg.chaos != 0.5 || cfg.room != 6 || cfg.mcpSlots != 8 || cfg.lbSkew != 0.0 {
			t.Fatalf("parseFlags(nil) = %+v, unexpected defaults", cfg)
		}
	})

	t.Run("valid custom flags", func(t *testing.T) {
		cfg, err := parseFlags([]string{"-addr", "[::1]:9090", "-grpc-addr", "127.0.0.1:9095", "-chaos", "0", "-room", "0", "-mcp-slots", "16", "-lb-skew", "0.75"})
		if err != nil {
			t.Fatalf("parseFlags valid err = %v", err)
		}
		if cfg.addr != "[::1]:9090" || cfg.grpcAddr != "127.0.0.1:9095" || cfg.mcpSlots != 16 || cfg.lbSkew != 0.75 {
			t.Fatalf("parseFlags valid = %+v", cfg)
		}
	})

	t.Run("valid grpc loopback forms", func(t *testing.T) {
		for _, addr := range []string{"127.0.0.1:9095", "[::1]:9095", "localhost:9095"} {
			cfg, err := parseFlags([]string{"-grpc-addr", addr})
			if err != nil {
				t.Fatalf("parseFlags(-grpc-addr %q) err = %v", addr, err)
			}
			if cfg.grpcAddr != addr {
				t.Fatalf("cfg.grpcAddr = %q, want %q", cfg.grpcAddr, addr)
			}
		}
	})

	invalid := []struct {
		name string
		args []string
	}{
		{name: "non-loopback 0.0.0.0", args: []string{"-addr", "0.0.0.0:8080"}},
		{name: "non-loopback lan", args: []string{"-addr", "192.168.1.10:8080"}},
		{name: "grpc non-loopback 0.0.0.0", args: []string{"-grpc-addr", "0.0.0.0:9095"}},
		{name: "grpc non-loopback lan", args: []string{"-grpc-addr", "192.168.1.10:9095"}},
		{name: "grpc non-loopback hostname", args: []string{"-grpc-addr", "example.test:9095"}},
		{name: "grpc invalid host:port", args: []string{"-grpc-addr", "not-a-host-port"}},
		{name: "mcp-slots zero", args: []string{"-mcp-slots", "0"}},
		{name: "mcp-slots negative", args: []string{"-mcp-slots", "-2"}},
		{name: "mcp-slots over cap", args: []string{"-mcp-slots", "100000"}},
		{name: "lb-skew negative", args: []string{"-lb-skew", "-0.1"}},
		{name: "lb-skew over 1", args: []string{"-lb-skew", "1.2"}},
		{name: "lb-skew NaN", args: []string{"-lb-skew", "NaN"}},
		{name: "chaos negative", args: []string{"-chaos", "-0.5"}},
		{name: "room negative", args: []string{"-room", "-1"}},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseFlags(tt.args); err == nil {
				t.Fatalf("parseFlags(%v) error = nil, want non-nil", tt.args)
			}
		})
	}
}

func TestMCPStreamableHTTP(t *testing.T) {
	a := &arcade{chaos: 0, capacity: 0, mcpSlots: 4, mcpWorkDelay: 5 * time.Millisecond}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	client := srv.Client()

	// 1. initialize issues Mcp-Session-Id and returns protocol metadata.
	resp, body := postJSON(t, client, srv.URL+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	sessionID := resp.Header.Get("Mcp-Session-Id")
	if !strings.HasPrefix(sessionID, "mcp-") {
		t.Fatalf("Mcp-Session-Id = %q, want prefix mcp-", sessionID)
	}
	if node := resp.Header.Get("X-Served-By"); !slices.Contains(backendNodes[:], node) {
		t.Fatalf("X-Served-By = %q, want one of %v", node, backendNodes)
	}
	var initResp struct {
		JSONRPC string              `json:"jsonrpc"`
		ID      int                 `json:"id"`
		Result  mcpInitializeResult `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &initResp); err != nil {
		t.Fatalf("unmarshal initialize: %v (body=%s)", err, body)
	}
	if initResp.Result.ProtocolVersion != "2025-06-18" ||
		initResp.Result.ServerInfo.Name != "neon-arcade-mcp" ||
		initResp.Result.ServerInfo.Version != "2.1.0" ||
		initResp.Result.Capabilities.Tools == nil ||
		initResp.Result.Capabilities.Resources == nil {
		t.Fatalf("initialize result = %+v, unexpected", initResp.Result)
	}

	// 2. initialize preserves caller-supplied Mcp-Session-Id.
	resp, _ = postJSON(t, client, srv.URL+"/mcp", `{"jsonrpc":"2.0","id":"init-2","method":"initialize"}`, map[string]string{
		"Mcp-Session-Id": "custom-session-42",
	})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Mcp-Session-Id") != "custom-session-42" {
		t.Fatalf("preserve session: status=%d header=%q", resp.StatusCode, resp.Header.Get("Mcp-Session-Id"))
	}

	// 3. notifications/initialized returns 202 Accepted.
	resp, _ = postJSON(t, client, srv.URL+"/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, map[string]string{
		"Mcp-Session-Id": sessionID,
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("notifications/initialized status = %d, want 202", resp.StatusCode)
	}

	// 4. ping returns {}.
	resp, body = postJSON(t, client, srv.URL+"/mcp", `{"jsonrpc":"2.0","id":2,"method":"ping"}`, map[string]string{
		"Mcp-Session-Id": sessionID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ping status = %d, want 200", resp.StatusCode)
	}
	var pingResp struct {
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &pingResp); err != nil || len(pingResp.Result) != 0 || pingResp.Result == nil {
		t.Fatalf("ping body = %s, want empty object result", body)
	}

	// 5. tools/list returns exact 4 tools with read-only & destructive annotations.
	resp, body = postJSON(t, client, srv.URL+"/mcp", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, map[string]string{
		"Mcp-Session-Id": sessionID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list status = %d, want 200", resp.StatusCode)
	}
	var toolsResp struct {
		Result mcpToolsListResult `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &toolsResp); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	if len(toolsResp.Result.Tools) != 4 {
		t.Fatalf("tools/list count = %d, want 4", len(toolsResp.Result.Tools))
	}
	byName := make(map[string]mcpTool, 4)
	for _, tool := range toolsResp.Result.Tools {
		byName[tool.Name] = tool
	}
	wantEnum := []string{"outrun", "laser", "pixel", "vapor", "cosmic"}
	if g, ok := byName["arcade_list_games"]; !ok || g.Annotations.ReadOnlyHint == nil || !*g.Annotations.ReadOnlyHint || len(g.InputSchema.Required) != 0 {
		t.Fatalf("arcade_list_games = %+v", g)
	}
	if q, ok := byName["arcade_query_scores"]; !ok || q.Annotations.ReadOnlyHint == nil || !*q.Annotations.ReadOnlyHint ||
		!slices.Equal(q.InputSchema.Required, []string{"game"}) || !slices.Equal(q.InputSchema.Properties["game"].Enum, wantEnum) {
		t.Fatalf("arcade_query_scores = %+v", q)
	}
	if c, ok := byName["arcade_cabinet_info"]; !ok || c.Annotations.ReadOnlyHint == nil || !*c.Annotations.ReadOnlyHint ||
		!slices.Equal(c.InputSchema.Required, []string{"query"}) || c.InputSchema.Properties["query"].Type != "string" {
		t.Fatalf("arcade_cabinet_info = %+v", c)
	}
	if r, ok := byName["arcade_reset_scores"]; !ok ||
		r.Annotations.ReadOnlyHint == nil || *r.Annotations.ReadOnlyHint != false ||
		r.Annotations.DestructiveHint == nil || !*r.Annotations.DestructiveHint ||
		len(r.InputSchema.Required) != 0 {
		t.Fatalf("arcade_reset_scores = %+v, want readOnlyHint=false destructiveHint=true", r)
	}

	// 6. resources/list & resources/read (arcade://catalog).
	resp, body = postJSON(t, client, srv.URL+"/mcp", `{"jsonrpc":"2.0","id":4,"method":"resources/list"}`, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "arcade://catalog") {
		t.Fatalf("resources/list status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = postJSON(t, client, srv.URL+"/mcp", `{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"arcade://catalog"}}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resources/read status=%d body=%s", resp.StatusCode, body)
	}
	var readRes struct {
		Result mcpResourcesReadResult `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &readRes); err != nil || len(readRes.Result.Contents) != 1 {
		t.Fatalf("resources/read decode err=%v res=%+v", err, readRes)
	}
	var catalog []catalogEntry
	if err := json.Unmarshal([]byte(readRes.Result.Contents[0].Text), &catalog); err != nil || len(catalog) != 5 {
		t.Fatalf("arcade://catalog payload err=%v len=%d", err, len(catalog))
	}

	// 7. tools/call for valid tools and unknown tool (isError: true).
	for _, tc := range []struct {
		name    string
		payload string
		wantErr bool
		wantSub string
	}{
		{name: "list_games", payload: `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"arcade_list_games","arguments":{}}}`, wantSub: "outrun"},
		{name: "query_scores", payload: `{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"arcade_query_scores","arguments":{"game":"outrun"}}}`, wantSub: "999999"},
		{name: "query_scores_bad_game", payload: `{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"arcade_query_scores","arguments":{"game":"unknown"}}}`, wantErr: true, wantSub: "unknown game"},
		{name: "cabinet_info", payload: `{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"arcade_cabinet_info","arguments":{"query":"vapor"}}}`, wantSub: "Vapor Knights"},
		{name: "reset_scores", payload: `{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"arcade_reset_scores","arguments":{}}}`, wantSub: `"reset":true`},
		{name: "unknown_tool", payload: `{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"does_not_exist","arguments":{}}}`, wantErr: true, wantSub: "unknown tool"},
	} {
		t.Run("tool_"+tc.name, func(t *testing.T) {
			resp, body := postJSON(t, client, srv.URL+"/mcp", tc.payload, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.StatusCode, body)
			}
			var callResp struct {
				Result mcpToolCallResult `json:"result"`
			}
			if err := json.Unmarshal([]byte(body), &callResp); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if callResp.Result.IsError != tc.wantErr {
				t.Fatalf("isError = %v, want %v (body=%s)", callResp.Result.IsError, tc.wantErr, body)
			}
			if len(callResp.Result.Content) == 0 || !strings.Contains(callResp.Result.Content[0].Text, tc.wantSub) {
				t.Fatalf("content = %+v, want substring %q", callResp.Result.Content, tc.wantSub)
			}
		})
	}

	// 8. ?sse=1 with Accept: text/event-stream responds as SSE event: message.
	resp, body = postJSON(t, client, srv.URL+"/mcp?sse=1", `{"jsonrpc":"2.0","id":20,"method":"ping"}`, map[string]string{
		"Accept":         "application/json, text/event-stream",
		"Mcp-Session-Id": sessionID,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sse=1 status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("sse=1 Content-Type = %q, want text/event-stream", ct)
	}
	ev, err := readSSEEvent(bufio.NewReader(strings.NewReader(body)))
	if err != nil {
		t.Fatalf("readSSEEvent: %v (raw=%q)", err, body)
	}
	if ev.Event != "message" || !strings.Contains(ev.Data, `"jsonrpc":"2.0"`) || !strings.Contains(ev.Data, `"id":20`) {
		t.Fatalf("sse event = %+v", ev)
	}

	// 9. ?sse=1 WITHOUT Accept: text/event-stream stays application/json.
	resp, _ = postJSON(t, client, srv.URL+"/mcp?sse=1", `{"jsonrpc":"2.0","id":21,"method":"ping"}`, map[string]string{
		"Accept": "application/json",
	})
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("sse=1 without Accept text/event-stream Content-Type = %q, want application/json", ct)
	}

	// 10. DELETE /mcp cleans up session and returns 204.
	delReq, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, srv.URL+"/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	delReq.Header.Set("Mcp-Session-Id", sessionID)
	delResp, err := client.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = readAllStr(t, delResp)
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /mcp status = %d, want 204", delResp.StatusCode)
	}
	if delResp.Header.Get("X-Served-By") == "" {
		t.Fatalf("DELETE /mcp missing X-Served-By")
	}
	a.mcpMu.Lock()
	_, stillPresent := a.mcpSessions[sessionID]
	a.mcpMu.Unlock()
	if stillPresent {
		t.Fatalf("session %q still present after DELETE /mcp", sessionID)
	}

	// 11. Error boundaries: malformed JSON, invalid envelope, oversized body (>1 MiB), bad header.
	resp, body = postJSON(t, client, srv.URL+"/mcp", `{not-json`, nil)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "-32700") {
		t.Fatalf("malformed JSON: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = postJSON(t, client, srv.URL+"/mcp", `{"jsonrpc":"1.0","id":1,"method":"ping"}`, nil)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "-32600") {
		t.Fatalf("bad jsonrpc version: status=%d body=%s", resp.StatusCode, body)
	}
	oversized := `{"jsonrpc":"2.0","id":1,"method":"ping","params":"` + strings.Repeat("a", maxJSONRPCBodyBytes) + `"}`
	resp, _ = postJSON(t, client, srv.URL+"/mcp", oversized, nil)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", resp.StatusCode)
	}
	resp, _ = postJSON(t, client, srv.URL+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{
		"Mcp-Session-Id": "bad session with spaces",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid session header status = %d, want 400", resp.StatusCode)
	}
}

func TestMCPToolCallSlotsAndCancellation(t *testing.T) {
	a := &arcade{chaos: 0, capacity: 0, mcpSlots: 2, mcpWorkDelay: 120 * time.Millisecond}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	client := srv.Client()

	// Saturate both slots concurrently, and cancel a 3rd caller waiting on the semaphore.
	start := make(chan struct{})
	const total = 4
	errCh := make(chan error, total)
	var wg sync.WaitGroup
	t0 := time.Now()
	for i := range total {
		wg.Go(func() {
			<-start
			payload := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"arcade_list_games","arguments":{}}}`, i+1)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/mcp", strings.NewReader(payload))
			if err != nil {
				errCh <- err
				return
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				errCh <- fmt.Errorf("status %d", resp.StatusCode)
				return
			}
			errCh <- nil
		})
	}
	close(start)
	wg.Wait()
	elapsed := time.Since(t0)
	for range total {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent tools/call failed: %v", err)
		}
	}
	// 4 calls at 120ms each across 2 slots must take at least ~2 waves (~200ms+).
	if elapsed < 180*time.Millisecond {
		t.Fatalf("4 calls across 2 slots finished in %v, want >= 180ms (semaphore not enforcing slots)", elapsed)
	}

	// Verify context cancellation unblocks a request waiting on the semaphore and leaks zero slots.
	a.mcpSem <- struct{}{}
	a.mcpSem <- struct{}{}
	cancelCtx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, err := a.execMCPTool(cancelCtx, mcpToolCallParams{Name: "arcade_list_games"}, "arcade-node-1")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("execMCPTool with saturated slots err = %v, want context.DeadlineExceeded", err)
	}
	<-a.mcpSem
	<-a.mcpSem
	if got := len(a.mcpSem); got != 0 {
		t.Fatalf("mcpSem leaked slots: len=%d, want 0", got)
	}
}

func TestMCPLegacySSEAndMessages(t *testing.T) {
	a := &arcade{chaos: 0, capacity: 0, mcpSlots: 4, mcpWorkDelay: 5 * time.Millisecond, maxSSESessions: 2}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	client := srv.Client()

	// 1. Open legacy SSE session and read endpoint event.
	sseCtx, sseCancel := context.WithCancel(t.Context())
	defer sseCancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, srv.URL+"/mcp/sse", nil)
	if err != nil {
		t.Fatal(err)
	}
	sseResp, err := client.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()

	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /mcp/sse status = %d, want 200", sseResp.StatusCode)
	}
	if ct := sseResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("GET /mcp/sse Content-Type = %q", ct)
	}
	if sseResp.Header.Get("X-Served-By") == "" {
		t.Fatalf("GET /mcp/sse missing X-Served-By")
	}

	reader := bufio.NewReader(sseResp.Body)
	epEv, err := readSSEEvent(reader)
	if err != nil {
		t.Fatalf("read endpoint event: %v", err)
	}
	if epEv.Event != "endpoint" || !strings.HasPrefix(epEv.Data, "/mcp/messages?session=sse-") {
		t.Fatalf("endpoint event = %+v", epEv)
	}
	msgURL := srv.URL + epEv.Data

	// 2. Send initialize, notifications/initialized, tools/list, and tools/call via POST /mcp/messages.
	resp, _ := postJSON(t, client, msgURL, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST initialize status = %d, want 202", resp.StatusCode)
	}
	ev1, err := readSSEEvent(reader)
	if err != nil || ev1.Event != "message" || !strings.Contains(ev1.Data, `"protocolVersion":"2025-06-18"`) {
		t.Fatalf("initialize SSE reply err=%v ev=%+v", err, ev1)
	}

	resp, _ = postJSON(t, client, msgURL, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST notifications/initialized status = %d, want 202", resp.StatusCode)
	}

	resp, _ = postJSON(t, client, msgURL, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"arcade_query_scores","arguments":{"game":"laser"}}}`, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST tools/call status = %d, want 202", resp.StatusCode)
	}
	ev2, err := readSSEEvent(reader)
	if err != nil || ev2.Event != "message" || !strings.Contains(ev2.Data, "915420") {
		t.Fatalf("tools/call SSE reply err=%v ev=%+v", err, ev2)
	}

	// 3. Verify bounded session cap (maxSSESessions=2): 2nd succeeds, 3rd returns 503.
	sse2Ctx, sse2Cancel := context.WithCancel(t.Context())
	defer sse2Cancel()
	req2, _ := http.NewRequestWithContext(sse2Ctx, http.MethodGet, srv.URL+"/mcp/sse", nil)
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("2nd GET /mcp/sse status = %d, want 200", resp2.StatusCode)
	}
	epEv2, err := readSSEEvent(bufio.NewReader(resp2.Body))
	if err != nil {
		t.Fatalf("2nd session endpoint read: %v", err)
	}

	resp3, err := client.Get(srv.URL + "/mcp/sse")
	if err != nil {
		t.Fatal(err)
	}
	_ = readAllStr(t, resp3)
	if resp3.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("3rd GET /mcp/sse status = %d, want 503", resp3.StatusCode)
	}

	// 4. Error paths on POST /mcp/messages.
	resp, _ = postJSON(t, client, srv.URL+"/mcp/messages", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing session status = %d, want 400", resp.StatusCode)
	}
	resp, _ = postJSON(t, client, srv.URL+"/mcp/messages?session=sse-doesnotexist", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown session status = %d, want 404", resp.StatusCode)
	}

	// 5. Disconnect cleanup: closing both SSE streams signals sess.done and frees all sessions.
	sid1 := strings.TrimPrefix(epEv.Data, "/mcp/messages?session=")
	sid2 := strings.TrimPrefix(epEv2.Data, "/mcp/messages?session=")
	sess1, ok1 := a.getSSESession(sid1)
	sess2, ok2 := a.getSSESession(sid2)
	if !ok1 || !ok2 {
		t.Fatalf("expected active sessions %q (%v) and %q (%v)", sid1, ok1, sid2, ok2)
	}

	sseCancel()
	sse2Cancel()
	_ = sseResp.Body.Close()
	_ = resp2.Body.Close()

	for _, sess := range []*sseSession{sess1, sess2} {
		select {
		case <-sess.done:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for SSE session %q cleanup", sess.id)
		}
	}
	a.sseMu.Lock()
	remaining := len(a.sseSessions)
	a.sseMu.Unlock()
	if remaining != 0 {
		t.Fatalf("sseSessions remaining after disconnect = %d, want 0", remaining)
	}
	if defaultMaxSSESessions != 512 {
		t.Fatalf("defaultMaxSSESessions = %d, want 512", defaultMaxSSESessions)
	}

	// Posting to a cleaned-up session must return 404.
	resp, _ = postJSON(t, client, msgURL, `{"jsonrpc":"2.0","id":99,"method":"ping"}`, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST after SSE disconnect status = %d, want 404", resp.StatusCode)
	}
}

func TestRPCEndpointAndLBSkew(t *testing.T) {
	t.Run("methods and errors", func(t *testing.T) {
		a := &arcade{chaos: 0, capacity: 0, lbSkew: 0}
		srv := httptest.NewServer(a.routes())
		defer srv.Close()
		client := srv.Client()

		// arcade.ping
		resp, body := postJSON(t, client, srv.URL+"/rpc", `{"jsonrpc":"2.0","id":1,"method":"arcade.ping"}`, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("arcade.ping status=%d body=%s", resp.StatusCode, body)
		}
		var pingOut struct {
			ID     int           `json:"id"`
			Result rpcPingResult `json:"result"`
		}
		if err := json.Unmarshal([]byte(body), &pingOut); err != nil || !pingOut.Result.Pong || pingOut.Result.Node != resp.Header.Get("X-Served-By") {
			t.Fatalf("arcade.ping decode err=%v out=%+v header=%q", err, pingOut, resp.Header.Get("X-Served-By"))
		}

		// arcade.echo
		resp, body = postJSON(t, client, srv.URL+"/rpc", `{"jsonrpc":"2.0","id":"e1","method":"arcade.echo","params":{"coin":2,"tags":["neon"]}}`, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"coin":2`) || !strings.Contains(body, `"neon"`) {
			t.Fatalf("arcade.echo status=%d body=%s", resp.StatusCode, body)
		}

		// arcade.leaderboard (all and filtered)
		resp, body = postJSON(t, client, srv.URL+"/rpc", `{"jsonrpc":"2.0","id":2,"method":"arcade.leaderboard"}`, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "999999") || !strings.Contains(body, "972340") {
			t.Fatalf("arcade.leaderboard status=%d body=%s", resp.StatusCode, body)
		}
		resp, body = postJSON(t, client, srv.URL+"/rpc", `{"jsonrpc":"2.0","id":3,"method":"arcade.leaderboard","params":{"game":"cosmic"}}`, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"game":"cosmic"`) || !strings.Contains(body, "972340") {
			t.Fatalf("arcade.leaderboard filtered status=%d body=%s", resp.StatusCode, body)
		}

		// arcade.fail -> -32000 "simulated arcade fault"
		resp, body = postJSON(t, client, srv.URL+"/rpc", `{"jsonrpc":"2.0","id":4,"method":"arcade.fail"}`, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("arcade.fail status=%d, want 200", resp.StatusCode)
		}
		var failOut jsonRPCResponse
		if err := json.Unmarshal([]byte(body), &failOut); err != nil || failOut.Error == nil ||
			failOut.Error.Code != -32000 || failOut.Error.Message != "simulated arcade fault" {
			t.Fatalf("arcade.fail = %+v (body=%s)", failOut, body)
		}

		// unknown method -> -32601
		resp, body = postJSON(t, client, srv.URL+"/rpc", `{"jsonrpc":"2.0","id":5,"method":"arcade.unknown"}`, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("unknown method status=%d, want 200", resp.StatusCode)
		}
		var unkOut jsonRPCResponse
		if err := json.Unmarshal([]byte(body), &unkOut); err != nil || unkOut.Error == nil || unkOut.Error.Code != -32601 {
			t.Fatalf("unknown method = %+v (body=%s)", unkOut, body)
		}

		// malformed JSON -> 400 -32700
		resp, body = postJSON(t, client, srv.URL+"/rpc", `{bad`, nil)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "-32700") {
			t.Fatalf("malformed rpc status=%d body=%s", resp.StatusCode, body)
		}
	})

	t.Run("balanced X-Served-By at lb-skew 0", func(t *testing.T) {
		a := &arcade{chaos: 0, capacity: 0, lbSkew: 0}
		srv := httptest.NewServer(a.routes())
		defer srv.Close()
		client := srv.Client()

		counts := make(map[string]int, 3)
		for range 90 {
			resp, _ := postJSON(t, client, srv.URL+"/rpc", `{"jsonrpc":"2.0","id":1,"method":"arcade.ping"}`, nil)
			counts[resp.Header.Get("X-Served-By")]++
		}
		for _, node := range backendNodes {
			if counts[node] != 30 {
				t.Fatalf("balanced distribution %v, want 30 each", counts)
			}
		}
	})

	t.Run("skewed X-Served-By at lb-skew 0.7 and 1.0", func(t *testing.T) {
		aFull := &arcade{chaos: 0, capacity: 0, lbSkew: 1.0}
		srvFull := httptest.NewServer(aFull.routes())
		defer srvFull.Close()
		for range 30 {
			resp, _ := postJSON(t, srvFull.Client(), srvFull.URL+"/rpc", `{"jsonrpc":"2.0","id":1,"method":"arcade.ping"}`, nil)
			if got := resp.Header.Get("X-Served-By"); got != "arcade-node-1" {
				t.Fatalf("lb-skew=1.0 X-Served-By = %q, want arcade-node-1", got)
			}
		}

		aSkew := &arcade{chaos: 0, capacity: 0, lbSkew: 0.7}
		srvSkew := httptest.NewServer(aSkew.routes())
		defer srvSkew.Close()
		var mu sync.Mutex
		counts := make(map[string]int, 3)
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				for range 30 {
					resp, _ := postJSON(t, srvSkew.Client(), srvSkew.URL+"/rpc", `{"jsonrpc":"2.0","id":1,"method":"arcade.ping"}`, nil)
					mu.Lock()
					counts[resp.Header.Get("X-Served-By")]++
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		if counts["arcade-node-1"] <= counts["arcade-node-2"]*2 || counts["arcade-node-1"] <= counts["arcade-node-3"]*2 {
			t.Fatalf("lb-skew=0.7 counts = %v, expected strong bias toward arcade-node-1", counts)
		}
	})
}

func TestWebSocketEndpoint(t *testing.T) {
	a := &arcade{chaos: 0, capacity: 0, lbSkew: 0}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()

	// 1. Verify raw RFC 6455 HTTP 101 handshake includes X-Served-By header.
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	rawConn, err := net.DialTimeout("tcp", u.Host, 2*time.Second)
	if err != nil {
		t.Fatalf("dial raw tcp: %v", err)
	}
	hsReq := "GET /ws HTTP/1.1\r\n" +
		"Host: " + u.Host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := rawConn.Write([]byte(hsReq)); err != nil {
		_ = rawConn.Close()
		t.Fatalf("write raw handshake: %v", err)
	}
	hsResp, err := http.ReadResponse(bufio.NewReader(rawConn), &http.Request{Method: http.MethodGet})
	_ = rawConn.Close()
	if err != nil {
		t.Fatalf("read handshake response: %v", err)
	}
	if hsResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("ws handshake status = %d, want 101", hsResp.StatusCode)
	}
	if node := hsResp.Header.Get("X-Served-By"); !slices.Contains(backendNodes[:], node) {
		t.Fatalf("ws handshake X-Served-By = %q, want one of %v", node, backendNodes)
	}

	// 2. Dial with golang.org/x/net/websocket and test JSON-RPC + JSON echo + text echo.
	wsURL := "ws://" + u.Host + "/ws"
	ws, err := websocket.Dial(wsURL, "", srv.URL)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer ws.Close()

	sendRecv := func(in string) string {
		t.Helper()
		if err := websocket.Message.Send(ws, in); err != nil {
			t.Fatalf("ws Send(%q): %v", in, err)
		}
		var out string
		if err := websocket.Message.Receive(ws, &out); err != nil {
			t.Fatalf("ws Receive after %q: %v", in, err)
		}
		return out
	}

	// JSON-RPC arcade.ping
	got := sendRecv(`{"jsonrpc":"2.0","id":1,"method":"arcade.ping"}`)
	if !strings.Contains(got, `"pong":true`) || !strings.Contains(got, `"arcade-node-`) {
		t.Fatalf("ws arcade.ping = %s", got)
	}

	// JSON-RPC arcade.echo
	got = sendRecv(`{"jsonrpc":"2.0","id":2,"method":"arcade.echo","params":{"level":9}}`)
	if !strings.Contains(got, `"level":9`) {
		t.Fatalf("ws arcade.echo = %s", got)
	}

	// JSON-RPC arcade.leaderboard
	got = sendRecv(`{"jsonrpc":"2.0","id":3,"method":"arcade.leaderboard","params":{"game":"pixel"}}`)
	if !strings.Contains(got, "884200") {
		t.Fatalf("ws arcade.leaderboard = %s", got)
	}

	// JSON-RPC arcade.fail
	got = sendRecv(`{"jsonrpc":"2.0","id":4,"method":"arcade.fail"}`)
	if !strings.Contains(got, "-32000") || !strings.Contains(got, "simulated arcade fault") {
		t.Fatalf("ws arcade.fail = %s", got)
	}

	// Non-JSON-RPC JSON object echo
	got = sendRecv(`{"hello":"world"}`)
	var echoObj struct {
		Echo map[string]string `json:"echo"`
		Node string            `json:"node"`
	}
	if err := json.Unmarshal([]byte(got), &echoObj); err != nil || echoObj.Echo["hello"] != "world" || !slices.Contains(backendNodes[:], echoObj.Node) {
		t.Fatalf("ws json echo = %s (err=%v)", got, err)
	}

	// Plain text non-JSON echo
	got = sendRecv("insert coin")
	var echoStr wsEchoString
	if err := json.Unmarshal([]byte(got), &echoStr); err != nil || echoStr.Echo != "insert coin" || !slices.Contains(backendNodes[:], echoStr.Node) {
		t.Fatalf("ws text echo = %s (err=%v)", got, err)
	}

	// 3. Oversized payload (> 64 KiB) terminates that connection cleanly without affecting other clients.
	wsBig, err := websocket.Dial(wsURL, "", srv.URL)
	if err != nil {
		t.Fatalf("websocket.Dial oversized: %v", err)
	}
	defer wsBig.Close()
	_ = websocket.Message.Send(wsBig, strings.Repeat("x", maxWSPayloadBytes+1024))
	var unused string
	if err := websocket.Message.Receive(wsBig, &unused); err == nil {
		t.Fatalf("expected oversized WS frame connection to close, got reply %q", unused)
	}

	// 4. Concurrent WebSocket clients operate cleanly under -race.
	const clients = 6
	errCh := make(chan error, clients)
	var wg sync.WaitGroup
	for i := range clients {
		wg.Go(func() {
			c, err := websocket.Dial(wsURL, "", srv.URL)
			if err != nil {
				errCh <- err
				return
			}
			defer c.Close()
			req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"arcade.ping"}`, i+100)
			if err := websocket.Message.Send(c, req); err != nil {
				errCh <- err
				return
			}
			var reply string
			if err := websocket.Message.Receive(c, &reply); err != nil {
				errCh <- err
				return
			}
			if !strings.Contains(reply, `"pong":true`) {
				errCh <- fmt.Errorf("unexpected reply: %s", reply)
				return
			}
			errCh <- nil
		})
	}
	wg.Wait()
	for range clients {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent ws client: %v", err)
		}
	}
}

func TestSSEEventsTelemetry(t *testing.T) {
	a := &arcade{chaos: 0, capacity: 0, eventInterval: 5 * time.Millisecond}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	client := srv.Client()

	// 1. ?max=3 emits exactly 3 score events with sequential IDs and closes cleanly.
	resp, err := client.Get(srv.URL + "/events?max=3")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /events?max=3 status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", cc)
	}
	node := resp.Header.Get("X-Served-By")
	if !slices.Contains(backendNodes[:], node) {
		t.Fatalf("X-Served-By = %q, want one of %v", node, backendNodes)
	}

	reader := bufio.NewReader(resp.Body)
	var events []sseEvent
	for {
		ev, err := readSSEEvent(reader)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("readSSEEvent: %v", err)
		}
		events = append(events, ev)
	}
	if len(events) != 3 {
		t.Fatalf("got %d SSE events, want 3", len(events))
	}
	for i, ev := range events {
		wantID := fmt.Sprintf("%d", i+1)
		if ev.ID != wantID || ev.Event != "score" {
			t.Fatalf("event[%d] = %+v, want id=%s event=score", i, ev, wantID)
		}
		var payload sseScoreEvent
		if err := json.Unmarshal([]byte(ev.Data), &payload); err != nil {
			t.Fatalf("event[%d] invalid JSON %q: %v", i, ev.Data, err)
		}
		if payload.Game == "" || payload.Score <= 0 || payload.Node != node {
			t.Fatalf("event[%d] payload = %+v, want non-empty game/score and node %q", i, payload, node)
		}
	}

	// 2. Last-Event-ID resumes numbering.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/events?max=2", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Last-Event-ID", "41")
	resp2, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	r2 := bufio.NewReader(resp2.Body)
	evA, err := readSSEEvent(r2)
	if err != nil || evA.ID != "42" {
		t.Fatalf("resumed first event err=%v ev=%+v, want id=42", err, evA)
	}
	evB, err := readSSEEvent(r2)
	if err != nil || evB.ID != "43" {
		t.Fatalf("resumed second event err=%v ev=%+v, want id=43", err, evB)
	}

	// 2b. Boundary Last-Event-ID values (MaxInt64 and MaxUint64) must never overflow or panic.
	for _, tc := range []struct {
		name    string
		lastID  string
		wantIDs []string
	}{
		{
			name:    "MaxInt64",
			lastID:  "9223372036854775807",
			wantIDs: []string{"9223372036854775808", "9223372036854775809", "9223372036854775810"},
		},
		{
			name:    "MaxUint64",
			lastID:  "18446744073709551615",
			wantIDs: []string{"0", "1", "2"},
		},
	} {
		t.Run("LastEventID_"+tc.name, func(t *testing.T) {
			reqEdge, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/events?max=3", nil)
			if err != nil {
				t.Fatal(err)
			}
			reqEdge.Header.Set("Last-Event-ID", tc.lastID)
			respEdge, err := client.Do(reqEdge)
			if err != nil {
				t.Fatal(err)
			}
			defer respEdge.Body.Close()
			if respEdge.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", respEdge.StatusCode)
			}
			rEdge := bufio.NewReader(respEdge.Body)
			for i, wantID := range tc.wantIDs {
				ev, err := readSSEEvent(rEdge)
				if err != nil {
					t.Fatalf("event[%d] read err: %v", i, err)
				}
				if ev.ID != wantID || ev.Event != "score" {
					t.Fatalf("event[%d] = %+v, want id=%s event=score", i, ev, wantID)
				}
				var payload sseScoreEvent
				if err := json.Unmarshal([]byte(ev.Data), &payload); err != nil {
					t.Fatalf("event[%d] json err: %v", i, err)
				}
				if payload.Game == "" || payload.Score < 10000 || payload.Score > 999999 {
					t.Fatalf("event[%d] payload = %+v, want valid game and score in [10000,999999]", i, payload)
				}
			}
		})
	}

	// 3. Default ?max=0 streams until client cancels, leaving zero active eventStreams.
	streamCtx, streamCancel := context.WithCancel(t.Context())
	req3, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, srv.URL+"/events", nil)
	resp3, err := client.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	r3 := bufio.NewReader(resp3.Body)
	if _, err := readSSEEvent(r3); err != nil {
		t.Fatalf("stream first event: %v", err)
	}
	streamCancel()
	_ = resp3.Body.Close()

	// 4. Invalid ?max returns 400.
	respBad, err := client.Get(srv.URL + "/events?max=-5")
	if err != nil {
		t.Fatal(err)
	}
	_ = readAllStr(t, respBad)
	if respBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("GET /events?max=-5 status = %d, want 400", respBad.StatusCode)
	}
}

func grpcMethodNames(specs []protocol.GRPCMethodSpec) []string {
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.FullMethod)
	}
	return out
}

func TestArcadeGRPCServer(t *testing.T) {
	// Reject non-loopback addresses at startGRPCServer boundary.
	if _, _, _, err := startGRPCServer(&arcade{}, "0.0.0.0:0"); err == nil {
		t.Fatal("startGRPCServer(0.0.0.0:0) error = nil, want non-nil")
	}

	a := &arcade{chaos: 0, capacity: 0, mcpSlots: 4, mcpWorkDelay: -1, lbSkew: 0}
	srv, err := newArcadeGRPCServer(a)
	if err != nil {
		t.Fatalf("newArcadeGRPCServer: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	serveErrc := make(chan error, 1)
	go func() {
		serveErrc <- srv.Serve(ln)
	}()
	t.Cleanup(func() {
		stopGRPCServer(srv, 2*time.Second)
		if serr := <-serveErrc; serr != nil {
			t.Errorf("grpc Serve returned error on shutdown: %v", serr)
		}
	})

	client, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
		Target:    "grpc://" + ln.Addr().String(),
		Plaintext: true,
		Auth: protocol.AuthConfig{
			LBHeaders: []string{"X-Served-By"},
			Timeout:   3 * time.Second,
		},
	})
	if err != nil {
		t.Fatalf("NewGRPCClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	// 1. Reflection discovery with allowWrites=false keeps GetStatus, ListGames, GetScore, Health/Check and skips SubmitScore.
	wlRO, err := protocol.DiscoverGRPCWorkload(t.Context(), client, false)
	if err != nil {
		t.Fatalf("DiscoverGRPCWorkload(allowWrites=false): %v", err)
	}
	wantServices := []string{"arcade.v1.ArcadeService", "grpc.health.v1.Health"}
	if !slices.Equal(wlRO.Services, wantServices) {
		t.Fatalf("Services = %v, want %v", wlRO.Services, wantServices)
	}
	keptRO := grpcMethodNames(wlRO.Kept)
	for _, want := range []string{
		"arcade.v1.ArcadeService/GetStatus",
		"arcade.v1.ArcadeService/ListGames",
		"arcade.v1.ArcadeService/GetScore",
		"grpc.health.v1.Health/Check",
	} {
		if !slices.Contains(keptRO, want) {
			t.Errorf("allowWrites=false Kept = %v, missing %q", keptRO, want)
		}
	}
	if slices.Contains(keptRO, "arcade.v1.ArcadeService/SubmitScore") {
		t.Errorf("allowWrites=false must NOT keep SubmitScore; Kept = %v", keptRO)
	}
	if !slices.Contains(grpcMethodNames(wlRO.Skipped), "arcade.v1.ArcadeService/SubmitScore") {
		t.Errorf("allowWrites=false Skipped = %v, want SubmitScore", grpcMethodNames(wlRO.Skipped))
	}

	// 2. allowWrites=true includes SubmitScore.
	wlRW, err := protocol.DiscoverGRPCWorkload(t.Context(), client, true)
	if err != nil {
		t.Fatalf("DiscoverGRPCWorkload(allowWrites=true): %v", err)
	}
	if !slices.Contains(grpcMethodNames(wlRW.Kept), "arcade.v1.ArcadeService/SubmitScore") {
		t.Errorf("allowWrites=true Kept = %v, want SubmitScore", grpcMethodNames(wlRW.Kept))
	}

	// 3. Verify v1alpha reflection also resolves arcade.v1.ArcadeService and grpc.health.v1.Health.
	rawConn, err := grpc.NewClient("passthrough:///"+ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("grpc.NewClient for v1alpha reflection: %v", err)
	}
	t.Cleanup(func() { _ = rawConn.Close() })
	v1aStream, err := grpc_reflection_v1alpha.NewServerReflectionClient(rawConn).ServerReflectionInfo(t.Context())
	if err != nil {
		t.Fatalf("v1alpha ServerReflectionInfo: %v", err)
	}
	for _, sym := range []string{"arcade.v1.ArcadeService", "grpc.health.v1.Health"} {
		if err := v1aStream.Send(&grpc_reflection_v1alpha.ServerReflectionRequest{
			MessageRequest: &grpc_reflection_v1alpha.ServerReflectionRequest_FileContainingSymbol{
				FileContainingSymbol: sym,
			},
		}); err != nil {
			t.Fatalf("v1alpha Send(%s): %v", sym, err)
		}
		resp, err := v1aStream.Recv()
		if err != nil {
			t.Fatalf("v1alpha Recv(%s): %v", sym, err)
		}
		if fdr := resp.GetFileDescriptorResponse(); fdr == nil || len(fdr.GetFileDescriptorProto()) == 0 {
			t.Fatalf("v1alpha empty file descriptor for %s: %+v", sym, resp)
		}
	}
	_ = v1aStream.CloseSend()

	// 4. Unary GetStatus: status=="ok", version=="2.1.0", activeSlots>=1, backend matches x-served-by.
	statusOut := client.Call(t.Context(), "arcade.v1.ArcadeService/GetStatus", []byte(`{}`), nil)
	if statusOut.Err != nil || statusOut.GRPCCode != "OK" || statusOut.StatusCode != http.StatusOK {
		t.Fatalf("GetStatus failed: err=%v code=%q status=%d", statusOut.Err, statusOut.GRPCCode, statusOut.StatusCode)
	}
	var statusResp struct {
		Status      string `json:"status"`
		Version     string `json:"version"`
		ActiveSlots int32  `json:"activeSlots"`
		Backend     string `json:"backend"`
	}
	if err := json.Unmarshal(statusOut.ResultJSON, &statusResp); err != nil {
		t.Fatalf("unmarshal GetStatus %q: %v", string(statusOut.ResultJSON), err)
	}
	if statusResp.Status != "ok" || statusResp.Version != mcpServerVersion || statusResp.ActiveSlots < 1 {
		t.Fatalf("GetStatus = %+v, unexpected fields", statusResp)
	}
	if !slices.Contains(backendNodes[:], statusOut.Backend) || statusOut.Backend != statusResp.Backend {
		t.Fatalf("GetStatus Backend=%q body.backend=%q, want matching node in %v", statusOut.Backend, statusResp.Backend, backendNodes)
	}
	if hdr := statusOut.Headers.Get("X-Served-By"); hdr != statusOut.Backend {
		t.Fatalf("GetStatus X-Served-By=%q, want %q", hdr, statusOut.Backend)
	}

	// 5. Unary ListGames returns exact 4 arcade games + x-served-by attribution.
	listOut := client.Call(t.Context(), "arcade.v1.ArcadeService/ListGames", []byte(`{}`), nil)
	if listOut.Err != nil || listOut.GRPCCode != "OK" {
		t.Fatalf("ListGames failed: err=%v code=%q", listOut.Err, listOut.GRPCCode)
	}
	if !slices.Contains(backendNodes[:], listOut.Backend) {
		t.Fatalf("ListGames Backend=%q, want one of %v", listOut.Backend, backendNodes)
	}
	var listResp struct {
		Games []string `json:"games"`
	}
	if err := json.Unmarshal(listOut.ResultJSON, &listResp); err != nil {
		t.Fatalf("unmarshal ListGames: %v", err)
	}
	if !slices.Equal(listResp.Games, arcadeGRPCGames[:]) {
		t.Fatalf("ListGames = %v, want %v", listResp.Games, arcadeGRPCGames)
	}

	// 6. Unary GetScore: valid game succeeds; empty or unknown game returns InvalidArgument.
	scoreOut := client.Call(t.Context(), "arcade.v1.ArcadeService/GetScore", []byte(`{"game":"cyber-runner","player":"alice"}`), nil)
	if scoreOut.Err != nil || scoreOut.GRPCCode != "OK" {
		t.Fatalf("GetScore failed: err=%v code=%q", scoreOut.Err, scoreOut.GRPCCode)
	}
	if !slices.Contains(backendNodes[:], scoreOut.Backend) {
		t.Fatalf("GetScore Backend=%q, want one of %v", scoreOut.Backend, backendNodes)
	}
	var scoreResp struct {
		Game   string `json:"game"`
		Player string `json:"player"`
		Score  int32  `json:"score"`
		Rank   int32  `json:"rank"`
	}
	if err := json.Unmarshal(scoreOut.ResultJSON, &scoreResp); err != nil {
		t.Fatalf("unmarshal GetScore: %v", err)
	}
	if scoreResp.Game != "cyber-runner" || scoreResp.Player != "alice" || scoreResp.Score <= 0 || scoreResp.Rank < 1 {
		t.Fatalf("GetScore = %+v, unexpected", scoreResp)
	}

	for _, badBody := range []string{`{}`, `{"game":"unknown-cabinet","player":"alice"}`} {
		badOut := client.Call(t.Context(), "arcade.v1.ArcadeService/GetScore", []byte(badBody), nil)
		if badOut.Err == nil || badOut.GRPCCode != "InvalidArgument" || badOut.StatusCode != http.StatusBadRequest {
			t.Fatalf("GetScore(%s) = (err=%v, code=%q, status=%d), want InvalidArgument/400", badBody, badOut.Err, badOut.GRPCCode, badOut.StatusCode)
		}
	}

	// 7. Unary SubmitScore: valid submission persists for GetScore; negative score and bad game return InvalidArgument.
	subOut := client.Call(t.Context(), "arcade.v1.ArcadeService/SubmitScore", []byte(`{"game":"cyber-runner","player":"alice","score":123456}`), nil)
	if subOut.Err != nil || subOut.GRPCCode != "OK" {
		t.Fatalf("SubmitScore failed: err=%v code=%q", subOut.Err, subOut.GRPCCode)
	}
	if !slices.Contains(backendNodes[:], subOut.Backend) {
		t.Fatalf("SubmitScore Backend=%q, want one of %v", subOut.Backend, backendNodes)
	}
	var subResp struct {
		Accepted bool  `json:"accepted"`
		Rank     int32 `json:"rank"`
		Score    int32 `json:"score"`
	}
	if err := json.Unmarshal(subOut.ResultJSON, &subResp); err != nil {
		t.Fatalf("unmarshal SubmitScore: %v", err)
	}
	if !subResp.Accepted || subResp.Score != 123456 || subResp.Rank != 1 {
		t.Fatalf("SubmitScore = %+v, want accepted=true score=123456 rank=1", subResp)
	}
	afterSub := client.Call(t.Context(), "arcade.v1.ArcadeService/GetScore", []byte(`{"game":"cyber-runner","player":"alice"}`), nil)
	if afterSub.Err != nil {
		t.Fatalf("GetScore after SubmitScore: %v", afterSub.Err)
	}
	if err := json.Unmarshal(afterSub.ResultJSON, &scoreResp); err != nil || scoreResp.Score != 123456 {
		t.Fatalf("GetScore after SubmitScore = %+v (err=%v), want score 123456", scoreResp, err)
	}

	for _, badSub := range []string{
		`{"game":"cyber-runner","player":"alice","score":-10}`,
		`{"game":"unknown-cabinet","player":"alice","score":100}`,
	} {
		badOut := client.Call(t.Context(), "arcade.v1.ArcadeService/SubmitScore", []byte(badSub), nil)
		if badOut.Err == nil || badOut.GRPCCode != "InvalidArgument" {
			t.Fatalf("SubmitScore(%s) = (err=%v, code=%q), want InvalidArgument", badSub, badOut.Err, badOut.GRPCCode)
		}
	}

	// 8. grpc.health.v1.Health/Check serves SERVING for "" and "arcade.v1.ArcadeService" with x-served-by.
	for _, body := range []string{`{}`, `{"service":"arcade.v1.ArcadeService"}`} {
		hOut := client.Call(t.Context(), "grpc.health.v1.Health/Check", []byte(body), nil)
		if hOut.Err != nil || hOut.GRPCCode != "OK" {
			t.Fatalf("Health/Check(%s) failed: err=%v code=%q", body, hOut.Err, hOut.GRPCCode)
		}
		if !strings.Contains(string(hOut.Body), `"SERVING"`) {
			t.Fatalf("Health/Check(%s) body = %s, want SERVING", body, string(hOut.Body))
		}
		if !slices.Contains(backendNodes[:], hOut.Backend) {
			t.Fatalf("Health/Check(%s) Backend = %q, want one of %v", body, hOut.Backend, backendNodes)
		}
	}

	// 9. -lb-skew 1.0 and -mcp-slots semaphore cancellation via startGRPCServer.
	t.Run("lb-skew and mcp-slots semaphore", func(t *testing.T) {
		aSkew := &arcade{chaos: 0, capacity: 0, mcpSlots: 2, mcpWorkDelay: -1, lbSkew: 1.0}
		gs, gln, gerrc, err := startGRPCServer(aSkew, "127.0.0.1:0")
		if err != nil {
			t.Fatalf("startGRPCServer: %v", err)
		}
		t.Cleanup(func() {
			stopGRPCServer(gs, 2*time.Second)
			if serr := <-gerrc; serr != nil {
				t.Errorf("startGRPCServer serve err: %v", serr)
			}
		})

		cSkew, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
			Target:    "grpc://" + gln.Addr().String(),
			Plaintext: true,
			Auth: protocol.AuthConfig{
				LBHeaders: []string{"X-Served-By"},
				Timeout:   2 * time.Second,
			},
		})
		if err != nil {
			t.Fatalf("NewGRPCClient: %v", err)
		}
		t.Cleanup(func() { _ = cSkew.Close() })

		// Concurrent calls under -race with lb-skew=1.0 must all attribute to arcade-node-1.
		start := make(chan struct{})
		const calls = 8
		errCh := make(chan error, calls)
		var wg sync.WaitGroup
		for range calls {
			wg.Go(func() {
				<-start
				out := cSkew.Call(t.Context(), "arcade.v1.ArcadeService/GetStatus", []byte(`{}`), nil)
				if out.Err != nil {
					errCh <- out.Err
					return
				}
				if out.Backend != "arcade-node-1" {
					errCh <- fmt.Errorf("Backend = %q, want arcade-node-1", out.Backend)
					return
				}
				errCh <- nil
			})
		}
		close(start)
		wg.Wait()
		for range calls {
			if err := <-errCh; err != nil {
				t.Fatalf("concurrent skewed gRPC call: %v", err)
			}
		}

		// Saturate mcpSem and verify gRPC call respects deadline and leaks zero slots.
		aSkew.mcpSem <- struct{}{}
		aSkew.mcpSem <- struct{}{}
		deadCtx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()
		satOut := cSkew.Call(deadCtx, "arcade.v1.ArcadeService/GetStatus", []byte(`{}`), nil)
		<-aSkew.mcpSem
		<-aSkew.mcpSem
		if satOut.Err == nil || satOut.GRPCCode != "DeadlineExceeded" {
			t.Fatalf("saturated gRPC call = (err=%v, code=%q), want DeadlineExceeded", satOut.Err, satOut.GRPCCode)
		}
		if got := len(aSkew.mcpSem); got != 0 {
			t.Fatalf("mcpSem leaked slots: len=%d, want 0", got)
		}
	})

	// 10. Bounded FIFO eviction for grpcScores (cap maxGRPCScores=1024) and default player handling.
	t.Run("bounded grpc scores FIFO eviction", func(t *testing.T) {
		aCap := &arcade{chaos: 0, capacity: 0}
		for i := range maxGRPCScores + 5 {
			aCap.recordGRPCScore("cyber-runner", fmt.Sprintf("p-%d", i), int32(1000+i))
		}
		// Updating an existing key must not grow the map or corrupt ring invariants.
		aCap.recordGRPCScore("cyber-runner", fmt.Sprintf("p-%d", maxGRPCScores+4), 999999)

		aCap.grpcMu.Lock()
		n := len(aCap.grpcScores)
		_, evictedExists := aCap.grpcScores[grpcScoreKey{game: "cyber-runner", player: "p-0"}]
		keptScore, keptExists := aCap.grpcScores[grpcScoreKey{game: "cyber-runner", player: fmt.Sprintf("p-%d", maxGRPCScores+4)}]
		aCap.grpcMu.Unlock()

		if n != maxGRPCScores {
			t.Fatalf("grpcScores len = %d, want %d", n, maxGRPCScores)
		}
		if evictedExists {
			t.Fatal("expected oldest key p-0 to be evicted")
		}
		if !keptExists || keptScore != 999999 {
			t.Fatalf("latest key = (%v, %d), want (true, 999999)", keptExists, keptScore)
		}
	})
}

func TestArcadeWorkflowEndpoints(t *testing.T) {
	a := &arcade{chaos: 0, capacity: 0, lbSkew: 0}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	client := srv.Client()

	// 1. POST /api/seed -> 201 + X-Served-By.
	seedResp, seedBody := postJSON(t, client, srv.URL+"/api/seed", `{}`, nil)
	if seedResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/seed status = %d, want 201; body=%s", seedResp.StatusCode, seedBody)
	}
	if node := seedResp.Header.Get("X-Served-By"); !slices.Contains(backendNodes[:], node) {
		t.Fatalf("POST /api/seed X-Served-By = %q, want one of %v", node, backendNodes)
	}
	var seedOut struct {
		SeedID string `json:"seed_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(seedBody), &seedOut); err != nil || seedOut.SeedID != "seed-arcade-01" || seedOut.Status != "seeded" {
		t.Fatalf("POST /api/seed = %+v (err=%v body=%s)", seedOut, err, seedBody)
	}

	// 2. POST /api/jobs + GET /api/jobs/{id} pending -> ready polling.
	jobResp, jobBody := postJSON(t, client, srv.URL+"/api/jobs", `{}`, nil)
	if jobResp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/jobs status = %d, want 202; body=%s", jobResp.StatusCode, jobBody)
	}
	if node := jobResp.Header.Get("X-Served-By"); !slices.Contains(backendNodes[:], node) {
		t.Fatalf("POST /api/jobs X-Served-By = %q, want one of %v", node, backendNodes)
	}
	var jobCreate struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(jobBody), &jobCreate); err != nil || !strings.HasPrefix(jobCreate.JobID, "job-") || jobCreate.Status != "pending" {
		t.Fatalf("POST /api/jobs = %+v (err=%v body=%s)", jobCreate, err, jobBody)
	}

	pollJob := func(id string) (*http.Response, struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
		Polls  int    `json:"polls"`
	}) {
		t.Helper()
		resp, err := client.Get(srv.URL + "/api/jobs/" + id)
		if err != nil {
			t.Fatalf("GET /api/jobs/%s: %v", id, err)
		}
		raw := readAllStr(t, resp)
		var out struct {
			JobID  string `json:"job_id"`
			Status string `json:"status"`
			Polls  int    `json:"polls"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("unmarshal GET /api/jobs/%s %q: %v", id, raw, err)
		}
		return resp, out
	}

	p1Resp, p1 := pollJob(jobCreate.JobID)
	if p1Resp.StatusCode != http.StatusOK || p1.JobID != jobCreate.JobID || p1.Status != "pending" || p1.Polls != 1 {
		t.Fatalf("1st poll = (status=%d, %+v), want 200 pending polls=1", p1Resp.StatusCode, p1)
	}
	if node := p1Resp.Header.Get("X-Served-By"); !slices.Contains(backendNodes[:], node) {
		t.Fatalf("GET /api/jobs X-Served-By = %q", node)
	}

	p2Resp, p2 := pollJob(jobCreate.JobID)
	if p2Resp.StatusCode != http.StatusOK || p2.JobID != jobCreate.JobID || p2.Status != "ready" || p2.Polls != 2 {
		t.Fatalf("2nd poll = (status=%d, %+v), want 200 ready polls=2", p2Resp.StatusCode, p2)
	}

	p3Resp, p3 := pollJob(jobCreate.JobID)
	if p3Resp.StatusCode != http.StatusOK || p3.Status != "ready" || p3.Polls != 3 {
		t.Fatalf("3rd poll = (status=%d, %+v), want 200 ready polls=3", p3Resp.StatusCode, p3)
	}

	missingResp, err := client.Get(srv.URL + "/api/jobs/job-missing")
	if err != nil {
		t.Fatal(err)
	}
	_ = readAllStr(t, missingResp)
	if missingResp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET unknown job status = %d, want 404", missingResp.StatusCode)
	}

	// 3. DELETE /api/cleanup -> 200 {"cleaned":true} + X-Served-By, and clears active jobs.
	cleanReq, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, srv.URL+"/api/cleanup", nil)
	if err != nil {
		t.Fatal(err)
	}
	cleanResp, err := client.Do(cleanReq)
	if err != nil {
		t.Fatal(err)
	}
	cleanBody := readAllStr(t, cleanResp)
	if cleanResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/cleanup status = %d, want 200; body=%s", cleanResp.StatusCode, cleanBody)
	}
	if node := cleanResp.Header.Get("X-Served-By"); !slices.Contains(backendNodes[:], node) {
		t.Fatalf("DELETE /api/cleanup X-Served-By = %q", node)
	}
	var cleanOut struct {
		Cleaned bool `json:"cleaned"`
	}
	if err := json.Unmarshal([]byte(cleanBody), &cleanOut); err != nil || !cleanOut.Cleaned {
		t.Fatalf("DELETE /api/cleanup = %+v (err=%v body=%s)", cleanOut, err, cleanBody)
	}

	// 4. Bounded FIFO eviction on POST /api/jobs (cap maxJobs=1024).
	t.Run("bounded jobs FIFO eviction", func(t *testing.T) {
		aCap := &arcade{chaos: 0, capacity: 0}
		capSrv := httptest.NewServer(aCap.routes())
		defer capSrv.Close()
		capClient := capSrv.Client()

		const total = maxJobs + 5
		var firstID, sixthID, lastID string
		for i := range total {
			resp, body := postJSON(t, capClient, capSrv.URL+"/api/jobs", `{}`, nil)
			if resp.StatusCode != http.StatusAccepted {
				t.Fatalf("job %d status = %d, want 202", i, resp.StatusCode)
			}
			var created struct {
				JobID string `json:"job_id"`
			}
			if err := json.Unmarshal([]byte(body), &created); err != nil {
				t.Fatalf("unmarshal job %d: %v", i, err)
			}
			switch i {
			case 0:
				firstID = created.JobID
			case 5:
				sixthID = created.JobID
			case total - 1:
				lastID = created.JobID
			}
		}
		aCap.jobsMu.Lock()
		mapLen := len(aCap.jobs)
		aCap.jobsMu.Unlock()
		if mapLen != maxJobs {
			t.Fatalf("jobs map len = %d, want %d", mapLen, maxJobs)
		}
		evictedResp, err := capClient.Get(capSrv.URL + "/api/jobs/" + firstID)
		if err != nil {
			t.Fatal(err)
		}
		_ = readAllStr(t, evictedResp)
		if evictedResp.StatusCode != http.StatusNotFound {
			t.Fatalf("evicted %s status = %d, want 404", firstID, evictedResp.StatusCode)
		}
		for _, kept := range []string{sixthID, lastID} {
			r, err := capClient.Get(capSrv.URL + "/api/jobs/" + kept)
			if err != nil {
				t.Fatal(err)
			}
			_ = readAllStr(t, r)
			if r.StatusCode != http.StatusOK {
				t.Fatalf("kept %s status = %d, want 200", kept, r.StatusCode)
			}
		}
	})

	// 5. POST /api/upload multipart/form-data (valid, invalid content-type, oversized > 8 MiB).
	t.Run("multipart upload", func(t *testing.T) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		if err := mw.WriteField("user", "alice"); err != nil {
			t.Fatal(err)
		}
		part, err := mw.CreateFormFile("payload", "sample.bin")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(bytes.Repeat([]byte("A"), 1024)); err != nil {
			t.Fatal(err)
		}
		if err := mw.Close(); err != nil {
			t.Fatal(err)
		}

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/upload", &buf)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readAllStr(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /api/upload status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		if node := resp.Header.Get("X-Served-By"); !slices.Contains(backendNodes[:], node) {
			t.Fatalf("POST /api/upload X-Served-By = %q", node)
		}
		var upOut struct {
			Uploaded bool  `json:"uploaded"`
			Fields   int   `json:"fields"`
			Bytes    int64 `json:"bytes"`
		}
		if err := json.Unmarshal([]byte(body), &upOut); err != nil {
			t.Fatalf("unmarshal upload %q: %v", body, err)
		}
		if !upOut.Uploaded || upOut.Fields != 2 || upOut.Bytes != int64(len("alice")+1024) {
			t.Fatalf("upload = %+v, want uploaded=true fields=2 bytes=%d", upOut, len("alice")+1024)
		}

		// Non-multipart content-type returns 400.
		badResp, _ := postJSON(t, client, srv.URL+"/api/upload", `{"not":"multipart"}`, nil)
		if badResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("non-multipart status = %d, want 400", badResp.StatusCode)
		}

		// Oversized multipart (> 8 MiB) returns 413.
		var bigBuf bytes.Buffer
		bigMW := multipart.NewWriter(&bigBuf)
		bigPart, err := bigMW.CreateFormFile("blob", "too-big.bin")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bigPart.Write(bytes.Repeat([]byte("X"), maxUploadBytes+1024)); err != nil {
			t.Fatal(err)
		}
		if err := bigMW.Close(); err != nil {
			t.Fatal(err)
		}
		bigReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/upload", &bigBuf)
		if err != nil {
			t.Fatal(err)
		}
		bigReq.Header.Set("Content-Type", bigMW.FormDataContentType())
		bigResp, err := client.Do(bigReq)
		if err != nil {
			t.Fatal(err)
		}
		_ = readAllStr(t, bigResp)
		if bigResp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized upload status = %d, want 413", bigResp.StatusCode)
		}
	})

	// 6. Concurrent job creation and polling under -race.
	t.Run("concurrent jobs race check", func(t *testing.T) {
		const workers = 12
		start := make(chan struct{})
		errCh := make(chan error, workers)
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				<-start
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/jobs", strings.NewReader(`{}`))
				if err != nil {
					errCh <- err
					return
				}
				resp, err := client.Do(req)
				if err != nil {
					errCh <- err
					return
				}
				raw, rerr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if rerr != nil || resp.StatusCode != http.StatusAccepted {
					errCh <- fmt.Errorf("create job: status=%d err=%v", resp.StatusCode, rerr)
					return
				}
				var created struct {
					JobID string `json:"job_id"`
				}
				if err := json.Unmarshal(raw, &created); err != nil {
					errCh <- err
					return
				}
				for _, want := range []struct {
					polls  int
					status string
				}{
					{polls: 1, status: "pending"},
					{polls: 2, status: "ready"},
				} {
					gResp, err := client.Get(srv.URL + "/api/jobs/" + created.JobID)
					if err != nil {
						errCh <- err
						return
					}
					gRaw, gErr := io.ReadAll(gResp.Body)
					_ = gResp.Body.Close()
					if gErr != nil || gResp.StatusCode != http.StatusOK {
						errCh <- fmt.Errorf("poll %d: status=%d err=%v", want.polls, gResp.StatusCode, gErr)
						return
					}
					var polled struct {
						Status string `json:"status"`
						Polls  int    `json:"polls"`
					}
					if err := json.Unmarshal(gRaw, &polled); err != nil {
						errCh <- err
						return
					}
					if polled.Polls != want.polls || polled.Status != want.status {
						errCh <- fmt.Errorf("poll %+v, want %+v", polled, want)
						return
					}
				}
				errCh <- nil
			})
		}
		close(start)
		wg.Wait()
		for range workers {
			if err := <-errCh; err != nil {
				t.Fatalf("concurrent jobs worker failed: %v", err)
			}
		}
	})
}
