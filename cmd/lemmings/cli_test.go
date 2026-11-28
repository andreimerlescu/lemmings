package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/capacity"
	"github.com/andreimerlescu/lemmings/v2/internal/events"
	"github.com/andreimerlescu/lemmings/v2/internal/report"
	"github.com/andreimerlescu/lemmings/v2/internal/swarm"
)

func TestNormalizeSubcommandArgs(t *testing.T) {
	t.Parallel()

	got := normalizeSubcommandArgs([]string{"lemmings", "capacity", "-hit", "http://127.0.0.1:8080/mcp", "-capacity-max", "16"})
	want := []string{"lemmings", "-capacity=true", "-hit", "http://127.0.0.1:8080/mcp", "-capacity-max", "16"}
	if !slices.Equal(got, want) {
		t.Fatalf("normalizeSubcommandArgs(capacity) = %v, want %v", got, want)
	}

	regular := []string{"lemmings", "-hit", "http://127.0.0.1:8080/"}
	if gotReg := normalizeSubcommandArgs(regular); !slices.Equal(gotReg, regular) {
		t.Fatalf("normalizeSubcommandArgs(regular) = %v, want %v", gotReg, regular)
	}
}

func TestScanExplicitFlags(t *testing.T) {
	t.Parallel()

	// Ensure a value flag carrying "-capture" as its payload does not set capture=true.
	ef := scanExplicitFlags([]string{"-ws-message", "-capture", "-hit", "ws://127.0.0.1:8080/ws"})
	if !ef.hit || ef.capture || ef.thinkMin || ef.thinkMax {
		t.Fatalf("unexpected explicitFlags for value-payload case: %+v", ef)
	}

	ef2 := scanExplicitFlags([]string{"--tmin=5ms", "-think-max", "20ms", "-capture=true", "--", "-hit"})
	if ef2.hit || !ef2.thinkMin || !ef2.thinkMax || !ef2.capture {
		t.Fatalf("unexpected explicitFlags after -- stop: %+v", ef2)
	}
}

func TestParseCSVListAndMCPArgs(t *testing.T) {
	t.Parallel()

	if got := parseCSVList("  "); got != nil {
		t.Fatalf("parseCSVList(blank) = %v, want nil", got)
	}
	if got, want := parseCSVList(" X-Served-By , , Fly-Machine-ID "), []string{"X-Served-By", "Fly-Machine-ID"}; !slices.Equal(got, want) {
		t.Fatalf("parseCSVList = %v, want %v", got, want)
	}

	args, err := parseMCPArgs("repo=acme/app, filter=a=b, ")
	if err != nil {
		t.Fatalf("parseMCPArgs valid error: %v", err)
	}
	if args["repo"] != "acme/app" || args["filter"] != "a=b" || len(args) != 2 {
		t.Fatalf("parseMCPArgs = %v, want repo+filter", args)
	}

	for _, bad := range []string{"missing_equals", "=emptykey"} {
		if _, err := parseMCPArgs(bad); err == nil {
			t.Errorf("parseMCPArgs(%q) succeeded, want error", bad)
		}
	}
}

func TestValidators_HitSchemeAndDurationNonNegative(t *testing.T) {
	t.Parallel()

	for _, okVal := range []string{
		"",
		"http://127.0.0.1:8080/",
		"https://example.com/mcp",
		"ws://127.0.0.1:8080/ws",
		"wss://example.com/ws",
		"stdio://local",
		"http://127.0.0.1:9001/rpc,http://127.0.0.1:9002/rpc",
	} {
		if err := assureHitSchemeOrEmpty(okVal); err != nil {
			t.Errorf("assureHitSchemeOrEmpty(%q) = %v, want nil", okVal, err)
		}
	}
	badURL := "ftp://" + "user:no-leak@" + "example.com/file"
	if err := assureHitSchemeOrEmpty(badURL); err == nil {
		t.Fatal("assureHitSchemeOrEmpty accepted ftp://")
	} else if strings.Contains(err.Error(), "no-leak") {
		t.Errorf("assureHitSchemeOrEmpty leaked raw URL in error: %v", err)
	}

	if err := assureDurationNonNegative(time.Duration(0)); err != nil {
		t.Errorf("assureDurationNonNegative(0) = %v, want nil", err)
	}
	if err := assureDurationNonNegative(5 * time.Second); err != nil {
		t.Errorf("assureDurationNonNegative(5s) = %v, want nil", err)
	}
	if err := assureDurationNonNegative(-time.Millisecond); err == nil {
		t.Error("assureDurationNonNegative(-1ms) = nil, want error")
	}
}

func TestBuildCapacityOptions(t *testing.T) {
	t.Parallel()

	cfg := swarm.Config{
		CapacityStart:     2,
		CapacityMax:       64,
		CapacityPrecision: 2,
		CapacityLevel:     10 * time.Second,
		CapacityCooldown:  time.Second,
		CapacityConfirm:   true,
	}
	opts := buildCapacityOptions(cfg)
	if opts.TargetP95 != capacity.DefaultTargetP95 || opts.MaxFailureRate != capacity.DefaultMaxFailureRate {
		t.Fatalf("default SLO opts = %+v, want p95=%s fail=%.2f", opts, capacity.DefaultTargetP95, capacity.DefaultMaxFailureRate)
	}

	cfg.P95Budget = 150 * time.Millisecond
	cfg.FailureGate = true
	cfg.MaxFailureRate = 0.02
	cfg.PlanPassGate = true
	cfg.MinPlanPassRate = 0.95
	opts = buildCapacityOptions(cfg)
	if opts.TargetP95 != 150*time.Millisecond || opts.MaxFailureRate != 0.02 || !opts.PlanPassGate || opts.MinPlanPassRate != 0.95 {
		t.Fatalf("explicit SLO opts = %+v", opts)
	}
}

func TestRunCompare_MaxCapacityDrop(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeCapReport := func(name string, capMax int) string {
		d := report.Data{
			SchemaVersion: report.SchemaVersion,
			Config:        swarm.Config{Hit: "http://127.0.0.1:8080/mcp"},
			Capacity: &capacity.Summary{
				RecommendedMax: capMax,
				Best:           capacity.LevelResult{Concurrency: capMax, Passed: capMax > 0},
			},
		}
		raw, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	base := writeCapReport("base.json", 16)
	same := writeCapReport("same.json", 16)
	smallDrop := writeCapReport("small.json", 15)
	bigDrop := writeCapReport("big.json", 12)

	var out, errBuf bytes.Buffer
	if code := runCompare([]string{"-max-capacity-drop", "1", "-tty=false", base, same}, &out, &errBuf); code != exitOK {
		t.Fatalf("equal compare exit %d, want 0:\n%s\n%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "capacity:") || !strings.Contains(out.String(), "16 → 16 (+0)") {
		t.Errorf("compare output missing capacity line:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := runCompare([]string{"-max-capacity-drop", "0", "-tty=false", base, smallDrop}, &out, &errBuf); code != exitGateFailed {
		t.Fatalf("-max-capacity-drop 0 on 16->15 exited %d, want %d:\n%s", code, exitGateFailed, out.String())
	}

	out.Reset()
	errBuf.Reset()
	if code := runCompare([]string{"-max-capacity-drop", "1", "-tty=false", base, bigDrop}, &out, &errBuf); code != exitGateFailed {
		t.Fatalf("-max-capacity-drop 1 on 16->12 exited %d, want %d:\n%s", code, exitGateFailed, out.String())
	}
	if !strings.Contains(out.String(), "REGRESSED") {
		t.Errorf("expected REGRESSED in output:\n%s", out.String())
	}
}

func TestRecordLevelEventMetrics(t *testing.T) {
	t.Parallel()

	var m swarm.Metrics
	recordLevelEventMetrics(&m, events.Event{Kind: events.TerrainOnline})
	recordLevelEventMetrics(&m, events.Event{Kind: events.LemmingBorn})
	recordLevelEventMetrics(&m, events.Event{
		Kind:    events.VisitComplete,
		Payload: &swarm.Visit{StatusCode: 200, BytesIn: 128, FramesSent: 2, FramesRecv: 2, SSEEvents: 3},
	})
	recordLevelEventMetrics(&m, events.Event{Kind: events.LemmingDied, Role: swarm.RolePlan, PlanPassed: true})
	recordLevelEventMetrics(&m, events.Event{Kind: events.LemmingFailed})
	recordLevelEventMetrics(&m, events.Event{Kind: events.TerrainDone})

	if m.LemmingsStarted.Load() != 1 || m.LemmingsAlive.Load() != 0 || m.LemmingsCompleted.Load() != 1 || m.LemmingsFailed.Load() != 1 {
		t.Fatalf("unexpected lifecycle counters: started=%d alive=%d completed=%d failed=%d",
			m.LemmingsStarted.Load(), m.LemmingsAlive.Load(), m.LemmingsCompleted.Load(), m.LemmingsFailed.Load())
	}
	if m.TotalVisits.Load() != 1 || m.Total2xx.Load() != 1 || m.WSFramesSent.Load() != 2 || m.SSEEvents.Load() != 3 || m.PlanLemmingsPassed.Load() != 1 {
		t.Fatalf("unexpected visit/plan counters: visits=%d 2xx=%d ws=%d sse=%d planPass=%d",
			m.TotalVisits.Load(), m.Total2xx.Load(), m.WSFramesSent.Load(), m.SSEEvents.Load(), m.PlanLemmingsPassed.Load())
	}
	if m.TerrainsOnline.Load() != 0 {
		t.Fatalf("TerrainsOnline = %d, want 0", m.TerrainsOnline.Load())
	}
}
