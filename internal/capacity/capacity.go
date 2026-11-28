// Package capacity implements a protocol-agnostic host capacity search engine
// using exponential doubling, binary-search narrowing, confirmation re-runs,
// and throughput-knee tracking.
package capacity

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	// PhaseDoubling is the initial exponential ramp-up phase (Start, 2*Start, ...).
	PhaseDoubling = "doubling"
	// PhaseNarrowing is the binary-search phase between the highest passing
	// concurrency and the lowest failing concurrency.
	PhaseNarrowing = "narrowing"
	// PhaseConfirm is the confirmation re-run phase for the winning concurrency.
	PhaseConfirm = "confirm"

	// DefaultStart is the default starting concurrency level.
	DefaultStart = 1
	// DefaultMax is the default maximum concurrency ceiling.
	DefaultMax = 1024
	// DefaultPrecision is the default binary-search stopping precision.
	DefaultPrecision = 1
	// DefaultLevelDuration is the default probe duration per concurrency level.
	DefaultLevelDuration = 20 * time.Second
	// DefaultCooldown is the default pause between consecutive probe levels.
	DefaultCooldown = 2 * time.Second
	// DefaultTargetP95 is the default p95 latency SLO threshold.
	DefaultTargetP95 = 2 * time.Second
	// DefaultMaxFailureRate is the default maximum permitted failure rate (1%).
	DefaultMaxFailureRate = 0.01
)

const maxConcurrencyLimit = 100000

// Options configures a capacity search run.
//
// Use DefaultOptions to start from production defaults (including Confirm
// enabled). Validate fills zero values for Start, Max, Precision, and
// LevelDuration, while preserving zero values for Cooldown (no pause),
// TargetP95 (no latency gate), MaxFailureRate (0% errors allowed), and
// Confirm (false unless explicitly enabled).
type Options struct {
	Start           int           `json:"start"`
	Max             int           `json:"max"`
	Precision       int           `json:"precision"`
	LevelDuration   time.Duration `json:"level_duration_ns"`
	Cooldown        time.Duration `json:"cooldown_ns"`
	Confirm         bool          `json:"confirm"`
	TargetP95       time.Duration `json:"target_p95_ns"`
	MaxFailureRate  float64       `json:"max_failure_rate"`
	PlanPassGate    bool          `json:"plan_pass_gate,omitempty"`
	MinPlanPassRate float64       `json:"min_plan_pass_rate,omitempty"`
}

// LevelResult records the observed metrics and SLO verdict of a single
// concurrency probe level. All fields are scalar values safe to copy.
type LevelResult struct {
	Concurrency  int           `json:"concurrency"`
	Visits       int64         `json:"visits"`
	Errors       int64         `json:"errors"`
	FailureRate  float64       `json:"failure_rate"`
	PlanPassRate float64       `json:"plan_pass_rate,omitempty"`
	P50          time.Duration `json:"p50_ns"`
	P95          time.Duration `json:"p95_ns"`
	P99          time.Duration `json:"p99_ns"`
	RPS          float64       `json:"rps"`
	Passed       bool          `json:"passed"`
	Phase        string        `json:"phase"`
	Reason       string        `json:"reason,omitempty"`
	Duration     time.Duration `json:"duration_ns"`
	BackendSkew  float64       `json:"backend_skew,omitempty"`
}

// Summary holds the complete outcome of a capacity search, including every
// completed probe level, the highest confirmed (or passing) level in Best,
// the highest-throughput level in Peak, and a human-readable Verdict.
//
// Callers own the returned Summary and its Levels slice.
type Summary struct {
	Options        Options       `json:"options"`
	Best           LevelResult   `json:"best"`
	Peak           LevelResult   `json:"peak"`
	Levels         []LevelResult `json:"levels"`
	AtMax          bool          `json:"at_max"`
	FellBack       bool          `json:"fell_back"`
	Unconfirmed    int           `json:"unconfirmed,omitempty"`
	Interrupted    bool          `json:"interrupted,omitempty"`
	RecommendedMax int           `json:"recommended_max"`
	Verdict        string        `json:"verdict"`
}

// DefaultOptions returns Options populated with production defaults, including
// confirmation re-runs enabled.
func DefaultOptions() Options {
	return Options{
		Start:          DefaultStart,
		Max:            DefaultMax,
		Precision:      DefaultPrecision,
		LevelDuration:  DefaultLevelDuration,
		Cooldown:       DefaultCooldown,
		Confirm:        true,
		TargetP95:      DefaultTargetP95,
		MaxFailureRate: DefaultMaxFailureRate,
	}
}

// Validate normalizes omitted zero defaults on o and rejects invalid settings.
//
// Zero values are defaulted for Start, Max, Precision, and LevelDuration.
// Cooldown, TargetP95, MaxFailureRate, and Confirm are preserved as provided
// because zero/false are valid explicit configurations. On error, o is left
// unmodified.
func (o *Options) Validate() error {
	if o == nil {
		return errors.New("capacity: options must not be nil")
	}

	v := *o
	if v.Start == 0 {
		v.Start = DefaultStart
	}
	if v.Max == 0 {
		v.Max = DefaultMax
	}
	if v.Precision == 0 {
		v.Precision = DefaultPrecision
	}
	if v.LevelDuration == 0 {
		v.LevelDuration = DefaultLevelDuration
	}

	if v.Start < 1 {
		return fmt.Errorf("capacity: start must be >= 1, got %d", v.Start)
	}
	if v.Max < v.Start {
		return fmt.Errorf("capacity: max (%d) must be >= start (%d)", v.Max, v.Start)
	}
	if v.Max > maxConcurrencyLimit {
		return fmt.Errorf("capacity: max (%d) exceeds limit %d", v.Max, maxConcurrencyLimit)
	}
	if v.Precision < 1 {
		return fmt.Errorf("capacity: precision must be >= 1, got %d", v.Precision)
	}
	if v.LevelDuration <= 0 {
		return fmt.Errorf("capacity: level duration must be positive, got %s", v.LevelDuration)
	}
	if v.Cooldown < 0 {
		return fmt.Errorf("capacity: cooldown must not be negative, got %s", v.Cooldown)
	}
	if v.TargetP95 < 0 {
		return fmt.Errorf("capacity: target p95 must not be negative, got %s", v.TargetP95)
	}
	if math.IsNaN(v.MaxFailureRate) || v.MaxFailureRate < 0 || v.MaxFailureRate > 1 {
		return fmt.Errorf("capacity: max failure rate must be in [0, 1], got %v", v.MaxFailureRate)
	}
	if v.PlanPassGate {
		if math.IsNaN(v.MinPlanPassRate) || v.MinPlanPassRate < 0 || v.MinPlanPassRate > 1 {
			return fmt.Errorf("capacity: min plan pass rate must be in [0, 1], got %v", v.MinPlanPassRate)
		}
	}

	*o = v
	return nil
}

// EvaluateSLO checks whether l meets the SLO thresholds configured in opts.
// It returns true and an empty reason when every enabled gate passes, or false
// with a concise human-readable explanation of all failing gates.
//
// FailureRate, MaxFailureRate, PlanPassRate, and MinPlanPassRate are expressed
// as fractions in [0, 1].
func EvaluateSLO(l LevelResult, opts Options) (bool, string) {
	if l.Visits <= 0 {
		return false, "no visits completed"
	}

	var reasons []string
	if opts.TargetP95 > 0 && l.P95 > opts.TargetP95 {
		reasons = append(reasons, fmt.Sprintf("p95 %s > %s", formatDuration(l.P95), formatDuration(opts.TargetP95)))
	}
	if math.IsNaN(l.FailureRate) {
		reasons = append(reasons, "failure rate is NaN")
	} else if l.FailureRate > opts.MaxFailureRate {
		reasons = append(reasons, fmt.Sprintf("failure rate %.2f%% > %.2f%%", l.FailureRate*100, opts.MaxFailureRate*100))
	}
	if opts.PlanPassGate {
		if math.IsNaN(l.PlanPassRate) {
			reasons = append(reasons, "plan pass rate is NaN")
		} else if l.PlanPassRate < opts.MinPlanPassRate {
			reasons = append(reasons, fmt.Sprintf("plan pass rate %.2f%% < %.2f%%", l.PlanPassRate*100, opts.MinPlanPassRate*100))
		}
	}
	if len(reasons) > 0 {
		return false, strings.Join(reasons, "; ")
	}
	return true, ""
}

// Search discovers the highest sustainable concurrency for a host by running
// three phases: exponential doubling (PhaseDoubling), binary-search narrowing
// (PhaseNarrowing), and an optional confirmation re-run (PhaseConfirm).
//
// Search runs synchronously without spawning goroutines and invokes run and
// onLevel sequentially; concurrent calls to Search with independent callbacks
// are safe.
//
// Context cancellation or deadline expiration during search or cooldown sets
// Summary.Interrupted and returns (summary, nil) with the best passing level
// observed so far. Non-nil errors are returned only for invalid opts, nil ctx,
// nil run, or non-context fatal errors from run (in which case any partial
// Summary collected prior to the error is also returned).
func Search(
	ctx context.Context,
	opts Options,
	run func(ctx context.Context, concurrency int, phase string) (LevelResult, error),
	onLevel func(LevelResult),
) (Summary, error) {
	if ctx == nil {
		return Summary{}, errors.New("capacity: context must not be nil")
	}
	if err := opts.Validate(); err != nil {
		return Summary{}, err
	}
	if run == nil {
		return Summary{}, errors.New("capacity: run function must not be nil")
	}

	summary := Summary{
		Options: opts,
	}
	passed := make(map[int]LevelResult)
	ranAny := false

	probe := func(concurrency int, phase string) (LevelResult, bool, error) {
		if ctx.Err() != nil {
			summary.Interrupted = true
			return LevelResult{}, false, nil
		}
		if ranAny && opts.Cooldown > 0 {
			if !waitCooldown(ctx, opts.Cooldown) {
				summary.Interrupted = true
				return LevelResult{}, false, nil
			}
		}

		ranAny = true
		lvl, err := run(ctx, concurrency, phase)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				summary.Interrupted = true
				return LevelResult{}, false, nil
			}
			return LevelResult{}, false, fmt.Errorf("capacity: level %d (%s): %w", concurrency, phase, err)
		}

		lvl.Concurrency = concurrency
		lvl.Phase = phase
		lvl.Passed, lvl.Reason = EvaluateSLO(lvl, opts)

		summary.Levels = append(summary.Levels, lvl)
		if lvl.RPS > summary.Peak.RPS {
			summary.Peak = lvl
		}
		if lvl.Passed {
			passed[lvl.Concurrency] = lvl
		}
		if onLevel != nil {
			onLevel(lvl)
		}
		return lvl, true, nil
	}

	// Phase 1: exponential doubling from Start up to Max.
	lo := 0
	hi := 0
	n := opts.Start
	for {
		lvl, ok, err := probe(n, PhaseDoubling)
		if err != nil {
			return finalize(summary, passed), err
		}
		if !ok {
			return finalize(summary, passed), nil
		}
		if !lvl.Passed {
			hi = n
			break
		}
		lo = n
		if n >= opts.Max {
			summary.AtMax = true
			break
		}
		if n > opts.Max/2 {
			n = opts.Max
		} else {
			n *= 2
		}
	}

	// Phase 2: binary-search narrowing between highest passing (lo) and lowest
	// failing (hi) concurrency. Only runs when Start itself passed (lo > 0).
	for lo > 0 && hi > 0 && hi-lo > opts.Precision {
		mid := lo + (hi-lo)/2
		lvl, ok, err := probe(mid, PhaseNarrowing)
		if err != nil {
			return finalize(summary, passed), err
		}
		if !ok {
			return finalize(summary, passed), nil
		}
		if lvl.Passed {
			lo = mid
		} else {
			hi = mid
		}
	}

	// Phase 3: optional confirmation re-run of the winning concurrency level.
	if opts.Confirm && lo > opts.Start {
		if ctx.Err() != nil {
			summary.Interrupted = true
		} else {
			lvl, ok, err := probe(lo, PhaseConfirm)
			if err != nil {
				return finalize(summary, passed), err
			}
			if !ok {
				return finalize(summary, passed), nil
			}
			if !lvl.Passed {
				summary.FellBack = true
				summary.Unconfirmed = lo
				summary.AtMax = false
				delete(passed, lo)
			}
		}
	}

	return finalize(summary, passed), nil
}

// waitCooldown sleeps for d unless ctx is cancelled first. It returns true when
// the full cooldown elapsed with ctx still active.
func waitCooldown(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

func finalize(summary Summary, passed map[int]LevelResult) Summary {
	bestConcurrency := 0
	for c, lvl := range passed {
		if c > bestConcurrency {
			bestConcurrency = c
			summary.Best = lvl
		}
	}
	summary.RecommendedMax = summary.Best.Concurrency
	summary.Verdict = buildVerdict(summary)
	return summary
}

func buildVerdict(s Summary) string {
	if s.Best.Concurrency == 0 {
		if s.Interrupted && len(s.Levels) == 0 {
			return "Capacity search was interrupted before any level completed."
		}
		targetP95 := "unlimited"
		if s.Options.TargetP95 > 0 {
			targetP95 = formatDuration(s.Options.TargetP95)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Even %d concurrent lemming(s) missed the SLO target (p95 <= %s, errors <= %.2f%%).",
			s.Options.Start, targetP95, s.Options.MaxFailureRate*100)
		if s.Options.PlanPassGate {
			fmt.Fprintf(&b, " Plan pass gate: >= %.2f%%.", s.Options.MinPlanPassRate*100)
		}
		if s.Interrupted {
			b.WriteString(" Search was interrupted before any level passed.")
		}
		return b.String()
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Your host can handle %d concurrent lemmings (p95 %s, %.2f%% errors, %.1f req/s).",
		s.Best.Concurrency, formatDuration(s.Best.P95), s.Best.FailureRate*100, s.Best.RPS)
	if s.FellBack {
		fmt.Fprintf(&b, " Fell back from unconfirmed %d.", s.Unconfirmed)
	}
	if s.AtMax {
		fmt.Fprintf(&b, " Reached configured ceiling (%d); true capacity may be higher.", s.Options.Max)
	}
	if s.Peak.Concurrency > 0 && s.Peak.Concurrency < s.Best.Concurrency {
		fmt.Fprintf(&b, " Throughput peaked earlier at %d concurrent (%.1f req/s).", s.Peak.Concurrency, s.Peak.RPS)
	}
	if s.Interrupted {
		b.WriteString(" Search was interrupted; result reflects the highest level completed.")
	}
	return b.String()
}

func formatDuration(d time.Duration) string {
	switch {
	case d == 0:
		return "0s"
	case d >= time.Second:
		return d.Round(time.Millisecond).String()
	case d >= time.Millisecond:
		return d.Round(100 * time.Microsecond).String()
	default:
		return d.String()
	}
}
