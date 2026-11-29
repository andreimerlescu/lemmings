package swarm

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/events"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
)

// rateJob is a small immutable value dispatched from the open-model arrival
// scheduler to the fixed worker pool (C3).
type rateJob struct {
	seq         int64
	scheduledAt time.Time
}

// effectiveRateMaxWorkers returns the bounded worker pool size for open-model
// arrival-rate mode: cfg.RateMaxWorkers when positive, else
// clamp(ceil(max(Rate, RateEnd)*4), 64, 4096).
func effectiveRateMaxWorkers(cfg Config) int {
	if cfg.RateMaxWorkers > 0 {
		return cfg.RateMaxWorkers
	}
	peakRate := max(cfg.Rate, cfg.RateEnd)
	n := int(math.Ceil(peakRate * 4))
	return min(max(n, 64), 4096)
}

// arrivalOffset returns the exact drift-free offset from window start for the
// 0-based k-th arrival in [0, total) under constant rate (rateEnd <= 0 or
// rateEnd == rateStart) or a linear rate ramp from rateStart to rateEnd.
//
// For linear ramps, cumulative arrivals are N(t) = R0*t + (R1-R0)/(2*T)*t^2.
// Solving N(t_k) = k with the Citardauq quadratic formula
//
//	t_k = 2*k / (R0 + sqrt(R0^2 + 2*(R1-R0)*k/T))
//
// is exact for ramp-up, ramp-down, and constant rate without catastrophic
// cancellation.
func arrivalOffset(k int64, rateStart, rateEnd float64, total time.Duration) (time.Duration, bool) {
	if k < 0 || rateStart <= 0 || total <= 0 {
		return 0, false
	}
	if k == 0 {
		return 0, true
	}
	totalSec := total.Seconds()
	if rateEnd <= 0 || rateEnd == rateStart {
		sec := float64(k) / rateStart
		if sec >= totalSec {
			return 0, false
		}
		return time.Duration(sec * float64(time.Second)), true
	}
	disc := rateStart*rateStart + (2.0*(rateEnd-rateStart)/totalSec)*float64(k)
	if disc < 0 {
		return 0, false
	}
	sec := (2.0 * float64(k)) / (rateStart + math.Sqrt(disc))
	if math.IsNaN(sec) || math.IsInf(sec, 0) || sec < 0 || sec >= totalSec {
		return 0, false
	}
	return time.Duration(sec * float64(time.Second)), true
}

func updateAtomicMax(dst *atomic.Int64, val int64) {
	for {
		cur := dst.Load()
		if val <= cur || dst.CompareAndSwap(cur, val) {
			return
		}
	}
}

// runRateMode executes an open-model arrival-rate run over s.cfg.Until.
//
// Concurrency and ownership model (R1, R2, R3, C1-C6):
//   - Exactly maxWorkers persistent worker goroutines are spawned and joined
//     via workersWg before runRateMode returns.
//   - Each worker owns an isolated *http.Client, *InspectingJar, and *Lemming
//     (and its protocol clients), closed on exit.
//   - jobs is a bounded channel (cap = max(maxWorkers*2, 128)) owned and closed
//     solely by the scheduler loop once the arrival window finishes or ctx is
//     cancelled.
//   - Backpressure policy: non-blocking dispatch into jobs; when saturated,
//     arrivals are shed immediately and counted in s.metrics.RateDropped
//     without spawning unbounded goroutines.
func (s *Swarm) runRateMode(ctx context.Context) error {
	maxWorkers := effectiveRateMaxWorkers(s.cfg)
	queueCap := max(maxWorkers*2, 128)
	jobs := make(chan rateJob, queueCap)

	windowStart := time.Now()
	windowEnd := windowStart.Add(s.cfg.Until)
	windowCtx, cancelWindow := context.WithDeadline(ctx, windowEnd)
	defer cancelWindow()

	if s.onProgress != nil {
		if s.cfg.RateEnd > 0 && s.cfg.RateEnd != s.cfg.Rate {
			s.onProgress(fmt.Sprintf("open-model rate ramp %.2f/s -> %.2f/s over %s (max %d workers)",
				s.cfg.Rate, s.cfg.RateEnd, s.cfg.Until, maxWorkers))
		} else {
			s.onProgress(fmt.Sprintf("open-model rate %.2f/s over %s (max %d workers)",
				s.cfg.Rate, s.cfg.Until, maxWorkers))
		}
	}

	var workersWg sync.WaitGroup
	for workerIdx := range maxWorkers {
		workersWg.Add(1)
		go func(idx int) {
			defer workersWg.Done()
			s.runRateWorker(ctx, windowCtx, idx, jobs)
		}(workerIdx)
	}

	// Sole producer & closer of jobs (C5).
	s.scheduleArrivals(windowCtx, windowStart, jobs)
	close(jobs)

	workersWg.Wait()
	return nil
}

func (s *Swarm) scheduleArrivals(windowCtx context.Context, windowStart time.Time, jobs chan<- rateJob) {
	timer := time.NewTimer(0)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	for k := int64(0); ; k++ {
		if s.cfg.MaxPages > 0 && k >= int64(s.cfg.MaxPages) {
			return
		}
		offset, ok := arrivalOffset(k, s.cfg.Rate, s.cfg.RateEnd, s.cfg.Until)
		if !ok {
			// Hold the arrival window open until windowEnd (or parent cancel)
			// so the achieved RPS over cfg.Until matches the scheduled rate
			// even when the final arrival falls early in the last interval.
			<-windowCtx.Done()
			return
		}
		scheduledAt := windowStart.Add(offset)
		if wait := time.Until(scheduledAt); wait > 0 {
			timer.Reset(wait)
			select {
			case <-windowCtx.Done():
				return
			case <-timer.C:
			}
		} else {
			select {
			case <-windowCtx.Done():
				return
			default:
			}
		}

		s.metrics.RateScheduled.Add(1)
		select {
		case jobs <- rateJob{seq: k, scheduledAt: scheduledAt}:
		default:
			s.metrics.RateDropped.Add(1)
		}
	}
}

func (s *Swarm) runRateWorker(ctx, windowCtx context.Context, workerIdx int, jobs <-chan rateJob) {
	jar, err := NewInspectingJar(s.fpKey)
	if err != nil {
		s.metrics.LemmingsFailed.Add(1)
		if s.events != nil {
			s.events.Emit(events.Event{
				Kind:    events.LemmingFailed,
				Terrain: 0,
				Pack:    workerIdx,
				Err:     err,
			})
		}
		// Drain remaining queued jobs without executing if this worker failed to init.
		return
	}
	timeout := s.cfg.RequestTimeout
	if timeout <= 0 {
		timeout = DefaultRequestTimeout
	}
	client := &http.Client{
		Jar:       jar,
		Timeout:   timeout,
		Transport: NewHTTPTransport(s.cfg.ConnMode, s.cfg.TLSConfig),
	}
	defer client.CloseIdleConnections()

	number := s.NextLemmingNumber()
	lem := NewLemming(number, 0, int64(workerIdx), s.cfg, s.pool, client, jar, s.events, &s.metrics, s.forensics)
	lem.targetCounter = &s.targetCounter
	defer lem.closeClients()

	ident := lem.Identity()
	s.metrics.LemmingsStarted.Add(1)
	s.metrics.LemmingsAlive.Add(1)
	if s.events != nil {
		s.events.Emit(events.Event{
			Kind:          events.LemmingBorn,
			LemmingID:     ident.ID,
			LemmingNumber: ident.Number,
			Terrain:       0,
			Pack:          workerIdx,
			Role:          ident.Role,
			PlanName:      ident.PlanName,
			Payload:       &ident,
		})
	}

	ll := LifeLog{
		Identity:   ident,
		Terrain:    0,
		Pack:       workerIdx,
		Role:       ident.Role,
		PlanName:   ident.PlanName,
		BornAt:     time.Now(),
		ExitReason: ExitLifespan,
		Streamed:   true,
	}
	tail := make([]Visit, 0, 16)
	head := 0
	appendVisit := func(v Visit) {
		if len(tail) < lifeTailSize {
			tail = append(tail, v)
		} else {
			tail[head] = v
			head = (head + 1) % lifeTailSize
			ll.OmittedVisits++
		}
	}

	var completedAny bool
	for job := range jobs {
		if windowCtx.Err() != nil {
			s.metrics.RateDropped.Add(1)
			continue
		}

		active := s.metrics.RateActiveWorkers.Add(1)
		updateAtomicMax(&s.metrics.RatePeakWorkers, active)

		jobStart := time.Now()
		queueDelay := max(jobStart.Sub(job.scheduledAt), 0)

		var executed bool
		if s.cfg.Plan != nil && len(s.cfg.Plan.Plans) > 0 && ident.Role != RoleRogue {
			executed = s.executeRatePlanJob(ctx, lem, &ll, appendVisit, job, queueDelay)
		} else {
			executed = s.executeRateSingleJob(ctx, lem, &ll, appendVisit, job, queueDelay)
		}

		s.metrics.RateActiveWorkers.Add(-1)
		if executed {
			s.metrics.RateCompleted.Add(1)
			completedAny = true
		} else {
			s.metrics.RateDropped.Add(1)
		}
	}

	if ctx.Err() != nil {
		ll.ExitReason = ExitCancelled
	}
	ll.Visits = append(tail[head:len(tail):len(tail)], tail[:head]...)
	ll.DiedAt = time.Now()
	ll.Duration = ll.DiedAt.Sub(ll.BornAt)
	ll.FinalCookieNames = lem.finalCookieNames()
	if ll.Role == RolePlan &&
		completedAny &&
		ll.TotalVisits > 0 &&
		ll.Error == nil &&
		ll.FailedVisits == 0 &&
		ll.CancelledVisits == 0 &&
		ll.ExitReason != ExitCancelled &&
		ll.ExitReason != ExitFeederExhausted &&
		ll.ExitReason != ExitPlanFailed {
		ll.PlanPassed = true
	}

	s.metrics.LemmingsAlive.Add(-1)
	s.metrics.LemmingsCompleted.Add(1)
	if completedAny || ll.Error != nil {
		s.metrics.recordDeath(&ll)
	}
	s.SendLifeLog(ll)
	if s.events != nil {
		s.events.Emit(events.Event{
			Kind:          events.LemmingDied,
			LemmingID:     ident.ID,
			LemmingNumber: ident.Number,
			Terrain:       0,
			Pack:          workerIdx,
			Duration:      ll.Duration,
			Role:          ll.Role,
			PlanName:      ll.PlanName,
			PlanPassed:    ll.PlanPassed,
			Payload:       &ll,
		})
	}
}

func (s *Swarm) executeRateSingleJob(
	ctx context.Context,
	lem *Lemming,
	ll *LifeLog,
	appendVisit func(Visit),
	job rateJob,
	queueDelay time.Duration,
) bool {
	lem.assignedPlan = nil
	target, _, _, ok := lem.next(ll.TotalVisits)
	if !ok {
		return false
	}
	visit, links, rawBody, headers, contentType := lem.hitStep(ctx, target, nil, 0)
	stampCoordinatedOmission(&visit, job.scheduledAt, queueDelay)
	visit.Sequence = int(ll.TotalVisits) + 1
	lem.remember(ll, &visit, links)
	if visit.Failed && s.forensics != nil {
		lem.submitForensics(ll, &visit, nil, rawBody, headers, contentType)
	}
	appendVisit(visit)
	return true
}

func (s *Swarm) executeRatePlanJob(
	ctx context.Context,
	lem *Lemming,
	ll *LifeLog,
	appendVisit func(Visit),
	job rateJob,
	queueDelay time.Duration,
) bool {
	p := s.cfg.Plan.Pick(job.seq)
	if p == nil {
		return false
	}
	lem.assignedPlan = p
	lem.identity.PlanName = p.Name
	lem.step = 0
	lem.iterNum++
	lem.vars = plan.NewVarStore()
	if len(s.setupVars) > 0 {
		lem.sharedVars = s.setupVars[p.Name]
		lem.seedSharedVars()
	} else {
		lem.sharedVars = nil
	}
	if err := lem.bindFeeders(lem.iterNum == 1); err != nil {
		if errors.Is(err, plan.ErrFeederExhausted) {
			ll.ExitReason = ExitFeederExhausted
		} else {
			ll.Error = err
			ll.ExitReason = ExitPlanFailed
		}
		return false
	}

	firstStep := true
	executed := false
	for i := range p.Items {
		if ctx.Err() != nil {
			break
		}
		step := &p.Items[i]
		proto := lem.effectiveProtocol(step)
		target := lem.selectBaseTargetForProtocol(proto)
		visit, links, rawBody, headers, contentType := lem.hitStep(ctx, target, step, i+1)
		if visit.Skipped {
			appendVisit(visit)
			continue
		}
		executed = true
		if firstStep {
			stampCoordinatedOmission(&visit, job.scheduledAt, queueDelay)
			firstStep = false
		} else {
			visit.CorrectedLatency = visit.EffectiveLatency()
		}
		visit.Sequence = int(ll.TotalVisits) + 1
		lem.remember(ll, &visit, links)
		if visit.Failed && s.forensics != nil {
			lem.submitForensics(ll, &visit, step, rawBody, headers, contentType)
		}
		appendVisit(visit)

		if visit.Cancelled {
			break
		}
		if visit.Failed && step.ShouldStopOnFail(p.StopOnFail) {
			break
		}
		if step.Chill != nil && *step.Chill > 0 {
			if !lem.sleepContext(ctx, *step.Chill) {
				break
			}
		}
	}
	return executed
}

func stampCoordinatedOmission(v *Visit, scheduledAt time.Time, queueDelay time.Duration) {
	v.ScheduledAt = scheduledAt
	v.QueueDelay = queueDelay
	end := v.FinishedAt
	if end.IsZero() {
		end = time.Now()
	}
	corrected := end.Sub(scheduledAt)
	if eff := v.EffectiveLatency(); corrected < eff {
		corrected = eff
	}
	v.CorrectedLatency = corrected
}
