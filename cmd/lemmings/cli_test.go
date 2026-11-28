package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/capacity"
	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/events"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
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

	// Ensure new bool flags (-grpc-plaintext, -grpc-allow-writes) do not consume the following flag token,
	// and all v2.1 explicit flags/aliases are tracked accurately.
	ef3 := scanExplicitFlags([]string{
		"-grpc-plaintext", "-t", "4",
		"-grpc-allow-writes", "-p", "10",
		"-l", "40", "-u", "15s", "-r", "2s",
		"-vus", "8", "-duration", "20s",
		"-rate", "50/s", "-rate-ramp", "10/s:50/s",
		"-cap",
	})
	if !ef3.terrain || !ef3.pack || !ef3.limit || !ef3.until || !ef3.ramp ||
		!ef3.vus || !ef3.duration || !ef3.rate || !ef3.rateRamp || !ef3.capacity {
		t.Fatalf("expected all tracked explicitFlags true, got %+v", ef3)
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
		"grpc://127.0.0.1:9095",
		"grpcs://grpc.example.test:443",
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
		Terrain:           defaultTerrain, // 50 default must NOT multiply capacity when -terrain not explicit
		CapacityStart:     2,
		CapacityMax:       64,
		CapacityPrecision: 2,
		CapacityLevel:     10 * time.Second,
		CapacityCooldown:  time.Second,
		CapacityConfirm:   true,
	}
	opts := buildCapacityOptions(cfg, explicitFlags{})
	if opts.TargetP95 != capacity.DefaultTargetP95 || opts.MaxFailureRate != capacity.DefaultMaxFailureRate {
		t.Fatalf("default SLO opts = %+v, want p95=%s fail=%.2f", opts, capacity.DefaultTargetP95, capacity.DefaultMaxFailureRate)
	}
	if opts.Terrains != 1 {
		t.Fatalf("default capacity Terrains = %d, want 1 even when defaultTerrain=%d", opts.Terrains, defaultTerrain)
	}

	cfg.Terrain = 4
	cfg.P95Budget = 150 * time.Millisecond
	cfg.FailureGate = true
	cfg.MaxFailureRate = 0.02
	cfg.PlanPassGate = true
	cfg.MinPlanPassRate = 0.95
	opts = buildCapacityOptions(cfg, explicitFlags{terrain: true})
	if opts.TargetP95 != 150*time.Millisecond || opts.MaxFailureRate != 0.02 || !opts.PlanPassGate || opts.MinPlanPassRate != 0.95 || opts.Terrains != 4 {
		t.Fatalf("explicit multi-terrain SLO opts = %+v, want Terrains=4", opts)
	}

	// Explicit -terrain 1 keeps single-terrain mode.
	cfg.Terrain = 1
	opts = buildCapacityOptions(cfg, explicitFlags{terrain: true})
	if opts.Terrains != 1 {
		t.Fatalf("explicit -terrain 1 gave Terrains = %d, want 1", opts.Terrains)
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

func TestApplyCLIExtensions_VUsDurationRateAndConflicts(t *testing.T) {
	t.Parallel()

	baseCfg := func() swarm.Config {
		return swarm.Config{
			Terrain: defaultTerrain,
			Pack:    defaultPack,
			Limit:   defaultLimit,
			Until:   defaultUntil,
			Ramp:    defaultRamp,
		}
	}

	t.Run("vus maps terrain=1 pack=N limit=N ramp=0", func(t *testing.T) {
		cfg := baseCfg()
		if err := applyCLIExtensions(&cfg, explicitFlags{vus: true}, 16, 0, "", ""); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Terrain != 1 || cfg.Pack != 16 || cfg.Limit != 16 || cfg.Ramp != 0 {
			t.Fatalf("got terrain=%d pack=%d limit=%d ramp=%s, want 1/16/16/0s", cfg.Terrain, cfg.Pack, cfg.Limit, cfg.Ramp)
		}
	})

	t.Run("vus preserves explicit ramp", func(t *testing.T) {
		cfg := baseCfg()
		cfg.Ramp = 5 * time.Second
		if err := applyCLIExtensions(&cfg, explicitFlags{vus: true, ramp: true}, 12, 0, "", ""); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Terrain != 1 || cfg.Pack != 12 || cfg.Limit != 12 || cfg.Ramp != 5*time.Second {
			t.Fatalf("got terrain=%d pack=%d limit=%d ramp=%s, want 1/12/12/5s", cfg.Terrain, cfg.Pack, cfg.Limit, cfg.Ramp)
		}
	})

	t.Run("duration maps to until", func(t *testing.T) {
		cfg := baseCfg()
		if err := applyCLIExtensions(&cfg, explicitFlags{duration: true}, 0, 45*time.Second, "", ""); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Until != 45*time.Second {
			t.Fatalf("Until = %s, want 45s", cfg.Until)
		}
	})

	t.Run("rate and rate-ramp parse cleanly", func(t *testing.T) {
		cfg := baseCfg()
		if err := applyCLIExtensions(&cfg, explicitFlags{rate: true}, 0, 0, "120/m", ""); err != nil {
			t.Fatalf("rate error: %v", err)
		}
		if cfg.Rate != 2 || cfg.RateEnd != 0 {
			t.Fatalf("Rate/RateEnd = %v/%v, want 2/0", cfg.Rate, cfg.RateEnd)
		}

		cfg2 := baseCfg()
		if err := applyCLIExtensions(&cfg2, explicitFlags{rateRamp: true}, 0, 0, "", "50/s:500/s"); err != nil {
			t.Fatalf("rate-ramp error: %v", err)
		}
		if cfg2.Rate != 50 || cfg2.RateEnd != 500 {
			t.Fatalf("Rate/RateEnd = %v/%v, want 50/500", cfg2.Rate, cfg2.RateEnd)
		}
	})

	conflicts := []struct {
		name     string
		explicit explicitFlags
		capMode  bool
		vus      int64
		duration time.Duration
		rate     string
		rateRamp string
		wantSub  string
	}{
		{name: "vus+terrain", explicit: explicitFlags{vus: true, terrain: true}, vus: 4, wantSub: "-terrain"},
		{name: "vus+pack", explicit: explicitFlags{vus: true, pack: true}, vus: 4, wantSub: "-pack"},
		{name: "vus+limit", explicit: explicitFlags{vus: true, limit: true}, vus: 4, wantSub: "-limit"},
		{name: "vus+rate", explicit: explicitFlags{vus: true, rate: true}, vus: 4, rate: "20/s", wantSub: "-rate"},
		{name: "vus+rate-ramp", explicit: explicitFlags{vus: true, rateRamp: true}, vus: 4, rateRamp: "10/s:20/s", wantSub: "-rate-ramp"},
		{name: "vus+capacity-flag", explicit: explicitFlags{vus: true, capacity: true}, vus: 4, wantSub: "-capacity"},
		{name: "vus+capacity-mode", explicit: explicitFlags{vus: true}, capMode: true, vus: 4, wantSub: "-capacity"},
		{name: "vus-zero", explicit: explicitFlags{vus: true}, vus: 0, wantSub: "-vus"},
		{name: "duration+until", explicit: explicitFlags{duration: true, until: true}, duration: 5 * time.Second, wantSub: "-until"},
		{name: "duration-zero", explicit: explicitFlags{duration: true}, duration: 0, wantSub: "-duration"},
		{name: "rate+rate-ramp", explicit: explicitFlags{rate: true, rateRamp: true}, rate: "20/s", rateRamp: "10/s:30/s", wantSub: "-rate-ramp"},
		{name: "bad-rate", explicit: explicitFlags{rate: true}, rate: "0/s", wantSub: "-rate"},
		{name: "bad-rate-ramp", explicit: explicitFlags{rateRamp: true}, rateRamp: "50/s", wantSub: "-rate-ramp"},
	}

	for _, tc := range conflicts {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseCfg()
			cfg.CapacityMode = tc.capMode
			err := applyCLIExtensions(&cfg, tc.explicit, tc.vus, tc.duration, tc.rate, tc.rateRamp)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestLoadConfig_V21Flags(t *testing.T) {
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })

	loadWithArgs := func(args ...string) (swarm.Config, error) {
		os.Args = append([]string{"lemmings"}, args...)
		explicit := scanExplicitFlags(os.Args[1:])
		cfg, _, err := loadConfig(explicit)
		return cfg, err
	}

	cfg, err := loadWithArgs("-hit", "https://api.example.test/", "-vus", "8", "-duration", "12s", "-tls-min-version", "1.3", "-tls-server-name", "api.example.test")
	if err != nil {
		t.Fatalf("loadConfig(-vus/-duration/-tls-*) error: %v", err)
	}
	if cfg.Terrain != 1 || cfg.Pack != 8 || cfg.Limit != 8 || cfg.Ramp != 0 || cfg.Until != 12*time.Second {
		t.Fatalf("unexpected vus/duration mapping: terrain=%d pack=%d limit=%d ramp=%s until=%s",
			cfg.Terrain, cfg.Pack, cfg.Limit, cfg.Ramp, cfg.Until)
	}
	if cfg.TLSMinVersion != discovery.TLSVersion13 || cfg.TLSServerName != "api.example.test" {
		t.Fatalf("unexpected TLS config fields: min=%q sni=%q", cfg.TLSMinVersion, cfg.TLSServerName)
	}

	grpcCfg, err := loadWithArgs(
		"-hit", "grpc://127.0.0.1:9095",
		"-protocol", protocol.GRPC,
		"-grpc-method", "demo.Catalog/GetItem",
		"-grpc-body", `{"id":"1"}`,
		"-grpc-plaintext",
		"-grpc-allow-writes",
		"-rate", "50/s",
		"-rate-max-workers", "128",
		"-duration", "5s",
	)
	if err != nil {
		t.Fatalf("loadConfig(grpc+rate) error: %v", err)
	}
	if grpcCfg.Protocol != protocol.GRPC || grpcCfg.GRPCMethod != "demo.Catalog/GetItem" ||
		!grpcCfg.GRPCPlaintext || !grpcCfg.GRPCAllowWrites ||
		grpcCfg.Rate != 50 || grpcCfg.RateMaxWorkers != 128 || grpcCfg.Until != 5*time.Second {
		t.Fatalf("unexpected gRPC/rate config: %+v", grpcCfg)
	}
	if err := grpcCfg.Validate(); err != nil {
		t.Fatalf("grpcCfg.Validate() error: %v", err)
	}

	// Reject unsupported TLS min version and forbid -tls-insecure flag completely.
	if _, err := loadWithArgs("-hit", "https://api.example.test/", "-tls-min-version", "1.0"); err == nil {
		t.Fatal("expected -tls-min-version 1.0 to fail")
	}
	if _, err := loadWithArgs("-hit", "https://api.example.test/", "-tls-insecure"); err == nil {
		t.Fatal("expected unknown -tls-insecure flag to fail")
	}
	if _, err := loadWithArgs("-hit", "https://api.example.test/", "-vus", "4", "-terrain", "2"); err == nil {
		t.Fatal("expected -vus + -terrain conflict to fail")
	}
	if _, err := loadWithArgs("-hit", "https://api.example.test/", "-duration", "5s", "-until", "10s"); err == nil {
		t.Fatal("expected -duration + -until conflict to fail")
	}
}

func TestNewProbeHTTPClient_TLSConfig(t *testing.T) {
	t.Parallel()

	defClient := newProbeHTTPClient(swarm.ConnModeReuse, nil)
	defTr, ok := defClient.Transport.(*http.Transport)
	if !ok || defTr.TLSClientConfig == nil {
		t.Fatal("expected *http.Transport with non-nil TLSClientConfig")
	}
	if defTr.TLSClientConfig.MinVersion != tls.VersionTLS12 || defTr.TLSClientConfig.InsecureSkipVerify {
		t.Fatalf("unexpected default probe TLS config: min=%x insecure=%v",
			defTr.TLSClientConfig.MinVersion, defTr.TLSClientConfig.InsecureSkipVerify)
	}

	in := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		ServerName:         "probe.example.test",
		InsecureSkipVerify: true, // must be forced false
	}
	c := newProbeHTTPClient(swarm.ConnModeHTTP1, in)
	tr := c.Transport.(*http.Transport)
	if tr.TLSClientConfig == in {
		t.Fatal("probe client must clone caller tls.Config")
	}
	if tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("probe client failed to force InsecureSkipVerify=false")
	}
	if tr.TLSClientConfig.MinVersion != tls.VersionTLS13 || tr.TLSClientConfig.ServerName != "probe.example.test" {
		t.Fatalf("unexpected cloned probe TLS config: min=%x sni=%q",
			tr.TLSClientConfig.MinVersion, tr.TLSClientConfig.ServerName)
	}
}

func TestRunImport(t *testing.T) {
	t.Parallel()

	synthAuth := syntheticE2EValue(t, "imp-unit-tok")

	t.Run("curl stdin to stdout has clean stderr and strips credentials", func(t *testing.T) {
		curlCmd := "curl -k -X POST https://api.example.test/v1/items -H 'Authorization: Bearer " + synthAuth + "' -H 'Content-Type: application/json' -d '{\"name\":\"widget\"}'\n"
		var stdout, stderr bytes.Buffer
		code := runImport([]string{"curl"}, strings.NewReader(curlCmd), &stdout, &stderr)
		if code != exitOK {
			t.Fatalf("runImport(curl stdin) exit %d, want 0; stderr=%s", code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("expected empty stderr when writing to stdout, got %q", stderr.String())
		}
		yamlOut := stdout.String()
		if !strings.Contains(yamlOut, "path: /v1/items") || !strings.Contains(yamlOut, "Authorization") {
			t.Errorf("unexpected imported curl YAML:\n%s", yamlOut)
		}
		if strings.Contains(yamlOut, synthAuth) {
			t.Errorf("S5 violation: synthetic auth value leaked into imported YAML")
		}
	})

	t.Run("curl via explicit dash stdin", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runImport([]string{"curl", "-"}, strings.NewReader("curl https://api.example.test/healthz\n"), &stdout, &stderr)
		if code != exitOK || !strings.Contains(stdout.String(), "path: /healthz") {
			t.Fatalf("runImport(curl -) exit %d; out=%s; err=%s", code, stdout.String(), stderr.String())
		}
	})

	t.Run("har file to -o output file strips credentials and prints stderr summary", func(t *testing.T) {
		dir := t.TempDir()
		harPath := filepath.Join(dir, "session.har")
		outPath := filepath.Join(dir, "sub", "plan.yaml")
		harBody := `{"log":{"version":"1.2","entries":[
			{"request":{"method":"GET","url":"https://app.example.test/api/me","headers":[{"name":"Authorization","value":"Bearer ` + synthAuth + `"},{"name":"Accept","value":"application/json"}]},"response":{"status":200}},
			{"request":{"method":"GET","url":"https://app.example.test/static/app.css","headers":[]},"response":{"status":200}}
		]}}`
		if err := os.WriteFile(harPath, []byte(harBody), 0o600); err != nil {
			t.Fatal(err)
		}

		var stdout, stderr bytes.Buffer
		code := runImport([]string{"har", "-o", outPath, "-name", "har-smoke", harPath}, nil, &stdout, &stderr)
		if code != exitOK {
			t.Fatalf("runImport(har -o) exit %d; stderr=%s", code, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Errorf("expected empty stdout when -o is set, got %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "imported har plan") || !strings.Contains(stderr.String(), "stripped credentials: Authorization") {
			t.Errorf("expected summary and stripped credentials on stderr, got:\n%s", stderr.String())
		}
		raw, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "name: har-smoke") || !strings.Contains(string(raw), "path: /api/me") {
			t.Errorf("unexpected HAR YAML:\n%s", string(raw))
		}
		if strings.Contains(string(raw), synthAuth) || strings.Contains(string(raw), "/static/app.css") {
			t.Errorf("HAR YAML leaked credentials or failed to filter static asset:\n%s", string(raw))
		}
		if runtime.GOOS != "windows" {
			fi, err := os.Stat(outPath)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm()&0o077 != 0 {
				t.Errorf("output file mode %04o is too permissive, want 0600", fi.Mode().Perm())
			}
		}
	})

	t.Run("openapi flag-style -from/-in/-out with -include-mutations", func(t *testing.T) {
		dir := t.TempDir()
		specPath := filepath.Join(dir, "openapi.yaml")
		outPath := filepath.Join(dir, "openapi-plan.yaml")
		spec := `openapi: "3.0.3"
info:
  title: Arcade API
  version: "1.0"
servers:
  - url: https://arcade.example.test
paths:
  /v1/scores:
    get:
      operationId: listScores
      responses:
        "200":
          description: ok
    post:
      operationId: createScore
      requestBody:
        content:
          application/json:
            schema:
              type: object
              properties:
                player:
                  type: string
      responses:
        "201":
          description: created
`
		if err := os.WriteFile(specPath, []byte(spec), 0o600); err != nil {
			t.Fatal(err)
		}

		var stdout, stderr bytes.Buffer
		code := runImport([]string{"-from", "openapi", "-in", specPath, "-out", outPath, "-include-mutations", "-max-steps", "10"}, nil, &stdout, &stderr)
		if code != exitOK {
			t.Fatalf("runImport(openapi) exit %d; stderr=%s", code, stderr.String())
		}
		raw, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "method: POST") || !strings.Contains(string(raw), "path: /v1/scores") {
			t.Errorf("expected GET and POST steps in OpenAPI plan:\n%s", string(raw))
		}
	})

	t.Run("errors and safety rejections", func(t *testing.T) {
		dir := t.TempDir()
		realFile := filepath.Join(dir, "real.yaml")
		if err := os.WriteFile(realFile, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		linkFile := filepath.Join(dir, "link.yaml")
		if runtime.GOOS != "windows" {
			if err := os.Symlink(realFile, linkFile); err != nil {
				t.Fatal(err)
			}
		}

		cases := [][]string{
			{},
			{"unknown"},
			{"curl", "-from", "curl"},
			{"curl", "-o", filepath.Join(dir, "a.yaml"), "-out", filepath.Join(dir, "b.yaml")},
			{"curl", "-in", "a.sh", "b.sh"},
			{"curl", "-max-steps", "0"},
			{"curl", filepath.Join(dir, "missing.sh")},
			{"curl", "-o", dir},
		}
		if runtime.GOOS != "windows" {
			cases = append(cases, []string{"curl", "-o", linkFile})
		}
		for _, args := range cases {
			var stdout, stderr bytes.Buffer
			if code := runImport(args, strings.NewReader("curl https://example.test/\n"), &stdout, &stderr); code != exitError {
				t.Errorf("runImport(%v) exit %d, want %d (stderr=%q)", args, code, exitError, stderr.String())
			}
		}
		// Ensure symlink target was not clobbered.
		got, err := os.ReadFile(realFile)
		if err != nil || string(got) != "keep" {
			t.Fatalf("symlink target modified: got=%q err=%v", string(got), err)
		}
	})
}
