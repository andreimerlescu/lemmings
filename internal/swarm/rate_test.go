package swarm

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

	// 80/s over 500ms = 40 expected arrivals.
	if sched != 40 {
		t.Errorf("RateScheduled = %d, want 40", sched)
	}
	if comp+dropped != sched {
		t.Errorf("conservation violated: completed(%d) + dropped(%d) != scheduled(%d)", comp, dropped, sched)
	}
	if comp < 36 || dropped > 4 {
		t.Errorf("unexpected rate completion: completed=%d dropped=%d (want ~40 completed)", comp, dropped)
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
	if achievedRPS < 50 || achievedRPS > 110 {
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
	// Integral of 40 -> 240 over 0.5s = 140 * 0.5 = 70 arrivals.
	if got := m.RateScheduled.Load(); got != 70 {
		t.Errorf("RateScheduled = %d, want 70", got)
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

	if sched < 300 {
		t.Errorf("RateScheduled = %d, want >= 300 for 1000/s over 400ms", sched)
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
