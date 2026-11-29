package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/capacity"
	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/forensics"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/report"
	"github.com/andreimerlescu/lemmings/v2/internal/swarm"
)

func TestUI_PlainOutputNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var buf bytes.Buffer
	cfg := swarm.Config{
		Hit:             "https://" + "alice:" + "redactedcheck@" + "example.com/",
		Terrain:         2,
		Pack:            3,
		Limit:           6,
		Until:           10 * time.Second,
		Ramp:            2 * time.Second,
		RampShape:       swarm.RampFibonacci,
		Version:         "2.0.0",
		SaveTo:          []string{"."},
		CaptureEnabled:  true,
		CaptureMax:      50,
		CapturePerError: 3,
		CaptureWorkers:  2,
		CaptureFormat:   swarm.CaptureFormatJPEG,
		TTY:             false,
		Color:           true,
	}
	u := New(cfg, &buf)
	u.PrintDryRun(cfg, &discovery.URLPool{Origin: "https://example.com", URLs: []string{"https://example.com/"}}, "Chrome 124")
	u.PrintCompare(report.CompareResult{
		Target:          "https://example.com/",
		OldRescuedPct:   100,
		NewRescuedPct:   95,
		RescuedDeltaPct: -5,
		Regressed:       true,
	})
	u.PrintFinalSummary(cfg, time.Now().Add(-time.Second), &swarm.Metrics{}, report.Data{
		TotalVisits: 10,
		Forensics:   report.ForensicsReport{Stats: forensics.Stats{Captured: 2, WithScreenshots: 2, Bug: 1, Mode: forensics.ModeCDPReplay}},
	})
	u.PrintVerdict(report.Data{Sessions: 6, Rescued: 6, RescuedPercent: 100, Verdict: "PASSED"}, false)

	out := buf.String()
	if strings.Contains(out, "\x1b[") {
		t.Errorf("ANSI escapes leaked when NO_COLOR=1 / non-TTY:\n%s", out)
	}
	if strings.Contains(out, "redactedcheck") {
		t.Error("URL credentials leaked into CLI output")
	}
	if !strings.Contains(out, "DRY RUN") || !strings.Contains(out, "REGRESSED") || !strings.Contains(out, "All lemmings accounted for.") {
		t.Errorf("expected sections missing from CLI output:\n%s", out)
	}
}

func TestUI_ConcertAssetsScoutsAndDataDroppedSummary(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var buf bytes.Buffer
	cfg := swarm.Config{
		Hit:            "http://127.0.0.1:8080/",
		Terrain:        2,
		Pack:           3,
		Limit:          6,
		Until:          10 * time.Second,
		Ramp:           time.Second,
		RampShape:      swarm.RampLinear,
		Version:        "2.0.0",
		SaveTo:         []string{"."},
		Assets:         true,
		AssetsPerPage:  12,
		AllowRemoteCDP: true,
		Scouts:         2,
		TTY:            false,
	}
	u := New(cfg, &buf)
	u.PrintBootSummary(cfg, "remote CDP")
	u.PrintFinalSummary(cfg, time.Now().Add(-2*time.Second), &swarm.Metrics{}, report.Data{
		TotalLemmings:     6,
		LemmingsStarted:   5,
		LemmingsCompleted: 4,
		LemmingsUnborn:    1,
		TotalVisits:       20,
		TotalBytes:        4096,
		P50:               12 * time.Millisecond,
		P95:               35 * time.Millisecond,
		P99:               50 * time.Millisecond,
		Assets: report.AssetReport{
			Requests:  16,
			Failed:    1,
			Denied403: 0,
			Bytes:     8192,
			P50:       4 * time.Millisecond,
			P95:       9 * time.Millisecond,
			P99:       11 * time.Millisecond,
		},
		Room: report.RoomReport{
			Held:        4,
			Admitted:    3,
			Expired:     1,
			Denied:      0,
			Rejected503: 2,
			TotalPolls:  9,
			MaxPosition: 7,
			P95Wait:     2 * time.Second,
			LongestWait: 3 * time.Second,
		},
		Concert: report.ConcertReport{
			AdmitPasses: 3,
			RoomTickets: 4,
			Bans429:     1,
			Bans403:     0,
		},
		Scouts: report.ScoutReport{
			Visits:   6,
			Failures: 1,
		},
		DroppedLogs:  2,
		TraceDropped: 3,
		Forensics: report.ForensicsReport{
			Stats: forensics.Stats{
				Captured:     2,
				DroppedQueue: 4,
				Mode:         forensics.ModeCDPReplay,
			},
		},
	})

	out := buf.String()
	for _, want := range []string{
		"assets:",
		"up to 12 uncached per page",
		"-allow-remote-cdp",
		"started:",
		"completed:",
		"unborn:",
		"page latency:",
		"asset latency:",
		"16 requests",
		"4 held",
		"3 admitted",
		"9 polls",
		"3 admit passes",
		"4 room tickets",
		"1 bans (429)",
		"6 visits",
		"1 failures",
		"DATA DROPPED",
		"2 life records dropped",
		"3 JSONL trace entries dropped",
		"4 forensic error captures dropped",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in UI output:\n%s", want, out)
		}
	}
}

func TestUI_SinglePlanAndMultiPersonaBootDryRunAndSummary(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	chill := 250 * time.Millisecond

	singleSuite, err := plan.NewSuite([]*plan.Plan{
		{
			Name:       "auth-flow",
			Weight:     1,
			StopOnFail: true,
			Loop:       false,
			Items: []plan.PlanItem{
				{Name: "home", Path: "/", Method: "GET"},
				{
					Name:   "submit-login",
					Path:   "/login?secret=should-strip",
					Method: "POST",
					Chill:  &chill,
					WithBody: []plan.PlanBody{
						{Key: "password", Value: "top-secret-password"},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	cfg := swarm.Config{
		Hit:             "http://127.0.0.1:8080/",
		Terrain:         2,
		Pack:            10,
		Limit:           20,
		Until:           30 * time.Second,
		Ramp:            time.Second,
		RampShape:       swarm.RampLinear,
		Version:         "2.0.0",
		SaveTo:          []string{"."},
		Plan:            singleSuite,
		MaxPlanItems:    250,
		RogueRate:       0.05,
		PlanPassGate:    true,
		MinPlanPassRate: 0.95,
		TTY:             false,
	}
	u := New(cfg, &buf)
	u.PrintDryRun(cfg, &discovery.URLPool{Origin: "http://127.0.0.1:8080", URLs: []string{"http://127.0.0.1:8080/"}}, "HTTP-only")

	singleOut := buf.String()
	for _, want := range []string{
		"plan:",
		"auth-flow (2 steps)",
		"rogue rate:",
		"5.0% rogue · 95.0% plan",
		"max plan items:",
		"250",
		"plan pass rate ≥ 95.00%",
		"weight 1, 2 steps, stop-on-fail=true, loop=false",
		"1. GET",
		"2. POST",
		"/login",
		"submit-login",
		"(chill 250ms)",
	} {
		if !strings.Contains(singleOut, want) {
			t.Errorf("expected %q in single-plan dry-run output:\n%s", want, singleOut)
		}
	}
	for _, forbidden := range []string{"top-secret-password", "should-strip"} {
		if strings.Contains(singleOut, forbidden) {
			t.Errorf("secret %q leaked into dry-run output:\n%s", forbidden, singleOut)
		}
	}

	multiSuite, err := plan.NewSuite([]*plan.Plan{
		{
			Name:       "casual-browser",
			Weight:     5,
			StopOnFail: false,
			Loop:       true,
			Items: []plan.PlanItem{
				{Name: "home", Path: "/"},
				{Name: "games", Path: "/games"},
			},
		},
		{
			Name:       "token-buyer",
			Weight:     3,
			StopOnFail: true,
			Loop:       false,
			Items: []plan.PlanItem{
				{Name: "checkout", Path: "/checkout", Method: "POST"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	buf.Reset()
	cfg.Plan = multiSuite
	cfg.MaxPlanItems = plan.DefaultMaxPlanItems
	cfg.RogueRate = 0.0
	u.PrintDryRun(cfg, &discovery.URLPool{Origin: "http://127.0.0.1:8080", URLs: []string{"http://127.0.0.1:8080/"}}, "HTTP-only")
	u.PrintFinalSummary(cfg, time.Now().Add(-time.Second), &swarm.Metrics{}, report.Data{
		TotalLemmings:     20,
		LemmingsStarted:   20,
		LemmingsCompleted: 20,
		TotalVisits:       40,
		Plan: &report.PlanReport{
			RogueRate:     0.05,
			PlanLemmings:  19,
			PlanPassed:    17,
			PlanFailed:    2,
			PlanPassRate:  89.4736842,
			RogueLemmings: 1,
			RogueFlawless: 1,
			Personas: []report.PersonaReport{
				{
					Name:       "casual-browser",
					Weight:     5,
					TotalSteps: 2,
					Lemmings:   12,
					Passed:     12,
					Failed:     0,
					PassRate:   100.0,
					Steps: []report.PlanStepReport{
						{Index: 1, Name: "home", Method: "GET", Path: "/", Hits: 12, Passed: 12},
						{Index: 2, Name: "games", Method: "GET", Path: "/games", Hits: 12, Passed: 12},
					},
				},
				{
					Name:       "token-buyer",
					Weight:     3,
					TotalSteps: 1,
					Lemmings:   7,
					Passed:     5,
					Failed:     2,
					PassRate:   71.4285714,
					Steps: []report.PlanStepReport{
						{Index: 1, Name: "checkout", Method: "POST", Path: "/checkout", Hits: 7, Passed: 5, Failed: 2, TopFailure: "status: received 500 (want 200)"},
					},
				},
			},
		},
	})

	multiOut := buf.String()
	for _, want := range []string{
		"2 personas (casual-browser, token-buyer; 3 total steps)",
		"0.0% rogue · 100.0% plan",
		"casual-browser (weight 5, 2 steps, stop-on-fail=false, loop=true)",
		"token-buyer (weight 3, 1 step, stop-on-fail=true, loop=false)",
		"plan cohort:",
		"17/19 (89.5%) · rogue: 1 (1 flawless)",
		"casual-browser",
		"12/12 passed (100.0%)",
		"token-buyer",
		"5/7 passed (71.4%) · 2 failed",
		"[top failure: #1 checkout: status: received 500 (want 200)]",
	} {
		if !strings.Contains(multiOut, want) {
			t.Errorf("expected %q in multi-persona output:\n%s", want, multiOut)
		}
	}
	if strings.Contains(multiOut, "max plan items:") {
		t.Errorf("did not expect default max plan items line in output:\n%s", multiOut)
	}
}

func TestUI_V21MCPCapacityProtocolLBAndCompare(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var buf bytes.Buffer

	workload := &protocol.MCPWorkload{
		Server: protocol.MCPServerInfo{
			Name:            "graphicle-mcp",
			Version:         "2.1.0",
			ProtocolVersion: "2025-06-18",
		},
		Transport:  protocol.MCPStreamableHTTP,
		Discovered: []string{"list_projects", "query_graph", "delete_project"},
		Kept: []protocol.MCPToolCall{
			{Method: "tools/call", Tool: "list_projects", Args: map[string]any{"internal_hint": "never-print-arg-val"}},
			{Method: "tools/call", Tool: "query_graph", Args: map[string]any{"project_id": "proj-1"}},
		},
		Skipped: []protocol.MCPSkippedTool{
			{Name: "delete_project", Reason: "skipped mutating tool: destructiveHint is true"},
		},
	}

	cfg := swarm.Config{
		Hit:            "http://127.0.0.1:9001/mcp,http://127.0.0.1:9002/mcp",
		Targets:        []string{"http://127.0.0.1:9001/mcp", "http://127.0.0.1:9002/mcp"},
		TargetStrategy: swarm.TargetStrategyStickyLemming,
		ConnMode:       swarm.ConnModeFresh,
		LBHeaders:      []string{"X-Served-By", "Fly-Machine-ID"},
		Protocol:       protocol.MCP,
		MCPTransport:   protocol.MCPStreamableHTTP,
		Terrain:        1,
		Pack:           4,
		Limit:          4,
		Until:          5 * time.Second,
		Ramp:           time.Second,
		RampShape:      swarm.RampLinear,
		Version:        "2.1.0",
		SaveTo:         []string{"."},
		TTY:            false,
	}

	u := New(cfg, &buf)
	// Nil MCP workload must be a clean no-op.
	u.PrintMCPDiscovery(nil)
	if buf.Len() != 0 {
		t.Fatalf("PrintMCPDiscovery(nil) wrote unexpected output: %q", buf.String())
	}

	u.PrintDryRunWithMCP(cfg, &discovery.URLPool{
		Origin: "http://127.0.0.1:9001",
		URLs:   cfg.Targets,
	}, "HTTP-only error forensics", workload)

	dryOut := buf.String()
	for _, want := range []string{
		"http://127.0.0.1:9001/mcp (+1 more)",
		"protocol:",
		"mcp (streamable-http)",
		"target pool:",
		"2 targets (sticky-lemming)",
		"conn-mode:",
		"fresh",
		"lb-headers:",
		"X-Served-By, Fly-Machine-ID",
		"mcp server:",
		"graphicle-mcp v2.1.0 [streamable-http]",
		"mcp kept:",
		"2 tools (list_projects, query_graph)",
		"mcp skipped:",
		"delete_project: skipped mutating tool: destructiveHint is true",
	} {
		if !strings.Contains(dryOut, want) {
			t.Errorf("dry-run with MCP missing %q:\n%s", want, dryOut)
		}
	}
	if strings.Contains(dryOut, "never-print-arg-val") {
		t.Errorf("tool args leaked into CLI output:\n%s", dryOut)
	}

	// Capacity header, levels, and verdict callouts.
	buf.Reset()
	opts := capacity.Options{
		Start:           1,
		Max:             32,
		Precision:       1,
		LevelDuration:   10 * time.Second,
		Cooldown:        2 * time.Second,
		Confirm:         true,
		TargetP95:       250 * time.Millisecond,
		MaxFailureRate:  0.01,
		PlanPassGate:    true,
		MinPlanPassRate: 0.95,
	}
	u.PrintCapacityHeader(cfg, opts)
	u.PrintCapacityLevel(capacity.LevelResult{
		Concurrency: 8,
		Visits:      1200,
		Errors:      0,
		FailureRate: 0,
		P50:         12 * time.Millisecond,
		P95:         45 * time.Millisecond,
		RPS:         120.0,
		Passed:      true,
		Phase:       capacity.PhaseDoubling,
	})
	u.PrintCapacityLevel(capacity.LevelResult{
		Concurrency: 16,
		Visits:      900,
		Errors:      18,
		FailureRate: 0.02,
		P50:         80 * time.Millisecond,
		P95:         320 * time.Millisecond,
		RPS:         90.0,
		Passed:      false,
		Phase:       capacity.PhaseConfirm,
		Reason:      "p95 320ms > 250ms",
	})
	u.PrintCapacityVerdict(capacity.Summary{
		Options:        opts,
		Best:           capacity.LevelResult{Concurrency: 8, P95: 45 * time.Millisecond, RPS: 120.0, Passed: true},
		Peak:           capacity.LevelResult{Concurrency: 8, P95: 45 * time.Millisecond, RPS: 120.0, Passed: true},
		AtMax:          true,
		FellBack:       true,
		Unconfirmed:    16,
		Interrupted:    true,
		RecommendedMax: 8,
		Verdict:        "Your host can handle 8 concurrent lemmings (p95 45ms, 0.00% errors, 120.0 req/s).",
	})

	capOut := buf.String()
	for _, want := range []string{
		"CAPACITY",
		"1..32 lemmings (precision: 1, confirm: true)",
		"10s (cooldown: 2s)",
		"≤ 250ms",
		"≤ 1.00%",
		"≥ 95.00%",
		"LEMMINGS |   VISITS |  ERRORS |   FAIL% |      P50 |      P95 |      RPS | STATUS | PHASE",
		"1,200",
		"PASS",
		"doubling",
		"FAIL",
		"confirm",
		"(p95 320ms > 250ms)",
		"Your host can handle 8 concurrent lemmings",
		"peak knee:",
		"reached configured ceiling (32)",
		"confirmation re-run failed at 16",
		"search interrupted",
	} {
		if !strings.Contains(capOut, want) {
			t.Errorf("capacity output missing %q:\n%s", want, capOut)
		}
	}

	// Final summary with Protocol and LoadBalancer sections.
	buf.Reset()
	u.PrintFinalSummary(cfg, time.Now().Add(-2*time.Second), &swarm.Metrics{}, report.Data{
		TotalVisits: 100,
		Protocol: &report.ProtocolReport{
			Name:          protocol.MCP,
			Transport:     protocol.MCPStreamableHTTP,
			ServerName:    "graphicle-mcp",
			ServerVersion: "2.1.0",
			WSFramesSent:  14,
			WSFramesRecv:  14,
			SSEEvents:     42,
			TTFEP50:       8 * time.Millisecond,
			TTFEP95:       19 * time.Millisecond,
			Operations: []report.OperationReport{
				{Operation: "mcp:tools/call:query_graph", Hits: 70, Failed: 1, P50: 11 * time.Millisecond, P95: 34 * time.Millisecond},
				{Operation: "mcp:tools/call:list_projects", Hits: 30, Failed: 0, P50: 5 * time.Millisecond, P95: 12 * time.Millisecond},
			},
		},
		LoadBalancer: &report.LBReport{
			Strategy:       swarm.TargetStrategyRoundRobin,
			ConnMode:       swarm.ConnModeFresh,
			BackendsCount:  2,
			JainFairness:   0.998,
			MaxSkewPercent: 2.0,
			BalanceVerdict: "balanced",
			Backends: []report.BackendReport{
				{Backend: "node-a", Hits: 52, SharePercent: 52.0, Failed: 0, ReusedPercent: 0, P95: 22 * time.Millisecond},
				{Backend: "node-b", Hits: 48, SharePercent: 48.0, Failed: 1, ReusedPercent: 0, P95: 28 * time.Millisecond},
			},
		},
	})
	sumOut := buf.String()
	for _, want := range []string{
		"protocol:",
		"mcp (streamable-http) · graphicle-mcp v2.1.0",
		"ws frames:",
		"14 sent · 14 recv",
		"sse stream:",
		"42 events · ttfe p50 8.0 ms · p95 19.0 ms",
		"mcp:tools/call:query_graph",
		"load balancer:",
		"2 backends · jain 0.998 · max skew 2.0% · balanced",
		"node-a",
		"node-b",
	} {
		if !strings.Contains(sumOut, want) {
			t.Errorf("final summary missing %q:\n%s", want, sumOut)
		}
	}

	// Compare with capacity comparison line.
	buf.Reset()
	u.PrintCompare(report.CompareResult{
		Target:        "http://127.0.0.1:9001/mcp",
		OldCapacity:   16,
		NewCapacity:   12,
		CapacityDelta: -4,
		Regressed:     true,
	})
	cmpOut := buf.String()
	if !strings.Contains(cmpOut, "capacity:") || !strings.Contains(cmpOut, "16 → 12 (-4)") {
		t.Errorf("compare output missing capacity delta line:\n%s", cmpOut)
	}
}

func TestUI_V21GRPCTLSRateAndMultiTerrainCapacity(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var buf bytes.Buffer

	grpcW := &protocol.GRPCWorkload{
		Services: []string{"arcade.v1.ArcadeService", "grpc.health.v1.Health"},
		Kept: []protocol.GRPCMethodSpec{
			{FullMethod: "arcade.v1.ArcadeService/GetStatus", Service: "arcade.v1.ArcadeService", Method: "GetStatus"},
			{FullMethod: "grpc.health.v1.Health/Check", Service: "grpc.health.v1.Health", Method: "Check"},
		},
		Skipped: []protocol.GRPCMethodSpec{
			{FullMethod: "arcade.v1.ArcadeService/SubmitScore", Service: "arcade.v1.ArcadeService", Method: "SubmitScore", Reason: "non-read-only method skipped (enable allow-writes to include)"},
		},
	}

	cfg := swarm.Config{
		Hit:            "grpcs://grpc.example.test:443",
		Protocol:       protocol.GRPC,
		GRPCMethod:     "arcade.v1.ArcadeService/GetStatus",
		GRPCBody:       `{"never_print":"hidden-grpc-body-payload"}`,
		TLSCertFile:    "/tmp/nonexistent-client.crt",
		TLSKeyFile:     "/tmp/never-print-private-key-path.key",
		TLSCAFile:      "/tmp/nonexistent-ca.pem",
		TLSMinVersion:  discovery.TLSVersion13,
		TLSServerName:  "grpc.example.test",
		Rate:           50,
		RateEnd:        250,
		RateMaxWorkers: 512,
		Until:          30 * time.Second,
		Version:        "2.1.0",
		SaveTo:         []string{"."},
		TTY:            false,
	}

	u := New(cfg, &buf)
	// Nil gRPC workload must be a clean no-op.
	u.PrintGRPCDiscovery(nil)
	if buf.Len() != 0 {
		t.Fatalf("PrintGRPCDiscovery(nil) wrote unexpected output: %q", buf.String())
	}

	u.PrintDryRunWithWorkloads(cfg, &discovery.URLPool{
		Origin: "grpcs://grpc.example.test:443",
		URLs:   []string{"grpcs://grpc.example.test:443"},
	}, "HTTP-only error forensics", nil, grpcW)

	dryOut := buf.String()
	for _, want := range []string{
		"protocol:",
		"grpc (tls)",
		"tls:",
		"TLS >= 1.3 · mTLS active · custom CA · SNI grpc.example.test",
		"grpc method:",
		"arcade.v1.ArcadeService/GetStatus",
		"rate mode:",
		"50.0/s → 250.0/s (linear ramp)",
		"worker cap:",
		"512 max workers",
		"duration:",
		"30s arrival window",
		"grpc services:",
		"2 services (arcade.v1.ArcadeService, grpc.health.v1.Health)",
		"grpc kept:",
		"2 methods (arcade.v1.ArcadeService/GetStatus, grpc.health.v1.Health/Check)",
		"grpc skipped:",
		"arcade.v1.ArcadeService/SubmitScore: non-read-only method skipped",
	} {
		if !strings.Contains(dryOut, want) {
			t.Errorf("dry-run gRPC/TLS/Rate output missing %q:\n%s", want, dryOut)
		}
	}
	for _, forbidden := range []string{"hidden-grpc-body-payload", "never-print-private-key-path", "terrain:"} {
		if strings.Contains(dryOut, forbidden) {
			t.Errorf("forbidden value %q appeared in dry-run output:\n%s", forbidden, dryOut)
		}
	}

	// Constant rate with auto worker cap.
	buf.Reset()
	constCfg := cfg
	constCfg.RateEnd = 0
	constCfg.RateMaxWorkers = 0
	constCfg.GRPCPlaintext = true
	u.PrintBootSummary(constCfg, "HTTP-only")
	constOut := buf.String()
	for _, want := range []string{
		"grpc (plaintext)",
		"50.0/s (constant open-model)",
		"200 max workers (auto)",
	} {
		if !strings.Contains(constOut, want) {
			t.Errorf("constant rate boot summary missing %q:\n%s", want, constOut)
		}
	}

	// Final summary with gRPC services, TLS compliance (<30d warning), and Rate dual latency.
	buf.Reset()
	u.PrintFinalSummary(cfg, time.Now().Add(-3*time.Second), &swarm.Metrics{}, report.Data{
		TotalVisits: 1200,
		P50:         4 * time.Millisecond,
		P95:         12 * time.Millisecond,
		P99:         25 * time.Millisecond,
		Protocol: &report.ProtocolReport{
			Name:               protocol.GRPC,
			GRPCServices:       []string{"arcade.v1.ArcadeService", "grpc.health.v1.Health"},
			GRPCMethodsKept:    2,
			GRPCMethodsSkipped: 1,
		},
		TLS: &report.TLSReport{
			MinVersionConfigured: "TLS 1.3",
			MutualTLS:            true,
			Handshakes:           24,
			HandshakeErrors:      1,
			Versions:             []report.CountRow{{Label: "TLS 1.3", Count: 24}},
			Ciphers:              []report.CountRow{{Label: "TLS_AES_128_GCM_SHA256", Count: 24}},
			ALPNs:                []report.CountRow{{Label: "h2", Count: 24}},
			CertSubject:          "grpc.example.test",
			CertNotAfter:         time.Now().UTC().Add(12 * 24 * time.Hour),
			CertDaysLeft:         12,
			ExpiryWarning:        true,
		},
		Rate: &report.RateReport{
			TargetRPS:     50,
			EndRPS:        250,
			AchievedRPS:   148.5,
			Scheduled:     1210,
			Completed:     1200,
			Dropped:       10,
			MaxWorkers:    512,
			PeakWorkers:   88,
			CorrectedP50:  6 * time.Millisecond,
			CorrectedP95:  42 * time.Millisecond,
			CorrectedP99:  95 * time.Millisecond,
			MaxQueueDelay: 80 * time.Millisecond,
		},
	})
	sumOut := buf.String()
	for _, want := range []string{
		"grpc services:",
		"2 (arcade.v1.ArcadeService, grpc.health.v1.Health)",
		"grpc methods:",
		"2 kept · 1 skipped",
		"tls:",
		"min TLS 1.3 · mTLS · 24 handshakes · 1 errors",
		"tls versions:",
		"TLS 1.3 (24)",
		"tls ciphers:",
		"TLS_AES_128_GCM_SHA256 (24)",
		"tls alpn:",
		"h2 (24)",
		"tls cert:",
		"grpc.example.test · expires in 12d (⚠ <30d)",
		"arrival rate:",
		"target 50.0/s → 250.0/s · achieved 148.5/s",
		"rate dispatch:",
		"1,210 scheduled · 1,200 completed · 10 dropped · peak 88/512 workers",
		"service latency:",
		"raw p50 4.0 ms · p95 12.0 ms · p99 25.0 ms",
		"corrected lat:",
		"p50 6.0 ms · p95 42.0 ms · p99 95.0 ms · max queue 80.0 ms",
	} {
		if !strings.Contains(sumOut, want) {
			t.Errorf("final summary missing %q:\n%s", want, sumOut)
		}
	}

	// Multi-terrain capacity header, level row, and verdict.
	buf.Reset()
	multiOpts := capacity.Options{
		Start:          1,
		Max:            16,
		Terrains:       4,
		Precision:      1,
		LevelDuration:  5 * time.Second,
		Cooldown:       time.Second,
		Confirm:        true,
		TargetP95:      200 * time.Millisecond,
		MaxFailureRate: 0.01,
	}
	u.PrintCapacityHeader(cfg, multiOpts)
	u.PrintCapacityLevel(capacity.LevelResult{
		Concurrency: 8,
		PerTerrain:  2,
		Terrains:    4,
		Visits:      400,
		Errors:      0,
		FailureRate: 0,
		P50:         10 * time.Millisecond,
		P95:         30 * time.Millisecond,
		RPS:         80.0,
		Passed:      true,
		Phase:       capacity.PhaseDoubling,
	})
	u.PrintCapacityVerdict(capacity.Summary{
		Options:               multiOpts,
		Best:                  capacity.LevelResult{Concurrency: 64, PerTerrain: 16, Terrains: 4, P95: 40 * time.Millisecond, RPS: 320.0, Passed: true},
		Peak:                  capacity.LevelResult{Concurrency: 64, PerTerrain: 16, Terrains: 4, P95: 40 * time.Millisecond, RPS: 320.0, Passed: true},
		AtMax:                 true,
		RecommendedMax:        64,
		RecommendedPerTerrain: 16,
		Verdict:               "Your host can handle 16 lemmings/terrain × 4 terrains = 64 total concurrent lemmings (p95 40ms, 0.00% errors, 320.0 req/s).",
	})
	multiCapOut := buf.String()
	for _, want := range []string{
		"1..16 /terrain × 4 terrains = 4..64 total lemmings",
		"LEMMINGS (P × T = N) |",
		"2 × 4 = 8",
		"16 × 4 = 64 concurrent lemmings",
		"reached configured ceiling (64)",
	} {
		if !strings.Contains(multiCapOut, want) {
			t.Errorf("multi-terrain capacity output missing %q:\n%s", want, multiCapOut)
		}
	}
}
