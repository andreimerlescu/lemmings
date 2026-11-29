package metrics

import (
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/andreimerlescu/lemmings/v2/internal/events"
	"github.com/andreimerlescu/lemmings/v2/internal/swarm"
)

func TestPrometheusObserver_MetricsCardinalityHostGuardAndShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	bus := events.NewBus()
	defer bus.Close()

	obs := NewPrometheusObserver(swarm.Config{
		MetricsPort:     port,
		MetricsURLLabel: "path",
	})
	if err := obs.Attach(context.Background(), bus); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer func() { _ = obs.Detach() }()

	// Emit lifecycle, visit, forensics, and scout events.
	bus.Emit(events.Event{Kind: events.TerrainOnline})
	bus.Emit(events.Event{Kind: events.LemmingBorn})
	bus.Emit(events.Event{Kind: events.VisitComplete, URL: "http://127.0.0.1/home", StatusCode: 200, BytesIn: 512, Duration: 20 * time.Millisecond})
	bus.Emit(events.Event{Kind: events.ArtifactCaptured, CaptureMode: "cdp_replay", ConsoleErrors: 3})
	bus.Emit(events.Event{Kind: events.ArtifactDropped, DropReason: "deduped"})
	bus.Emit(events.Event{Kind: events.ScoutStarted})
	bus.Emit(events.Event{Kind: events.ScoutDone})
	bus.Emit(events.Event{Kind: events.LemmingDied})
	bus.Emit(events.Event{Kind: events.TerrainDone})

	// Scrape /metrics with loopback Host.
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", port))
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics status = %d", resp.StatusCode)
	}
	text := string(body)
	for _, metric := range []string{
		"lemmings_alive",
		"lemmings_completed_total",
		"lemmings_visits_total",
		"lemmings_bytes_total 512",
		`lemmings_artifacts_captured_total{mode="cdp_replay"} 1`,
		`lemmings_artifacts_dropped_total{reason="deduped"} 1`,
		"lemmings_js_console_errors_total 3",
		"lemmings_scouts_alive 0",
	} {
		if !strings.Contains(text, metric) {
			t.Errorf("missing expected metric %q in /metrics output", metric)
		}
	}

	// SEC-04: Reject non-loopback Host header (DNS rebinding protection).
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/metrics", port), nil)
	req.Host = "evil.attacker.test"
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("evil Host request: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("SEC-04: non-loopback Host status = %d, want 403", resp2.StatusCode)
	}

	// URL cardinality cap at 999 -> "other".
	for i := range maxURLLabelCardinality + 5 {
		got := obs.urlLabel(fmt.Sprintf("http://127.0.0.1/p/%d", i))
		if i >= maxURLLabelCardinality && got != "other" {
			t.Fatalf("expected 'other' at index %d, got %q", i, got)
		}
	}

	// Synchronous bind failure on already-bound port.
	obs2 := NewPrometheusObserver(swarm.Config{MetricsPort: port, MetricsURLLabel: "none"})
	if err := obs2.Attach(context.Background(), bus); err == nil {
		_ = obs2.Detach()
		t.Error("expected synchronous error when metrics port is already in use")
	}
}

func TestPrometheusObserver_CancelledExclusionAndV2Metrics(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	bus := events.NewBus()
	defer bus.Close()

	obs := NewPrometheusObserver(swarm.Config{
		MetricsPort:     port,
		MetricsURLLabel: "path",
	})
	if err := obs.Attach(context.Background(), bus); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer func() { _ = obs.Detach() }()

	// Normal completed 200 visit.
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		URL:        "http://127.0.0.1/page",
		StatusCode: 200,
		BytesIn:    100,
		Duration:   15 * time.Millisecond,
	})
	// Cancelled 500 visit: must count cancelled & bytes, but NOT visits{status_class="5xx"}, failed, or bans.
	bus.Emit(events.Event{
		Kind:       events.VisitError,
		URL:        "http://127.0.0.1/page",
		StatusCode: 500,
		BytesIn:    40,
		Duration:   5 * time.Millisecond,
		Cancelled:  true,
		Failed:     true,
		Banned:     true,
	})
	// Real 429 and 403 bans, plus an out-of-band 500 with Banned=true (must be ignored by bounded bans metric).
	bus.Emit(events.Event{Kind: events.VisitError, URL: "http://127.0.0.1/api", StatusCode: 429, Failed: true, Banned: true, Duration: 8 * time.Millisecond})
	bus.Emit(events.Event{Kind: events.VisitError, URL: "http://127.0.0.1/api", StatusCode: 403, Failed: true, Banned: true, Duration: 9 * time.Millisecond})
	bus.Emit(events.Event{Kind: events.VisitError, URL: "http://127.0.0.1/api", StatusCode: 500, Failed: true, Banned: true, Duration: 7 * time.Millisecond})

	// Asset events (known class, 403 error, unbounded class -> "other", status 0 -> "000").
	bus.Emit(events.Event{
		Kind:       events.AssetComplete,
		AssetClass: "style",
		StatusCode: 200,
		Duration:   25 * time.Millisecond,
	})
	bus.Emit(events.Event{
		Kind:       events.AssetError,
		AssetClass: "image",
		StatusCode: 403,
		Failed:     true,
		Banned:     true,
		Duration:   12 * time.Millisecond,
	})
	bus.Emit(events.Event{
		Kind:       events.AssetError,
		AssetClass: "high-cardinality-evil-class",
		StatusCode: 0,
		Failed:     true,
		Duration:   5 * time.Millisecond,
	})

	// Queue polls.
	bus.Emit(events.Event{Kind: events.QueuePoll, StatusCode: 200})
	bus.Emit(events.Event{Kind: events.QueuePoll, StatusCode: 200})
	bus.Emit(events.Event{Kind: events.QueuePoll, StatusCode: 429})

	// Scout visits (ok and failed).
	bus.Emit(events.Event{Kind: events.ScoutVisit, StatusCode: 200, Failed: false})
	bus.Emit(events.Event{Kind: events.ScoutVisit, StatusCode: 500, Failed: true})

	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", port))
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics status = %d", resp.StatusCode)
	}
	text := string(body)

	for _, want := range []string{
		`lemmings_bytes_total 140`,
		`lemmings_cancelled_visits_total 1`,
		`lemmings_failed_visits_total 3`,
		`lemmings_visits_total{status_class="2xx"} 1`,
		`lemmings_visits_total{status_class="4xx"} 2`,
		`lemmings_visits_total{status_class="5xx"} 1`,
		`lemmings_assets_total{class="style",status_class="2xx"} 1`,
		`lemmings_assets_total{class="image",status_class="4xx"} 1`,
		`lemmings_assets_total{class="other",status_class="000"} 1`,
		`lemmings_asset_duration_seconds_count 3`,
		`lemmings_queue_polls_total 3`,
		`lemmings_bans_total{status="429"} 1`,
		`lemmings_bans_total{status="403"} 1`,
		`lemmings_scout_visits_total{outcome="ok"} 1`,
		`lemmings_scout_visits_total{outcome="failed"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing expected metric line %q\nfull metrics:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{
		`high-cardinality-evil-class`,
		`lemmings_bans_total{status="500"}`,
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("forbidden unbounded label %q appeared in /metrics output", forbidden)
		}
	}
}

func TestPrometheusObserver_PlanAndRogueCohortMetrics(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	bus := events.NewBus()
	defer bus.Close()

	obs := NewPrometheusObserver(swarm.Config{
		MetricsPort:     port,
		MetricsURLLabel: "none",
	})
	if err := obs.Attach(context.Background(), bus); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer func() { _ = obs.Detach() }()

	// Emit plan passed (2), plan failed (1), rogue (1), and non-plan (1) deaths.
	bus.Emit(events.Event{Kind: events.LemmingDied, Role: swarm.RolePlan, PlanName: "auth", PlanPassed: true})
	bus.Emit(events.Event{Kind: events.LemmingDied, Role: swarm.RolePlan, PlanName: "auth", PlanPassed: true})
	bus.Emit(events.Event{Kind: events.LemmingDied, Role: swarm.RolePlan, PlanName: "auth", PlanPassed: false})
	bus.Emit(events.Event{Kind: events.LemmingDied, Role: swarm.RoleRogue})
	bus.Emit(events.Event{Kind: events.LemmingDied}) // non-plan run: must not increment plan or rogue counters

	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", port))
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics status = %d", resp.StatusCode)
	}
	text := string(body)
	for _, want := range []string{
		`lemmings_completed_total 5`,
		`lemmings_plan_lemmings_total{outcome="passed"} 2`,
		`lemmings_plan_lemmings_total{outcome="failed"} 1`,
		`lemmings_rogue_lemmings_total 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing expected metric %q\nfull metrics:\n%s", want, text)
		}
	}
}

func scrapeMetrics(t *testing.T, addr string) string {
	t.Helper()
	resp, err := http.Get(fmt.Sprintf("http://%s/metrics", addr))
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read /metrics body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", resp.StatusCode)
	}
	return string(body)
}

func gatherLabelCounts(t *testing.T, obs *PrometheusObserver, metricName, labelName string) (map[string]float64, float64) {
	t.Helper()
	families, err := obs.Registry().Gather()
	if err != nil {
		t.Fatalf("Registry().Gather(): %v", err)
	}
	for _, mf := range families {
		if mf.GetName() != metricName {
			continue
		}
		counts := make(map[string]float64)
		var total float64
		for _, m := range mf.GetMetric() {
			var labelVal string
			for _, lp := range m.GetLabel() {
				if lp.GetName() == labelName {
					labelVal = lp.GetValue()
					break
				}
			}
			if !utf8.ValidString(labelVal) {
				t.Errorf("%s label %q is not valid UTF-8: %q", metricName, labelName, labelVal)
			}
			if len(labelVal) > maxLabelBytes {
				t.Errorf("%s label %q exceeds %d bytes: len=%d", metricName, labelName, maxLabelBytes, len(labelVal))
			}
			v := m.GetCounter().GetValue()
			counts[labelVal] += v
			total += v
		}
		return counts, total
	}
	t.Fatalf("metric family %q not found in registry", metricName)
	return nil, 0
}

func gatherGaugeValue(t *testing.T, obs *PrometheusObserver, metricName string) float64 {
	t.Helper()
	families, err := obs.Registry().Gather()
	if err != nil {
		t.Fatalf("Registry().Gather(): %v", err)
	}
	for _, mf := range families {
		if mf.GetName() == metricName {
			metrics := mf.GetMetric()
			if len(metrics) == 0 {
				t.Fatalf("metric family %q has no samples", metricName)
			}
			return metrics[0].GetGauge().GetValue()
		}
	}
	t.Fatalf("metric family %q not found in registry", metricName)
	return 0
}

func gatherCounterValue(t *testing.T, obs *PrometheusObserver, metricName string) float64 {
	t.Helper()
	families, err := obs.Registry().Gather()
	if err != nil {
		t.Fatalf("Registry().Gather(): %v", err)
	}
	for _, mf := range families {
		if mf.GetName() == metricName {
			metrics := mf.GetMetric()
			if len(metrics) == 0 {
				t.Fatalf("metric family %q has no samples", metricName)
			}
			return metrics[0].GetCounter().GetValue()
		}
	}
	t.Fatalf("metric family %q not found in registry", metricName)
	return 0
}

func TestPrometheusObserver_V21CapacityProtocolStreamingAndLBMetrics(t *testing.T) {
	bus := events.NewBus()
	defer bus.Close()

	obs := NewPrometheusObserver(swarm.Config{
		MetricsPort:     0,
		MetricsURLLabel: "none",
	})
	if err := obs.Attach(context.Background(), bus); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	t.Cleanup(func() { _ = obs.Detach() })

	// Capacity mode progression: second CapacityLevel must overwrite first; CapacityDone sets confirmed max.
	bus.Emit(events.Event{
		Kind:        events.CapacityLevel,
		Concurrency: 25,
		P95:         120 * time.Millisecond,
		RPS:         150.5,
		LevelPassed: true,
		LevelPhase:  "ramp",
	})
	bus.Emit(events.Event{
		Kind:        events.CapacityLevel,
		Concurrency: 50,
		P95:         250 * time.Millisecond,
		RPS:         312.25,
		LevelPassed: false,
		LevelPhase:  "bisect",
	})
	bus.Emit(events.Event{
		Kind:        events.CapacityDone,
		Concurrency: 40,
	})

	// Allowlisted protocols across ok, failed, cancelled outcomes, plus normalization and fallback to "other".
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		StatusCode: 200,
		Protocol:   "http",
		Operation:  "GET /api/items",
		Backend:    "edge-a",
	})
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		StatusCode: 200,
		Protocol:   " MCP ",
		Operation:  "tools/call:search",
		Backend:    "edge-b",
	})
	bus.Emit(events.Event{
		Kind:       events.VisitError,
		StatusCode: 502,
		Failed:     true,
		Protocol:   "jsonrpc",
		Operation:  "rpc:eth_blockNumber",
		Backend:    "edge-a",
	})
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		StatusCode: 101,
		Protocol:   "ws",
		Operation:  "ws:/stream",
		Backend:    "ws-1",
		FramesSent: 3,
		FramesRecv: 5,
	})
	// Cancelled WS visit: must record protocol outcome="cancelled", frames, backend, and cancelled_visits,
	// without incrementing failed_visits or visits status class.
	bus.Emit(events.Event{
		Kind:       events.VisitError,
		StatusCode: 500,
		Failed:     true,
		Cancelled:  true,
		Protocol:   "ws",
		Operation:  "ws:/stream",
		Backend:    "ws-1",
		FramesSent: 2,
		FramesRecv: 1,
	})
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		StatusCode: 200,
		Protocol:   "sse",
		Operation:  "sse:/events",
		Backend:    "sse-1",
		SSEEvents:  7,
	})
	bus.Emit(events.Event{
		Kind:      events.VisitError,
		Cancelled: true,
		Protocol:  "sse",
		Operation: "sse:/events",
		SSEEvents: 4,
	})
	// Unallowlisted protocol -> "other"; empty protocol with operation -> "other"; empty operation -> "unknown".
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		StatusCode: 200,
		Protocol:   "grpc-untrusted-label",
		Operation:  "CheckHealth",
	})
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		StatusCode: 200,
		Protocol:   "",
		Operation:  "custom-op",
	})
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		StatusCode: 200,
		Protocol:   "mcp",
		Operation:  "",
	})
	// Plain HTTP visit without Protocol or Operation, with zero/negative frame & SSE counts:
	// must NOT emit protocol_operations or add negative frames/SSE or empty backend.
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		StatusCode: 200,
		FramesSent: -5,
		FramesRecv: 0,
		SSEEvents:  -2,
		Backend:    "   ",
	})

	text := scrapeMetrics(t, obs.Addr())
	for _, want := range []string{
		`lemmings_capacity_current_concurrency 50`,
		`lemmings_capacity_confirmed_max 40`,
		`lemmings_capacity_level_p95_seconds 0.25`,
		`lemmings_capacity_level_rps 312.25`,
		`lemmings_protocol_operations_total{operation="GET /api/items",outcome="ok",protocol="http"} 1`,
		`lemmings_protocol_operations_total{operation="tools/call:search",outcome="ok",protocol="mcp"} 1`,
		`lemmings_protocol_operations_total{operation="rpc:eth_blockNumber",outcome="failed",protocol="jsonrpc"} 1`,
		`lemmings_protocol_operations_total{operation="ws:/stream",outcome="ok",protocol="ws"} 1`,
		`lemmings_protocol_operations_total{operation="ws:/stream",outcome="cancelled",protocol="ws"} 1`,
		`lemmings_protocol_operations_total{operation="sse:/events",outcome="ok",protocol="sse"} 1`,
		`lemmings_protocol_operations_total{operation="sse:/events",outcome="cancelled",protocol="sse"} 1`,
		`lemmings_protocol_operations_total{operation="CheckHealth",outcome="ok",protocol="other"} 1`,
		`lemmings_protocol_operations_total{operation="custom-op",outcome="ok",protocol="other"} 1`,
		`lemmings_protocol_operations_total{operation="unknown",outcome="ok",protocol="mcp"} 1`,
		`lemmings_ws_frames_total{direction="sent"} 5`,
		`lemmings_ws_frames_total{direction="recv"} 6`,
		`lemmings_sse_events_total 11`,
		`lemmings_lb_backend_requests_total{backend="edge-a"} 2`,
		`lemmings_lb_backend_requests_total{backend="edge-b"} 1`,
		`lemmings_lb_backend_requests_total{backend="ws-1"} 2`,
		`lemmings_lb_backend_requests_total{backend="sse-1"} 1`,
		`lemmings_cancelled_visits_total 2`,
		`lemmings_failed_visits_total 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing expected metric line %q\nfull metrics:\n%s", want, text)
		}
	}

	for _, forbidden := range []string{
		`grpc-untrusted-label`,
		`backend=""`,
		`backend="   "`,
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("forbidden label %q appeared in /metrics output", forbidden)
		}
	}

	// Negative / NaN capacity values clamp cleanly to 0 rather than producing negative/NaN gauges.
	bus.Emit(events.Event{
		Kind:        events.CapacityLevel,
		Concurrency: -10,
		P95:         -5 * time.Millisecond,
		RPS:         math.NaN(),
	})
	bus.Emit(events.Event{
		Kind:        events.CapacityDone,
		Concurrency: -1,
	})
	textAfterClamp := scrapeMetrics(t, obs.Addr())
	for _, want := range []string{
		`lemmings_capacity_current_concurrency 0`,
		`lemmings_capacity_confirmed_max 0`,
		`lemmings_capacity_level_p95_seconds 0`,
		`lemmings_capacity_level_rps 0`,
	} {
		if !strings.Contains(textAfterClamp, want) {
			t.Errorf("clamped capacity metric %q missing\nfull metrics:\n%s", want, textAfterClamp)
		}
	}

	// Detach must stop subsequent bus events from mutating metrics; double Detach is idempotent.
	if err := obs.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	if err := obs.Detach(); err != nil {
		t.Fatalf("second Detach: %v", err)
	}
	bus.Emit(events.Event{Kind: events.CapacityDone, Concurrency: 999})
	if got := gatherGaugeValue(t, obs, "lemmings_capacity_confirmed_max"); got != 0 {
		t.Errorf("CapacityDone after Detach mutated gauge: got %v, want 0", got)
	}
}

func TestPrometheusObserver_V21CardinalityCapsSequentialAndHostileLabels(t *testing.T) {
	bus := events.NewBus()
	defer bus.Close()

	obs := NewPrometheusObserver(swarm.Config{
		MetricsPort:     0,
		MetricsURLLabel: "none",
	})
	if err := obs.Attach(context.Background(), bus); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	t.Cleanup(func() { _ = obs.Detach() })

	// Explicit "[other]" must not consume a cardinality slot.
	bus.Emit(events.Event{Kind: events.VisitComplete, Protocol: "mcp", Operation: overflowLabel, Backend: overflowLabel})

	// Emit exactly 256 unique operations, then 10 overflow operations, then repeat op-0.
	const overflowOps = 10
	for i := range maxOperationLabelCardinality + overflowOps {
		bus.Emit(events.Event{
			Kind:      events.VisitComplete,
			Protocol:  "mcp",
			Operation: fmt.Sprintf("op-%03d", i),
		})
	}
	bus.Emit(events.Event{Kind: events.VisitComplete, Protocol: "mcp", Operation: "op-000"})

	// Emit exactly 128 unique backends, then 12 overflow backends, then repeat backend-0.
	const overflowBackends = 12
	for i := range maxBackendLabelCardinality + overflowBackends {
		bus.Emit(events.Event{
			Kind:    events.VisitComplete,
			Backend: fmt.Sprintf("backend-%03d", i),
		})
	}
	bus.Emit(events.Event{Kind: events.VisitComplete, Backend: "backend-000"})

	// Hostile labels: invalid UTF-8 and oversized (>256 byte) strings must not panic and stay capped.
	bus.Emit(events.Event{
		Kind:      events.VisitComplete,
		Protocol:  "ws",
		Operation: string([]byte{0xff, 0xfe}) + strings.Repeat("x", 400),
		Backend:   string([]byte{0xff, 0xfe}) + strings.Repeat("y", 400),
	})

	uniqueOps, totalOpCount := gatherLabelCounts(t, obs, "lemmings_protocol_operations_total", "operation")
	// 256 distinct named ops + "[other]" = 257 label values total.
	if got, want := len(uniqueOps), maxOperationLabelCardinality+1; got != want {
		t.Errorf("unique operation labels = %d, want %d (256 + %q)", got, want, overflowLabel)
	}
	if got, want := uniqueOps["op-000"], float64(2); got != want {
		t.Errorf("op-000 count = %v, want %v (existing op must stay tracked after cap)", got, want)
	}
	if _, exists := uniqueOps["op-256"]; exists {
		t.Errorf("overflow operation op-256 must not appear as its own label")
	}
	// Overflow bucket: 1 explicit "[other]" + 10 overflow ops + 1 hostile label = 12.
	if got, want := uniqueOps[overflowLabel], float64(1+overflowOps+1); got != want {
		t.Errorf("operation %q count = %v, want %v", overflowLabel, got, want)
	}
	if got, want := totalOpCount, float64(1+maxOperationLabelCardinality+overflowOps+1+1); got != want {
		t.Errorf("total protocol operation count = %v, want %v", got, want)
	}

	uniqueBackends, totalBackendCount := gatherLabelCounts(t, obs, "lemmings_lb_backend_requests_total", "backend")
	// 128 distinct named backends + "[other]" = 129 label values total.
	if got, want := len(uniqueBackends), maxBackendLabelCardinality+1; got != want {
		t.Errorf("unique backend labels = %d, want %d (128 + %q)", got, want, overflowLabel)
	}
	if got, want := uniqueBackends["backend-000"], float64(2); got != want {
		t.Errorf("backend-000 count = %v, want %v (existing backend must stay tracked after cap)", got, want)
	}
	if _, exists := uniqueBackends["backend-128"]; exists {
		t.Errorf("overflow backend backend-128 must not appear as its own label")
	}
	// Overflow bucket: 1 explicit "[other]" + 12 overflow backends + 1 hostile label = 14.
	if got, want := uniqueBackends[overflowLabel], float64(1+overflowBackends+1); got != want {
		t.Errorf("backend %q count = %v, want %v", overflowLabel, got, want)
	}
	if got, want := totalBackendCount, float64(1+maxBackendLabelCardinality+overflowBackends+1+1); got != want {
		t.Errorf("total backend request count = %v, want %v", got, want)
	}
}

func TestPrometheusObserver_V21ConcurrentCardinalityAndScrapeRace(t *testing.T) {
	bus := events.NewBus()
	defer bus.Close()

	obs := NewPrometheusObserver(swarm.Config{
		MetricsPort:     0,
		MetricsURLLabel: "path",
	})
	if err := obs.Attach(context.Background(), bus); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	t.Cleanup(func() { _ = obs.Detach() })

	const (
		workers       = 16
		opsPerWorker  = 25 // 400 unique operations > 256 cap
		bePerWorker   = 12 // 192 unique backends > 128 cap
		totalEmitOps  = workers * opsPerWorker
		totalEmitBack = workers * bePerWorker
	)

	start := make(chan struct{})
	var wg sync.WaitGroup

	// Concurrent event producers saturating operation, backend, WS, SSE, and capacity metrics.
	for w := range workers {
		wg.Go(func() {
			<-start
			for i := range opsPerWorker {
				op := fmt.Sprintf("worker-%02d-op-%02d", w, i)
				backend := ""
				if i < bePerWorker {
					backend = fmt.Sprintf("worker-%02d-be-%02d", w, i)
				}
				bus.Emit(events.Event{
					Kind:       events.VisitComplete,
					URL:        fmt.Sprintf("http://127.0.0.1/w/%d/%d", w, i),
					StatusCode: 200,
					Duration:   time.Millisecond,
					Protocol:   "mcp",
					Operation:  op,
					Backend:    backend,
					FramesSent: 1,
					FramesRecv: 2,
					SSEEvents:  3,
				})
			}
			bus.Emit(events.Event{
				Kind:        events.CapacityLevel,
				Concurrency: (w + 1) * 10,
				P95:         time.Duration(w+1) * 10 * time.Millisecond,
				RPS:         float64((w + 1) * 20),
			})
			bus.Emit(events.Event{
				Kind:        events.CapacityDone,
				Concurrency: (w + 1) * 5,
			})
		})
	}

	// Concurrent registry gathers and HTTP /metrics scrapes during live writes.
	for range 3 {
		wg.Go(func() {
			<-start
			for range 10 {
				if _, err := obs.Registry().Gather(); err != nil {
					t.Errorf("concurrent Gather: %v", err)
				}
			}
		})
	}
	wg.Go(func() {
		<-start
		client := &http.Client{Timeout: 5 * time.Second}
		url := fmt.Sprintf("http://%s/metrics", obs.Addr())
		for range 5 {
			resp, err := client.Get(url)
			if err != nil {
				t.Errorf("concurrent GET /metrics: %v", err)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("concurrent GET /metrics status = %d, want 200", resp.StatusCode)
			}
		}
	})

	close(start)
	wg.Wait()

	uniqueOps, opTotal := gatherLabelCounts(t, obs, "lemmings_protocol_operations_total", "operation")
	if got, want := len(uniqueOps), maxOperationLabelCardinality+1; got != want {
		t.Errorf("concurrent unique operation labels = %d, want %d", got, want)
	}
	if got, want := uniqueOps[overflowLabel], float64(totalEmitOps-maxOperationLabelCardinality); got != want {
		t.Errorf("concurrent operation %q count = %v, want %v", overflowLabel, got, want)
	}
	if got, want := opTotal, float64(totalEmitOps); got != want {
		t.Errorf("concurrent total protocol ops = %v, want %v", got, want)
	}

	uniqueBackends, beTotal := gatherLabelCounts(t, obs, "lemmings_lb_backend_requests_total", "backend")
	if got, want := len(uniqueBackends), maxBackendLabelCardinality+1; got != want {
		t.Errorf("concurrent unique backend labels = %d, want %d", got, want)
	}
	if got, want := uniqueBackends[overflowLabel], float64(totalEmitBack-maxBackendLabelCardinality); got != want {
		t.Errorf("concurrent backend %q count = %v, want %v", overflowLabel, got, want)
	}
	if got, want := beTotal, float64(totalEmitBack); got != want {
		t.Errorf("concurrent total backend requests = %v, want %v", got, want)
	}

	wsByDir, _ := gatherLabelCounts(t, obs, "lemmings_ws_frames_total", "direction")
	if got, want := wsByDir["sent"], float64(totalEmitOps); got != want {
		t.Errorf("concurrent ws sent = %v, want %v", got, want)
	}
	if got, want := wsByDir["recv"], float64(totalEmitOps*2); got != want {
		t.Errorf("concurrent ws recv = %v, want %v", got, want)
	}

	if got, want := gatherCounterValue(t, obs, "lemmings_sse_events_total"), float64(totalEmitOps*3); got != want {
		t.Errorf("concurrent sse events = %v, want %v", got, want)
	}
}

func gatherHistogramCount(t *testing.T, obs *PrometheusObserver, metricName string) uint64 {
	t.Helper()
	families, err := obs.Registry().Gather()
	if err != nil {
		t.Fatalf("Registry().Gather(): %v", err)
	}
	for _, mf := range families {
		if mf.GetName() == metricName {
			metrics := mf.GetMetric()
			if len(metrics) == 0 {
				t.Fatalf("metric family %q has no samples", metricName)
			}
			return metrics[0].GetHistogram().GetSampleCount()
		}
	}
	t.Fatalf("metric family %q not found in registry", metricName)
	return 0
}

func TestPrometheusObserver_V21RateTLSMetricsAndBoundedCardinality(t *testing.T) {
	t.Run("NonRateModeZeroTargetRPS", func(t *testing.T) {
		obs := NewPrometheusObserver(swarm.Config{MetricsPort: 0, MetricsURLLabel: "none"})
		if got := gatherGaugeValue(t, obs, "lemmings_rate_target_rps"); got != 0 {
			t.Errorf("non-rate lemmings_rate_target_rps = %v, want 0", got)
		}
	})

	bus := events.NewBus()
	defer bus.Close()

	obs := NewPrometheusObserver(swarm.Config{
		MetricsPort:     0,
		MetricsURLLabel: "none",
		Rate:            250.5,
		RateEnd:         500,
	})
	if err := obs.Attach(context.Background(), bus); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	t.Cleanup(func() { _ = obs.Detach() })

	// 1. Rate target RPS gauge is initialized from cfg.Rate.
	if got := gatherGaugeValue(t, obs, "lemmings_rate_target_rps"); got != 250.5 {
		t.Errorf("lemmings_rate_target_rps = %v, want 250.5", got)
	}

	// 2. Rate dropped counter increments when RateDropped > 0 across subscribed events, ignoring <= 0.
	bus.Emit(events.Event{Kind: events.VisitComplete, StatusCode: 200, Duration: 10 * time.Millisecond, CorrectedLatency: 40 * time.Millisecond, RateDropped: 3})
	bus.Emit(events.Event{Kind: events.SwarmDone, RateDropped: 7})
	bus.Emit(events.Event{Kind: events.VisitComplete, StatusCode: 200, Duration: 10 * time.Millisecond, RateDropped: -5})
	bus.Emit(events.Event{Kind: events.VisitError, StatusCode: 500, Failed: true, Duration: 15 * time.Millisecond, CorrectedLatency: 120 * time.Millisecond})
	// Cancelled visit with CorrectedLatency must NOT pollute lemmings_latency_corrected_seconds.
	bus.Emit(events.Event{Kind: events.VisitError, StatusCode: 500, Cancelled: true, Duration: 2 * time.Second, CorrectedLatency: 5 * time.Second})

	// 3. TLS handshakes metric with standard allowlisted versions/ciphers, empty cipher, and gRPC protocol label.
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		StatusCode: 200,
		Protocol:   "grpc",
		Operation:  "pkg.Catalog/GetItem",
		TLSVersion: "TLS 1.3",
		TLSCipher:  "TLS_AES_128_GCM_SHA256",
	})
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		StatusCode: 200,
		TLSVersion: "TLS 1.2",
		TLSCipher:  "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",
	})
	bus.Emit(events.Event{
		Kind:       events.VisitComplete,
		StatusCode: 200,
		TLSVersion: "TLS 1.3",
		TLSCipher:  "",
	})
	// Plain HTTP visit with empty TLSVersion must NOT emit TLS handshake series.
	bus.Emit(events.Event{Kind: events.VisitComplete, StatusCode: 200})

	// 4. Hostile high-cardinality TLS version and cipher labels must collapse to "other".
	const hostileCount = 150
	for i := range hostileCount {
		bus.Emit(events.Event{
			Kind:       events.VisitComplete,
			StatusCode: 200,
			TLSVersion: fmt.Sprintf("TLS-EVIL-%03d", i),
			TLSCipher:  fmt.Sprintf("CIPHER_NOT_REAL_ATTACKER_%03d", i),
		})
	}

	text := scrapeMetrics(t, obs.Addr())
	for _, want := range []string{
		`lemmings_rate_target_rps 250.5`,
		`lemmings_rate_dropped_total 10`,
		`lemmings_latency_corrected_seconds_count 2`,
		`lemmings_tls_handshakes_total{cipher="TLS_AES_128_GCM_SHA256",version="TLS 1.3"} 1`,
		`lemmings_tls_handshakes_total{cipher="TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256",version="TLS 1.2"} 1`,
		`lemmings_tls_handshakes_total{cipher="unknown",version="TLS 1.3"} 1`,
		fmt.Sprintf(`lemmings_tls_handshakes_total{cipher="other",version="other"} %d`, hostileCount),
		`lemmings_protocol_operations_total{operation="pkg.Catalog/GetItem",outcome="ok",protocol="grpc"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing expected metric %q\nfull metrics:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"TLS-EVIL-", "CIPHER_NOT_REAL_ATTACKER_"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("unbounded hostile TLS label %q leaked into /metrics output", forbidden)
		}
	}
	if got := gatherHistogramCount(t, obs, "lemmings_latency_corrected_seconds"); got != 2 {
		t.Errorf("lemmings_latency_corrected_seconds sample count = %d, want 2", got)
	}
	uniqueVersions, totalHS := gatherLabelCounts(t, obs, "lemmings_tls_handshakes_total", "version")
	if got, want := len(uniqueVersions), 3; got != want {
		t.Errorf("unique TLS version labels = %d, want %d (TLS 1.3, TLS 1.2, other)", got, want)
	}
	if got, want := totalHS, float64(3+hostileCount); got != want {
		t.Errorf("total TLS handshakes = %v, want %v", got, want)
	}

	// 5. Concurrent event emission and /metrics scraping under -race.
	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			<-start
			for i := range 25 {
				bus.Emit(events.Event{
					Kind:             events.VisitComplete,
					StatusCode:       200,
					Duration:         5 * time.Millisecond,
					CorrectedLatency: time.Duration(i+1) * time.Millisecond,
					RateDropped:      1,
					TLSVersion:       "TLS 1.3",
					TLSCipher:        fmt.Sprintf("HOSTILE_%d_%d", w, i),
				})
			}
		})
	}
	for range 2 {
		wg.Go(func() {
			<-start
			for range 10 {
				if _, err := obs.Registry().Gather(); err != nil {
					t.Errorf("concurrent Gather: %v", err)
				}
			}
		})
	}
	close(start)
	wg.Wait()

	if got, want := gatherCounterValue(t, obs, "lemmings_rate_dropped_total"), float64(10+8*25); got != want {
		t.Errorf("post-race lemmings_rate_dropped_total = %v, want %v", got, want)
	}
	if got, want := gatherHistogramCount(t, obs, "lemmings_latency_corrected_seconds"), uint64(2+8*25); got != want {
		t.Errorf("post-race lemmings_latency_corrected_seconds count = %d, want %d", got, want)
	}
}
