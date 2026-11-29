package swarm

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/events"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
)

func TestParseRateSpecAndRampSpec(t *testing.T) {
	t.Parallel()

	goodSpecs := []struct {
		in   string
		want float64
	}{
		{"200/s", 200},
		{"120/m", 2},
		{"3600/h", 1},
		{"50", 50},
		{" 25.5 / s ", 25.5},
		{"60/M", 1},
		{"7200/H", 2},
		{"100000/s", 100_000},
	}
	for _, tc := range goodSpecs {
		got, err := ParseRateSpec(tc.in)
		if err != nil {
			t.Errorf("ParseRateSpec(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("ParseRateSpec(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}

	badSpecs := []string{
		"",
		"   ",
		"0",
		"0/s",
		"-10/s",
		"NaN",
		"Inf",
		"+Inf/s",
		"-Inf/s",
		"100001/s",
		"6000060/m",
		"50/d",
		"50/",
		"/s",
		"abc/s",
		"50/s/s",
	}
	for _, raw := range badSpecs {
		if got, err := ParseRateSpec(raw); err == nil {
			t.Errorf("ParseRateSpec(%q) = %v, want error", raw, got)
		}
	}

	start, end, err := ParseRateRampSpec("50/s:500/s")
	if err != nil || start != 50 || end != 500 {
		t.Fatalf("ParseRateRampSpec(50/s:500/s) = (%v, %v, %v), want (50, 500, nil)", start, end, err)
	}
	start, end, err = ParseRateRampSpec("120/m:3600/h")
	if err != nil || start != 2 || end != 1 {
		t.Fatalf("ParseRateRampSpec(120/m:3600/h) = (%v, %v, %v), want (2, 1, nil)", start, end, err)
	}
	for _, bad := range []string{"50/s", "50:100:200", ":100", "50:", "0:100", "50:100001"} {
		if _, _, err := ParseRateRampSpec(bad); err == nil {
			t.Errorf("ParseRateRampSpec(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestConfig_Validate_RateAndTLS(t *testing.T) {
	t.Parallel()

	base := func() Config {
		c := DefaultConfig()
		c.Hit = "http://127.0.0.1:8080/"
		c.Until = 2 * time.Second
		return c
	}

	t.Run("valid rate and ramp configs", func(t *testing.T) {
		c := base()
		c.Rate = 50
		c.RateEnd = 200
		c.RateMaxWorkers = 32
		if err := c.Validate(); err != nil {
			t.Fatalf("Validate: %v", err)
		}
		if !c.IsRateMode() {
			t.Error("expected IsRateMode() == true")
		}
		if got := EstimateWallClock(c); got != c.Until {
			t.Errorf("EstimateWallClock in rate mode = %s, want %s", got, c.Until)
		}
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		s := string(raw)
		if !strings.Contains(s, `"rate_rps":50`) || !strings.Contains(s, `"rate_end_rps":200`) || !strings.Contains(s, `"rate_max_workers":32`) {
			t.Errorf("expected rate fields in JSON: %s", s)
		}
	})

	t.Run("rejects invalid rate configs", func(t *testing.T) {
		badCases := []struct {
			name string
			mod  func(*Config)
		}{
			{"negative rate", func(c *Config) { c.Rate = -1 }},
			{"NaN rate", func(c *Config) { c.Rate = math.NaN() }},
			{"Inf rate", func(c *Config) { c.Rate = math.Inf(1) }},
			{"rate above cap", func(c *Config) { c.Rate = 100_001 }},
			{"negative rate end", func(c *Config) { c.Rate = 10; c.RateEnd = -1 }},
			{"NaN rate end", func(c *Config) { c.Rate = 10; c.RateEnd = math.NaN() }},
			{"rate end above cap", func(c *Config) { c.Rate = 10; c.RateEnd = 100_001 }},
			{"rate end without start", func(c *Config) { c.RateEnd = 100 }},
			{"negative max workers", func(c *Config) { c.Rate = 10; c.RateMaxWorkers = -1 }},
			{"max workers above cap", func(c *Config) { c.Rate = 10; c.RateMaxWorkers = 32769 }},
			{"rate combined with capacity", func(c *Config) { c.Rate = 10; c.CapacityMode = true }},
		}
		for _, tc := range badCases {
			c := base()
			tc.mod(&c)
			if err := c.Validate(); err == nil {
				t.Errorf("%s: expected validation error, got nil", tc.name)
			}
		}
	})

	t.Run("pre-populated TLSConfig is cloned and hardened", func(t *testing.T) {
		callerTLS := &tls.Config{
			InsecureSkipVerify: true, // intentional test input verifying fail-closed clamping
			MinVersion:         tls.VersionTLS10,
			ServerName:         "api.example.test",
		}
		c := base()
		c.TLSConfig = callerTLS
		if err := c.Validate(); err != nil {
			t.Fatalf("Validate: %v", err)
		}
		if c.TLSConfig == callerTLS {
			t.Fatal("expected Validate to clone caller TLSConfig")
		}
		if c.TLSConfig.InsecureSkipVerify {
			t.Error("Validate must force InsecureSkipVerify = false")
		}
		if c.TLSConfig.MinVersion != tls.VersionTLS12 {
			t.Errorf("MinVersion = %x, want TLS 1.2 (%x)", c.TLSConfig.MinVersion, tls.VersionTLS12)
		}
		if wantSuites := discovery.MinTLSConfig().CipherSuites; !slices.Equal(c.TLSConfig.CipherSuites, wantSuites) {
			t.Errorf("TLS 1.2 CipherSuites = %v, want MinTLSConfig suites %v", c.TLSConfig.CipherSuites, wantSuites)
		}
		if c.TLSConfig.ServerName != "api.example.test" {
			t.Errorf("ServerName = %q, want api.example.test", c.TLSConfig.ServerName)
		}
		auth := c.AuthConfig()
		if auth.TLSConfig == nil || auth.TLSConfig == c.TLSConfig {
			t.Fatal("AuthConfig must return a cloned *tls.Config")
		}
		// Mutating caller's original TLSConfig must not affect c.TLSConfig.
		callerTLS.ServerName = "mutated.example.test"
		if c.TLSConfig.ServerName != "api.example.test" {
			t.Errorf("caller mutation leaked into c.TLSConfig: %q", c.TLSConfig.ServerName)
		}

		// Explicit TLS 1.2 CipherSuites provided by caller are preserved.
		customSuites := []uint16{tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384}
		cCustom := base()
		cCustom.TLSConfig = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			CipherSuites: customSuites,
		}
		if err := cCustom.Validate(); err != nil {
			t.Fatalf("Validate(custom suites): %v", err)
		}
		if !slices.Equal(cCustom.TLSConfig.CipherSuites, customSuites) {
			t.Errorf("custom CipherSuites = %v, want %v", cCustom.TLSConfig.CipherSuites, customSuites)
		}

		// TLS 1.3 configs do not populate TLS 1.2 CipherSuites.
		cTLS13 := base()
		cTLS13.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS13}
		if err := cTLS13.Validate(); err != nil {
			t.Fatalf("Validate(TLS 1.3): %v", err)
		}
		if len(cTLS13.TLSConfig.CipherSuites) != 0 {
			t.Errorf("TLS 1.3 CipherSuites = %v, want empty", cTLS13.TLSConfig.CipherSuites)
		}
	})

	t.Run("TLS paths and secrets never serialize to JSON", func(t *testing.T) {
		pki := newSwarmTestPKI(t, "cfg-json-server")
		c := base()
		c.TLSCertFile = pki.clientCertPath
		c.TLSKeyFile = pki.clientKeyPath
		c.TLSCAFile = pki.caCertPath
		c.TLSMinVersion = "1.3"
		c.TLSServerName = "cfg-json-server"
		if err := c.Validate(); err != nil {
			t.Fatalf("Validate with TLS files: %v", err)
		}
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		out := string(raw)
		for _, forbidden := range []string{pki.clientCertPath, pki.clientKeyPath, pki.caCertPath, "TLSConfig"} {
			if strings.Contains(out, forbidden) {
				t.Errorf("sensitive TLS field %q leaked into Config JSON: %s", forbidden, out)
			}
		}
		if !strings.Contains(out, `"tls_min_version":"1.3"`) || !strings.Contains(out, `"tls_server_name":"cfg-json-server"`) {
			t.Errorf("expected non-secret TLS metadata in JSON: %s", out)
		}
	})
}

func TestArrivalOffset_ConstantAndLinearRamp(t *testing.T) {
	t.Parallel()

	t.Run("constant rate exact spacing", func(t *testing.T) {
		const rate = 100.0
		total := time.Second
		var count int64
		var prev time.Duration
		for k := int64(0); ; k++ {
			off, ok := arrivalOffset(k, rate, 0, total)
			if !ok {
				break
			}
			if k > 0 && off <= prev {
				t.Fatalf("non-monotonic offset at k=%d: prev=%s cur=%s", k, prev, off)
			}
			if off >= total {
				t.Fatalf("offset %s >= total %s at k=%d", off, total, k)
			}
			prev = off
			count++
		}
		if count != 100 {
			t.Errorf("constant 100/s over 1s scheduled %d arrivals, want 100", count)
		}
	})

	t.Run("linear ramp-up integral and shrinking gaps", func(t *testing.T) {
		total := time.Second
		var offsets []time.Duration
		for k := int64(0); ; k++ {
			off, ok := arrivalOffset(k, 50, 500, total)
			if !ok {
				break
			}
			offsets = append(offsets, off)
		}
		// Integral of linear ramp 50 -> 500 over 1s is (50+500)/2 = 275 arrivals.
		if len(offsets) != 275 {
			t.Fatalf("ramp 50->500 over 1s scheduled %d arrivals, want 275", len(offsets))
		}
		firstGap := offsets[1] - offsets[0]
		lastGap := offsets[len(offsets)-1] - offsets[len(offsets)-2]
		if firstGap <= lastGap*5 {
			t.Errorf("expected ramp-up gaps to shrink sharply: first=%s last=%s", firstGap, lastGap)
		}
	})

	t.Run("linear ramp-down integral and growing gaps", func(t *testing.T) {
		total := time.Second
		var offsets []time.Duration
		for k := int64(0); ; k++ {
			off, ok := arrivalOffset(k, 500, 50, total)
			if !ok {
				break
			}
			offsets = append(offsets, off)
		}
		if len(offsets) != 275 {
			t.Fatalf("ramp 500->50 over 1s scheduled %d arrivals, want 275", len(offsets))
		}
		firstGap := offsets[1] - offsets[0]
		lastGap := offsets[len(offsets)-1] - offsets[len(offsets)-2]
		if lastGap <= firstGap*5 {
			t.Errorf("expected ramp-down gaps to grow sharply: first=%s last=%s", firstGap, lastGap)
		}
	})

	if got := effectiveRateMaxWorkers(Config{Rate: 5}); got != 64 {
		t.Errorf("effectiveRateMaxWorkers(Rate=5) = %d, want 64", got)
	}
	if got := effectiveRateMaxWorkers(Config{Rate: 100, RateEnd: 200}); got != 800 {
		t.Errorf("effectiveRateMaxWorkers(Rate=100, RateEnd=200) = %d, want 800", got)
	}
	if got := effectiveRateMaxWorkers(Config{Rate: 5000}); got != 4096 {
		t.Errorf("effectiveRateMaxWorkers(Rate=5000) = %d, want 4096", got)
	}
	if got := effectiveRateMaxWorkers(Config{Rate: 100, RateMaxWorkers: 7}); got != 7 {
		t.Errorf("effectiveRateMaxWorkers(explicit 7) = %d, want 7", got)
	}
}

func TestRateMode_ConstantRateAchievedRPS(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer srv.Close()

	bus := events.NewBus()
	evLog := events.NewLog(512)
	bus.Subscribe(evLog.AsSubscriber())
	sink := &sliceLifeSink{}

	cfg := DefaultConfig()
	cfg.Hit = srv.URL + "/"
	cfg.Rate = 80
	cfg.RateMaxWorkers = 16
	cfg.Until = 500 * time.Millisecond

	sw, err := New(t.Context(), cfg, Options{Bus: bus, LifeSink: sink})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	hits.Store(0) // exclude BuildURLPool boot discovery probes
	start := time.Now()
	if err := sw.Run(t.Context()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	elapsed := time.Since(start)

	m := sw.Metrics()
	sched := m.RateScheduled.Load()
	comp := m.RateCompleted.Load()
	dropped := m.RateDropped.Load()

	// 80/s over 500ms = 40 theoretical arrivals (exact math tested in
	// TestArrivalOffset_ConstantAndLinearRamp). Allow slight scheduler jitter
	// near the 500ms windowCtx deadline under parallel -race runs.
	if sched < 36 || sched > 40 {
		t.Errorf("RateScheduled = %d, want in [36, 40]", sched)
	}
	if comp+dropped != sched {
		t.Errorf("conservation violated: completed(%d) + dropped(%d) != scheduled(%d)", comp, dropped, sched)
	}
	if comp < sched-4 || dropped > 4 {
		t.Errorf("unexpected rate completion: completed=%d dropped=%d sched=%d", comp, dropped, sched)
	}
	if got := m.TotalVisits.Load(); got != comp {
		t.Errorf("TotalVisits = %d, want %d", got, comp)
	}
	if got := hits.Load(); got != comp {
		t.Errorf("server hits = %d, want %d", got, comp)
	}
	if got := m.FailedVisits.Load(); got != 0 {
		t.Errorf("FailedVisits = %d, want 0", got)
	}
	if got := m.RateActiveWorkers.Load(); got != 0 {
		t.Errorf("RateActiveWorkers after Run = %d, want 0", got)
	}
	if got := m.LemmingsAlive.Load(); got != 0 {
		t.Errorf("LemmingsAlive after Run = %d, want 0", got)
	}

	achievedRPS := float64(comp) / elapsed.Seconds()
	if achievedRPS < 35 || achievedRPS > 125 {
		t.Errorf("achievedRPS = %.1f (elapsed=%s, comp=%d), want near 80/s", achievedRPS, elapsed, comp)
	}

	visitEvents := 0
	for _, ev := range evLog.Snapshot() {
		if ev.Kind == events.VisitComplete {
			visitEvents++
			if ev.CorrectedLatency <= 0 {
				t.Errorf("expected positive CorrectedLatency on VisitComplete event, got %s", ev.CorrectedLatency)
			}
		}
	}
	if int64(visitEvents) != comp {
		t.Errorf("VisitComplete events = %d, want %d", visitEvents, comp)
	}
}

func TestRateMode_LinearRamp(t *testing.T) {
	var (
		mu    sync.Mutex
		times []time.Time
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprint(w, "ramp")
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.Hit = srv.URL + "/"
	cfg.Rate = 40
	cfg.RateEnd = 240
	cfg.RateMaxWorkers = 32
	cfg.Until = 500 * time.Millisecond

	sw, err := New(t.Context(), cfg, Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	mu.Lock()
	times = nil // exclude BuildURLPool boot discovery probes
	mu.Unlock()
	start := time.Now()
	if err := sw.Run(t.Context()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	m := sw.Metrics()
	// Integral of 40 -> 240 over 0.5s = 70 theoretical arrivals (arrival #69 is
	// at 495.8ms, just 4.2ms before windowCtx expires). Exact integral math is
	// verified deterministically in TestArrivalOffset_ConstantAndLinearRamp.
	if got := m.RateScheduled.Load(); got < 62 || got > 70 {
		t.Errorf("RateScheduled = %d, want in [62, 70]", got)
	}
	if got := m.FailedVisits.Load(); got != 0 {
		t.Errorf("FailedVisits = %d, want 0", got)
	}

	midpoint := start.Add(250 * time.Millisecond)
	var firstHalf, secondHalf int
	mu.Lock()
	for _, ts := range times {
		if ts.Before(midpoint) {
			firstHalf++
		} else {
			secondHalf++
		}
	}
	mu.Unlock()

	// Expected first half integral (40 -> 140 over 0.25s = 22.5), second half (140 -> 240 over 0.25s = 47.5).
	if secondHalf <= firstHalf {
		t.Errorf("linear ramp did not accelerate: firstHalf=%d secondHalf=%d", firstHalf, secondHalf)
	}
}

func TestRateMode_CoordinatedOmissionAndBoundedShedding(t *testing.T) {
	const workerCap = 2

	// Slow backend (60ms per request, context-cancellable) forces saturation of
	// the 2-worker pool under a 1000/s arrival schedule.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timer := time.NewTimer(60 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return
		case <-timer.C:
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprint(w, "slow")
	}))
	defer srv.Close()

	baseGoroutines := runtime.NumGoroutine()

	bus := events.NewBus()
	var (
		evMu          sync.Mutex
		correctedGT   int
		maxQueueDelay time.Duration
	)
	bus.Subscribe(events.Filter(func(e events.Event) {
		v, ok := e.Payload.(*Visit)
		if !ok || v == nil {
			return
		}
		evMu.Lock()
		if v.QueueDelay > maxQueueDelay {
			maxQueueDelay = v.QueueDelay
		}
		if v.CorrectedLatency > v.EffectiveLatency() && e.CorrectedLatency == v.CorrectedLatency && e.QueueDelay == v.QueueDelay {
			correctedGT++
		}
		evMu.Unlock()
	}, events.VisitComplete))

	cfg := DefaultConfig()
	cfg.Hit = srv.URL + "/"
	cfg.Rate = 1000
	cfg.RateMaxWorkers = workerCap
	cfg.Until = 400 * time.Millisecond
	cfg.RequestTimeout = 2 * time.Second

	sw, err := New(t.Context(), cfg, Options{Bus: bus})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := sw.Run(t.Context()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	m := sw.Metrics()
	sched := m.RateScheduled.Load()
	comp := m.RateCompleted.Load()
	dropped := m.RateDropped.Load()

	if sched < 200 {
		t.Errorf("RateScheduled = %d, want >= 200 for 1000/s over 400ms", sched)
	}
	if comp+dropped != sched {
		t.Errorf("conservation violated: completed(%d) + dropped(%d) != scheduled(%d)", comp, dropped, sched)
	}
	if dropped == 0 {
		t.Errorf("expected RateDropped > 0 under saturation (sched=%d comp=%d)", sched, comp)
	}
	if comp == 0 {
		t.Fatal("expected RateCompleted > 0")
	}
	if peak := m.RatePeakWorkers.Load(); peak > workerCap {
		t.Errorf("RatePeakWorkers = %d, exceeded RateMaxWorkers cap %d", peak, workerCap)
	}
	if active := m.RateActiveWorkers.Load(); active != 0 {
		t.Errorf("RateActiveWorkers after Run = %d, want 0", active)
	}
	if alive := m.LemmingsAlive.Load(); alive != 0 {
		t.Errorf("LemmingsAlive after Run = %d, want 0", alive)
	}

	evMu.Lock()
	gotCorrectedGT := correctedGT
	gotMaxQD := maxQueueDelay
	evMu.Unlock()
	if gotCorrectedGT == 0 || gotMaxQD <= 0 {
		t.Errorf("expected coordinated-omission QueueDelay > 0 and CorrectedLatency > ServiceLatency; got count=%d maxQueueDelay=%s",
			gotCorrectedGT, gotMaxQD)
	}

	// Verify bounded goroutine footprint (no goroutine explosion from 400 scheduled arrivals).
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > baseGoroutines+32 {
		t.Errorf("goroutine count grew excessively: before=%d after=%d", baseGoroutines, afterGoroutines)
	}
}

func TestRateMode_CancelMidRunAndPlanMode(t *testing.T) {
	t.Run("cancels promptly on parent ctx cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var (
			armed atomic.Bool
			hits  atomic.Int64
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if armed.Load() && hits.Add(1) >= 3 {
				cancel()
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = fmt.Fprint(w, "ok")
		}))
		defer srv.Close()

		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/"
		cfg.Rate = 50
		cfg.RateMaxWorkers = 4
		cfg.Until = 30 * time.Second

		sw, err := New(ctx, cfg, Options{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		armed.Store(true)
		start := time.Now()
		if err := sw.Run(ctx); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Errorf("cancelled rate run took %s, expected prompt exit", elapsed)
		}
		if sw.Metrics().RateActiveWorkers.Load() != 0 || sw.Metrics().LemmingsAlive.Load() != 0 {
			t.Errorf("workers not joined on cancel: active=%d alive=%d",
				sw.Metrics().RateActiveWorkers.Load(), sw.Metrics().LemmingsAlive.Load())
		}
	})

	t.Run("rate mode runs plan with setup vars", func(t *testing.T) {
		var setupHits, workHits, teardownHits atomic.Int64
		var seenToken atomic.Value

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/setup":
				setupHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"tok":"rate-setup-tok"}`)
			case "/work":
				workHits.Add(1)
				seenToken.Store(r.Header.Get("X-Setup-Tok"))
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"ok":true}`)
			case "/teardown":
				teardownHits.Add(1)
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		yamlDoc := `
name: rate-plan
setup:
  - name: init
    path: /setup
    extract:
      - name: setup_tok
        json: tok
plan:
  - name: work
    path: /work
    with-headers:
      - key: X-Setup-Tok
        value: "{{setup_tok}}"
    want-json:
      - path: ok
        is: "true"
teardown:
  - name: cleanup
    path: /teardown
    method: DELETE
    want-status: 204
`
		plans, err := plan.ParsePlanYAML(strings.NewReader(yamlDoc), "rate-plan", srv.URL, 10)
		if err != nil {
			t.Fatalf("ParsePlanYAML: %v", err)
		}
		suite, err := plan.NewSuite(plans)
		if err != nil {
			t.Fatalf("NewSuite: %v", err)
		}

		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/work"
		cfg.Plan = suite
		cfg.RogueRate = 0
		cfg.Rate = 40
		cfg.RateMaxWorkers = 4
		cfg.Until = 250 * time.Millisecond

		sw, err := New(t.Context(), cfg, Options{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := sw.Run(t.Context()); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if setupHits.Load() != 1 || teardownHits.Load() != 1 {
			t.Errorf("setupHits=%d teardownHits=%d, want 1 and 1", setupHits.Load(), teardownHits.Load())
		}
		if workHits.Load() < 5 {
			t.Errorf("workHits = %d, want >= 5", workHits.Load())
		}
		if got, _ := seenToken.Load().(string); got != "rate-setup-tok" {
			t.Errorf("X-Setup-Tok = %q, want rate-setup-tok", got)
		}
		if sw.Metrics().FailedVisits.Load() != 0 {
			t.Errorf("FailedVisits = %d, want 0", sw.Metrics().FailedVisits.Load())
		}
	})
}

func TestRateMode_FeederExhaustionAndPlanPassedContract(t *testing.T) {
	t.Run("exhausted unique feeder counts dropped arrivals and never marks PlanPassed", func(t *testing.T) {
		var (
			mu     sync.Mutex
			emails []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			emails = append(emails, r.URL.Query().Get("email"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		}))
		defer srv.Close()

		dir := t.TempDir()
		csvPath := filepath.Join(dir, "users.csv")
		if err := os.WriteFile(csvPath, []byte("email\na@example.test\nb@example.test\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		planPath := filepath.Join(dir, "unique.yaml")
		planYAML := `
name: unique-rate
feeders:
  - name: users
    file: users.csv
    mode: unique
plan:
  - name: register
    path: /register?email={{feed.users.email}}
    want-status: 200
`
		if err := os.WriteFile(planPath, []byte(planYAML), 0o600); err != nil {
			t.Fatal(err)
		}

		sink := &sliceLifeSink{}
		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/"
		cfg.PlanFile = planPath
		cfg.RogueRate = 0
		cfg.Rate = 500
		cfg.RateMaxWorkers = 4
		cfg.MaxPages = 10
		cfg.Until = 5 * time.Second

		sw, err := New(t.Context(), cfg, Options{
			LifeSink: sink,
			Pool:     &discovery.URLPool{Origin: srv.URL, URLs: []string{srv.URL + "/"}},
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := sw.Run(t.Context()); err != nil {
			t.Fatalf("Run: %v", err)
		}

		m := sw.Metrics()
		sched := m.RateScheduled.Load()
		comp := m.RateCompleted.Load()
		dropped := m.RateDropped.Load()

		if sched != 10 {
			t.Errorf("RateScheduled = %d, want 10", sched)
		}
		if comp != 2 {
			t.Errorf("RateCompleted = %d, want 2 (only jobs that executed requests)", comp)
		}
		if dropped != 8 {
			t.Errorf("RateDropped = %d, want 8 (exhausted feeder arrivals must count as dropped)", dropped)
		}
		if comp+dropped != sched {
			t.Errorf("conservation violated: completed(%d) + dropped(%d) != scheduled(%d)", comp, dropped, sched)
		}
		if got := m.TotalVisits.Load(); got != 2 {
			t.Errorf("TotalVisits = %d, want 2", got)
		}
		if got := m.FailedVisits.Load(); got != 0 {
			t.Errorf("FailedVisits = %d, want 0", got)
		}
		if got := m.PlanLemmingsFailed.Load(); got != 0 {
			t.Errorf("PlanLemmingsFailed = %d, want 0 (ExitFeederExhausted is not a failure)", got)
		}

		mu.Lock()
		gotEmails := slices.Clone(emails)
		mu.Unlock()
		slices.Sort(gotEmails)
		if !slices.Equal(gotEmails, []string{"a@example.test", "b@example.test"}) {
			t.Errorf("emails = %v, want [a@example.test b@example.test]", gotEmails)
		}

		for _, ll := range sink.snapshot() {
			if ll.TotalVisits == 0 && ll.PlanPassed {
				t.Errorf("zero-visit worker #%d (exit=%q) must never have PlanPassed=true", ll.Identity.Number, ll.ExitReason)
			}
			if ll.ExitReason == ExitFeederExhausted && ll.PlanPassed {
				t.Errorf("exhausted worker #%d (visits=%d) must have PlanPassed=false", ll.Identity.Number, ll.TotalVisits)
			}
		}
	})

	t.Run("zero-visit exhausted worker records RateDropped and PlanPassed=false", func(t *testing.T) {
		var hits atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		dir := t.TempDir()
		csvPath := filepath.Join(dir, "one.csv")
		if err := os.WriteFile(csvPath, []byte("email\nonly@example.test\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		planPath := filepath.Join(dir, "one.yaml")
		planYAML := `
name: pre-exhausted-rate
feeders:
  - name: users
    file: one.csv
    mode: unique
plan:
  - name: register
    path: /register?email={{feed.users.email}}
    want-status: 200
`
		if err := os.WriteFile(planPath, []byte(planYAML), 0o600); err != nil {
			t.Fatal(err)
		}

		suite, err := plan.LoadSuite(planPath, srv.URL+"/", 10)
		if err != nil {
			t.Fatalf("LoadSuite: %v", err)
		}
		// Exhaust the single unique row before starting the rate worker so every
		// arrival fails bindFeeders with plan.ErrFeederExhausted.
		if _, err := suite.Plans[0].LoadedFeeders["users"].Next(1, nil); err != nil {
			t.Fatalf("pre-exhaust Next: %v", err)
		}

		sink := &sliceLifeSink{}
		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/"
		cfg.Plan = suite
		cfg.RogueRate = 0
		cfg.Rate = 500
		cfg.RateMaxWorkers = 1
		cfg.MaxPages = 3
		cfg.Until = 5 * time.Second

		sw, err := New(t.Context(), cfg, Options{
			LifeSink: sink,
			Pool:     &discovery.URLPool{Origin: srv.URL, URLs: []string{srv.URL + "/"}},
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := sw.Run(t.Context()); err != nil {
			t.Fatalf("Run: %v", err)
		}

		m := sw.Metrics()
		if hits.Load() != 0 {
			t.Errorf("server hits = %d, want 0", hits.Load())
		}
		if m.RateScheduled.Load() != 3 || m.RateCompleted.Load() != 0 || m.RateDropped.Load() != 3 {
			t.Errorf("rate counters: sched=%d comp=%d dropped=%d, want 3/0/3",
				m.RateScheduled.Load(), m.RateCompleted.Load(), m.RateDropped.Load())
		}
		if m.PlanLemmingsPassed.Load() != 0 || m.PlanLemmingsFailed.Load() != 0 {
			t.Errorf("PlanLemmingsPassed=%d PlanLemmingsFailed=%d, want 0 and 0",
				m.PlanLemmingsPassed.Load(), m.PlanLemmingsFailed.Load())
		}
		logs := sink.snapshot()
		if len(logs) != 1 {
			t.Fatalf("expected 1 LifeLog, got %d", len(logs))
		}
		ll := logs[0]
		if ll.TotalVisits != 0 || ll.ExitReason != ExitFeederExhausted || ll.PlanPassed {
			t.Errorf("zero-visit exhausted LifeLog: visits=%d exit=%q passed=%v, want 0/%q/false",
				ll.TotalVisits, ll.ExitReason, ll.PlanPassed, ExitFeederExhausted)
		}
	})

	t.Run("all-skipped plan job counts as dropped and never marks PlanPassed", func(t *testing.T) {
		var hits atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		yamlDoc := `
name: skipped-only
plan:
  - name: never-runs
    path: /never
    if: "lemming_num == 0"
`
		plans, err := plan.ParsePlanYAML(strings.NewReader(yamlDoc), "skipped-only", srv.URL, 10)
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
		cfg.Plan = suite
		cfg.RogueRate = 0
		cfg.Rate = 500
		cfg.RateMaxWorkers = 2
		cfg.MaxPages = 4
		cfg.Until = 5 * time.Second

		sw, err := New(t.Context(), cfg, Options{
			LifeSink: sink,
			Pool:     &discovery.URLPool{Origin: srv.URL, URLs: []string{srv.URL + "/"}},
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := sw.Run(t.Context()); err != nil {
			t.Fatalf("Run: %v", err)
		}

		m := sw.Metrics()
		if hits.Load() != 0 {
			t.Errorf("server hits = %d, want 0", hits.Load())
		}
		if m.RateScheduled.Load() != 4 || m.RateCompleted.Load() != 0 || m.RateDropped.Load() != 4 {
			t.Errorf("rate counters: sched=%d comp=%d dropped=%d, want 4/0/4",
				m.RateScheduled.Load(), m.RateCompleted.Load(), m.RateDropped.Load())
		}
		if m.PlanLemmingsPassed.Load() != 0 {
			t.Errorf("PlanLemmingsPassed = %d, want 0", m.PlanLemmingsPassed.Load())
		}
		for _, ll := range sink.snapshot() {
			if ll.PlanPassed {
				t.Errorf("worker #%d with 0 visits must not have PlanPassed=true", ll.Identity.Number)
			}
		}
	})
}

func TestRateMode_MultiPlanPerLemmingFeederIsolation(t *testing.T) {
	var (
		mu    sync.Mutex
		seenA []string
		seenB []string
		seenC int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		switch r.URL.Path {
		case "/plan-a":
			seenA = append(seenA, r.URL.Query().Get("user"))
		case "/plan-b":
			seenB = append(seenB, r.URL.Query().Get("user"))
		case "/plan-c":
			seenC++
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "users_a.csv"), []byte("email\nalpha1@a.test\nalpha2@a.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "users_b.csv"), []byte("email\nbeta1@b.test\nbeta2@b.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Multi-plan YAML suite: plan-a and plan-b both define a per-lemming
	// feeder named "users" pointing at different CSV files; plan-c has no feeders.
	suitePath := filepath.Join(dir, "multi.yaml")
	suiteYAML := `
plans:
  - name: plan-a
    weight: 1
    feeders:
      - name: users
        file: users_a.csv
        mode: per-lemming
    plan:
      - name: hit-a
        path: /plan-a?user={{feed.users.email}}
        want-status: 200
  - name: plan-b
    weight: 1
    feeders:
      - name: users
        file: users_b.csv
        mode: per-lemming
    plan:
      - name: hit-b
        path: /plan-b?user={{feed.users.email}}
        want-status: 200
  - name: plan-c
    weight: 1
    plan:
      - name: hit-c
        path: /plan-c?n={{lemming_num}}
        want-status: 200
`
	if err := os.WriteFile(suitePath, []byte(suiteYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.Hit = srv.URL + "/"
	cfg.PlanFile = suitePath
	cfg.RogueRate = 0
	cfg.Rate = 500
	cfg.RateMaxWorkers = 1 // single worker switches across plan-a -> plan-b -> plan-c repeatedly
	cfg.MaxPages = 9       // exact 3 jobs per plan
	cfg.Until = 5 * time.Second

	sw, err := New(t.Context(), cfg, Options{
		Pool: &discovery.URLPool{Origin: srv.URL, URLs: []string{srv.URL + "/"}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := sw.Run(t.Context()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	m := sw.Metrics()
	if m.RateScheduled.Load() != 9 || m.RateCompleted.Load() != 9 || m.RateDropped.Load() != 0 {
		t.Errorf("rate counters: sched=%d comp=%d dropped=%d, want 9/9/0",
			m.RateScheduled.Load(), m.RateCompleted.Load(), m.RateDropped.Load())
	}
	if m.FailedVisits.Load() != 0 || m.PlanLemmingsPassed.Load() != 1 {
		t.Errorf("FailedVisits=%d PlanLemmingsPassed=%d, want 0 and 1",
			m.FailedVisits.Load(), m.PlanLemmingsPassed.Load())
	}

	mu.Lock()
	gotA := slices.Clone(seenA)
	gotB := slices.Clone(seenB)
	gotC := seenC
	mu.Unlock()

	if len(gotA) != 3 || len(gotB) != 3 || gotC != 3 {
		t.Fatalf("plan hit counts: A=%d B=%d C=%d, want 3/3/3", len(gotA), len(gotB), gotC)
	}
	for i, email := range gotA {
		if email != "alpha1@a.test" {
			t.Errorf("plan-a hit[%d] got user=%q, want alpha1@a.test (cross-plan feeder contamination)", i, email)
		}
	}
	for i, email := range gotB {
		if email != "beta1@b.test" {
			t.Errorf("plan-b hit[%d] got user=%q, want beta1@b.test (cross-plan feeder contamination)", i, email)
		}
	}
}
