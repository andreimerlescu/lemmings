package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/capacity"
	"github.com/andreimerlescu/lemmings/v2/internal/cli"
	"github.com/andreimerlescu/lemmings/v2/internal/dashboard"
	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/events"
	"github.com/andreimerlescu/lemmings/v2/internal/forensics"
	"github.com/andreimerlescu/lemmings/v2/internal/metrics"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/report"
	"github.com/andreimerlescu/lemmings/v2/internal/swarm"
)

// multiLifeSink fans a completed LifeLog out to multiple LifeSinks sequentially.
type multiLifeSink []swarm.LifeSink

func (m multiLifeSink) Ingest(ll swarm.LifeLog) {
	for _, sink := range m {
		if sink != nil {
			sink.Ingest(ll)
		}
	}
}

func firstTargetURL(cfg swarm.Config) string {
	if len(cfg.Targets) > 0 {
		return cfg.Targets[0]
	}
	return cfg.Hit
}

func staticPoolFromTargets(cfg swarm.Config) *discovery.URLPool {
	first := firstTargetURL(cfg)
	origin, _ := discovery.ParseEndpointOrigin(first)
	urls := slices.Clone(cfg.Targets)
	if len(urls) == 0 && first != "" {
		urls = []string{first}
	}
	return &discovery.URLPool{
		Origin:    origin,
		URLs:      urls,
		Checksums: make(map[string]string),
	}
}

func newProbeHTTPClient(connMode string, tlsCfg *tls.Config) *http.Client {
	clientTLS := discovery.MinTLSConfig()
	if tlsCfg != nil {
		clientTLS = tlsCfg.Clone()
		clientTLS.InsecureSkipVerify = false
		if clientTLS.MinVersion < tls.VersionTLS12 {
			clientTLS.MinVersion = tls.VersionTLS12
		}
		if clientTLS.MinVersion == tls.VersionTLS12 && len(clientTLS.CipherSuites) == 0 {
			clientTLS.CipherSuites = discovery.MinTLSConfig().CipherSuites
		}
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: discovery.SafeDialContext(&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}),
		TLSClientConfig:       clientTLS,
		MaxConnsPerHost:       6,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	switch strings.ToLower(strings.TrimSpace(connMode)) {
	case swarm.ConnModeFresh:
		tr.DisableKeepAlives = true
		tr.ForceAttemptHTTP2 = false
		tr.MaxIdleConns = -1
		tr.TLSNextProto = make(map[string]func(string, *tls.Conn) http.RoundTripper)
	case swarm.ConnModeHTTP1:
		tr.ForceAttemptHTTP2 = false
		tr.TLSNextProto = make(map[string]func(string, *tls.Conn) http.RoundTripper)
		tr.MaxIdleConns = 6
		tr.MaxIdleConnsPerHost = 6
		tr.IdleConnTimeout = 90 * time.Second
	default:
		tr.ForceAttemptHTTP2 = true
		tr.MaxIdleConns = 6
		tr.MaxIdleConnsPerHost = 6
		tr.IdleConnTimeout = 90 * time.Second
	}
	return &http.Client{Transport: tr}
}

// discoverMCPOnce probes an MCP server once, always closing the probe client
// and idle HTTP connections before returning.
func discoverMCPOnce(ctx context.Context, cfg swarm.Config, onProgress func(string)) (*protocol.MCPWorkload, error) {
	firstTarget := firstTargetURL(cfg)
	if onProgress != nil {
		onProgress(fmt.Sprintf("discovering MCP workload at %s...", discovery.SafeURL(firstTarget)))
	}

	probeHTTP := newProbeHTTPClient(cfg.ConnMode, cfg.TLSConfig)
	defer probeHTTP.CloseIdleConnections()

	probeClient, err := protocol.NewMCPClient(protocol.MCPClientConfig{
		Transport:     cfg.MCPTransport,
		URL:           firstTarget,
		Command:       cfg.MCPCmd,
		EnvAllow:      cfg.MCPEnv,
		HTTPClient:    probeHTTP,
		Auth:          cfg.AuthConfig(),
		ClientName:    "lemmings",
		ClientVersion: cfg.Version,
	})
	if err != nil {
		return nil, fmt.Errorf("mcp probe client: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = probeClient.Close(closeCtx)
		cancel()
	}()

	return protocol.DiscoverMCPWorkload(ctx, probeClient, protocol.MCPDiscoverOptions{
		AllowedTools:     cfg.MCPTools,
		ArgHints:         cfg.MCPArgs,
		AllowWrites:      cfg.MCPAllowWrites,
		IncludeResources: cfg.MCPIncludeResources,
	})
}

// discoverGRPCOnce probes a gRPC server once via Server Reflection, always
// closing the probe client before returning. If reflection succeeds but zero
// runnable unary methods pass the read-only filter, both the partial workload
// and an actionable error are returned so callers can display skipped methods.
func discoverGRPCOnce(ctx context.Context, cfg swarm.Config, onProgress func(string)) (*protocol.GRPCWorkload, error) {
	firstTarget := firstTargetURL(cfg)
	if onProgress != nil {
		onProgress(fmt.Sprintf("discovering gRPC workload at %s...", discovery.SafeURL(firstTarget)))
	}

	probeClient, err := protocol.NewGRPCClient(protocol.GRPCClientConfig{
		Target:    firstTarget,
		Plaintext: cfg.GRPCPlaintext,
		Auth:      cfg.AuthConfig(),
	})
	if err != nil {
		return nil, fmt.Errorf("grpc probe client: %w", err)
	}
	defer func() {
		_ = probeClient.Close() // probe connection cleanup
	}()

	workload, err := protocol.DiscoverGRPCWorkload(ctx, probeClient, cfg.GRPCAllowWrites)
	if err != nil {
		return nil, err
	}
	if len(workload.Kept) == 0 {
		return workload, fmt.Errorf("grpc discovery at %s found no runnable unary methods (%d services, %d skipped; pass -grpc-method or -grpc-allow-writes)",
			discovery.SafeURL(firstTarget), len(workload.Services), len(workload.Skipped))
	}
	return workload, nil
}

func buildCapacityOptions(cfg swarm.Config, explicit explicitFlags) capacity.Options {
	targetP95 := cfg.P95Budget
	if targetP95 <= 0 {
		targetP95 = capacity.DefaultTargetP95
	}
	maxFail := capacity.DefaultMaxFailureRate
	if cfg.FailureGate {
		maxFail = cfg.MaxFailureRate
	}
	terrains := capacity.DefaultTerrains
	if explicit.terrain && cfg.Terrain > 1 {
		terrains = int(cfg.Terrain)
	}
	return capacity.Options{
		Start:           cfg.CapacityStart,
		Max:             cfg.CapacityMax,
		Terrains:        terrains,
		Precision:       cfg.CapacityPrecision,
		LevelDuration:   cfg.CapacityLevel,
		Cooldown:        cfg.CapacityCooldown,
		Confirm:         cfg.CapacityConfirm,
		TargetP95:       targetP95,
		MaxFailureRate:  maxFail,
		PlanPassGate:    cfg.PlanPassGate,
		MinPlanPassRate: cfg.MinPlanPassRate,
	}
}

func runCapacity(
	ctx context.Context,
	cfg swarm.Config,
	explicit explicitFlags,
	ui *cli.UI,
	capturer forensics.Capturer,
	_ string,
) int {
	// Default think time to zero for non-HTTP capacity runs unless explicitly
	// configured on CLI, so every concurrent agent saturates cleanly.
	if cfg.IsNonHTTP() && !explicit.thinkMin && !explicit.thinkMax {
		cfg.ThinkMin = 0
		cfg.ThinkMax = 0
	}

	bus := events.NewBus()
	overallMetrics := &swarm.Metrics{}
	bus.Subscribe(events.Filter(func(events.Event) {
		overallMetrics.ArtifactsCaptured.Add(1)
	}, events.ArtifactCaptured))

	store := forensics.NewStore(cfg.CaptureMax, cfg.CapturePerError)
	coord := forensics.NewCoordinator(ctx, store, capturer, bus, forensics.CoordinatorConfig{
		Workers: cfg.CaptureWorkers,
		Queue:   max(cfg.CaptureMax*2, 64),
	})
	drained := false
	defer func() {
		if !drained {
			drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = coord.DrainAndClose(drainCtx)
		}
	}()

	// Pre-flight discovery ONCE before running probe levels.
	var (
		pool *discovery.URLPool
		err  error
	)
	if cfg.IsNonHTTP() {
		pool = staticPoolFromTargets(cfg)
	} else {
		firstTarget := firstTargetURL(cfg)
		ui.PrintProgress("indexing origin...")
		pool, err = discovery.BuildURLPool(ctx, firstTarget, discovery.BuildOptions{
			Crawl:      cfg.Crawl,
			CrawlDepth: cfg.CrawlDepth,
			TLSConfig:  cfg.TLSConfig,
			OnProgress: ui.PrintProgress,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "capacity index error: %v\n", err)
			return exitError
		}
		ui.PrintProgress(fmt.Sprintf("indexed %d URLs from %s", len(pool.URLs), discovery.SafeURL(firstTarget)))
	}

	if cfg.Protocol == protocol.MCP && cfg.Plan == nil && cfg.MCPWorkload == nil {
		workload, discErr := discoverMCPOnce(ctx, cfg, ui.PrintProgress)
		if discErr != nil {
			if workload != nil {
				ui.PrintMCPDiscovery(workload)
			}
			fmt.Fprintln(os.Stderr, "mcp discovery error:", discErr)
			return exitError
		}
		cfg.MCPWorkload = workload
		ui.PrintMCPDiscovery(workload)
	}

	if cfg.Protocol == protocol.GRPC && cfg.Plan == nil && strings.TrimSpace(cfg.GRPCMethod) == "" && cfg.GRPCWorkload == nil {
		workload, discErr := discoverGRPCOnce(ctx, cfg, ui.PrintProgress)
		if discErr != nil {
			if workload != nil {
				ui.PrintGRPCDiscovery(workload)
			}
			fmt.Fprintln(os.Stderr, "grpc discovery error:", discErr)
			return exitError
		}
		cfg.GRPCWorkload = workload
		ui.PrintGRPCDiscovery(workload)
	}

	opts := buildCapacityOptions(cfg, explicit)
	if err := opts.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "capacity config error:", err)
		return exitError
	}

	// Per-level SLO gates (-p95-budget, -max-failure-rate, -min-plan-pass-rate)
	// are enforced per level by capacity.Search and recorded in Summary.Options.
	// Intentional overload probe levels would always fail aggregate gates, so
	// clear them on the overall Reporter while retaining the capacity benchmark gate.
	repCfg := cfg
	repCfg.Terrain = int64(max(opts.Terrains, 1))
	repCfg.Pack = 0
	repCfg.FailureGate = false
	repCfg.P95Budget = 0
	repCfg.PlanPassGate = false

	rep := report.New(repCfg)
	rep.SetForensics(store)
	rep.SetDeliveryErrorHook(ui.PrintDeliveryError)
	if cfg.MCPWorkload != nil {
		rep.SetMCPWorkload(cfg.MCPWorkload)
	}
	if cfg.GRPCWorkload != nil {
		rep.SetGRPCWorkload(cfg.GRPCWorkload)
	}

	if cfg.TraceFile != "" {
		tw, err := report.NewTraceWriter(cfg.TraceFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "trace file error:", err)
			return exitError
		}
		rep.SetTrace(tw)
	}

	if err := configureDeliveryTargets(rep, cfg, ui); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitError
	}
	rep.Attach(bus)

	// Start authenticated Admin Portal on loopback (SEC-05).
	rawToken, err := dashboard.GenerateToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, "failed to generate dashboard token:", err)
		return exitError
	}
	dash, err := dashboard.New(repCfg, bus, overallMetrics, rawToken, rep, store)
	if err != nil {
		fmt.Fprintln(os.Stderr, "failed to initialize dashboard:", err)
		return exitError
	}
	if _, err := dash.Start(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "dashboard start error:", err)
		return exitError
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = dash.Shutdown(shutCtx)
	}()

	ui.PrintDashboard(cfg, rawToken)

	if cfg.Observe {
		promObs := metrics.NewPrometheusObserver(cfg)
		if err := promObs.Attach(ctx, bus); err != nil {
			fmt.Fprintln(os.Stderr, "prometheus observer error:", err)
			return exitError
		}
		defer func() { _ = promObs.Detach() }()
	}

	startedAt := time.Now()
	rep.MarkStarted(startedAt)
	dash.MarkStarted(startedAt)
	bus.Emit(events.Event{Kind: events.SwarmStarted, OccurredAt: startedAt})

	ui.PrintCapacityHeader(cfg, opts)

	runLevel := func(lctx context.Context, totalConcurrency int, _ string) (capacity.LevelResult, error) {
		terrains := max(opts.Terrains, 1)
		perTerrain := max(totalConcurrency/terrains, 1)

		levelCfg := cfg
		levelCfg.Terrain = int64(terrains)
		levelCfg.Pack = int64(perTerrain)
		levelCfg.Limit = totalConcurrency
		levelCfg.Until = opts.LevelDuration
		levelCfg.Ramp = 0
		levelCfg.CapacityMode = false
		levelCfg.Scouts = 0

		levelBus := events.NewBus()
		levelRep := report.New(levelCfg)
		levelRep.Attach(levelBus)

		unsubFwd := levelBus.Subscribe(func(e events.Event) {
			recordLevelEventMetrics(overallMetrics, e)
			switch e.Kind {
			case events.VisitComplete, events.VisitError,
				events.AssetComplete, events.AssetError,
				events.WaitingRoomQueued, events.WaitingRoom, events.QueuePoll,
				events.LemmingBorn, events.LemmingDied, events.LemmingFailed,
				events.LogOverflow, events.LogDropped:
				bus.Emit(e)
			}
		})

		levelSwarm, err := swarm.New(lctx, levelCfg, swarm.Options{
			Bus:       levelBus,
			Pool:      pool,
			Forensics: coord,
			LifeSink:  multiLifeSink{levelRep, rep},
		})
		if err != nil {
			unsubFwd()
			levelBus.Close()
			return capacity.LevelResult{}, err
		}

		levelStart := time.Now()
		levelRep.MarkStarted(levelStart)
		runErr := levelSwarm.Run(lctx)
		levelEnd := time.Now()

		unsubFwd()
		levelBus.Close()

		if runErr != nil {
			return capacity.LevelResult{}, runErr
		}
		if lctx.Err() != nil {
			return capacity.LevelResult{}, lctx.Err()
		}

		levelRep.MarkEnded(levelEnd, levelSwarm.Metrics())
		levelData := levelRep.Result()

		completedVisits := max(levelData.TotalVisits-levelData.CancelledVisits, 0)
		dur := levelEnd.Sub(levelStart)
		var rps float64
		if dur > 0 {
			rps = float64(completedVisits) / dur.Seconds()
		}
		var planPassRate float64
		if levelData.Plan != nil && levelData.Plan.PlanLemmings > 0 {
			planPassRate = float64(levelData.Plan.PlanPassed) / float64(levelData.Plan.PlanLemmings)
		}
		var backendSkew float64
		if levelData.LoadBalancer != nil {
			backendSkew = levelData.LoadBalancer.MaxSkewPercent
		}

		return capacity.LevelResult{
			Concurrency:  totalConcurrency,
			PerTerrain:   perTerrain,
			Terrains:     terrains,
			Visits:       completedVisits,
			Errors:       levelData.FailedVisits,
			FailureRate:  levelData.FailureRate,
			PlanPassRate: planPassRate,
			P50:          levelData.P50,
			P95:          levelData.P95,
			P99:          levelData.P99,
			RPS:          rps,
			Duration:     dur,
			BackendSkew:  backendSkew,
		}, nil
	}

	onLevel := func(lvl capacity.LevelResult) {
		ui.PrintCapacityLevel(lvl)
		bus.Emit(events.Event{
			Kind:        events.CapacityLevel,
			Duration:    lvl.Duration,
			Concurrency: lvl.Concurrency,
			PerTerrain:  lvl.PerTerrain,
			Terrains:    lvl.Terrains,
			RPS:         lvl.RPS,
			P95:         lvl.P95,
			FailureRate: lvl.FailureRate,
			LevelPassed: lvl.Passed,
			LevelPhase:  lvl.Phase,
		})
	}

	summary, searchErr := capacity.Search(ctx, opts, runLevel, onLevel)

	bus.Emit(events.Event{
		Kind:        events.CapacityDone,
		Concurrency: summary.RecommendedMax,
		PerTerrain:  summary.RecommendedPerTerrain,
		Terrains:    summary.Options.Terrains,
		P95:         summary.Best.P95,
		RPS:         summary.Best.RPS,
		FailureRate: summary.Best.FailureRate,
	})
	bus.Emit(events.Event{Kind: events.SwarmDone})

	drainCtx, drainCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	_ = coord.DrainAndClose(drainCtx)
	drainCancel()
	drained = true

	if searchErr != nil {
		fmt.Fprintln(os.Stderr, "capacity error:", searchErr)
		return exitError
	}

	rep.SetCapacity(&summary)

	interrupted := ctx.Err() != nil || summary.Interrupted
	if cfg.ReviewMode && !interrupted {
		finCh := dash.EnterReviewMode()
		ui.PrintReviewPrompt(cfg.DashboardPort, store.Stats().Captured)
		select {
		case <-finCh:
		case <-ctx.Done():
			interrupted = true
		}
	}

	rep.MarkEnded(time.Now(), overallMetrics)
	dash.Finish()

	result := rep.Result()
	ui.PrintCapacityVerdict(summary)

	reportCtx, reportCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	deliveryErr := rep.Write(reportCtx)
	reportCancel()

	switch {
	case interrupted:
		return exitInterrupted
	case deliveryErr != nil:
		fmt.Fprintln(os.Stderr, "report error:", deliveryErr)
		return exitError
	case result.GatesFailed():
		return exitGateFailed
	}
	return exitOK
}

func recordLevelEventMetrics(m *swarm.Metrics, e events.Event) {
	if m == nil {
		return
	}
	switch e.Kind {
	case events.LemmingBorn:
		m.LemmingsStarted.Add(1)
		m.LemmingsAlive.Add(1)
	case events.LemmingDied:
		m.LemmingsAlive.Add(-1)
		m.LemmingsCompleted.Add(1)
		switch e.Role {
		case swarm.RolePlan:
			if e.PlanPassed {
				m.PlanLemmingsPassed.Add(1)
			} else {
				m.PlanLemmingsFailed.Add(1)
			}
		case swarm.RoleRogue:
			m.RogueLemmings.Add(1)
		}
	case events.LemmingFailed:
		m.LemmingsFailed.Add(1)
	case events.VisitComplete, events.VisitError:
		if v, ok := e.Payload.(*swarm.Visit); ok && v != nil {
			m.RecordVisit(v)
		}
	case events.AssetComplete, events.AssetError:
		if av, ok := e.Payload.(*swarm.AssetVisit); ok && av != nil {
			m.RecordAsset(av)
		}
	case events.QueuePoll:
		m.QueuePolls.Add(1)
	case events.LogOverflow:
		m.OverflowLogs.Add(1)
	case events.LogDropped:
		m.DroppedLogs.Add(1)
	case events.TerrainOnline:
		m.TerrainsOnline.Add(1)
	case events.TerrainDone:
		m.TerrainsOnline.Add(-1)
	}
}
