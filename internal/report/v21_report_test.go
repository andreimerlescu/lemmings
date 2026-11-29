package report

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/capacity"
	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"github.com/andreimerlescu/lemmings/v2/internal/swarm"
)

func TestSchemaVersionAndV20BackwardCompat(t *testing.T) {
	if SchemaVersion != "2.1" {
		t.Fatalf("SchemaVersion = %q, want 2.1", SchemaVersion)
	}

	dir := t.TempDir()
	// Valid v2.0 report lacking v2.1 fields (capacity, protocol, load_balancer).
	v20JSON := `{
		"schema_version": "2.0",
		"version": "2.0.0",
		"generated_at": "2026-10-15T12:00:00Z",
		"duration_ns": 5000000000,
		"config": {"hit": "http://127.0.0.1:8080/"},
		"total_visits": 100,
		"rescued_percent": 99.0,
		"failure_rate": 0.01,
		"p50_ns": 20000000,
		"p95_ns": 80000000,
		"p99_ns": 120000000,
		"paths": [{"url": "http://127.0.0.1:8080/", "hits": 100, "p95_ns": 80000000}]
	}`
	oldPath := filepath.Join(dir, "v20.json")
	if err := os.WriteFile(oldPath, []byte(v20JSON), 0o600); err != nil {
		t.Fatal(err)
	}

	oldLoaded, err := LoadJSONFile(oldPath)
	if err != nil {
		t.Fatalf("LoadJSONFile v2.0: %v", err)
	}
	if oldLoaded.SchemaVersion != "2.0" {
		t.Errorf("loaded SchemaVersion = %q, want 2.0", oldLoaded.SchemaVersion)
	}
	if oldLoaded.Capacity != nil || oldLoaded.Protocol != nil || oldLoaded.LoadBalancer != nil {
		t.Fatalf("expected v2.0 report to decode nil v2.1 sections, got cap=%v proto=%v lb=%v",
			oldLoaded.Capacity, oldLoaded.Protocol, oldLoaded.LoadBalancer)
	}

	rep := New(swarm.Config{Hit: "http://127.0.0.1:8080/", Terrain: 1, Pack: 1, Limit: 1, Until: time.Second, Version: "2.1.0"})
	rep.RecordVisit(&swarm.Visit{
		URL:        "http://127.0.0.1:8080/",
		StatusCode: 200,
		Duration:   50 * time.Millisecond,
	})
	rendered, err := rep.Render()
	if err != nil {
		t.Fatalf("Render v2.1: %v", err)
	}
	newPath := filepath.Join(dir, "v21.json")
	if err := os.WriteFile(newPath, rendered.JSON, 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := CompareFiles(oldPath, newPath, CompareOptions{
		MaxFailureDelta: -1,
		MaxP95DeltaMS:   0,
		MaxRescuedDrop:  -1,
	})
	if err != nil {
		t.Fatalf("CompareFiles v2.0 vs v2.1: %v", err)
	}
	if res.Regressed {
		t.Errorf("unexpected regression comparing v2.0 and v2.1 with gates disabled: %+v", res)
	}
	if res.OldCapacity != 0 || res.NewCapacity != 0 || res.CapacityDelta != 0 {
		t.Errorf("expected zero capacity deltas for non-capacity reports, got old=%d new=%d delta=%d",
			res.OldCapacity, res.NewCapacity, res.CapacityDelta)
	}
}

func TestCapacityReport_SetCapacityDeepCopyAndGates(t *testing.T) {
	rep := New(swarm.Config{Hit: "http://127.0.0.1:8080/", Terrain: 1, Pack: 1, Limit: 1, Until: time.Second})

	summary := &capacity.Summary{
		Options: capacity.Options{
			Start:          1,
			Max:            64,
			TargetP95:      200 * time.Millisecond,
			MaxFailureRate: 0.01,
		},
		Best: capacity.LevelResult{
			Concurrency: 16,
			Visits:      400,
			Errors:      1,
			FailureRate: 0.0025,
			P50:         40 * time.Millisecond,
			P95:         120 * time.Millisecond,
			P99:         160 * time.Millisecond,
			RPS:         125.0,
			Passed:      true,
			Phase:       capacity.PhaseConfirm,
		},
		Peak: capacity.LevelResult{
			Concurrency: 12,
			RPS:         140.0,
			Passed:      true,
		},
		Levels: []capacity.LevelResult{
			{Concurrency: 1, Visits: 50, P95: 15 * time.Millisecond, RPS: 20, Passed: true, Phase: capacity.PhaseDoubling},
			{Concurrency: 16, Visits: 400, P95: 120 * time.Millisecond, RPS: 125, Passed: true, Phase: capacity.PhaseConfirm},
		},
		RecommendedMax: 16,
		Verdict:        "Your host can handle 16 concurrent lemmings.",
	}
	rep.SetCapacity(summary)

	// Mutate caller's summary and slice after SetCapacity — must not affect Reporter (C2/R1).
	summary.RecommendedMax = 999
	summary.Verdict = "MUTATED"
	summary.Levels[0].Concurrency = 777

	got := rep.Result()
	if got.Capacity == nil {
		t.Fatal("expected Capacity to be non-nil")
	}
	if got.Capacity.RecommendedMax != 16 || got.Capacity.Verdict != "Your host can handle 16 concurrent lemmings." {
		t.Fatalf("SetCapacity did not isolate struct fields: %+v", got.Capacity)
	}
	if len(got.Capacity.Levels) != 2 || got.Capacity.Levels[0].Concurrency != 1 {
		t.Fatalf("SetCapacity did not deep-copy Levels slice: %+v", got.Capacity.Levels)
	}
	if got.GatesFailed() {
		t.Errorf("passing capacity benchmark should not fail gates, got %+v", got.Gates)
	}

	// Mutating the returned Data.Capacity slice must not affect subsequent Result() snapshots.
	got.Capacity.Levels[0].Concurrency = 555
	if rep.Result().Capacity.Levels[0].Concurrency != 1 {
		t.Fatal("Result() returned aliased Capacity.Levels slice")
	}

	// Non-interrupted 0-capacity run must append failed "capacity benchmark" gate.
	rep.SetCapacity(&capacity.Summary{
		Options:        capacity.DefaultOptions(),
		Best:           capacity.LevelResult{Concurrency: 0},
		Interrupted:    false,
		RecommendedMax: 0,
		Verdict:        "Even 1 concurrent lemming(s) missed the SLO target.",
	})
	failedData := rep.Result()
	if !failedData.GatesFailed() || failedData.Verdict != "FAILED" {
		t.Fatalf("expected 0-capacity non-interrupted run to fail gates: verdict=%q gates=%+v",
			failedData.Verdict, failedData.Gates)
	}
	foundGate := false
	for _, g := range failedData.Gates {
		if g.Name == "capacity benchmark" {
			foundGate = true
			if g.Passed || g.Limit != ">= 1 concurrent lemming" || g.Observed != "0 concurrent lemmings" {
				t.Errorf("unexpected capacity gate: %+v", g)
			}
		}
	}
	if !foundGate {
		t.Fatalf("missing 'capacity benchmark' gate in %+v", failedData.Gates)
	}

	// Interrupted 0-capacity run must NOT append the failed gate.
	rep.SetCapacity(&capacity.Summary{
		Options:     capacity.DefaultOptions(),
		Best:        capacity.LevelResult{Concurrency: 0},
		Interrupted: true,
		Verdict:     "Interrupted.",
	})
	interruptedData := rep.Result()
	if interruptedData.GatesFailed() {
		t.Fatalf("interrupted 0-capacity run should not fail gates, got %+v", interruptedData.Gates)
	}

	// Passing nil clears Capacity.
	rep.SetCapacity(nil)
	if rep.Result().Capacity != nil {
		t.Fatal("SetCapacity(nil) did not clear Capacity")
	}
}

func TestCapacitySVG_EdgeCasesAndMarkers(t *testing.T) {
	// Nil and empty summaries return muted fallback without <svg>.
	if out := string(CapacitySVG(nil)); strings.Contains(out, "<svg") || !strings.Contains(out, "muted") {
		t.Errorf("CapacitySVG(nil) = %q, want muted fallback", out)
	}
	if out := string(CapacitySVG(&capacity.Summary{})); strings.Contains(out, "<svg") {
		t.Errorf("CapacitySVG(empty) unexpectedly emitted svg: %q", out)
	}

	// Single level must render cleanly without polyline or NaN/Inf.
	single := &capacity.Summary{
		Options: capacity.Options{TargetP95: 500 * time.Millisecond},
		Best:    capacity.LevelResult{Concurrency: 4, P95: 100 * time.Millisecond, RPS: 42.5, Passed: true},
		Peak:    capacity.LevelResult{Concurrency: 4, P95: 100 * time.Millisecond, RPS: 42.5, Passed: true},
		Levels:  []capacity.LevelResult{{Concurrency: 4, P95: 100 * time.Millisecond, RPS: 42.5, Passed: true, Phase: capacity.PhaseDoubling}},
	}
	singleSVG := string(CapacitySVG(single))
	for _, want := range []string{"<svg", "cap-slo", "Confirmed Max: 4", "Peak Knee: 4", "cap-dot-pass"} {
		if !strings.Contains(singleSVG, want) {
			t.Errorf("single-level CapacitySVG missing %q", want)
		}
	}
	if strings.Contains(singleSVG, "NaN") || strings.Contains(singleSVG, "Inf") {
		t.Errorf("single-level CapacitySVG contains invalid numeric output: %s", singleSVG)
	}

	// Multi-level with duplicate concurrency (doubling + confirm re-run), distinct Peak and Best, and failing overload level.
	multi := &capacity.Summary{
		Options: capacity.Options{TargetP95: 250 * time.Millisecond},
		Best:    capacity.LevelResult{Concurrency: 16, P95: 210 * time.Millisecond, RPS: 190.0, Passed: true},
		Peak:    capacity.LevelResult{Concurrency: 12, P95: 150 * time.Millisecond, RPS: 240.0, Passed: true},
		Levels: []capacity.LevelResult{
			{Concurrency: 1, P95: 15 * time.Millisecond, RPS: 30, Passed: true, Phase: capacity.PhaseDoubling},
			{Concurrency: 8, P95: 90 * time.Millisecond, RPS: 170, Passed: true, Phase: capacity.PhaseDoubling},
			{Concurrency: 16, P95: 180 * time.Millisecond, RPS: 205, Passed: true, Phase: capacity.PhaseDoubling},
			{Concurrency: 32, P95: 620 * time.Millisecond, RPS: 160, Passed: false, Phase: capacity.PhaseDoubling},
			{Concurrency: 12, P95: 150 * time.Millisecond, RPS: 240, Passed: true, Phase: capacity.PhaseNarrowing},
			// Confirm re-run updates concurrency 16 with latest p95/RPS.
			{Concurrency: 16, P95: 210 * time.Millisecond, RPS: 190, Passed: true, Phase: capacity.PhaseConfirm},
		},
	}
	svg := string(CapacitySVG(multi))
	for _, want := range []string{
		`<svg class="chart cap-chart"`,
		`class="cap-slo dash"`,
		`SLO 250 ms`,
		`class="s-p95 line"`,
		`class="s-rate line"`,
		`class="cap-dot-pass"`,
		`class="cap-dot-fail"`,
		`Confirmed Max: 16`,
		`Peak Knee: 12 (240.0/s)`,
		`class="cap-best dash"`,
		`class="cap-peak dash"`,
	} {
		if !strings.Contains(svg, want) {
			t.Errorf("multi-level CapacitySVG missing %q", want)
		}
	}
	// Verify deduplication: 5 unique concurrency levels (1, 8, 12, 16, 32) -> 5 latency dots, not 6.
	passDots := strings.Count(svg, `class="cap-dot-pass"`)
	failDots := strings.Count(svg, `class="cap-dot-fail"`)
	if passDots != 4 || failDots != 1 {
		t.Errorf("deduped dot counts = pass:%d fail:%d, want pass:4 fail:1", passDots, failDots)
	}

	// Hostile NaN/Inf/negative values must never produce NaN or Inf in SVG attributes.
	hostile := &capacity.Summary{
		Options: capacity.Options{TargetP95: -5 * time.Millisecond},
		Levels: []capacity.LevelResult{
			{Concurrency: 1, P95: -10 * time.Millisecond, RPS: math.NaN(), Passed: true},
			{Concurrency: 2, P95: 20 * time.Millisecond, RPS: math.Inf(1), Passed: false},
		},
	}
	hostileSVG := string(CapacitySVG(hostile))
	if strings.Contains(hostileSVG, "NaN") || strings.Contains(hostileSVG, "Inf") {
		t.Errorf("hostile CapacitySVG leaked NaN/Inf: %s", hostileSVG)
	}
}

func TestProtocolReport_ClassicHTTPOmittedAndNonHTTPProtocols(t *testing.T) {
	// Classic HTTP visits (including hitHTTP-populated Protocol="http", Operation="GET /")
	// must NOT emit a ProtocolReport or clutter HTML/Markdown reports.
	httpRep := New(swarm.Config{
		Hit:      "http://127.0.0.1:8080/",
		Protocol: protocol.HTTP,
		Terrain:  1,
		Pack:     1,
		Limit:    1,
		Until:    time.Second,
	})
	httpRep.RecordVisit(&swarm.Visit{
		URL:        "http://127.0.0.1:8080/",
		Method:     "GET",
		Protocol:   protocol.HTTP,
		Operation:  "GET /",
		Backend:    "127.0.0.1:8080",
		StatusCode: 200,
		Duration:   10 * time.Millisecond,
	})
	httpData := httpRep.Result()
	if httpData.Protocol != nil {
		t.Fatalf("classic HTTP run must have nil Protocol, got %+v", httpData.Protocol)
	}
	if httpData.LoadBalancer != nil {
		t.Fatalf("classic single-target HTTP run must have nil LoadBalancer, got %+v", httpData.LoadBalancer)
	}
	if live := httpRep.Live(5, 5); len(live.Operations) != 0 {
		t.Fatalf("classic HTTP Live.Operations should be empty, got %+v", live.Operations)
	}
	renderedHTTP, err := httpRep.Render()
	if err != nil {
		t.Fatalf("Render classic HTTP: %v", err)
	}
	for _, forbidden := range []string{"Capacity benchmark", "Protocol operations", "Load-balancer distribution"} {
		if strings.Contains(renderedHTTP.HTML, forbidden) {
			t.Errorf("classic HTTP HTML unexpectedly contains %q", forbidden)
		}
	}
	for _, forbidden := range []string{"## capacity benchmark", "## protocol operations", "## load-balancer distribution"} {
		if strings.Contains(renderedHTTP.Markdown, forbidden) {
			t.Errorf("classic HTTP Markdown unexpectedly contains %q", forbidden)
		}
	}

	// MCP workload + per-op metrics + deep-copy isolation.
	mcpRep := New(swarm.Config{
		Hit:          "http://127.0.0.1:9000/mcp",
		Protocol:     protocol.MCP,
		MCPTransport: protocol.MCPStreamableHTTP,
		Terrain:      1,
		Pack:         1,
		Limit:        1,
		Until:        time.Second,
	})
	workload := &protocol.MCPWorkload{
		Server: protocol.MCPServerInfo{
			Name:            "arcade-mcp",
			Version:         "1.4.0",
			ProtocolVersion: "2025-06-18",
		},
		Transport:  protocol.MCPStreamableHTTP,
		Discovered: []string{"get_status", "list_scores", "reset_db"},
		Skipped:    []protocol.MCPSkippedTool{{Name: "reset_db", Reason: "destructiveHint is true"}},
	}
	mcpRep.SetMCPWorkload(workload)
	// Mutate caller's workload slices after SetMCPWorkload.
	workload.Discovered[0] = "MUTATED"
	workload.Skipped[0].Reason = "MUTATED"

	mcpRep.RecordVisit(&swarm.Visit{
		URL:        "http://127.0.0.1:9000/mcp",
		Protocol:   protocol.MCP,
		Operation:  "mcp:tools/call:get_status",
		StatusCode: 200,
		BytesIn:    256,
		Duration:   20 * time.Millisecond,
	})
	mcpRep.RecordVisit(&swarm.Visit{
		URL:        "http://127.0.0.1:9000/mcp",
		Protocol:   protocol.MCP,
		Operation:  "mcp:tools/call:get_status",
		StatusCode: 500,
		BytesIn:    128,
		Duration:   80 * time.Millisecond,
		Failed:     true,
		Error:      errors.New("boom"),
	})
	// Cancelled visit should count in Hits/Bytes, NOT in FailRate denominator or latency.
	mcpRep.RecordVisit(&swarm.Visit{
		URL:       "http://127.0.0.1:9000/mcp",
		Protocol:  protocol.MCP,
		Operation: "mcp:tools/call:get_status",
		BytesIn:   64,
		Duration:  5 * time.Second,
		Cancelled: true,
	})

	mcpData := mcpRep.Result()
	if mcpData.Protocol == nil {
		t.Fatal("expected Protocol report for MCP")
	}
	pr := mcpData.Protocol
	if pr.Name != protocol.MCP || pr.Transport != protocol.MCPStreamableHTTP ||
		pr.ServerName != "arcade-mcp" || pr.ServerVersion != "1.4.0" || pr.ProtocolVersion != "2025-06-18" {
		t.Fatalf("unexpected MCP metadata: %+v", pr)
	}
	if len(pr.DiscoveredTools) != 3 || pr.DiscoveredTools[0] != "get_status" {
		t.Fatalf("SetMCPWorkload did not isolate DiscoveredTools: %+v", pr.DiscoveredTools)
	}
	if len(pr.SkippedTools) != 1 || pr.SkippedTools[0].Reason != "destructiveHint is true" {
		t.Fatalf("SetMCPWorkload did not isolate SkippedTools: %+v", pr.SkippedTools)
	}
	if len(pr.Operations) != 1 {
		t.Fatalf("expected 1 operation row, got %d", len(pr.Operations))
	}
	op := pr.Operations[0]
	if op.Operation != "mcp:tools/call:get_status" || op.Hits != 3 || op.Failed != 1 || op.FailRate != 0.5 || op.Bytes != 448 {
		t.Errorf("unexpected OperationReport: %+v", op)
	}
	if op.P95 != 80*time.Millisecond {
		t.Errorf("op.P95 = %s, want 80ms (cancelled 5s visit must not pollute latency)", op.P95)
	}

	// WS + SSE streaming counters and TTFE percentiles, plus non-streamed Ingest path.
	streamRep := New(swarm.Config{Hit: "http://127.0.0.1:9000/events", Protocol: protocol.SSE})
	streamRep.Ingest(swarm.LifeLog{
		Streamed: false,
		Visits: []swarm.Visit{
			{URL: "http://127.0.0.1:9000/events", Protocol: protocol.SSE, Operation: "sse:/events", StatusCode: 200, Duration: 100 * time.Millisecond, SSEEvents: 10, TTFE: 15 * time.Millisecond, FramesSent: 2, FramesRecv: 3},
			{URL: "http://127.0.0.1:9000/events", Protocol: protocol.SSE, Operation: "sse:/events", StatusCode: 200, Duration: 120 * time.Millisecond, SSEEvents: 12, TTFE: 45 * time.Millisecond, FramesSent: 1, FramesRecv: 4},
			{URL: "http://127.0.0.1:9000/events", Protocol: protocol.SSE, Operation: "sse:/events", Cancelled: true, SSEEvents: 3, TTFE: 9 * time.Second, FramesSent: 1, FramesRecv: 1},
		},
	})
	sp := streamRep.Result().Protocol
	if sp == nil {
		t.Fatal("expected Protocol report for streaming Ingest")
	}
	if sp.WSFramesSent != 4 || sp.WSFramesRecv != 8 || sp.SSEEvents != 25 {
		t.Errorf("streaming counts = sent:%d recv:%d sse:%d, want 4/8/25", sp.WSFramesSent, sp.WSFramesRecv, sp.SSEEvents)
	}
	if sp.TTFEP50 != 15*time.Millisecond || sp.TTFEP95 != 45*time.Millisecond {
		t.Errorf("TTFE p50=%s p95=%s, want 15ms/45ms (cancelled 9s must not pollute)", sp.TTFEP50, sp.TTFEP95)
	}
}

func TestProtocolReport_OperationCap256AndLiveCap64(t *testing.T) {
	rep := New(swarm.Config{Hit: "http://127.0.0.1:9000/rpc", Protocol: protocol.JSONRPC})
	for i := range 300 {
		// Give lower indices higher hit counts so sorting is deterministic and verifiable.
		hits := 1
		if i < 5 {
			hits = 10 - i
		}
		for range hits {
			rep.RecordVisit(&swarm.Visit{
				URL:        "http://127.0.0.1:9000/rpc",
				Protocol:   protocol.JSONRPC,
				Operation:  fmt.Sprintf("rpc:op-%03d", i),
				StatusCode: 200,
				Duration:   5 * time.Millisecond,
			})
		}
	}

	d := rep.Result()
	if d.Protocol == nil {
		t.Fatal("expected Protocol report")
	}
	if d.Protocol.Transport != protocol.HTTP {
		t.Errorf("JSONRPC HTTP Transport = %q, want http", d.Protocol.Transport)
	}
	if len(d.Protocol.Operations) != maxReportOperations+1 {
		t.Fatalf("len(Operations) = %d, want %d (256 unique + overflow)", len(d.Protocol.Operations), maxReportOperations+1)
	}
	var otherRow *OperationReport
	for i := range d.Protocol.Operations {
		if d.Protocol.Operations[i].Operation == otherOperation {
			otherRow = &d.Protocol.Operations[i]
			break
		}
	}
	if otherRow == nil || otherRow.Hits != 44 {
		t.Fatalf("expected %q overflow row with 44 hits, got %+v", otherOperation, otherRow)
	}

	live := rep.Live(0, 0)
	if len(live.Operations) != maxLiveRows {
		t.Fatalf("len(Live.Operations) = %d, want %d", len(live.Operations), maxLiveRows)
	}
	// First live row must be the highest-hit row (otherOperation has 44 hits!).
	if live.Operations[0].Operation != otherOperation || live.Operations[0].Hits != 44 {
		t.Errorf("top live op = %+v, want %q (44 hits)", live.Operations[0], otherOperation)
	}
	if live.Operations[1].Operation != "rpc:op-000" || live.Operations[1].Hits != 10 {
		t.Errorf("second live op = %+v, want rpc:op-000 (10 hits)", live.Operations[1])
	}
}

func TestLBReport_VerdictsFairnessAndCap128(t *testing.T) {
	t.Run("balanced", func(t *testing.T) {
		rawTarget := (&url.URL{
			Scheme:   "http",
			User:     url.UserPassword("test-actor", "placeholder-not-real"),
			Host:     "127.0.0.1:8080",
			Path:     "/",
			RawQuery: "q=redacted-query",
		}).String()
		rep := New(swarm.Config{
			Hit:            rawTarget + ",http://127.0.0.1:8081/",
			Targets:        []string{rawTarget, "http://127.0.0.1:8081/"},
			TargetStrategy: swarm.TargetStrategyRoundRobin,
			ConnMode:       swarm.ConnModeReuse,
			LBHeaders:      []string{"X-Served-By"},
		})
		for i := range 55 {
			rep.RecordVisit(&swarm.Visit{
				URL:        "http://127.0.0.1:8080/",
				Backend:    "node-a",
				StatusCode: 200,
				Duration:   10 * time.Millisecond,
				Timing:     swarm.RequestTiming{Reused: i > 0},
			})
		}
		for range 45 {
			rep.RecordVisit(&swarm.Visit{
				URL:        "http://127.0.0.1:8081/",
				Backend:    "node-b",
				StatusCode: 200,
				Duration:   20 * time.Millisecond,
				Timing:     swarm.RequestTiming{Reused: true},
			})
		}

		d := rep.Result()
		// Verify URL credentials/query stripped from Data.Config.Targets and Hit (S5).
		if strings.Contains(d.Config.Hit, "placeholder-not-real") || strings.Contains(d.Config.Hit, "redacted-query") {
			t.Errorf("Hit was not sanitized: %q", d.Config.Hit)
		}
		for _, tgt := range d.Config.Targets {
			if strings.Contains(tgt, "placeholder-not-real") || strings.Contains(tgt, "redacted-query") {
				t.Errorf("Target was not sanitized: %q", tgt)
			}
		}

		lb := d.LoadBalancer
		if lb == nil {
			t.Fatal("expected LoadBalancer report")
		}
		if lb.BalanceVerdict != "balanced" {
			t.Errorf("BalanceVerdict = %q, want balanced (jain=%v skew=%v)", lb.BalanceVerdict, lb.JainFairness, lb.MaxSkewPercent)
		}
		if lb.BackendsCount != 2 || lb.Strategy != swarm.TargetStrategyRoundRobin || lb.ConnMode != swarm.ConnModeReuse {
			t.Errorf("unexpected LB metadata: %+v", lb)
		}
		if math.Abs(lb.MaxSkewPercent-5.0) > 1e-6 {
			t.Errorf("MaxSkewPercent = %v, want 5.0", lb.MaxSkewPercent)
		}
		// Jain = 100^2 / (2 * (55^2 + 45^2)) = 10000 / 10100 = 0.990099...
		wantJain := 10000.0 / (2.0 * (55*55 + 45*45))
		if math.Abs(lb.JainFairness-wantJain) > 1e-6 {
			t.Errorf("JainFairness = %v, want %v", lb.JainFairness, wantJain)
		}
		if len(lb.Backends) != 2 || lb.Backends[0].Backend != "node-a" || lb.Backends[0].Hits != 55 {
			t.Fatalf("unexpected Backends order/counts: %+v", lb.Backends)
		}
		if math.Abs(lb.Backends[1].ReusedPercent-100.0) > 1e-6 {
			t.Errorf("node-b ReusedPercent = %v, want 100", lb.Backends[1].ReusedPercent)
		}

		live := rep.Live(0, 0)
		if math.Abs(live.BackendSkew-lb.MaxSkewPercent) > 1e-6 || math.Abs(live.JainFairness-lb.JainFairness) > 1e-6 {
			t.Errorf("Live fairness/skew mismatch: live=(%v,%v) lb=(%v,%v)",
				live.JainFairness, live.BackendSkew, lb.JainFairness, lb.MaxSkewPercent)
		}
		if len(live.Backends) != 2 || math.Abs(live.Backends[0].Share-0.55) > 1e-6 {
			t.Errorf("unexpected Live.Backends: %+v", live.Backends)
		}
	})

	t.Run("skewed", func(t *testing.T) {
		rep := New(swarm.Config{Hit: "http://127.0.0.1:8080/", LBHeaders: []string{"X-Backend"}})
		for range 90 {
			rep.RecordVisit(&swarm.Visit{URL: "http://127.0.0.1:8080/", Backend: "hot", StatusCode: 200, Duration: 10 * time.Millisecond})
		}
		for range 10 {
			rep.RecordVisit(&swarm.Visit{URL: "http://127.0.0.1:8080/", Backend: "cold", StatusCode: 500, Failed: true, Duration: 30 * time.Millisecond})
		}
		lb := rep.Result().LoadBalancer
		if lb == nil || lb.BalanceVerdict != "skewed" {
			t.Fatalf("expected skewed verdict, got %+v", lb)
		}
		if math.Abs(lb.MaxSkewPercent-40.0) > 1e-6 {
			t.Errorf("MaxSkewPercent = %v, want 40.0", lb.MaxSkewPercent)
		}
		if lb.Backends[1].FailRate != 1.0 {
			t.Errorf("cold backend FailRate = %v, want 1.0", lb.Backends[1].FailRate)
		}
	})

	t.Run("pinned_multi_target_and_lb_header", func(t *testing.T) {
		rep := New(swarm.Config{
			Hit:     "http://127.0.0.1:8080/,http://127.0.0.1:8081/",
			Targets: []string{"http://127.0.0.1:8080/", "http://127.0.0.1:8081/"},
		})
		for range 10 {
			rep.RecordVisit(&swarm.Visit{URL: "http://127.0.0.1:8080/", Backend: "sticky-1", StatusCode: 200, Duration: 5 * time.Millisecond})
		}
		if lb := rep.Result().LoadBalancer; lb == nil || lb.BalanceVerdict != "pinned" {
			t.Fatalf("expected pinned verdict for multi-target hitting 1 backend, got %+v", lb)
		}

		repHdr := New(swarm.Config{
			Hit:       "http://127.0.0.1:8080/",
			LBHeaders: []string{"X-Served-By"},
		})
		repHdr.RecordVisit(&swarm.Visit{URL: "http://127.0.0.1:8080/", Backend: "only-one", StatusCode: 200, Duration: 5 * time.Millisecond})
		if lb := repHdr.Result().LoadBalancer; lb == nil || lb.BalanceVerdict != "pinned" {
			t.Fatalf("expected pinned verdict for LBHeaders hitting 1 backend, got %+v", lb)
		}
	})

	t.Run("single_conn_mode_fresh", func(t *testing.T) {
		rep := New(swarm.Config{Hit: "http://127.0.0.1:8080/", ConnMode: swarm.ConnModeFresh})
		rep.RecordVisit(&swarm.Visit{URL: "http://127.0.0.1:8080/", PeerAddr: "127.0.0.1:8080", StatusCode: 200, Duration: 5 * time.Millisecond})
		lb := rep.Result().LoadBalancer
		if lb == nil || lb.BalanceVerdict != "single" || lb.BackendsCount != 1 {
			t.Fatalf("expected single verdict for ConnModeFresh with 1 backend, got %+v", lb)
		}
	})

	t.Run("cap_128_and_live_64", func(t *testing.T) {
		rep := New(swarm.Config{Hit: "http://127.0.0.1:8080/", LBHeaders: []string{"X-Backend"}})
		for i := range 160 {
			rep.RecordVisit(&swarm.Visit{
				URL:        "http://127.0.0.1:8080/",
				Backend:    fmt.Sprintf("pod-%03d", i),
				StatusCode: 200,
				Duration:   5 * time.Millisecond,
			})
		}
		lb := rep.Result().LoadBalancer
		if lb == nil {
			t.Fatal("expected LoadBalancer report")
		}
		if lb.BackendsCount != maxReportBackends+1 || len(lb.Backends) != maxReportBackends+1 {
			t.Fatalf("BackendsCount=%d len=%d, want %d", lb.BackendsCount, len(lb.Backends), maxReportBackends+1)
		}
		if lb.Backends[0].Backend != otherBackend || lb.Backends[0].Hits != 32 {
			t.Errorf("expected top overflow backend %q with 32 hits, got %+v", otherBackend, lb.Backends[0])
		}
		live := rep.Live(0, 0)
		if len(live.Backends) != maxLiveRows {
			t.Fatalf("len(Live.Backends) = %d, want %d", len(live.Backends), maxLiveRows)
		}
		if live.Backends[0].Backend != otherBackend || live.Backends[0].Hits != 32 {
			t.Errorf("top live backend = %+v, want %q (32 hits)", live.Backends[0], otherBackend)
		}
	})
}

func TestV21Templates_RenderAndXSSMarkdownEscaping(t *testing.T) {
	xss := `<script>alert(1)</script>`
	imgXSS := `"><img src=x onerror=alert(2)>`
	mdInject := "evil|cell\n|injected|"

	rep := New(swarm.Config{
		Hit:            "http://127.0.0.1:8080/mcp",
		Protocol:       protocol.MCP,
		MCPTransport:   protocol.MCPStreamableHTTP,
		TargetStrategy: swarm.TargetStrategyRoundRobin,
		ConnMode:       swarm.ConnModeFresh,
		LBHeaders:      []string{"X-Served-By", xss, mdInject},
		Version:        "2.1.0",
		Terrain:        1,
		Pack:           2,
		Limit:          2,
		Until:          time.Second,
	})
	rep.SetCapacity(&capacity.Summary{
		Options: capacity.Options{Start: 1, Max: 32, TargetP95: 300 * time.Millisecond, MaxFailureRate: 0.01},
		Best:    capacity.LevelResult{Concurrency: 8, Visits: 200, Errors: 0, P50: 25 * time.Millisecond, P95: 90 * time.Millisecond, P99: 130 * time.Millisecond, RPS: 100.0, Passed: true, Phase: capacity.PhaseConfirm},
		Peak:    capacity.LevelResult{Concurrency: 8, RPS: 100.0, Passed: true},
		Levels: []capacity.LevelResult{
			{Concurrency: 8, Visits: 200, Errors: 0, P50: 25 * time.Millisecond, P95: 90 * time.Millisecond, P99: 130 * time.Millisecond, RPS: 100.0, Passed: true, Phase: xss},
			{Concurrency: 16, Visits: 150, Errors: 15, FailureRate: 0.10, P50: 100 * time.Millisecond, P95: 450 * time.Millisecond, P99: 600 * time.Millisecond, RPS: 75.0, Passed: false, Phase: mdInject, Reason: imgXSS + " " + mdInject},
		},
		RecommendedMax: 8,
		Verdict:        "Host verdict " + xss + " " + mdInject,
	})
	rep.SetMCPWorkload(&protocol.MCPWorkload{
		Server: protocol.MCPServerInfo{
			Name:            "srv-" + xss + "-" + mdInject,
			Version:         "1.0-" + imgXSS,
			ProtocolVersion: "2025-06-18",
		},
		Transport:  protocol.MCPStreamableHTTP,
		Discovered: []string{"safe_tool", xss, mdInject},
		Skipped:    []protocol.MCPSkippedTool{{Name: xss, Reason: imgXSS + " " + mdInject}},
	})
	rep.RecordVisit(&swarm.Visit{
		URL:        "http://127.0.0.1:8080/mcp",
		Protocol:   protocol.MCP,
		Operation:  "op-" + xss + "-" + mdInject,
		Backend:    "be-" + xss + "-" + mdInject,
		StatusCode: 200,
		BytesIn:    1024,
		Duration:   30 * time.Millisecond,
		FramesSent: 5,
		FramesRecv: 6,
		SSEEvents:  7,
		TTFE:       12 * time.Millisecond,
	})
	rep.RecordVisit(&swarm.Visit{
		URL:        "http://127.0.0.1:8080/mcp",
		Protocol:   protocol.MCP,
		Operation:  "mcp:tools/call:safe_tool",
		Backend:    "be-clean-2",
		StatusCode: 200,
		BytesIn:    512,
		Duration:   20 * time.Millisecond,
		Timing:     swarm.RequestTiming{Reused: true},
	})

	rendered, err := rep.Render()
	if err != nil {
		t.Fatalf("Render v2.1: %v", err)
	}

	// Verify HTML renders all 3 sections + CapacitySVG and strictly escapes XSS.
	for _, want := range []string{
		"Capacity benchmark",
		`<svg class="chart cap-chart"`,
		"Protocol operations",
		"Discovered MCP tools",
		"Skipped MCP tools",
		"Load-balancer distribution",
		"&lt;script&gt;alert(1)&lt;/script&gt;",
	} {
		if !strings.Contains(rendered.HTML, want) {
			t.Errorf("HTML missing expected content %q", want)
		}
	}
	if strings.Contains(rendered.HTML, xss) {
		t.Fatal("HTML contains unescaped <script> XSS payload!")
	}
	if strings.Contains(rendered.HTML, `<img src=x onerror=alert(2)>`) {
		t.Fatal("HTML contains unescaped <img> onerror XSS payload!")
	}

	// Verify Markdown renders all 3 sections and escapes pipes/newlines in table cells.
	for _, want := range []string{
		"## capacity benchmark",
		"| phase | lemmings | visits | errors | fail% | p50 | p95 | p99 | rps | result |",
		"## protocol operations",
		"### skipped tools",
		"### operations",
		"## load-balancer distribution",
		`evil\|cell \|injected\|`,
		"schema 2.1",
	} {
		if !strings.Contains(rendered.Markdown, want) {
			t.Errorf("Markdown missing expected content %q", want)
		}
	}
	for _, line := range strings.Split(rendered.Markdown, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "|injected|") {
			t.Fatalf("Markdown table injection broke onto new line: %q", line)
		}
	}

	// Verify JSON round-trip includes all v2.1 sections cleanly.
	var decoded Data
	if err := json.Unmarshal(rendered.JSON, &decoded); err != nil {
		t.Fatalf("unmarshal v2.1 JSON: %v", err)
	}
	if decoded.SchemaVersion != "2.1" || decoded.Capacity == nil || decoded.Protocol == nil || decoded.LoadBalancer == nil {
		t.Fatalf("JSON round-trip lost v2.1 fields: schema=%q cap=%v proto=%v lb=%v",
			decoded.SchemaVersion, decoded.Capacity != nil, decoded.Protocol != nil, decoded.LoadBalancer != nil)
	}
}

func TestCompare_CapacityDropGatesAndZeroValueSafety(t *testing.T) {
	mkCap := func(recMax int) Data {
		return Data{
			SchemaVersion:  SchemaVersion,
			Config:         swarm.Config{Hit: "http://127.0.0.1:8080/"},
			RescuedPercent: 100,
			P95:            50 * time.Millisecond,
			Capacity:       &capacity.Summary{RecommendedMax: recMax},
		}
	}

	// 1. Go zero-value CompareOptions{} must NOT trigger capacity drop gate.
	zeroRes := Compare(mkCap(100), mkCap(20), CompareOptions{})
	if zeroRes.OldCapacity != 100 || zeroRes.NewCapacity != 20 || zeroRes.CapacityDelta != -80 {
		t.Fatalf("unexpected capacity deltas: old=%d new=%d delta=%d",
			zeroRes.OldCapacity, zeroRes.NewCapacity, zeroRes.CapacityDelta)
	}
	for _, g := range zeroRes.Gates {
		if g.Name == "capacity drop" {
			t.Fatalf("zero-value CompareOptions{} unexpectedly evaluated capacity drop gate: %+v", g)
		}
	}

	// 2. Explicit negative MaxCapacityDrop disables the gate even if CapacityDropGate is true.
	negRes := Compare(mkCap(100), mkCap(10), CompareOptions{
		MaxFailureDelta:  -1,
		MaxRescuedDrop:   -1,
		MaxCapacityDrop:  -1,
		CapacityDropGate: true,
	})
	if negRes.Regressed || len(negRes.Gates) != 0 {
		t.Fatalf("negative MaxCapacityDrop should disable gate, got regressed=%v gates=%+v", negRes.Regressed, negRes.Gates)
	}

	// 3. MaxCapacityDrop > 0 works without setting CapacityDropGate explicitly.
	passDrop := Compare(mkCap(100), mkCap(92), CompareOptions{
		MaxFailureDelta: -1,
		MaxRescuedDrop:  -1,
		MaxCapacityDrop: 10,
	})
	if passDrop.Regressed || len(passDrop.Gates) != 1 || !passDrop.Gates[0].Passed {
		t.Fatalf("drop of 8 with limit 10 should pass: %+v", passDrop)
	}
	failDrop := Compare(mkCap(100), mkCap(85), CompareOptions{
		MaxFailureDelta: -1,
		MaxRescuedDrop:  -1,
		MaxCapacityDrop: 10,
	})
	if !failDrop.Regressed || len(failDrop.Gates) != 1 || failDrop.Gates[0].Passed {
		t.Fatalf("drop of 15 with limit 10 should fail: %+v", failDrop)
	}

	// 4. CapacityDropGate: true + MaxCapacityDrop: 0 enforces zero regression allowed.
	strictSame := Compare(mkCap(100), mkCap(100), CompareOptions{
		MaxFailureDelta:  -1,
		MaxRescuedDrop:   -1,
		MaxCapacityDrop:  0,
		CapacityDropGate: true,
	})
	if strictSame.Regressed || len(strictSame.Gates) != 1 || !strictSame.Gates[0].Passed {
		t.Fatalf("drop of 0 with strict 0 limit should pass: %+v", strictSame)
	}
	strictImprove := Compare(mkCap(100), mkCap(115), CompareOptions{
		MaxFailureDelta:  -1,
		MaxRescuedDrop:   -1,
		MaxCapacityDrop:  0,
		CapacityDropGate: true,
	})
	if strictImprove.Regressed || strictImprove.CapacityDelta != 15 {
		t.Fatalf("capacity improvement should pass strict 0 limit: %+v", strictImprove)
	}
	strictFail := Compare(mkCap(100), mkCap(99), CompareOptions{
		MaxFailureDelta:  -1,
		MaxRescuedDrop:   -1,
		MaxCapacityDrop:  0,
		CapacityDropGate: true,
	})
	if !strictFail.Regressed || len(strictFail.Gates) != 1 || strictFail.Gates[0].Passed {
		t.Fatalf("drop of 1 with strict 0 limit should fail: %+v", strictFail)
	}

	// 5. Missing baseline capacity (OldCapacity == 0) must not spuriously fail gate.
	noBase := Compare(Data{Config: swarm.Config{Hit: "http://127.0.0.1:8080/"}}, mkCap(50), CompareOptions{
		MaxFailureDelta:  -1,
		MaxRescuedDrop:   -1,
		MaxCapacityDrop:  0,
		CapacityDropGate: true,
	})
	if noBase.Regressed || len(noBase.Gates) != 0 {
		t.Fatalf("OldCapacity==0 should not trip capacity drop gate: %+v", noBase)
	}

	// 6. Verify CompareResult JSON serialization tags.
	b, err := json.Marshal(failDrop)
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{`"old_capacity":100`, `"new_capacity":85`, `"capacity_delta":-15`} {
		if !strings.Contains(js, want) {
			t.Errorf("CompareResult JSON missing %s: %s", want, js)
		}
	}
}

func TestReporter_V21ConcurrentStress(t *testing.T) {
	rep := New(swarm.Config{
		Hit:       "http://127.0.0.1:8080/mcp",
		Protocol:  protocol.MCP,
		LBHeaders: []string{"X-Backend"},
		Terrain:   4,
		Pack:      10,
		Limit:     8,
		Until:     time.Second,
	})

	const writers = 8
	const perWriter = 50
	start := make(chan struct{})
	var wg sync.WaitGroup

	for w := range writers {
		wg.Go(func() {
			<-start
			for i := range perWriter {
				rep.RecordVisit(&swarm.Visit{
					URL:        "http://127.0.0.1:8080/mcp",
					Protocol:   protocol.MCP,
					Operation:  fmt.Sprintf("mcp:op-%d", i%12),
					Backend:    fmt.Sprintf("node-%d", (w+i)%4),
					StatusCode: 200,
					BytesIn:    128,
					Duration:   time.Duration(i+1) * time.Millisecond,
					FramesSent: 1,
					FramesRecv: 1,
					SSEEvents:  1,
					TTFE:       2 * time.Millisecond,
					Timing:     swarm.RequestTiming{Reused: i%2 == 0},
				})
				if i%10 == 0 {
					capSum := &capacity.Summary{
						Options:        capacity.DefaultOptions(),
						Best:           capacity.LevelResult{Concurrency: w + 1, Passed: true, RPS: 50},
						Levels:         []capacity.LevelResult{{Concurrency: w + 1, Passed: true, RPS: 50, P95: 10 * time.Millisecond}},
						RecommendedMax: w + 1,
						Verdict:        "ok",
					}
					rep.SetCapacity(capSum)
					capSum.Levels[0].Concurrency = 9999 // concurrent caller mutation must not race

					wl := &protocol.MCPWorkload{
						Server:     protocol.MCPServerInfo{Name: "mcp"},
						Transport:  protocol.MCPStreamableHTTP,
						Discovered: []string{"tool-a", "tool-b"},
						Skipped:    []protocol.MCPSkippedTool{{Name: "drop_db", Reason: "write"}},
					}
					rep.SetMCPWorkload(wl)
					wl.Discovered[0] = "mutated" // concurrent caller mutation must not race
				}
			}
		})
	}

	// Concurrent readers calling Live, Result, and Render simultaneously.
	for range 4 {
		wg.Go(func() {
			<-start
			for range 20 {
				_ = rep.Live(10, 10)
				_ = rep.Result()
				if _, err := rep.Render(); err != nil {
					t.Errorf("concurrent Render failed: %v", err)
				}
			}
		})
	}

	close(start)
	wg.Wait()

	final := rep.Result()
	const wantVisits = writers * perWriter
	if final.TotalVisits != wantVisits {
		t.Fatalf("TotalVisits = %d, want %d", final.TotalVisits, wantVisits)
	}
	if final.Protocol == nil || final.Protocol.WSFramesSent != wantVisits || final.Protocol.SSEEvents != wantVisits {
		t.Fatalf("unexpected final Protocol counters: %+v", final.Protocol)
	}
	if final.LoadBalancer == nil || final.LoadBalancer.BackendsCount != 4 || final.LoadBalancer.BalanceVerdict != "balanced" {
		t.Fatalf("unexpected final LoadBalancer: %+v", final.LoadBalancer)
	}
	if final.Capacity == nil || final.Capacity.Levels[0].Concurrency == 9999 {
		t.Fatalf("caller mutation leaked into final Capacity: %+v", final.Capacity)
	}
}

func TestTLSReport_TelemetryExpiryWarningBoundsAndZeroSecrets(t *testing.T) {
	// Classic plain HTTP without TLS config or handshakes must omit Data.TLS.
	plainRep := New(swarm.Config{Hit: "http://127.0.0.1:8080/", Terrain: 1, Pack: 1, Limit: 1, Until: time.Second})
	plainRep.RecordVisit(&swarm.Visit{URL: "http://127.0.0.1:8080/", StatusCode: 200, Duration: 5 * time.Millisecond})
	if got := plainRep.Result().TLS; got != nil {
		t.Fatalf("plain HTTP run must have nil TLS report, got %+v", got)
	}

	// Config-only TLS (zero visits) still populates Data.TLS without leaking file paths.
	fakeCertPath := "/tmp/not-real-example-client-cert-path.crt"
	fakeKeyPath := "/tmp/not-real-example-client-key-path.pem"
	fakeCAPath := "/tmp/not-real-example-ca-bundle-path.crt"
	fakeBearer := "placeholder-bearer-not-real-sentinel"
	fakeGRPCBody := `{"note":"placeholder-grpc-body-not-real"}`
	// Construct PEM markers dynamically so source scans never see raw PEM literals.
	pemHdr := strings.Repeat("-", 5) + "BEGIN " + "PRIVATE KEY" + strings.Repeat("-", 5)
	pemFtr := strings.Repeat("-", 5) + "END " + "PRIVATE KEY" + strings.Repeat("-", 5)
	pemBlob := pemHdr + "\nFAKEBODYNOTREAL\n" + pemFtr

	cfgOnlyRep := New(swarm.Config{
		Hit:           "https://tls.example.test/",
		TLSCertFile:   fakeCertPath,
		TLSKeyFile:    fakeKeyPath,
		TLSCAFile:     fakeCAPath,
		TLSMinVersion: discovery.TLSVersion13,
		AuthBearer:    secrets.New(fakeBearer),
		GRPCBody:      fakeGRPCBody,
	})
	cfgTLS := cfgOnlyRep.Result().TLS
	if cfgTLS == nil {
		t.Fatal("expected non-nil TLSReport when TLS config flags are set")
	}
	if cfgTLS.MinVersionConfigured != "TLS 1.3" || !cfgTLS.MutualTLS || cfgTLS.ExpiryWarning {
		t.Errorf("unexpected config-only TLSReport: %+v", cfgTLS)
	}

	// Full TLS telemetry with <30d expiry warning, earliest-expiring cert selection,
	// handshake errors, XSS/Markdown escaping, and PEM/secret scrubbing.
	xss := `<script>alert("tls")</script>`
	mdInject := "cn|pipe\n|injected|"
	expSoon := time.Now().UTC().Add(12 * 24 * time.Hour).Truncate(time.Second)
	expLater := time.Now().UTC().Add(90 * 24 * time.Hour).Truncate(time.Second)

	rep := New(swarm.Config{
		Hit:           "https://tls.example.test/",
		Version:       "2.1.0",
		Terrain:       1,
		Pack:          2,
		Limit:         2,
		Until:         time.Second,
		TLSCertFile:   fakeCertPath,
		TLSKeyFile:    fakeKeyPath,
		TLSCAFile:     fakeCAPath,
		TLSMinVersion: discovery.TLSVersion12,
		AuthBearer:    secrets.New(fakeBearer),
		GRPCBody:      fakeGRPCBody,
	})
	rep.RecordVisit(&swarm.Visit{
		URL:        "https://tls.example.test/a",
		StatusCode: 200,
		Duration:   15 * time.Millisecond,
		TLS: &discovery.TLSInfo{
			Version:      "TLS 1.3",
			CipherSuite:  "TLS_AES_128_GCM_SHA256",
			ALPN:         "h2",
			CertSubject:  "healthy.example.test",
			CertIssuer:   "Example Root CA",
			CertNotAfter: expLater,
			CertDaysLeft: 90,
			MutualTLS:    true,
		},
	})
	rep.RecordVisit(&swarm.Visit{
		URL:        "https://tls.example.test/b",
		StatusCode: 200,
		Duration:   20 * time.Millisecond,
		TLS: &discovery.TLSInfo{
			Version:      "TLS 1.2",
			CipherSuite:  "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
			ALPN:         "http/1.1",
			CertSubject:  "expiring-" + xss + "-" + mdInject,
			CertIssuer:   "Issuer " + pemBlob,
			CertNotAfter: expSoon,
			CertDaysLeft: 12,
			MutualTLS:    true,
		},
	})
	rep.RecordVisit(&swarm.Visit{
		URL:       "https://tls.example.test/bad",
		Duration:  5 * time.Millisecond,
		Failed:    true,
		ErrorKind: "tls",
		Error:     errors.New("x509: certificate signed by unknown authority"),
	})

	data := rep.Result()
	if data.TLS == nil {
		t.Fatal("expected non-nil Data.TLS")
	}
	tlsRep := data.TLS
	if tlsRep.MinVersionConfigured != "TLS 1.2" || !tlsRep.MutualTLS {
		t.Errorf("MinVersionConfigured=%q MutualTLS=%v, want TLS 1.2 / true", tlsRep.MinVersionConfigured, tlsRep.MutualTLS)
	}
	if tlsRep.Handshakes != 2 || tlsRep.HandshakeErrors != 1 {
		t.Errorf("Handshakes=%d HandshakeErrors=%d, want 2/1", tlsRep.Handshakes, tlsRep.HandshakeErrors)
	}
	if len(tlsRep.Versions) != 2 || len(tlsRep.Ciphers) != 2 || len(tlsRep.ALPNs) != 2 {
		t.Errorf("unexpected TLS breakdown lengths: ver=%d cipher=%d alpn=%d", len(tlsRep.Versions), len(tlsRep.Ciphers), len(tlsRep.ALPNs))
	}
	if !tlsRep.ExpiryWarning || tlsRep.CertDaysLeft != 12 || !tlsRep.CertNotAfter.Equal(expSoon) {
		t.Errorf("expected earliest cert (<30d warning): warn=%v days=%d notAfter=%s", tlsRep.ExpiryWarning, tlsRep.CertDaysLeft, tlsRep.CertNotAfter)
	}

	rendered, err := rep.Render()
	if err != nil {
		t.Fatalf("Render TLS report: %v", err)
	}

	// Verify HTML renders TLS Compliance section, mTLS badge, <30d warning, and escapes XSS.
	for _, want := range []string{
		"TLS compliance &amp; certificate telemetry",
		"mTLS ENABLED",
		"&lt;30d WARNING",
		"TLS 1.3",
		"TLS_AES_128_GCM_SHA256",
		"h2",
		"&lt;script&gt;alert(&#34;tls&#34;)&lt;/script&gt;",
	} {
		if !strings.Contains(rendered.HTML, want) {
			t.Errorf("HTML missing expected TLS content %q", want)
		}
	}
	if strings.Contains(rendered.HTML, xss) {
		t.Fatal("HTML contains unescaped XSS payload in TLS report")
	}

	// Verify Markdown renders TLS section and escapes pipes/newlines.
	for _, want := range []string{
		"## tls compliance & certificate telemetry",
		"| mutual tls (mtls)  | enabled |",
		"WARNING: <30d",
		`cn\|pipe \|injected\|`,
		"### negotiated tls versions",
		"### negotiated cipher suites",
		"### negotiated alpn protocols",
	} {
		if !strings.Contains(rendered.Markdown, want) {
			t.Errorf("Markdown missing expected TLS content %q", want)
		}
	}

	// Verify ZERO secrets, file paths, or PEM headers appear in JSON, HTML, or Markdown (S5).
	forbidden := []string{fakeCertPath, fakeKeyPath, fakeCAPath, fakeBearer, fakeGRPCBody, pemHdr, "FAKEBODYNOTREAL"}
	for label, doc := range map[string]string{"JSON": string(rendered.JSON), "HTML": rendered.HTML, "Markdown": rendered.Markdown} {
		for _, needle := range forbidden {
			if strings.Contains(doc, needle) {
				t.Errorf("S5 violation: %s output leaked sensitive string %q", label, needle)
			}
		}
	}

	// Verify bounded map caps prevent cardinality blowup (R3).
	capRep := New(swarm.Config{Hit: "https://tls.example.test/"})
	for i := range 90 {
		capRep.RecordVisit(&swarm.Visit{
			URL:        "https://tls.example.test/",
			StatusCode: 200,
			Duration:   time.Millisecond,
			TLS: &discovery.TLSInfo{
				Version:     fmt.Sprintf("v-%03d", i),
				CipherSuite: fmt.Sprintf("c-%03d", i),
				ALPN:        fmt.Sprintf("a-%03d", i),
			},
		})
	}
	capTLS := capRep.Result().TLS
	if len(capTLS.Versions) != maxReportTLSVersions+1 {
		t.Errorf("Versions len = %d, want %d", len(capTLS.Versions), maxReportTLSVersions+1)
	}
	if len(capTLS.Ciphers) != maxReportTLSCiphers+1 {
		t.Errorf("Ciphers len = %d, want %d", len(capTLS.Ciphers), maxReportTLSCiphers+1)
	}
	if len(capTLS.ALPNs) != maxReportTLSALPNs+1 {
		t.Errorf("ALPNs len = %d, want %d", len(capTLS.ALPNs), maxReportTLSALPNs+1)
	}
}

func TestRateReport_CoordinatedOmissionDroppedAndRendering(t *testing.T) {
	// Non-rate mode must omit Data.Rate.
	nonRate := New(swarm.Config{Hit: "http://127.0.0.1:8080/", Terrain: 1, Pack: 1, Limit: 1, Until: time.Second})
	if nonRate.Result().Rate != nil {
		t.Fatal("non-rate run must have nil Data.Rate")
	}

	start := time.Now().Add(-2 * time.Second)
	rep := New(swarm.Config{
		Hit:            "http://127.0.0.1:8080/",
		Version:        "2.1.0",
		Terrain:        1,
		Pack:           1,
		Limit:          1,
		Until:          2 * time.Second,
		Rate:           200,
		RateEnd:        400,
		RateMaxWorkers: 128,
	})
	rep.MarkStarted(start)

	// Record 20 completed visits: fast raw service latency (10ms..20ms),
	// inflated coordinated-omission latency (100ms..300ms), plus queue delay.
	for i := 1; i <= 20; i++ {
		raw := time.Duration(10+i/2) * time.Millisecond
		qd := time.Duration(i*15) * time.Millisecond
		rep.RecordVisit(&swarm.Visit{
			URL:              "http://127.0.0.1:8080/",
			StatusCode:       200,
			Duration:         raw,
			QueueDelay:       qd,
			CorrectedLatency: raw + qd,
			FinishedAt:       start.Add(time.Duration(i*50) * time.Millisecond),
		})
	}
	// Cancelled visit with huge corrected latency must NOT pollute percentiles.
	rep.RecordVisit(&swarm.Visit{
		URL:              "http://127.0.0.1:8080/",
		Cancelled:        true,
		Duration:         8 * time.Second,
		QueueDelay:       9 * time.Second,
		CorrectedLatency: 17 * time.Second,
		FinishedAt:       start.Add(1500 * time.Millisecond),
	})

	var swMetrics swarm.Metrics
	swMetrics.RateScheduled.Store(500)
	swMetrics.RateCompleted.Store(450)
	swMetrics.RateDropped.Store(50)
	swMetrics.RatePeakWorkers.Store(96)
	rep.MarkEnded(start.Add(2*time.Second), &swMetrics)

	data := rep.Result()
	if data.Rate == nil {
		t.Fatal("expected non-nil Data.Rate in rate mode")
	}
	rr := data.Rate
	if rr.TargetRPS != 200 || rr.EndRPS != 400 || rr.MaxWorkers != 128 {
		t.Errorf("rate config fields = %+v, want target=200 end=400 maxWorkers=128", rr)
	}
	if rr.Scheduled != 500 || rr.Completed != 450 || rr.Dropped != 50 || rr.PeakWorkers != 96 {
		t.Errorf("rate counters = %+v, want sched=500 comp=450 drop=50 peak=96", rr)
	}
	if math.Abs(rr.AchievedRPS-225.0) > 1e-3 {
		t.Errorf("AchievedRPS = %v, want 225.0", rr.AchievedRPS)
	}
	if rr.MaxQueueDelay != 300*time.Millisecond {
		t.Errorf("MaxQueueDelay = %s, want 300ms", rr.MaxQueueDelay)
	}
	if rr.CorrectedP95 <= data.P95 {
		t.Errorf("expected CorrectedP95 (%s) > raw service P95 (%s)", rr.CorrectedP95, data.P95)
	}
	if rr.CorrectedP99 > time.Second {
		t.Errorf("cancelled 17s visit polluted CorrectedP99: %s", rr.CorrectedP99)
	}

	rendered, err := rep.Render()
	if err != nil {
		t.Fatalf("Render rate report: %v", err)
	}
	for _, want := range []string{
		"Open-model arrival rate &amp; coordinated omission",
		"raw service latency",
		"coordinated-omission corrected",
		"max queue delay",
		"300 ms",
		"50",
		"96 / 128",
	} {
		if !strings.Contains(rendered.HTML, want) {
			t.Errorf("HTML missing expected rate content %q", want)
		}
	}
	for _, want := range []string{
		"## open-model arrival rate & coordinated omission",
		"| target rate     | 200.0 req/s → 400.0 req/s |",
		"| dispatches      | 500 scheduled · 450 completed · 50 dropped |",
		"| max queue delay | 300 ms |",
		"| percentile | raw service latency | coordinated-omission corrected |",
	} {
		if !strings.Contains(rendered.Markdown, want) {
			t.Errorf("Markdown missing expected rate content %q", want)
		}
	}

	var decoded Data
	if err := json.Unmarshal(rendered.JSON, &decoded); err != nil {
		t.Fatalf("unmarshal rate JSON: %v", err)
	}
	if decoded.Rate == nil || decoded.Rate.Dropped != 50 || decoded.Rate.CorrectedP95 != rr.CorrectedP95 {
		t.Fatalf("JSON round-trip lost RateReport fields: %+v", decoded.Rate)
	}
}

func TestGRPCWorkload_SetCloneAndRendering(t *testing.T) {
	xss := `<script>alert("grpc")</script>`
	rep := New(swarm.Config{
		Hit:      "grpcs://api.example.test:443",
		Protocol: protocol.GRPC,
		Version:  "2.1.0",
		Terrain:  1,
		Pack:     1,
		Limit:    1,
		Until:    time.Second,
	})
	wl := &protocol.GRPCWorkload{
		Services: []string{"pkg.CatalogService", "pkg.HealthService", "svc-" + xss},
		Kept: []protocol.GRPCMethodSpec{
			{FullMethod: "pkg.CatalogService/ListItems", Service: "pkg.CatalogService", Method: "ListItems"},
			{FullMethod: "pkg.HealthService/Check", Service: "pkg.HealthService", Method: "Check"},
		},
		Skipped: []protocol.GRPCMethodSpec{
			{FullMethod: "pkg.CatalogService/DeleteAll", Service: "pkg.CatalogService", Method: "DeleteAll", Reason: "write method"},
		},
	}
	rep.SetGRPCWorkload(wl)
	// Mutating caller's slices after SetGRPCWorkload must not affect Reporter (C2/R1).
	wl.Services[0] = "MUTATED"
	wl.Kept = wl.Kept[:0]

	rep.RecordVisit(&swarm.Visit{
		URL:        "grpcs://api.example.test:443",
		Protocol:   protocol.GRPC,
		Operation:  "pkg.CatalogService/ListItems",
		GRPCCode:   "OK",
		StatusCode: 200,
		BytesIn:    128,
		Duration:   12 * time.Millisecond,
	})

	data := rep.Result()
	if data.Protocol == nil {
		t.Fatal("expected non-nil Protocol report for gRPC")
	}
	pr := data.Protocol
	if pr.Name != protocol.GRPC || pr.Transport != "tls" {
		t.Errorf("Protocol name/transport = %q/%q, want grpc/tls", pr.Name, pr.Transport)
	}
	if len(pr.GRPCServices) != 3 || pr.GRPCServices[0] != "pkg.CatalogService" {
		t.Fatalf("SetGRPCWorkload did not isolate GRPCServices: %+v", pr.GRPCServices)
	}
	if pr.GRPCMethodsKept != 2 || pr.GRPCMethodsSkipped != 1 {
		t.Errorf("GRPC methods kept/skipped = %d/%d, want 2/1", pr.GRPCMethodsKept, pr.GRPCMethodsSkipped)
	}

	rendered, err := rep.Render()
	if err != nil {
		t.Fatalf("Render gRPC report: %v", err)
	}
	for _, want := range []string{
		"Reflected gRPC services",
		"pkg.CatalogService",
		"2 kept · 1 skipped",
		"&lt;script&gt;alert(&#34;grpc&#34;)&lt;/script&gt;",
	} {
		if !strings.Contains(rendered.HTML, want) {
			t.Errorf("HTML missing expected gRPC content %q", want)
		}
	}
	if strings.Contains(rendered.HTML, xss) {
		t.Fatal("HTML leaked unescaped XSS in gRPC service name")
	}
	for _, want := range []string{
		"| grpc methods | 2 kept, 1 skipped |",
		"**Reflected gRPC services (3):**",
		"`pkg.CatalogService`",
	} {
		if !strings.Contains(rendered.Markdown, want) {
			t.Errorf("Markdown missing expected gRPC content %q", want)
		}
	}

	rep.SetGRPCWorkload(nil)
	cleared := rep.Result().Protocol
	if cleared == nil || len(cleared.GRPCServices) != 0 || cleared.GRPCMethodsKept != 0 {
		t.Errorf("SetGRPCWorkload(nil) did not clear gRPC metadata: %+v", cleared)
	}
}

func TestCapacityReport_MultiTerrainHTMLAndMarkdownRendering(t *testing.T) {
	multiRep := New(swarm.Config{Hit: "http://127.0.0.1:8080/", Terrain: 4, Pack: 1, Limit: 1, Until: time.Second, Version: "2.1.0"})
	multiRep.SetCapacity(&capacity.Summary{
		Options: capacity.Options{
			Start:          1,
			Max:            16,
			Terrains:       4,
			TargetP95:      200 * time.Millisecond,
			MaxFailureRate: 0.01,
		},
		Best: capacity.LevelResult{
			Concurrency: 24,
			PerTerrain:  6,
			Terrains:    4,
			Visits:      600,
			P50:         20 * time.Millisecond,
			P95:         80 * time.Millisecond,
			P99:         110 * time.Millisecond,
			RPS:         300.0,
			Passed:      true,
			Phase:       capacity.PhaseConfirm,
		},
		Peak: capacity.LevelResult{
			Concurrency: 16,
			PerTerrain:  4,
			Terrains:    4,
			RPS:         340.0,
			Passed:      true,
		},
		Levels: []capacity.LevelResult{
			{Concurrency: 4, PerTerrain: 1, Terrains: 4, Visits: 100, P50: 10 * time.Millisecond, P95: 30 * time.Millisecond, P99: 40 * time.Millisecond, RPS: 80, Passed: true, Phase: capacity.PhaseDoubling},
			{Concurrency: 24, PerTerrain: 6, Terrains: 4, Visits: 600, P50: 20 * time.Millisecond, P95: 80 * time.Millisecond, P99: 110 * time.Millisecond, RPS: 300, Passed: true, Phase: capacity.PhaseConfirm},
		},
		AtMax:                 true,
		RecommendedMax:        24,
		RecommendedPerTerrain: 6,
		Verdict:               "Your host can handle 6 lemmings/terrain × 4 terrains = 24 total concurrent lemmings.",
	})

	renderedMulti, err := multiRep.Render()
	if err != nil {
		t.Fatalf("Render multi-terrain capacity: %v", err)
	}
	for _, want := range []string{"6 × 4 = 24", "4 × 4 = 16", "1 × 4 = 4", "16 × 4 = 64"} {
		if !strings.Contains(renderedMulti.HTML, want) {
			t.Errorf("multi-terrain HTML missing %q", want)
		}
		if !strings.Contains(renderedMulti.Markdown, want) {
			t.Errorf("multi-terrain Markdown missing %q", want)
		}
	}

	// Single-terrain (Terrains == 1) must preserve the classic single-number display.
	singleRep := New(swarm.Config{Hit: "http://127.0.0.1:8080/", Terrain: 1, Pack: 1, Limit: 1, Until: time.Second, Version: "2.1.0"})
	singleRep.SetCapacity(&capacity.Summary{
		Options:               capacity.Options{Start: 1, Max: 16, Terrains: 1},
		Best:                  capacity.LevelResult{Concurrency: 8, PerTerrain: 8, Terrains: 1, Visits: 100, P95: 40 * time.Millisecond, RPS: 100, Passed: true, Phase: capacity.PhaseConfirm},
		Peak:                  capacity.LevelResult{Concurrency: 8, PerTerrain: 8, Terrains: 1, RPS: 100, Passed: true},
		Levels:                []capacity.LevelResult{{Concurrency: 8, PerTerrain: 8, Terrains: 1, Visits: 100, P95: 40 * time.Millisecond, RPS: 100, Passed: true, Phase: capacity.PhaseConfirm}},
		RecommendedMax:        8,
		RecommendedPerTerrain: 8,
		Verdict:               "Your host can handle 8 concurrent lemmings.",
	})
	renderedSingle, err := singleRep.Render()
	if err != nil {
		t.Fatalf("Render single-terrain capacity: %v", err)
	}
	if strings.Contains(renderedSingle.Markdown, "8 × 1 =") || strings.Contains(renderedSingle.HTML, "8 × 1 =") {
		t.Error("single-terrain capacity rendering must not show '8 × 1 =' multiplication format")
	}
	if !strings.Contains(renderedSingle.HTML, "Recommended max: <strong>8</strong> concurrent lemmings") {
		t.Error("single-terrain HTML recommended max changed unexpectedly")
	}
	if !strings.Contains(renderedSingle.Markdown, "| recommended max | 8 concurrent lemmings |") {
		t.Errorf("single-terrain Markdown recommended max changed unexpectedly")
	}
}

func TestV21_TLSRateAndGRPCConcurrentRace(t *testing.T) {
	rep := New(swarm.Config{
		Hit:           "grpcs://api.example.test:443",
		Protocol:      protocol.GRPC,
		TLSMinVersion: discovery.TLSVersion13,
		Rate:          100,
		RateEnd:       200,
		Until:         time.Second,
		Version:       "2.1.0",
	})
	exp := time.Now().UTC().Add(15 * 24 * time.Hour).Truncate(time.Second)

	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := range 6 {
		wg.Go(func() {
			<-start
			for i := range 30 {
				rep.RecordVisit(&swarm.Visit{
					URL:              "grpcs://api.example.test:443",
					Protocol:         protocol.GRPC,
					Operation:        fmt.Sprintf("pkg.Svc/M%d", i%5),
					StatusCode:       200,
					Duration:         10 * time.Millisecond,
					QueueDelay:       time.Duration(i+1) * time.Millisecond,
					CorrectedLatency: time.Duration(11+i) * time.Millisecond,
					TLS: &discovery.TLSInfo{
						Version:      "TLS 1.3",
						CipherSuite:  "TLS_AES_128_GCM_SHA256",
						ALPN:         "h2",
						CertSubject:  "api.example.test",
						CertIssuer:   "Example CA",
						CertNotAfter: exp,
						CertDaysLeft: 15,
						MutualTLS:    true,
					},
				})
				if i%10 == 0 {
					wl := &protocol.GRPCWorkload{
						Services: []string{fmt.Sprintf("pkg.Svc%d", w)},
						Kept:     []protocol.GRPCMethodSpec{{FullMethod: "pkg.Svc/Get"}},
					}
					rep.SetGRPCWorkload(wl)
					wl.Services[0] = "MUTATED"
				}
			}
		})
	}
	for range 3 {
		wg.Go(func() {
			<-start
			for range 15 {
				_ = rep.Live(5, 5)
				_ = rep.Result()
				if _, err := rep.Render(); err != nil {
					t.Errorf("concurrent Render failed: %v", err)
				}
			}
		})
	}
	close(start)
	wg.Wait()

	final := rep.Result()
	if final.TLS == nil || final.TLS.Handshakes != 180 || !final.TLS.ExpiryWarning {
		t.Fatalf("unexpected concurrent TLS result: %+v", final.TLS)
	}
	if final.Rate == nil || final.Rate.MaxQueueDelay != 30*time.Millisecond || final.Rate.CorrectedP95 == 0 {
		t.Fatalf("unexpected concurrent Rate result: %+v", final.Rate)
	}
	if final.Protocol == nil || len(final.Protocol.GRPCServices) != 1 || final.Protocol.GRPCServices[0] == "MUTATED" {
		t.Fatalf("unexpected concurrent gRPC Protocol result: %+v", final.Protocol)
	}
}
