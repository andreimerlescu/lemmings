package capacity_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/capacity"
)

func TestDefaultOptions(t *testing.T) {
	t.Parallel()

	opts := capacity.DefaultOptions()
	if opts.Start != capacity.DefaultStart {
		t.Errorf("Start = %d, want %d", opts.Start, capacity.DefaultStart)
	}
	if opts.Max != capacity.DefaultMax {
		t.Errorf("Max = %d, want %d", opts.Max, capacity.DefaultMax)
	}
	if opts.Precision != capacity.DefaultPrecision {
		t.Errorf("Precision = %d, want %d", opts.Precision, capacity.DefaultPrecision)
	}
	if opts.LevelDuration != capacity.DefaultLevelDuration {
		t.Errorf("LevelDuration = %s, want %s", opts.LevelDuration, capacity.DefaultLevelDuration)
	}
	if opts.Cooldown != capacity.DefaultCooldown {
		t.Errorf("Cooldown = %s, want %s", opts.Cooldown, capacity.DefaultCooldown)
	}
	if !opts.Confirm {
		t.Error("Confirm = false, want true")
	}
	if opts.TargetP95 != capacity.DefaultTargetP95 {
		t.Errorf("TargetP95 = %s, want %s", opts.TargetP95, capacity.DefaultTargetP95)
	}
	if opts.MaxFailureRate != capacity.DefaultMaxFailureRate {
		t.Errorf("MaxFailureRate = %v, want %v", opts.MaxFailureRate, capacity.DefaultMaxFailureRate)
	}
	if err := opts.Validate(); err != nil {
		t.Fatalf("DefaultOptions().Validate() unexpected error: %v", err)
	}
}

func TestOptions_Validate(t *testing.T) {
	t.Parallel()

	t.Run("nil receiver rejected", func(t *testing.T) {
		var o *capacity.Options
		if err := o.Validate(); err == nil {
			t.Fatal("nil Options.Validate() = nil, want error")
		}
	})

	t.Run("zero values filled and explicit zero gates preserved", func(t *testing.T) {
		var o capacity.Options
		if err := o.Validate(); err != nil {
			t.Fatalf("Options{}.Validate() error = %v", err)
		}
		if o.Start != capacity.DefaultStart {
			t.Errorf("Start = %d, want %d", o.Start, capacity.DefaultStart)
		}
		if o.Max != capacity.DefaultMax {
			t.Errorf("Max = %d, want %d", o.Max, capacity.DefaultMax)
		}
		if o.Precision != capacity.DefaultPrecision {
			t.Errorf("Precision = %d, want %d", o.Precision, capacity.DefaultPrecision)
		}
		if o.LevelDuration != capacity.DefaultLevelDuration {
			t.Errorf("LevelDuration = %s, want %s", o.LevelDuration, capacity.DefaultLevelDuration)
		}
		if o.Cooldown != 0 {
			t.Errorf("Cooldown = %s, want 0", o.Cooldown)
		}
		if o.TargetP95 != 0 {
			t.Errorf("TargetP95 = %s, want 0", o.TargetP95)
		}
		if o.MaxFailureRate != 0 {
			t.Errorf("MaxFailureRate = %v, want 0", o.MaxFailureRate)
		}
		if o.Confirm {
			t.Error("Confirm = true, want false")
		}
	})

	invalid := []struct {
		name string
		opts capacity.Options
	}{
		{name: "negative start", opts: capacity.Options{Start: -1, Max: 10}},
		{name: "max below start", opts: capacity.Options{Start: 20, Max: 10}},
		{name: "max exceeds cap", opts: capacity.Options{Start: 1, Max: 100001}},
		{name: "negative precision", opts: capacity.Options{Start: 1, Max: 10, Precision: -1}},
		{name: "negative level duration", opts: capacity.Options{Start: 1, Max: 10, LevelDuration: -time.Second}},
		{name: "negative cooldown", opts: capacity.Options{Start: 1, Max: 10, Cooldown: -time.Millisecond}},
		{name: "negative target p95", opts: capacity.Options{Start: 1, Max: 10, TargetP95: -time.Millisecond}},
		{name: "negative failure rate", opts: capacity.Options{Start: 1, Max: 10, MaxFailureRate: -0.01}},
		{name: "failure rate above 1", opts: capacity.Options{Start: 1, Max: 10, MaxFailureRate: 1.01}},
		{name: "failure rate NaN", opts: capacity.Options{Start: 1, Max: 10, MaxFailureRate: math.NaN()}},
		{name: "failure rate Inf", opts: capacity.Options{Start: 1, Max: 10, MaxFailureRate: math.Inf(1)}},
		{name: "plan pass gate negative min", opts: capacity.Options{Start: 1, Max: 10, PlanPassGate: true, MinPlanPassRate: -0.1}},
		{name: "plan pass gate above 1", opts: capacity.Options{Start: 1, Max: 10, PlanPassGate: true, MinPlanPassRate: 1.1}},
		{name: "plan pass gate NaN", opts: capacity.Options{Start: 1, Max: 10, PlanPassGate: true, MinPlanPassRate: math.NaN()}},
	}

	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			o := tc.opts
			before := o
			if err := o.Validate(); err == nil {
				t.Fatalf("Validate(%+v) = nil, want error", tc.opts)
			}
			// Verify failed validation does not mutate caller's struct (ignoring NaN equality).
			if !math.IsNaN(before.MaxFailureRate) && !math.IsNaN(before.MinPlanPassRate) && o != before {
				t.Errorf("failed Validate mutated options: got %+v, want %+v", o, before)
			}
		})
	}

	t.Run("valid upper cap", func(t *testing.T) {
		o := capacity.Options{Start: 1, Max: 100000, Precision: 1, LevelDuration: time.Second, PlanPassGate: true, MinPlanPassRate: 1.0}
		if err := o.Validate(); err != nil {
			t.Fatalf("Validate(Max=100000) unexpected error: %v", err)
		}
	})
}

func TestEvaluateSLO(t *testing.T) {
	t.Parallel()

	baseOpts := capacity.Options{
		TargetP95:      2 * time.Second,
		MaxFailureRate: 0.01,
	}

	tests := []struct {
		name         string
		lvl          capacity.LevelResult
		opts         capacity.Options
		wantPass     bool
		wantContains string
	}{
		{
			name:     "passes at exact boundaries",
			lvl:      capacity.LevelResult{Visits: 100, P95: 2 * time.Second, FailureRate: 0.01},
			opts:     baseOpts,
			wantPass: true,
		},
		{
			name:         "zero visits fails",
			lvl:          capacity.LevelResult{Visits: 0, P95: 10 * time.Millisecond, FailureRate: 0},
			opts:         baseOpts,
			wantPass:     false,
			wantContains: "no visits completed",
		},
		{
			name:         "negative visits fails",
			lvl:          capacity.LevelResult{Visits: -5},
			opts:         baseOpts,
			wantPass:     false,
			wantContains: "no visits completed",
		},
		{
			name:         "p95 exceeded fails",
			lvl:          capacity.LevelResult{Visits: 50, P95: 2100 * time.Millisecond, FailureRate: 0},
			opts:         baseOpts,
			wantPass:     false,
			wantContains: "p95",
		},
		{
			name:     "zero target p95 disables latency gate",
			lvl:      capacity.LevelResult{Visits: 50, P95: 10 * time.Second, FailureRate: 0},
			opts:     capacity.Options{TargetP95: 0, MaxFailureRate: 0.01},
			wantPass: true,
		},
		{
			name:         "failure rate exceeded fails",
			lvl:          capacity.LevelResult{Visits: 100, P95: 100 * time.Millisecond, FailureRate: 0.02},
			opts:         baseOpts,
			wantPass:     false,
			wantContains: "failure rate",
		},
		{
			name:         "failure rate NaN fails",
			lvl:          capacity.LevelResult{Visits: 100, P95: 100 * time.Millisecond, FailureRate: math.NaN()},
			opts:         baseOpts,
			wantPass:     false,
			wantContains: "NaN",
		},
		{
			name: "plan pass gate enforced",
			lvl:  capacity.LevelResult{Visits: 100, P95: 100 * time.Millisecond, FailureRate: 0, PlanPassRate: 0.90},
			opts: capacity.Options{
				TargetP95:       2 * time.Second,
				MaxFailureRate:  0.01,
				PlanPassGate:    true,
				MinPlanPassRate: 0.95,
			},
			wantPass:     false,
			wantContains: "plan pass rate",
		},
		{
			name: "plan pass gate NaN fails",
			lvl:  capacity.LevelResult{Visits: 100, P95: 100 * time.Millisecond, FailureRate: 0, PlanPassRate: math.NaN()},
			opts: capacity.Options{
				TargetP95:       2 * time.Second,
				MaxFailureRate:  0.01,
				PlanPassGate:    true,
				MinPlanPassRate: 0.95,
			},
			wantPass:     false,
			wantContains: "NaN",
		},
		{
			name: "plan pass gate disabled ignores low plan pass rate",
			lvl:  capacity.LevelResult{Visits: 100, P95: 100 * time.Millisecond, FailureRate: 0, PlanPassRate: 0.10},
			opts: capacity.Options{
				TargetP95:       2 * time.Second,
				MaxFailureRate:  0.01,
				PlanPassGate:    false,
				MinPlanPassRate: 0.95,
			},
			wantPass: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotPass, gotReason := capacity.EvaluateSLO(tc.lvl, tc.opts)
			if gotPass != tc.wantPass {
				t.Errorf("EvaluateSLO() passed = %v (reason %q), want %v", gotPass, gotReason, tc.wantPass)
			}
			if tc.wantPass && gotReason != "" {
				t.Errorf("EvaluateSLO() passing reason = %q, want empty", gotReason)
			}
			if tc.wantContains != "" && !strings.Contains(gotReason, tc.wantContains) {
				t.Errorf("EvaluateSLO() reason = %q, want substring %q", gotReason, tc.wantContains)
			}
		})
	}
}

// hostModel returns a deterministic probe callback whose host passes SLO up to
// edge (inclusive) and peaks in RPS at peakAt.
func hostModel(edge, peakAt int) func(ctx context.Context, c int, phase string) (capacity.LevelResult, error) {
	return func(_ context.Context, c int, _ string) (capacity.LevelResult, error) {
		rps := math.Max(10, 1000-math.Abs(float64(c-peakAt))*10)
		if c <= edge {
			return capacity.LevelResult{
				Concurrency: c,
				Visits:      int64(c * 100),
				Errors:      0,
				FailureRate: 0.002,
				P50:         50 * time.Millisecond,
				P95:         500 * time.Millisecond,
				P99:         900 * time.Millisecond,
				RPS:         rps,
				Duration:    time.Second,
			}, nil
		}
		return capacity.LevelResult{
			Concurrency: c,
			Visits:      int64(c * 50),
			Errors:      int64(c * 5),
			FailureRate: 0.10,
			P50:         1200 * time.Millisecond,
			P95:         3500 * time.Millisecond,
			P99:         5000 * time.Millisecond,
			RPS:         rps,
			Duration:    time.Second,
		}, nil
	}
}

func TestSearch_ExactSequence(t *testing.T) {
	t.Parallel()

	opts := capacity.Options{
		Start:          1,
		Max:            1024,
		Precision:      1,
		LevelDuration:  time.Second,
		Cooldown:       0,
		Confirm:        true,
		TargetP95:      2 * time.Second,
		MaxFailureRate: 0.01,
	}

	var observed []capacity.LevelResult
	summary, err := capacity.Search(t.Context(), opts, hostModel(72, 32), func(lvl capacity.LevelResult) {
		observed = append(observed, lvl)
	})
	if err != nil {
		t.Fatalf("Search() unexpected error: %v", err)
	}

	wantSeq := []int{1, 2, 4, 8, 16, 32, 64, 128, 96, 80, 72, 76, 74, 73, 72}
	gotSeq := make([]int, len(summary.Levels))
	for i, lvl := range summary.Levels {
		gotSeq[i] = lvl.Concurrency
	}
	if !slices.Equal(gotSeq, wantSeq) {
		t.Fatalf("tried sequence = %v, want %v", gotSeq, wantSeq)
	}
	if len(observed) != len(summary.Levels) {
		t.Fatalf("onLevel count = %d, want %d", len(observed), len(summary.Levels))
	}

	// Verify phase labels across all 15 probes.
	for i := range 8 {
		if summary.Levels[i].Phase != capacity.PhaseDoubling {
			t.Errorf("level[%d].Phase = %q, want %q", i, summary.Levels[i].Phase, capacity.PhaseDoubling)
		}
	}
	for i := 8; i < 14; i++ {
		if summary.Levels[i].Phase != capacity.PhaseNarrowing {
			t.Errorf("level[%d].Phase = %q, want %q", i, summary.Levels[i].Phase, capacity.PhaseNarrowing)
		}
	}
	if summary.Levels[14].Phase != capacity.PhaseConfirm {
		t.Errorf("level[14].Phase = %q, want %q", summary.Levels[14].Phase, capacity.PhaseConfirm)
	}

	if summary.Best.Concurrency != 72 {
		t.Errorf("Best.Concurrency = %d, want 72", summary.Best.Concurrency)
	}
	if summary.Best.Phase != capacity.PhaseConfirm {
		t.Errorf("Best.Phase = %q, want %q", summary.Best.Phase, capacity.PhaseConfirm)
	}
	if summary.RecommendedMax != 72 {
		t.Errorf("RecommendedMax = %d, want 72", summary.RecommendedMax)
	}
	if summary.Peak.Concurrency != 32 {
		t.Errorf("Peak.Concurrency = %d, want 32", summary.Peak.Concurrency)
	}
	if summary.AtMax || summary.FellBack || summary.Interrupted {
		t.Errorf("unexpected flags: AtMax=%v FellBack=%v Interrupted=%v", summary.AtMax, summary.FellBack, summary.Interrupted)
	}
	if !strings.Contains(summary.Verdict, "Your host can handle 72 concurrent lemmings") {
		t.Errorf("Verdict = %q, missing winning capacity headline", summary.Verdict)
	}
	if !strings.Contains(summary.Verdict, "32") {
		t.Errorf("Verdict = %q, expected throughput-knee note mentioning peak at 32", summary.Verdict)
	}
}

func TestSearch_Precision8(t *testing.T) {
	t.Parallel()

	opts := capacity.Options{
		Start:          1,
		Max:            1024,
		Precision:      8,
		LevelDuration:  time.Second,
		Cooldown:       0,
		Confirm:        true,
		TargetP95:      2 * time.Second,
		MaxFailureRate: 0.01,
	}

	summary, err := capacity.Search(t.Context(), opts, hostModel(75, 64), nil)
	if err != nil {
		t.Fatalf("Search() unexpected error: %v", err)
	}

	// Doubling: [1 2 4 8 16 32 64 128] -> lo=64, hi=128
	// Narrowing: 96 (fail, hi=96), 80 (fail, hi=80), 72 (pass, lo=72; hi-lo=8 <= 8 stops)
	// Confirm: 72 (pass)
	wantSeq := []int{1, 2, 4, 8, 16, 32, 64, 128, 96, 80, 72, 72}
	gotSeq := make([]int, len(summary.Levels))
	for i, lvl := range summary.Levels {
		gotSeq[i] = lvl.Concurrency
	}
	if !slices.Equal(gotSeq, wantSeq) {
		t.Fatalf("tried sequence = %v, want %v", gotSeq, wantSeq)
	}
	if summary.Best.Concurrency != 72 {
		t.Errorf("Best.Concurrency = %d, want 72", summary.Best.Concurrency)
	}
	if summary.RecommendedMax != 72 {
		t.Errorf("RecommendedMax = %d, want 72", summary.RecommendedMax)
	}
}

func TestSearch_FlakyConfirmFallback(t *testing.T) {
	t.Parallel()

	t.Run("72 fails confirm falls back to 64", func(t *testing.T) {
		opts := capacity.Options{
			Start:          1,
			Max:            1024,
			Precision:      1,
			LevelDuration:  time.Second,
			Cooldown:       0,
			Confirm:        true,
			TargetP95:      2 * time.Second,
			MaxFailureRate: 0.01,
		}

		base := hostModel(72, 64)
		flaky := func(ctx context.Context, c int, phase string) (capacity.LevelResult, error) {
			if phase == capacity.PhaseConfirm && c == 72 {
				return capacity.LevelResult{
					Concurrency: c,
					Visits:      500,
					Errors:      25,
					FailureRate: 0.05,
					P95:         2600 * time.Millisecond,
					RPS:         400,
				}, nil
			}
			return base(ctx, c, phase)
		}

		summary, err := capacity.Search(t.Context(), opts, flaky, nil)
		if err != nil {
			t.Fatalf("Search() unexpected error: %v", err)
		}
		if !summary.FellBack {
			t.Error("FellBack = false, want true")
		}
		if summary.Unconfirmed != 72 {
			t.Errorf("Unconfirmed = %d, want 72", summary.Unconfirmed)
		}
		if summary.Best.Concurrency < 64 || summary.Best.Concurrency > 71 {
			t.Errorf("Best.Concurrency = %d, want in [64..71]", summary.Best.Concurrency)
		}
		if summary.Best.Concurrency != 64 {
			t.Errorf("Best.Concurrency = %d, want highest prior passed level 64", summary.Best.Concurrency)
		}
		if summary.RecommendedMax != summary.Best.Concurrency {
			t.Errorf("RecommendedMax = %d, want %d", summary.RecommendedMax, summary.Best.Concurrency)
		}
		if !strings.Contains(summary.Verdict, "72") || !strings.Contains(summary.Verdict, "64") {
			t.Errorf("Verdict = %q, want fallback from 72 to 64", summary.Verdict)
		}
	})

	t.Run("picks highest passed level below unconfirmed", func(t *testing.T) {
		opts := capacity.Options{
			Start:          1,
			Max:            1024,
			Precision:      1,
			LevelDuration:  time.Second,
			Cooldown:       0,
			Confirm:        true,
			TargetP95:      2 * time.Second,
			MaxFailureRate: 0.01,
		}

		// Edge=74: narrowing passes 72 and 74; confirm fails 74 -> must pick 72 (not 64).
		base := hostModel(74, 32)
		flaky := func(ctx context.Context, c int, phase string) (capacity.LevelResult, error) {
			if phase == capacity.PhaseConfirm && c == 74 {
				return capacity.LevelResult{
					Concurrency: c,
					Visits:      500,
					FailureRate: 0.05,
					P95:         3 * time.Second,
				}, nil
			}
			return base(ctx, c, phase)
		}

		summary, err := capacity.Search(t.Context(), opts, flaky, nil)
		if err != nil {
			t.Fatalf("Search() unexpected error: %v", err)
		}
		if !summary.FellBack || summary.Unconfirmed != 74 || summary.Best.Concurrency != 72 {
			t.Errorf("got FellBack=%v Unconfirmed=%d Best=%d, want true/74/72",
				summary.FellBack, summary.Unconfirmed, summary.Best.Concurrency)
		}
	})

	t.Run("at-max confirm failure clears AtMax and falls back", func(t *testing.T) {
		opts := capacity.Options{
			Start:          1,
			Max:            100,
			Precision:      1,
			LevelDuration:  time.Second,
			Cooldown:       0,
			Confirm:        true,
			TargetP95:      2 * time.Second,
			MaxFailureRate: 0.01,
		}

		base := hostModel(100, 64)
		flaky := func(ctx context.Context, c int, phase string) (capacity.LevelResult, error) {
			if phase == capacity.PhaseConfirm && c == 100 {
				return capacity.LevelResult{
					Concurrency: c,
					Visits:      500,
					FailureRate: 0.05,
					P95:         3 * time.Second,
				}, nil
			}
			return base(ctx, c, phase)
		}

		summary, err := capacity.Search(t.Context(), opts, flaky, nil)
		if err != nil {
			t.Fatalf("Search() unexpected error: %v", err)
		}
		if summary.AtMax {
			t.Error("AtMax = true after confirm fallback, want false")
		}
		if !summary.FellBack || summary.Unconfirmed != 100 || summary.Best.Concurrency != 64 {
			t.Errorf("got FellBack=%v Unconfirmed=%d Best=%d, want true/100/64",
				summary.FellBack, summary.Unconfirmed, summary.Best.Concurrency)
		}
	})
}

func TestSearch_AtMax(t *testing.T) {
	t.Parallel()

	t.Run("all levels pass up to max without confirm", func(t *testing.T) {
		opts := capacity.Options{
			Start:          1,
			Max:            100,
			Precision:      1,
			LevelDuration:  time.Second,
			Cooldown:       0,
			Confirm:        false,
			TargetP95:      2 * time.Second,
			MaxFailureRate: 0.01,
		}
		summary, err := capacity.Search(t.Context(), opts, hostModel(500, 100), nil)
		if err != nil {
			t.Fatalf("Search() unexpected error: %v", err)
		}
		wantSeq := []int{1, 2, 4, 8, 16, 32, 64, 100}
		gotSeq := make([]int, len(summary.Levels))
		for i, lvl := range summary.Levels {
			gotSeq[i] = lvl.Concurrency
		}
		if !slices.Equal(gotSeq, wantSeq) {
			t.Fatalf("tried sequence = %v, want %v", gotSeq, wantSeq)
		}
		if !summary.AtMax {
			t.Error("AtMax = false, want true")
		}
		if summary.Best.Concurrency != 100 || summary.RecommendedMax != 100 {
			t.Errorf("Best=%d RecommendedMax=%d, want 100", summary.Best.Concurrency, summary.RecommendedMax)
		}
		if !strings.Contains(summary.Verdict, "ceiling") {
			t.Errorf("Verdict = %q, expected ceiling note", summary.Verdict)
		}
	})

	t.Run("all levels pass up to max with confirm", func(t *testing.T) {
		opts := capacity.Options{
			Start:          1,
			Max:            100,
			Precision:      1,
			LevelDuration:  time.Second,
			Cooldown:       0,
			Confirm:        true,
			TargetP95:      2 * time.Second,
			MaxFailureRate: 0.01,
		}
		summary, err := capacity.Search(t.Context(), opts, hostModel(500, 100), nil)
		if err != nil {
			t.Fatalf("Search() unexpected error: %v", err)
		}
		wantSeq := []int{1, 2, 4, 8, 16, 32, 64, 100, 100}
		gotSeq := make([]int, len(summary.Levels))
		for i, lvl := range summary.Levels {
			gotSeq[i] = lvl.Concurrency
		}
		if !slices.Equal(gotSeq, wantSeq) {
			t.Fatalf("tried sequence = %v, want %v", gotSeq, wantSeq)
		}
		if !summary.AtMax || summary.FellBack {
			t.Errorf("AtMax=%v FellBack=%v, want true/false", summary.AtMax, summary.FellBack)
		}
		if summary.Best.Concurrency != 100 || summary.Best.Phase != capacity.PhaseConfirm {
			t.Errorf("Best = %+v, want concurrency 100 in confirm phase", summary.Best)
		}
	})
}

func TestSearch_StartFails(t *testing.T) {
	t.Parallel()

	t.Run("start=1 fails", func(t *testing.T) {
		opts := capacity.Options{
			Start:          1,
			Max:            64,
			Precision:      1,
			LevelDuration:  time.Second,
			Cooldown:       0,
			Confirm:        true,
			TargetP95:      2 * time.Second,
			MaxFailureRate: 0.01,
		}
		summary, err := capacity.Search(t.Context(), opts, hostModel(0, 1), nil)
		if err != nil {
			t.Fatalf("Search() unexpected error: %v", err)
		}
		if len(summary.Levels) != 1 || summary.Levels[0].Concurrency != 1 {
			t.Fatalf("Levels = %+v, want single probe at concurrency 1", summary.Levels)
		}
		if summary.Best.Concurrency != 0 || summary.RecommendedMax != 0 {
			t.Errorf("Best=%d RecommendedMax=%d, want 0", summary.Best.Concurrency, summary.RecommendedMax)
		}
		wantPrefix := "Even 1 concurrent lemming(s) missed the SLO target (p95 <= 2s, errors <= 1.00%)."
		if summary.Verdict != wantPrefix {
			t.Errorf("Verdict = %q, want %q", summary.Verdict, wantPrefix)
		}
	})

	t.Run("start>1 fails without probing below start", func(t *testing.T) {
		opts := capacity.Options{
			Start:          10,
			Max:            100,
			Precision:      1,
			LevelDuration:  time.Second,
			Cooldown:       0,
			Confirm:        true,
			TargetP95:      2 * time.Second,
			MaxFailureRate: 0.01,
		}
		summary, err := capacity.Search(t.Context(), opts, hostModel(5, 5), nil)
		if err != nil {
			t.Fatalf("Search() unexpected error: %v", err)
		}
		if len(summary.Levels) != 1 || summary.Levels[0].Concurrency != 10 {
			t.Fatalf("Levels = %+v, want only concurrency 10 probed", summary.Levels)
		}
		if summary.Best.Concurrency != 0 || summary.RecommendedMax != 0 {
			t.Errorf("Best=%d RecommendedMax=%d, want 0", summary.Best.Concurrency, summary.RecommendedMax)
		}
		if !strings.HasPrefix(summary.Verdict, "Even 10 concurrent lemming(s) missed the SLO target") {
			t.Errorf("Verdict = %q, want Start=10 failure message", summary.Verdict)
		}
	})
}

func TestSearch_PlanPassGate(t *testing.T) {
	t.Parallel()

	opts := capacity.Options{
		Start:           1,
		Max:             16,
		Precision:       1,
		LevelDuration:   time.Second,
		Cooldown:        0,
		Confirm:         false,
		TargetP95:       2 * time.Second,
		MaxFailureRate:  0.05,
		PlanPassGate:    true,
		MinPlanPassRate: 0.95,
	}

	// Latency and HTTP error rate stay healthy at all levels, but plan pass rate
	// drops below 0.95 above concurrency 5.
	run := func(_ context.Context, c int, _ string) (capacity.LevelResult, error) {
		planPass := 0.98
		if c > 5 {
			planPass = 0.80
		}
		return capacity.LevelResult{
			Concurrency:  c,
			Visits:       int64(c * 50),
			Errors:       0,
			FailureRate:  0,
			PlanPassRate: planPass,
			P95:          100 * time.Millisecond,
			RPS:          float64(c * 25),
		}, nil
	}

	summary, err := capacity.Search(t.Context(), opts, run, nil)
	if err != nil {
		t.Fatalf("Search() unexpected error: %v", err)
	}
	if summary.Best.Concurrency != 5 {
		t.Errorf("Best.Concurrency = %d, want 5", summary.Best.Concurrency)
	}
	sawPlanReason := false
	for _, lvl := range summary.Levels {
		if !lvl.Passed && strings.Contains(lvl.Reason, "plan pass rate") {
			sawPlanReason = true
		}
	}
	if !sawPlanReason {
		t.Errorf("expected at least one failed level with plan pass rate reason; levels=%+v", summary.Levels)
	}
}

func TestSearch_CooldownAndCancellation(t *testing.T) {
	t.Parallel()

	t.Run("cancel during cooldown aborts immediately", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			opts := capacity.Options{
				Start:          1,
				Max:            64,
				Precision:      1,
				LevelDuration:  time.Second,
				Cooldown:       30 * time.Second,
				Confirm:        true,
				TargetP95:      2 * time.Second,
				MaxFailureRate: 0.01,
			}

			level1Done := make(chan struct{})
			type outcome struct {
				summary capacity.Summary
				err     error
			}
			done := make(chan outcome, 1)

			go func() {
				s, err := capacity.Search(ctx, opts, hostModel(64, 32), func(lvl capacity.LevelResult) {
					if lvl.Concurrency == 1 {
						close(level1Done)
					}
				})
				done <- outcome{summary: s, err: err}
			}()

			<-level1Done
			// Wait until Search is durably blocked inside waitCooldown's select.
			synctest.Wait()

			// Search must still be waiting during the 30s cooldown.
			select {
			case out := <-done:
				t.Fatalf("Search returned early during cooldown: %+v", out)
			default:
			}

			// Cancel after 5s of fake time (well before the 30s cooldown expires).
			synctest.Sleep(5 * time.Second)
			cancel()

			out := <-done
			if out.err != nil {
				t.Fatalf("Search() error = %v, want nil on cancellation", out.err)
			}
			if !out.summary.Interrupted {
				t.Error("Interrupted = false, want true")
			}
			if len(out.summary.Levels) != 1 || out.summary.Best.Concurrency != 1 || out.summary.RecommendedMax != 1 {
				t.Errorf("unexpected summary after cooldown cancel: levels=%d best=%d rec=%d",
					len(out.summary.Levels), out.summary.Best.Concurrency, out.summary.RecommendedMax)
			}
			if !strings.Contains(out.summary.Verdict, "interrupted") {
				t.Errorf("Verdict = %q, want interrupted note", out.summary.Verdict)
			}
		})
	})

	t.Run("cooldown elapses between consecutive levels only", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			opts := capacity.Options{
				Start:          1,
				Max:            4,
				Precision:      1,
				LevelDuration:  time.Second,
				Cooldown:       2 * time.Second,
				Confirm:        false,
				TargetP95:      2 * time.Second,
				MaxFailureRate: 0.01,
			}

			start := time.Now()
			var timestamps []time.Duration
			run := func(_ context.Context, c int, _ string) (capacity.LevelResult, error) {
				timestamps = append(timestamps, time.Since(start))
				return capacity.LevelResult{
					Concurrency: c,
					Visits:      100,
					P95:         100 * time.Millisecond,
					RPS:         float64(c * 10),
				}, nil
			}

			summary, err := capacity.Search(t.Context(), opts, run, nil)
			if err != nil {
				t.Fatalf("Search() unexpected error: %v", err)
			}
			total := time.Since(start)

			// 3 levels (1, 2, 4) -> 2 cooldowns (2s each), 0s before first, 0s after last.
			wantTimes := []time.Duration{0, 2 * time.Second, 4 * time.Second}
			if !slices.Equal(timestamps, wantTimes) {
				t.Errorf("probe start times = %v, want %v", timestamps, wantTimes)
			}
			if total != 4*time.Second {
				t.Errorf("total elapsed = %s, want 4s (no trailing cooldown)", total)
			}
			if !summary.AtMax || summary.Best.Concurrency != 4 {
				t.Errorf("summary AtMax=%v Best=%d, want true/4", summary.AtMax, summary.Best.Concurrency)
			}
		})
	})

	t.Run("cancel inside run preserves completed levels", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		opts := capacity.Options{
			Start:          1,
			Max:            64,
			Precision:      1,
			LevelDuration:  time.Second,
			Cooldown:       0,
			Confirm:        true,
			TargetP95:      2 * time.Second,
			MaxFailureRate: 0.01,
		}

		run := func(rctx context.Context, c int, _ string) (capacity.LevelResult, error) {
			if c == 4 {
				cancel()
				return capacity.LevelResult{}, rctx.Err()
			}
			return capacity.LevelResult{
				Concurrency: c,
				Visits:      100,
				P95:         100 * time.Millisecond,
				RPS:         float64(c * 20),
			}, nil
		}

		summary, err := capacity.Search(ctx, opts, run, nil)
		if err != nil {
			t.Fatalf("Search() error = %v, want nil on cancellation", err)
		}
		if !summary.Interrupted {
			t.Error("Interrupted = false, want true")
		}
		if len(summary.Levels) != 2 {
			t.Fatalf("len(Levels) = %d, want 2 (levels 1 and 2)", len(summary.Levels))
		}
		if summary.Best.Concurrency != 2 || summary.RecommendedMax != 2 {
			t.Errorf("Best=%d RecommendedMax=%d, want 2", summary.Best.Concurrency, summary.RecommendedMax)
		}
	})

	t.Run("cancel before confirm sets Interrupted without running confirm", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		opts := capacity.Options{
			Start:          1,
			Max:            4,
			Precision:      1,
			LevelDuration:  time.Second,
			Cooldown:       0,
			Confirm:        true,
			TargetP95:      2 * time.Second,
			MaxFailureRate: 0.01,
		}

		confirmRan := false
		run := func(rctx context.Context, c int, phase string) (capacity.LevelResult, error) {
			if phase == capacity.PhaseConfirm {
				confirmRan = true
			}
			return hostModel(4, 2)(rctx, c, phase)
		}

		summary, err := capacity.Search(ctx, opts, run, func(lvl capacity.LevelResult) {
			if lvl.Concurrency == 4 && lvl.Phase == capacity.PhaseDoubling {
				cancel()
			}
		})
		if err != nil {
			t.Fatalf("Search() error = %v, want nil", err)
		}
		if confirmRan {
			t.Error("confirm phase ran after cancellation")
		}
		if !summary.Interrupted || summary.Best.Concurrency != 4 {
			t.Errorf("got Interrupted=%v Best=%d, want true/4", summary.Interrupted, summary.Best.Concurrency)
		}
	})

	t.Run("pre-cancelled context does not invoke run", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		called := false
		opts := capacity.Options{Start: 1, Max: 8, LevelDuration: time.Second}
		summary, err := capacity.Search(ctx, opts, func(context.Context, int, string) (capacity.LevelResult, error) {
			called = true
			return capacity.LevelResult{}, nil
		}, nil)
		if err != nil {
			t.Fatalf("Search() error = %v, want nil", err)
		}
		if called {
			t.Error("run was invoked on pre-cancelled context")
		}
		if !summary.Interrupted || summary.Best.Concurrency != 0 || len(summary.Levels) != 0 {
			t.Errorf("unexpected summary: %+v", summary)
		}
	})
}

func TestSearch_ErrorPropagation(t *testing.T) {
	t.Parallel()

	t.Run("invalid options", func(t *testing.T) {
		_, err := capacity.Search(t.Context(), capacity.Options{Start: 10, Max: 5}, hostModel(10, 5), nil)
		if err == nil {
			t.Fatal("Search(invalid opts) = nil, want error")
		}
	})

	t.Run("nil run function", func(t *testing.T) {
		_, err := capacity.Search(t.Context(), capacity.DefaultOptions(), nil, nil)
		if err == nil {
			t.Fatal("Search(nil run) = nil, want error")
		}
	})

	t.Run("nil context", func(t *testing.T) {
		var nilCtx context.Context
		_, err := capacity.Search(nilCtx, capacity.DefaultOptions(), hostModel(10, 5), nil)
		if err == nil {
			t.Fatal("Search(nil ctx) = nil, want error")
		}
	})

	t.Run("non-context fatal error from run", func(t *testing.T) {
		sentinel := errors.New("dial tcp 127.0.0.1:9999: connection refused")
		opts := capacity.Options{
			Start:          1,
			Max:            16,
			Precision:      1,
			LevelDuration:  time.Second,
			Cooldown:       0,
			Confirm:        false,
			TargetP95:      2 * time.Second,
			MaxFailureRate: 0.01,
		}
		run := func(_ context.Context, c int, _ string) (capacity.LevelResult, error) {
			if c == 2 {
				return capacity.LevelResult{}, sentinel
			}
			return capacity.LevelResult{
				Concurrency: c,
				Visits:      100,
				P95:         50 * time.Millisecond,
				RPS:         100,
			}, nil
		}

		summary, err := capacity.Search(t.Context(), opts, run, nil)
		if !errors.Is(err, sentinel) {
			t.Fatalf("Search() error = %v, want wrapped %v", err, sentinel)
		}
		if summary.Interrupted {
			t.Error("Interrupted = true, want false on non-context fatal error")
		}
		if len(summary.Levels) != 1 || summary.Best.Concurrency != 1 {
			t.Errorf("partial summary = %+v, want 1 completed level with Best=1", summary)
		}
	})
}

func TestSummary_JSONContract(t *testing.T) {
	t.Parallel()

	in := capacity.Summary{
		Options: capacity.Options{
			Start:           1,
			Max:             64,
			Precision:       1,
			LevelDuration:   10 * time.Second,
			Cooldown:        time.Second,
			Confirm:         true,
			TargetP95:       2 * time.Second,
			MaxFailureRate:  0.01,
			PlanPassGate:    true,
			MinPlanPassRate: 0.95,
		},
		Best: capacity.LevelResult{
			Concurrency:  32,
			Visits:       1000,
			Errors:       2,
			FailureRate:  0.002,
			PlanPassRate: 0.99,
			P50:          50 * time.Millisecond,
			P95:          200 * time.Millisecond,
			P99:          400 * time.Millisecond,
			RPS:          250.5,
			Passed:       true,
			Phase:        capacity.PhaseConfirm,
			Reason:       "",
			Duration:     10 * time.Second,
			BackendSkew:  0.12,
		},
		Peak: capacity.LevelResult{
			Concurrency: 16,
			Visits:      900,
			RPS:         300,
			Passed:      true,
			Phase:       capacity.PhaseDoubling,
		},
		Levels: []capacity.LevelResult{
			{Concurrency: 1, Visits: 100, Passed: true, Phase: capacity.PhaseDoubling, Reason: "sample"},
		},
		AtMax:          false,
		FellBack:       true,
		Unconfirmed:    48,
		Interrupted:    true,
		RecommendedMax: 32,
		Verdict:        "test verdict",
	}

	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("json.Marshal(Summary) error = %v", err)
	}

	// Verify required JSON keys are present verbatim.
	for _, key := range []string{
		`"start"`, `"max"`, `"precision"`, `"level_duration_ns"`, `"cooldown_ns"`,
		`"confirm"`, `"target_p95_ns"`, `"max_failure_rate"`, `"plan_pass_gate"`, `"min_plan_pass_rate"`,
		`"concurrency"`, `"visits"`, `"errors"`, `"failure_rate"`, `"plan_pass_rate"`,
		`"p50_ns"`, `"p95_ns"`, `"p99_ns"`, `"rps"`, `"passed"`, `"phase"`, `"reason"`,
		`"duration_ns"`, `"backend_skew"`,
		`"options"`, `"best"`, `"peak"`, `"levels"`, `"at_max"`, `"fell_back"`,
		`"unconfirmed"`, `"interrupted"`, `"recommended_max"`, `"verdict"`,
	} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("marshaled Summary missing JSON key %s:\n%s", key, raw)
		}
	}

	var out capacity.Summary
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("json.Unmarshal(Summary) error = %v", err)
	}
	if out.Options != in.Options || out.Best != in.Best || out.Peak != in.Peak ||
		out.AtMax != in.AtMax || out.FellBack != in.FellBack || out.Unconfirmed != in.Unconfirmed ||
		out.Interrupted != in.Interrupted || out.RecommendedMax != in.RecommendedMax ||
		out.Verdict != in.Verdict || !slices.Equal(out.Levels, in.Levels) {
		t.Errorf("JSON round-trip mismatch:\ngot:  %+v\nwant: %+v", out, in)
	}
}
