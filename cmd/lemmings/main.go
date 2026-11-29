// Command lemmings unleashes stateful simulated visitors onto an HTTP(S) origin,
// streams live error forensics (screenshots, JS console output, session state,
// cookie jar status, and extracted error bodies) into a hardened localhost admin
// portal, and delivers HTML, Markdown, and JSON reports with CI gates.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/andreimerlescu/figtree/v2"
	"github.com/andreimerlescu/lemmings/v2/internal/capacity"
	"github.com/andreimerlescu/lemmings/v2/internal/cli"
	"github.com/andreimerlescu/lemmings/v2/internal/dashboard"
	"github.com/andreimerlescu/lemmings/v2/internal/delivery"
	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/events"
	"github.com/andreimerlescu/lemmings/v2/internal/forensics"
	"github.com/andreimerlescu/lemmings/v2/internal/metrics"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/report"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"github.com/andreimerlescu/lemmings/v2/internal/swarm"
	"github.com/andreimerlescu/lemmings/v2/internal/version"
)

const (
	// CLI flag names and unique aliases (strictly verified collision-free).
	argHit, aliasHit                         = "hit", "h"
	argTerrain, aliasTerrain                 = "terrain", "t"
	argPack, aliasPack                       = "pack", "p"
	argLimit, aliasLimit                     = "limit", "l"
	argUntil, aliasUntil                     = "until", "u"
	argRamp, aliasRamp                       = "ramp", "r"
	argRampShape, aliasRampShape             = "ramp-shape", "rs"
	argCrawl, aliasCrawl                     = "crawl", "c"
	argCrawlDepth, aliasCrawlDepth           = "crawl-depth", "cd"
	argSaveTo, aliasSaveTo                   = "save-to", "s"
	argUniqueReport, aliasUniqueReport       = "unique-report", "ur"
	argReportName, aliasReportName           = "report-name", "rn"
	argDashboardPort, aliasDashboardPort     = "dashboard-port", "dp"
	argTTY                                   = "tty"
	argColor                                 = "color"
	argObserve, aliasObserve                 = "observe", "obs"
	argMetricsPort, aliasMetricsPort         = "metrics-port", "mp"
	argMetricsURLLabel, aliasMetricsURLLabel = "metrics-url-label", "mul"
	argVersion, aliasVersion                 = "version", "v"
	argSMTPHost, aliasSMTPHost               = "smtp-host", "sh"
	argSMTPPort, aliasSMTPPort               = "smtp-port", "sp"
	argSMTPFrom, aliasSMTPFrom               = "smtp-from", "sf"
	argSMTPUser, aliasSMTPUser               = "smtp-user", "su"
	argSMTPPassFile, aliasSMTPPassFile       = "smtp-pass-file", "spf"
	argSMTPPassStdin                         = "smtp-pass-stdin"
	argSMTPRequireTLS                        = "smtp-require-tls"
	argThinkMin, aliasThinkMin               = "think-min", "tmin"
	argThinkMax, aliasThinkMax               = "think-max", "tmax"
	argRequestTimeout, aliasRequestTimeout   = "request-timeout", "rt"
	argMaxBodyBytes, aliasMaxBodyBytes       = "max-body-bytes", "mbb"
	argMaxPages, aliasMaxPages               = "max-pages", "mpg"
	argNavigation, aliasNavigation           = "navigation", "nav"
	argStrictChecksum, aliasStrictChecksum   = "strict-checksum", "sc"
	argAssets                                = "assets"
	argAssetsPerPage                         = "assets-per-page"
	argPlan, aliasPlan                       = "plan", "pl"
	argMaxPlanItems, aliasMaxPlanItems       = "max-plan-items", "mpi"
	argRogueRate, aliasRogueRate             = "rogue-rate", "rr"
	argMinPlanPassRate, aliasMinPlanPassRate = "min-plan-pass-rate", "mppr"
	argTraceFile, aliasTraceFile             = "trace-file", "tf"
	argMaxFailureRate, aliasMaxFailureRate   = "max-failure-rate", "mfr"
	argP95Budget, aliasP95Budget             = "p95-budget", "p95"
	argMinQueueHeld, aliasMinQueueHeld       = "min-queue-held", "mqh"
	argMaxQueueWait, aliasMaxQueueWait       = "max-queue-wait", "mqw"

	// v2.0 forensics, scouts, admin review, and dry-run flags.
	argCapture                               = "capture"
	argCaptureMax, aliasCaptureMax           = "capture-max", "cmax"
	argCapturePerError, aliasCapturePerError = "capture-per-error", "cpe"
	argCaptureWorkers, aliasCaptureWorkers   = "capture-workers", "cw"
	argCaptureTimeout, aliasCaptureTimeout   = "capture-timeout", "ct"
	argCaptureFormat, aliasCaptureFormat     = "capture-format", "cf"
	argChromeBin                             = "chrome-bin"
	argCDPURL                                = "cdp-url"
	argAllowRemoteCDP                        = "allow-remote-cdp"
	argIncludeRemoteScreenshots              = "include-remote-screenshots"
	argScouts                                = "scouts"
	argRevealSessionCookies                  = "reveal-session-cookies"
	argReview                                = "review"
	argDryRun                                = "dry-run"

	// v2.1 multi-protocol, load-balancer, auth-file, and capacity flags.
	argProtocol, aliasProtocol             = "protocol", "proto"
	argTargetStrategy, aliasTargetStrategy = "target-strategy", "ts"
	argConnMode, aliasConnMode             = "conn-mode", "cm"
	argLBHeader, aliasLBHeader             = "lb-header", "lbh"
	argAuthBearerFile, aliasAuthBearerFile = "auth-bearer-file", "abf"
	argAuthBearerStdin                     = "auth-bearer-stdin"
	argHeaderFile, aliasHeaderFile         = "header-file", "hf"
	argMCPTransport                        = "mcp-transport"
	argMCPCmd                              = "mcp-cmd"
	argMCPEnv                              = "mcp-env"
	argMCPTools                            = "mcp-tools"
	argMCPArg                              = "mcp-arg"
	argMCPAllowWrites                      = "mcp-allow-writes"
	argMCPIncludeResources                 = "mcp-include-resources"
	argRPCMethod                           = "rpc-method"
	argRPCParams                           = "rpc-params"
	argWSMessage                           = "ws-message"
	argWSExpect                            = "ws-expect"
	argSSEMaxEvents                        = "sse-max-events"
	argSSEDuration                         = "sse-duration"
	argCapacity, aliasCapacity             = "capacity", "cap"
	argCapacityStart                       = "capacity-start"
	argCapacityMax                         = "capacity-max"
	argCapacityPrecision                   = "capacity-precision"
	argCapacityLevel                       = "capacity-level"
	argCapacityCooldown                    = "capacity-cooldown"
	argCapacityConfirm                     = "capacity-confirm"

	// v2.1 TLS/mTLS, gRPC, open-model arrival rate, and ergonomic alias flags.
	// Zero -tls-insecure flag (S9); private key is loaded from a 0600 file only (S4/S8).
	argTLSCert         = "tls-cert"
	argTLSKey          = "tls-key"
	argTLSCAFile       = "tls-ca-file"
	argTLSMinVersion   = "tls-min-version"
	argTLSServerName   = "tls-server-name"
	argGRPCMethod      = "grpc-method"
	argGRPCBody        = "grpc-body"
	argGRPCPlaintext   = "grpc-plaintext"
	argGRPCAllowWrites = "grpc-allow-writes"
	argRate            = "rate"
	argRateRamp        = "rate-ramp"
	argRateMaxWorkers  = "rate-max-workers"
	argVUs             = "vus"
	argDuration        = "duration"

	// Defaults.
	defaultHit             = "http://localhost:8080/"
	defaultTerrain         = int64(50)
	defaultPack            = int64(50)
	defaultLimit           = 100
	defaultUntil           = 30 * time.Second
	defaultRamp            = 5 * time.Minute
	defaultCrawl           = false
	defaultCrawlDepth      = 3
	defaultSaveTo          = "."
	defaultDashboardPort   = 4000
	defaultTTY             = true
	defaultObserve         = false
	defaultMetricsPort     = 9090
	defaultMetricsURLLabel = "path"
	defaultThinkMin        = 300 * time.Millisecond
	defaultThinkMax        = 1200 * time.Millisecond
	defaultCaptureMax      = 50
	defaultCapturePerError = 3
	defaultCaptureWorkers  = 2
	defaultCaptureTimeout  = 8 * time.Second
)

// Exit codes allow CI pipelines to distinguish operational errors from failed gates.
const (
	exitOK          = 0   // run (or compare) completed and all gates passed
	exitError       = 1   // configuration, indexing, browser setup, or delivery error
	exitGateFailed  = 2   // run completed but CI gate or regression threshold tripped
	exitInterrupted = 130 // stopped by SIGINT/SIGTERM during swarm run; partial report saved
)

var assureStringInSet = func(set ...string) figtree.FigValidatorFunc {
	return func(value any) error {
		v := figtree.NewFlesh(value)
		if v.IsString() {
			s := v.ToString()
			for _, allowed := range set {
				if s == allowed {
					return nil
				}
			}
			return fmt.Errorf("string must be one of %v, got %q", set, s)
		}
		return figtree.ErrInvalidType{Wanted: "String", Got: value}
	}
}

var assureHitSchemeOrEmpty = func(value any) error {
	v := figtree.NewFlesh(value)
	if !v.IsString() {
		return figtree.ErrInvalidType{Wanted: "String", Got: value}
	}
	s := strings.TrimSpace(v.ToString())
	if s == "" {
		return nil // cfg.Validate enforces -hit unless -mcp-cmd is supplied.
	}
	first := strings.TrimSpace(strings.Split(s, ",")[0])
	lower := strings.ToLower(first)
	for _, prefix := range []string{"http://", "https://", "ws://", "wss://", "grpc://", "grpcs://", "stdio://"} {
		if strings.HasPrefix(lower, prefix) {
			return nil
		}
	}
	return errors.New("target URL must start with http://, https://, ws://, wss://, grpc://, grpcs://, or stdio://")
}

var assureDurationNonNegative = func(value any) error {
	v := figtree.NewFlesh(value)
	if !v.IsDuration() {
		return figtree.ErrInvalidType{Wanted: "Duration", Got: value}
	}
	if v.ToDuration() < 0 {
		return fmt.Errorf("duration must not be negative, got %s", v.ToDuration())
	}
	return nil
}

type explicitFlags struct {
	hit      bool
	terrain  bool
	pack     bool
	limit    bool
	until    bool
	ramp     bool
	thinkMin bool
	thinkMax bool
	capture  bool
	vus      bool
	duration bool
	rate     bool
	rateRamp bool
	capacity bool
}

var boolFlagNames = map[string]bool{
	argCrawl:                    true,
	aliasCrawl:                  true,
	argStrictChecksum:           true,
	aliasStrictChecksum:         true,
	argAssets:                   true,
	argUniqueReport:             true,
	aliasUniqueReport:           true,
	argSMTPPassStdin:            true,
	argSMTPRequireTLS:           true,
	argAuthBearerStdin:          true,
	argCapture:                  true,
	argAllowRemoteCDP:           true,
	argIncludeRemoteScreenshots: true,
	argRevealSessionCookies:     true,
	argReview:                   true,
	argDryRun:                   true,
	argObserve:                  true,
	aliasObserve:                true,
	argVersion:                  true,
	aliasVersion:                true,
	argTTY:                      true,
	argColor:                    true,
	argMCPAllowWrites:           true,
	argMCPIncludeResources:      true,
	argGRPCPlaintext:            true,
	argGRPCAllowWrites:          true,
	argCapacity:                 true,
	aliasCapacity:               true,
	argCapacityConfirm:          true,
}

func normalizeSubcommandArgs(args []string) []string {
	if len(args) > 1 && args[1] == "capacity" {
		out := make([]string, 0, len(args)+1)
		out = append(out, args[0], "-capacity=true")
		out = append(out, args[2:]...)
		return out
	}
	return args
}

func scanExplicitFlags(args []string) explicitFlags {
	var ef explicitFlags
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		trimmed := strings.TrimPrefix(a, "--")
		if len(trimmed) == len(a) {
			trimmed = strings.TrimPrefix(a, "-")
		}
		name, _, hasEq := strings.Cut(trimmed, "=")
		switch name {
		case argHit, aliasHit:
			ef.hit = true
		case argTerrain, aliasTerrain:
			ef.terrain = true
		case argPack, aliasPack:
			ef.pack = true
		case argLimit, aliasLimit:
			ef.limit = true
		case argUntil, aliasUntil:
			ef.until = true
		case argRamp, aliasRamp:
			ef.ramp = true
		case argThinkMin, aliasThinkMin:
			ef.thinkMin = true
		case argThinkMax, aliasThinkMax:
			ef.thinkMax = true
		case argCapture:
			ef.capture = true
		case argVUs:
			ef.vus = true
		case argDuration:
			ef.duration = true
		case argRate:
			ef.rate = true
		case argRateRamp:
			ef.rateRamp = true
		case argCapacity, aliasCapacity:
			ef.capacity = true
		}
		if !hasEq && !boolFlagNames[name] {
			i++ // skip flag value token
		}
	}
	return ef
}

func parseCSVList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseMCPArgs(raw string) (map[string]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make(map[string]string, len(parts))
	for _, part := range parts {
		entry := strings.TrimSpace(part)
		if entry == "" {
			continue
		}
		k, v, ok := strings.Cut(entry, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, errors.New("-mcp-arg entries must use key=value form")
		}
		out[k] = strings.TrimSpace(v)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func configureDeliveryTargets(rep *report.Reporter, cfg swarm.Config, ui *cli.UI) error {
	for _, uri := range cfg.SaveTo {
		t, err := delivery.ParseTarget(uri, ui.PrintDelivered)
		if err != nil {
			return fmt.Errorf("invalid -save-to target %q: %w", uri, err)
		}
		if mt, ok := t.(*delivery.MailTarget); ok {
			delivery.ApplyFlagSMTPOverrides(mt, cfg)
			mt.SetIncludeScreenshots(cfg.IncludeRemoteScreenshots)
		}
		if st, ok := t.(*delivery.S3Target); ok {
			st.SetIncludeScreenshots(cfg.IncludeRemoteScreenshots)
		}
		rep.AddTarget(t)
	}
	return nil
}

func main() {
	os.Exit(run())
}

func run() int {
	if len(os.Args) > 1 && os.Args[1] == "compare" {
		return runCompare(os.Args[2:], os.Stdout, os.Stderr)
	}
	if len(os.Args) > 1 && os.Args[1] == "import" {
		return runImport(os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
	}
	os.Args = normalizeSubcommandArgs(os.Args)
	explicit := scanExplicitFlags(os.Args[1:])

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, showVersion, err := loadConfig(explicit)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config error:", err)
		return exitError
	}
	if showVersion {
		fmt.Println(version.String())
		return exitOK
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "config error:", err)
		return exitError
	}

	ui := cli.New(cfg, os.Stdout)

	// Initialize forensics capturer (pure-Go CDP Chromium or HTTP-only fallback).
	capturer, browserStatus, err := initCapturer(ctx, cfg, explicit.capture)
	if err != nil {
		fmt.Fprintln(os.Stderr, "forensics error:", err)
		return exitError
	}

	// Dry-run validates config, probes Chromium/CDP, indexes origin (or discovers MCP/gRPC), prints plan, and exits.
	if cfg.DryRun {
		defer func() { _ = capturer.Close() }()
		var (
			pool         *discovery.URLPool
			mcpWorkload  *protocol.MCPWorkload
			grpcWorkload *protocol.GRPCWorkload
		)
		if cfg.IsNonHTTP() {
			pool = staticPoolFromTargets(cfg)
			if cfg.Protocol == protocol.MCP && cfg.Plan == nil {
				mcpWorkload, err = discoverMCPOnce(ctx, cfg, ui.PrintProgress)
				if err != nil {
					if mcpWorkload != nil {
						ui.PrintMCPDiscovery(mcpWorkload)
					}
					fmt.Fprintf(os.Stderr, "dry-run mcp discovery error: %v\n", err)
					return exitError
				}
			}
			if cfg.Protocol == protocol.GRPC && cfg.Plan == nil && strings.TrimSpace(cfg.GRPCMethod) == "" {
				grpcWorkload, err = discoverGRPCOnce(ctx, cfg, ui.PrintProgress)
				if err != nil {
					if grpcWorkload != nil {
						ui.PrintGRPCDiscovery(grpcWorkload)
					}
					fmt.Fprintf(os.Stderr, "dry-run grpc discovery error: %v\n", err)
					return exitError
				}
			}
		} else {
			pool, err = discovery.BuildURLPool(ctx, firstTargetURL(cfg), discovery.BuildOptions{
				Crawl:      cfg.Crawl,
				CrawlDepth: cfg.CrawlDepth,
				TLSConfig:  cfg.TLSConfig,
				OnProgress: ui.PrintProgress,
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, "dry-run index error: %v\n", err)
				return exitError
			}
		}
		ui.PrintDryRunWithWorkloads(cfg, pool, browserStatus, mcpWorkload, grpcWorkload)
		return exitOK
	}

	if cfg.CapacityMode {
		return runCapacity(ctx, cfg, explicit, ui, capturer, browserStatus)
	}

	ui.PrintBootSummary(cfg, browserStatus)

	bus := events.NewBus()
	store := forensics.NewStore(cfg.CaptureMax, cfg.CapturePerError)
	coord := forensics.NewCoordinator(ctx, store, capturer, bus, forensics.CoordinatorConfig{
		Workers: cfg.CaptureWorkers,
		Queue:   max(cfg.CaptureMax*2, 64),
	})
	// Safety net if we exit early before normal DrainAndClose.
	drained := false
	defer func() {
		if !drained {
			drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = coord.DrainAndClose(drainCtx)
		}
	}()

	rep := report.New(cfg)
	rep.SetForensics(store)
	rep.SetDeliveryErrorHook(ui.PrintDeliveryError)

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

	sw, err := swarm.New(ctx, cfg, swarm.Options{
		Bus:        bus,
		Forensics:  coord,
		LifeSink:   rep,
		OnProgress: ui.PrintProgress,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "failed to initialize swarm:", err)
		return exitError
	}
	if w := sw.MCPWorkload(); w != nil {
		rep.SetMCPWorkload(w)
		ui.PrintMCPDiscovery(w)
	}
	if w := sw.GRPCWorkload(); w != nil {
		rep.SetGRPCWorkload(w)
		ui.PrintGRPCDiscovery(w)
	}

	rep.Attach(bus)

	// Generate dashboard token once here; Swarm never holds the raw token (SEC-05).
	rawToken, err := dashboard.GenerateToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, "failed to generate dashboard token:", err)
		return exitError
	}
	dash, err := dashboard.New(cfg, bus, sw.Metrics(), rawToken, rep, store)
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
		if err := sw.RegisterObserver(ctx, promObs); err != nil {
			fmt.Fprintln(os.Stderr, "prometheus observer error:", err)
			return exitError
		}
	}

	startedAt := time.Now()
	rep.MarkStarted(startedAt)
	dash.MarkStarted(startedAt)

	tickDone := make(chan struct{})
	var tickerWg sync.WaitGroup
	tickerWg.Add(1)
	go func() {
		defer tickerWg.Done()
		ui.Tick(ctx, tickDone, startedAt, sw.Metrics(), func() report.LiveStats {
			return rep.Live(0, 0)
		})
	}()

	runErr := sw.Run(ctx)
	close(tickDone)
	tickerWg.Wait()

	// Drain any in-flight screenshot captures using a fresh bounded context so
	// screenshots queued near the end (or before Ctrl-C) still land in the store.
	drainCtx, drainCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	_ = coord.DrainAndClose(drainCtx)
	drainCancel()
	drained = true

	if runErr != nil {
		fmt.Fprintln(os.Stderr, "swarm error:", runErr)
		return exitError
	}

	interrupted := ctx.Err() != nil

	// Optional post-run admin review hold mode: keep portal alive until the admin
	// clicks "Finalize & Write Report" or sends Ctrl-C.
	if cfg.ReviewMode && !interrupted {
		finCh := dash.EnterReviewMode()
		ui.PrintReviewPrompt(cfg.DashboardPort, store.Stats().Captured)
		select {
		case <-finCh:
		case <-ctx.Done():
		}
	}

	rep.MarkEnded(time.Now(), sw.Metrics())
	dash.Finish()

	result := rep.Result()
	ui.PrintFinalSummary(cfg, startedAt, sw.Metrics(), result)

	reportCtx, reportCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	deliveryErr := rep.Write(reportCtx)
	reportCancel()

	ui.PrintVerdict(result, interrupted)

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

func initCapturer(ctx context.Context, cfg swarm.Config, captureExplicit bool) (forensics.Capturer, string, error) {
	if !cfg.CaptureEnabled && cfg.Scouts == 0 {
		msg := "disabled (-capture=false; HTTP-only error forensics)"
		return forensics.NewHTTPFallbackCapturer(msg), msg, nil
	}
	explicitBrowser := strings.TrimSpace(cfg.CDPURL) != "" || strings.TrimSpace(cfg.ChromeBin) != ""
	if cfg.IsNonHTTP() && !captureExplicit && !explicitBrowser && cfg.Scouts == 0 {
		msg := fmt.Sprintf("HTTP-only error forensics (browser capture skipped for %s)", cfg.Protocol)
		return forensics.NewHTTPFallbackCapturer(msg), msg, nil
	}
	capCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cdp, err := forensics.NewCDPCapturer(capCtx, forensics.CDPOptions{
		ChromeBin:      cfg.ChromeBin,
		CDPURL:         cfg.CDPURL,
		AllowRemoteCDP: cfg.AllowRemoteCDP,
		Format:         cfg.CaptureFormat,
		Timeout:        cfg.CaptureTimeout,
	})
	if err == nil {
		return cdp, cdp.BrowserInfo(), nil
	}
	if explicitBrowser || cfg.Scouts > 0 {
		return nil, "", fmt.Errorf("headless browser required (%v)", err)
	}
	fallbackMsg := "HTTP-only fallback (no local Chrome/Chromium found)"
	return forensics.NewHTTPFallbackCapturer(fallbackMsg), fallbackMsg, nil
}

func runCompare(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	fs.SetOutput(stderr)

	maxFailDelta := fs.Float64("max-failure-delta", -1, "fail (exit 2) if failure rate increased by more than this share (0..1); negative disables")
	maxP95Delta := fs.Duration("max-p95-delta", 0, "fail (exit 2) if p95 latency increased by more than this duration; 0 disables")
	maxRescuedDrop := fs.Float64("max-rescued-drop", -1, "fail (exit 2) if rescued percentage dropped by more than this many points (0..100); negative disables")
	maxCapacityDrop := fs.Int("max-capacity-drop", -1, "fail (exit 2) if recommended max concurrency dropped by more than this many lemmings (>=0 enables; negative disables)")
	asJSON := fs.Bool("json", false, "output comparison as JSON")
	tty := fs.Bool("tty", true, "enable TTY formatting")
	color := fs.Bool("color", true, "enable color output")

	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: lemmings compare [flags] <baseline.json> <candidate.json>")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}
	if fs.NArg() != 2 {
		fs.Usage()
		return exitError
	}

	opts := report.CompareOptions{
		MaxFailureDelta: *maxFailDelta,
		MaxP95DeltaMS:   report.Millis(*maxP95Delta),
		MaxRescuedDrop:  *maxRescuedDrop,
	}
	if *maxCapacityDrop >= 0 {
		opts.CapacityDropGate = true
		opts.MaxCapacityDrop = *maxCapacityDrop
	}
	res, err := report.CompareFiles(fs.Arg(0), fs.Arg(1), opts)
	if err != nil {
		fmt.Fprintln(stderr, "compare error:", err)
		return exitError
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintln(stderr, "encode error:", err)
			return exitError
		}
	} else {
		ui := cli.New(swarm.Config{TTY: *tty, Color: *color}, stdout)
		ui.PrintCompare(res)
	}

	if res.Regressed {
		return exitGateFailed
	}
	return exitOK
}

func loadConfig(explicit explicitFlags) (swarm.Config, bool, error) {
	figs := figtree.Grow()

	figs.NewString(argHit, defaultHit, "Origin URL (or comma-separated pool: http(s)://, ws(s)://, grpc(s)://, or stdio://)").
		WithAlias(argHit, aliasHit).
		WithValidator(argHit, assureHitSchemeOrEmpty)

	figs.NewInt64(argTerrain, defaultTerrain, "Number of terrain goroutine groups").
		WithAlias(argTerrain, aliasTerrain).
		WithValidator(argTerrain, figtree.AssureInt64InRange(1, 10_000))

	figs.NewInt64(argPack, defaultPack, "Number of lemmings per terrain group").
		WithAlias(argPack, aliasPack).
		WithValidator(argPack, figtree.AssureInt64InRange(0, 100_000))

	figs.NewInt(argLimit, defaultLimit, "Semaphore ceiling for concurrent lemmings (-1 disables ceiling)").
		WithAlias(argLimit, aliasLimit).
		WithValidator(argLimit, figtree.AssureIntInRange(-1, 1_000_000))

	figs.NewDuration(argUntil, defaultUntil, "How long each lemming lives").
		WithAlias(argUntil, aliasUntil).
		WithValidator(argUntil, figtree.AssureDurationGreaterThan(0)).
		WithValidator(argUntil, figtree.AssureDurationLessThan(24*time.Hour))

	figs.NewDuration(argRamp, defaultRamp, "Duration to bring all terrain groups online").
		WithAlias(argRamp, aliasRamp).
		WithValidator(argRamp, figtree.AssureDurationLessThan(24*time.Hour))

	figs.NewString(argRampShape, swarm.RampLinear, "Terrain ramp curve: linear, fibonacci, or step").
		WithAlias(argRampShape, aliasRampShape).
		WithValidator(argRampShape, assureStringInSet(swarm.RampLinear, swarm.RampFibonacci, swarm.RampStep))

	figs.NewBool(argCrawl, defaultCrawl, "Crawl origin for links when sitemap unavailable").
		WithAlias(argCrawl, aliasCrawl)

	figs.NewInt(argCrawlDepth, defaultCrawlDepth, "How many links deep to crawl").
		WithAlias(argCrawlDepth, aliasCrawlDepth).
		WithValidator(argCrawlDepth, figtree.AssureIntInRange(1, 100))

	figs.NewDuration(argThinkMin, defaultThinkMin, "Minimum pause between pages (0 with -think-max 0 saturates)").
		WithAlias(argThinkMin, aliasThinkMin)

	figs.NewDuration(argThinkMax, defaultThinkMax, "Maximum pause between pages").
		WithAlias(argThinkMax, aliasThinkMax)

	figs.NewString(argNavigation, plan.NavigationLinks, "Page selection: links (follow page links) or random (pick from pool)").
		WithAlias(argNavigation, aliasNavigation).
		WithValidator(argNavigation, assureStringInSet(plan.NavigationLinks, plan.NavigationRandom))

	figs.NewString(argPlan, "", "YAML plan file, comma-separated list, or directory of *.yaml/*.yml user personas").
		WithAlias(argPlan, aliasPlan)

	figs.NewInt(argMaxPlanItems, plan.DefaultMaxPlanItems, "Maximum steps allowed per YAML plan (1..1000000)").
		WithAlias(argMaxPlanItems, aliasMaxPlanItems).
		WithValidator(argMaxPlanItems, figtree.AssureIntInRange(1, 1_000_000))

	figs.NewFloat64(argRogueRate, -1.0, "Fraction of lemmings wandering sitemap/crawled links instead of following -plan (-1=auto: 0.05 with -plan, 0 otherwise)").
		WithAlias(argRogueRate, aliasRogueRate).
		WithValidator(argRogueRate, figtree.AssureFloat64InRange(-1, 1))

	figs.NewFloat64(argMinPlanPassRate, -1.0, "CI gate: exit 2 if plan cohort pass share (0..1) falls below this; negative disables").
		WithAlias(argMinPlanPassRate, aliasMinPlanPassRate).
		WithValidator(argMinPlanPassRate, figtree.AssureFloat64InRange(-1, 1))

	figs.NewInt(argMaxPages, 0, "Pages per lemming before exit (0 browses until -until)").
		WithAlias(argMaxPages, aliasMaxPages).
		WithValidator(argMaxPages, figtree.AssureIntInRange(0, 1_000_000))

	figs.NewDuration(argRequestTimeout, swarm.DefaultRequestTimeout, "Timeout for a single request, including redirects and body").
		WithAlias(argRequestTimeout, aliasRequestTimeout).
		WithValidator(argRequestTimeout, figtree.AssureDurationGreaterThan(0))

	figs.NewInt64(argMaxBodyBytes, swarm.DefaultMaxBodyBytes, "Largest decoded response body read per page").
		WithAlias(argMaxBodyBytes, aliasMaxBodyBytes).
		WithValidator(argMaxBodyBytes, figtree.AssureInt64InRange(1, 64<<20))

	figs.NewBool(argStrictChecksum, false, "Fail a visit when its body differs from the body seen at index time").
		WithAlias(argStrictChecksum, aliasStrictChecksum)

	figs.NewBool(argAssets, false, "Fetch up to -assets-per-page uncached same-origin static assets per HTML page")

	figs.NewInt(argAssetsPerPage, swarm.DefaultAssetsPerPage, "Maximum uncached same-origin static assets fetched per HTML page when -assets is enabled (1..64)").
		WithValidator(argAssetsPerPage, figtree.AssureIntInRange(0, 64))

	figs.NewString(argTraceFile, "", "Write every visit to this new JSONL file (mode 0600, never overwrites)").
		WithAlias(argTraceFile, aliasTraceFile)

	figs.NewFloat64(argMaxFailureRate, -1, "CI gate: exit 2 if failure share (0..1) exceeds this; negative disables").
		WithAlias(argMaxFailureRate, aliasMaxFailureRate).
		WithValidator(argMaxFailureRate, figtree.AssureFloat64InRange(-1, 1))

	figs.NewDuration(argP95Budget, 0, "CI gate: exit 2 if p95 visit latency exceeds this; 0 disables").
		WithAlias(argP95Budget, aliasP95Budget)

	figs.NewInt64(argMinQueueHeld, 0, "CI gate: exit 2 if waiting-room held visits fall below this count; 0 disables").
		WithAlias(argMinQueueHeld, aliasMinQueueHeld).
		WithValidator(argMinQueueHeld, figtree.AssureInt64InRange(0, 1_000_000_000))

	figs.NewDuration(argMaxQueueWait, 0, "CI gate: exit 2 if p95 waiting-room wait duration exceeds this; 0 disables").
		WithAlias(argMaxQueueWait, aliasMaxQueueWait)

	figs.NewList(argSaveTo, []string{defaultSaveTo}, "Report destinations: comma-separated local paths, s3:// URIs, or mailto: URIs").
		WithAlias(argSaveTo, aliasSaveTo).
		WithValidator(argSaveTo, figtree.AssureListNotEmpty)

	figs.NewBool(argUniqueReport, false, "Include UTC timestamp in report filenames to avoid same-day overwrites").
		WithAlias(argUniqueReport, aliasUniqueReport)

	figs.NewString(argReportName, "", "Custom base slug for report filenames ([a-zA-Z0-9._-]+)").
		WithAlias(argReportName, aliasReportName)

	// SMTP configuration — password is NEVER accepted as a CLI flag (S4).
	figs.NewString(argSMTPHost, "", "SMTP server hostname (overrides LEMMINGS_SMTP_HOST)").
		WithAlias(argSMTPHost, aliasSMTPHost)

	figs.NewInt(argSMTPPort, 0, "SMTP server port (465=implicit TLS, else STARTTLS; overrides LEMMINGS_SMTP_PORT)").
		WithAlias(argSMTPPort, aliasSMTPPort).
		WithValidator(argSMTPPort, figtree.AssureIntInRange(0, 65535))

	figs.NewString(argSMTPUser, "", "SMTP username (overrides LEMMINGS_SMTP_USER)").
		WithAlias(argSMTPUser, aliasSMTPUser)

	figs.NewString(argSMTPPassFile, "", "Path to 0600 file containing SMTP password (or set LEMMINGS_SMTP_PASS_FILE / LEMMINGS_SMTP_PASS)").
		WithAlias(argSMTPPassFile, aliasSMTPPassFile)

	figs.NewBool(argSMTPPassStdin, false, "Read SMTP password from a single line on stdin")

	figs.NewBool(argSMTPRequireTLS, false, "Fail SMTP delivery if server does not negotiate TLS/STARTTLS (default true for remote hosts)")

	figs.NewString(argSMTPFrom, "", "SMTP from address (overrides LEMMINGS_SMTP_FROM)").
		WithAlias(argSMTPFrom, aliasSMTPFrom)

	// Forensics, CDP screenshots, Scouts, Admin Review, Dry Run.
	figs.NewBool(argCapture, true, "Capture live error forensics & screenshots via headless Chromium when available")

	figs.NewInt(argCaptureMax, defaultCaptureMax, "Maximum error artifacts captured per run (1..500)").
		WithAlias(argCaptureMax, aliasCaptureMax).
		WithValidator(argCaptureMax, figtree.AssureIntInRange(1, 500))

	figs.NewInt(argCapturePerError, defaultCapturePerError, "Maximum artifacts captured per unique error fingerprint (1..50)").
		WithAlias(argCapturePerError, aliasCapturePerError).
		WithValidator(argCapturePerError, figtree.AssureIntInRange(1, 50))

	figs.NewInt(argCaptureWorkers, defaultCaptureWorkers, "Concurrent headless browser capture workers (1..8)").
		WithAlias(argCaptureWorkers, aliasCaptureWorkers).
		WithValidator(argCaptureWorkers, figtree.AssureIntInRange(1, 8))

	figs.NewDuration(argCaptureTimeout, defaultCaptureTimeout, "Timeout per browser error capture").
		WithAlias(argCaptureTimeout, aliasCaptureTimeout).
		WithValidator(argCaptureTimeout, figtree.AssureDurationGreaterThan(0))

	figs.NewString(argCaptureFormat, swarm.CaptureFormatJPEG, "Screenshot format: jpeg or png").
		WithAlias(argCaptureFormat, aliasCaptureFormat).
		WithValidator(argCaptureFormat, assureStringInSet(swarm.CaptureFormatJPEG, swarm.CaptureFormatPNG))

	figs.NewString(argChromeBin, "", "Explicit path to local Chrome/Chromium executable (overrides auto-detection)")

	figs.NewString(argCDPURL, "", "Remote Chrome DevTools Protocol ws:// or http:// endpoint instead of local Chrome")

	figs.NewBool(argAllowRemoteCDP, false, "Allow non-loopback -cdp-url endpoints (cloud metadata and link-local IPs remain blocked)")

	figs.NewBool(argIncludeRemoteScreenshots, false, "Include unscrubbed error screenshots in remote reports (mailto: and s3:// targets); local reports and Admin Portal always include screenshots")

	figs.NewInt(argScouts, 0, "Real-browser Scout lemmings running alongside HTTP swarm to catch JS/render errors (0..8)").
		WithValidator(argScouts, figtree.AssureIntInRange(0, 8))

	figs.NewBool(argRevealSessionCookies, false, "Allow authenticated localhost portal to inspect raw session cookie values (never saved to reports)")

	figs.NewBool(argReview, false, "Keep Admin Portal open after swarm ends until Finalize & Write Report is clicked")

	figs.NewBool(argDryRun, false, "Validate config, index target URL pool, probe browser, and exit without sending swarm load")

	figs.NewInt(argDashboardPort, defaultDashboardPort, "Loopback port for the live Admin Portal").
		WithAlias(argDashboardPort, aliasDashboardPort).
		WithValidator(argDashboardPort, figtree.AssureIntInRange(1024, 65535))

	figs.NewBool(argObserve, defaultObserve, "Enable Prometheus /metrics exporter on -metrics-port").
		WithAlias(argObserve, aliasObserve)

	figs.NewInt(argMetricsPort, defaultMetricsPort, "Loopback port for Prometheus /metrics").
		WithAlias(argMetricsPort, aliasMetricsPort).
		WithValidator(argMetricsPort, figtree.AssureIntInRange(1024, 65535))

	figs.NewString(argMetricsURLLabel, defaultMetricsURLLabel, "URL label granularity on visit duration histogram: full, path, or none").
		WithAlias(argMetricsURLLabel, aliasMetricsURLLabel).
		WithValidator(argMetricsURLLabel, assureStringInSet("full", "path", "none"))

	// v2.1 multi-protocol, load-balancer, auth-file, TLS/mTLS, gRPC, arrival-rate, and capacity flags (S4: never raw secret flags).
	figs.NewString(argProtocol, protocol.Auto, "Target protocol: auto, http, mcp, jsonrpc, ws, sse, or grpc").
		WithAlias(argProtocol, aliasProtocol).
		WithValidator(argProtocol, assureStringInSet(protocol.Auto, protocol.HTTP, protocol.MCP, protocol.JSONRPC, protocol.WS, protocol.SSE, protocol.GRPC))

	figs.NewString(argTargetStrategy, swarm.TargetStrategyRoundRobin, "Multi-target selection strategy: round-robin, random, or sticky-lemming").
		WithAlias(argTargetStrategy, aliasTargetStrategy).
		WithValidator(argTargetStrategy, assureStringInSet(swarm.TargetStrategyRoundRobin, swarm.TargetStrategyRandom, swarm.TargetStrategyStickyLemming))

	figs.NewString(argConnMode, swarm.ConnModeReuse, "HTTP connection mode: reuse (keep-alive/H2), fresh (new TCP per request), or http1").
		WithAlias(argConnMode, aliasConnMode).
		WithValidator(argConnMode, assureStringInSet(swarm.ConnModeReuse, swarm.ConnModeFresh, swarm.ConnModeHTTP1))

	figs.NewString(argLBHeader, "", "Comma-separated response headers identifying load-balancer backends (e.g. X-Served-By,Fly-Machine-ID)").
		WithAlias(argLBHeader, aliasLBHeader)

	figs.NewString(argAuthBearerFile, "", "Path to 0600 file containing Bearer auth token (or set LEMMINGS_AUTH_BEARER_FILE / LEMMINGS_AUTH_BEARER)").
		WithAlias(argAuthBearerFile, aliasAuthBearerFile)

	figs.NewBool(argAuthBearerStdin, false, "Read Bearer auth token from stdin (cannot be combined with -smtp-pass-stdin)")

	figs.NewString(argHeaderFile, "", "Path to 0600 file containing extra Key: Value request headers (or set LEMMINGS_HEADER_FILE)").
		WithAlias(argHeaderFile, aliasHeaderFile)

	figs.NewString(argMCPTransport, protocol.MCPAuto, "MCP transport: auto, streamable-http, legacy-sse, or stdio").
		WithValidator(argMCPTransport, assureStringInSet(protocol.MCPAuto, protocol.MCPStreamableHTTP, protocol.MCPLegacySSE, protocol.MCPStdio))

	figs.NewString(argMCPCmd, "", "Command line for stdio MCP server subprocess (parsed directly without a shell)")
	figs.NewString(argMCPEnv, "", "Comma-separated host environment variable names allowed into stdio MCP child process")
	figs.NewString(argMCPTools, "", "Comma-separated MCP tool allowlist for auto-discovery")
	figs.NewString(argMCPArg, "", "Comma-separated key=value argument hints for MCP auto-discovery")
	figs.NewBool(argMCPAllowWrites, false, "Allow mutating/destructive MCP tools during auto-discovery (default read-only safe mode)")
	figs.NewBool(argMCPIncludeResources, false, "Also discover and exercise MCP resources/read endpoints during auto-discovery")

	figs.NewString(argRPCMethod, "", "JSON-RPC 2.0 method name for quick -protocol jsonrpc runs")
	figs.NewString(argRPCParams, "", "JSON-encoded params payload for quick -protocol jsonrpc runs")
	figs.NewString(argWSMessage, "", "Message payload to send per exchange in quick -protocol ws runs")
	figs.NewString(argWSExpect, "", "Expected response substring in quick -protocol ws runs")

	figs.NewInt(argSSEMaxEvents, 0, "Maximum SSE events to read per visit (0..1000000)").
		WithValidator(argSSEMaxEvents, figtree.AssureIntInRange(0, 1_000_000))

	figs.NewDuration(argSSEDuration, 0, "Maximum duration to hold an SSE stream per visit (0 disables)").
		WithValidator(argSSEDuration, assureDurationNonNegative)

	// Strict TLS 1.2/1.3 & mTLS flags (zero -tls-insecure flag by design; S4/S8/S9).
	figs.NewString(argTLSCert, "", "Path to client certificate PEM file for mutual TLS (requires -tls-key)")
	figs.NewString(argTLSKey, "", "Path to mode-0600 client private key PEM file for mutual TLS (requires -tls-cert)")
	figs.NewString(argTLSCAFile, "", "Path to custom PEM CA bundle appended to system roots")
	figs.NewString(argTLSMinVersion, "", "Minimum TLS protocol version enforced on outbound handshakes: 1.2 (default) or 1.3").
		WithValidator(argTLSMinVersion, assureStringInSet("", discovery.TLSVersion12, discovery.TLSVersion13))
	figs.NewString(argTLSServerName, "", "Override TLS SNI and server certificate hostname verification")

	// Native gRPC flags (Server Reflection v1/v1alpha; grpcs:// TLS default).
	figs.NewString(argGRPCMethod, "", "gRPC RPC method in pkg.Service/Method format for quick -protocol grpc runs")
	figs.NewString(argGRPCBody, "", "JSON request payload for quick -grpc-method runs (defaults to {})")
	figs.NewBool(argGRPCPlaintext, false, "Explicit opt-in required to dial plaintext grpc:// targets (default fails closed; prefer grpcs://)")
	figs.NewBool(argGRPCAllowWrites, false, "Include non-read-only unary gRPC methods during reflection auto-discovery")

	// Open-model arrival-rate pacing flags.
	figs.NewString(argRate, "", "Open-model constant arrival rate (e.g. 200/s, 120/m, 3600/h, or 50; cannot combine with -rate-ramp)")
	figs.NewString(argRateRamp, "", "Open-model linear arrival-rate ramp <start>:<end> over -until/-duration (e.g. 50/s:500/s)")
	figs.NewInt(argRateMaxWorkers, 0, "Worker pool cap for open-model arrival-rate mode (0=auto, 1..32768)").
		WithValidator(argRateMaxWorkers, figtree.AssureIntInRange(0, 32768))

	// Ergonomic shorthand aliases for closed-loop VUs and duration.
	figs.NewInt64(argVUs, 0, "Virtual users shorthand: maps to -terrain 1 -pack N -limit N -ramp 0s (1..100000)").
		WithValidator(argVUs, figtree.AssureInt64InRange(0, 100_000))
	figs.NewDuration(argDuration, 0, "Alias for -until (lifespan or open-model arrival window duration; < 24h)").
		WithValidator(argDuration, assureDurationNonNegative).
		WithValidator(argDuration, figtree.AssureDurationLessThan(24*time.Hour))

	figs.NewBool(argCapacity, false, "Enable automated host capacity search mode (equivalent to 'lemmings capacity')").
		WithAlias(argCapacity, aliasCapacity)

	figs.NewInt(argCapacityStart, capacity.DefaultStart, "Starting concurrency level for capacity search (1..100000)").
		WithValidator(argCapacityStart, figtree.AssureIntInRange(1, 100_000))

	figs.NewInt(argCapacityMax, capacity.DefaultMax, "Maximum concurrency ceiling for capacity search (1..100000)").
		WithValidator(argCapacityMax, figtree.AssureIntInRange(1, 100_000))

	figs.NewInt(argCapacityPrecision, capacity.DefaultPrecision, "Binary-search stopping precision for capacity mode (1..1000)").
		WithValidator(argCapacityPrecision, figtree.AssureIntInRange(1, 1_000))

	figs.NewDuration(argCapacityLevel, capacity.DefaultLevelDuration, "Probe duration per concurrency level in capacity mode").
		WithValidator(argCapacityLevel, figtree.AssureDurationGreaterThan(0))

	figs.NewDuration(argCapacityCooldown, capacity.DefaultCooldown, "Cooldown pause between consecutive capacity probe levels").
		WithValidator(argCapacityCooldown, assureDurationNonNegative)

	figs.NewBool(argCapacityConfirm, true, "Re-run the winning concurrency level once to confirm stability in capacity mode")

	figs.NewBool(argVersion, false, "Show version").WithAlias(argVersion, aliasVersion)
	figs.NewBool(argTTY, defaultTTY, "Use carriage return for live STDOUT updates (set false for CI)")
	figs.NewBool(argColor, true, "Color terminal output (also disabled by NO_COLOR or -tty=false)")

	if problems := figs.Problems(); len(problems) > 0 {
		return swarm.Config{}, false, errors.Join(problems...)
	}
	if err := figs.Load(); err != nil {
		return swarm.Config{}, false, fmt.Errorf("failed to load configuration: %w", err)
	}
	if *figs.Bool(argVersion) {
		return swarm.Config{}, true, nil
	}

	if *figs.Bool(argAuthBearerStdin) && *figs.Bool(argSMTPPassStdin) {
		return swarm.Config{}, false, errors.New("-auth-bearer-stdin and -smtp-pass-stdin cannot both be enabled")
	}

	smtpPass, _, err := secrets.ResolveOptional(
		*figs.String(argSMTPPassFile),
		"LEMMINGS_SMTP_PASS",
		*figs.Bool(argSMTPPassStdin),
		os.Stdin,
	)
	if err != nil {
		return swarm.Config{}, false, fmt.Errorf("smtp password: %w", err)
	}

	authBearer, _, err := secrets.ResolveOptional(
		*figs.String(argAuthBearerFile),
		"LEMMINGS_AUTH_BEARER",
		*figs.Bool(argAuthBearerStdin),
		os.Stdin,
	)
	if err != nil {
		return swarm.Config{}, false, fmt.Errorf("auth bearer: %w", err)
	}

	var extraHeaders []secrets.Header
	headerFile := strings.TrimSpace(*figs.String(argHeaderFile))
	if headerFile == "" {
		headerFile = strings.TrimSpace(os.Getenv("LEMMINGS_HEADER_FILE"))
	}
	if headerFile != "" {
		extraHeaders, err = secrets.LoadHeadersFile(headerFile)
		if err != nil {
			return swarm.Config{}, false, fmt.Errorf("header file: %w", err)
		}
	}

	mcpArgs, err := parseMCPArgs(*figs.String(argMCPArg))
	if err != nil {
		return swarm.Config{}, false, err
	}

	hit := *figs.String(argHit)
	mcpCmd := *figs.String(argMCPCmd)
	if !explicit.hit && strings.TrimSpace(mcpCmd) != "" && hit == defaultHit && os.Getenv("HIT") == "" {
		hit = "stdio://local"
	}

	failureRate := *figs.Float64(argMaxFailureRate)
	minPlanPass := *figs.Float64(argMinPlanPassRate)
	cfg := swarm.Config{
		Hit:                      hit,
		Terrain:                  *figs.Int64(argTerrain),
		Pack:                     *figs.Int64(argPack),
		Limit:                    *figs.Int(argLimit),
		Until:                    *figs.Duration(argUntil),
		Ramp:                     *figs.Duration(argRamp),
		RampShape:                *figs.String(argRampShape),
		Crawl:                    *figs.Bool(argCrawl),
		CrawlDepth:               *figs.Int(argCrawlDepth),
		SaveTo:                   delivery.SaveTargets(*figs.List(argSaveTo), os.Getenv("LEMMINGS_SAVE_TO")),
		UniqueReport:             *figs.Bool(argUniqueReport),
		ReportName:               *figs.String(argReportName),
		SMTPHost:                 *figs.String(argSMTPHost),
		SMTPPort:                 *figs.Int(argSMTPPort),
		SMTPUser:                 *figs.String(argSMTPUser),
		SMTPPass:                 smtpPass,
		SMTPFrom:                 *figs.String(argSMTPFrom),
		SMTPRequireTLS:           *figs.Bool(argSMTPRequireTLS),
		DashboardPort:            *figs.Int(argDashboardPort),
		TTY:                      *figs.Bool(argTTY),
		Color:                    *figs.Bool(argColor),
		Version:                  version.Raw(),
		Observe:                  *figs.Bool(argObserve),
		MetricsPort:              *figs.Int(argMetricsPort),
		MetricsURLLabel:          *figs.String(argMetricsURLLabel),
		ThinkMin:                 *figs.Duration(argThinkMin),
		ThinkMax:                 *figs.Duration(argThinkMax),
		RequestTimeout:           *figs.Duration(argRequestTimeout),
		MaxBodyBytes:             *figs.Int64(argMaxBodyBytes),
		MaxPages:                 *figs.Int(argMaxPages),
		Navigation:               *figs.String(argNavigation),
		StrictChecksum:           *figs.Bool(argStrictChecksum),
		Assets:                   *figs.Bool(argAssets),
		AssetsPerPage:            *figs.Int(argAssetsPerPage),
		PlanFile:                 *figs.String(argPlan),
		MaxPlanItems:             *figs.Int(argMaxPlanItems),
		RogueRate:                *figs.Float64(argRogueRate),
		TraceFile:                *figs.String(argTraceFile),
		CaptureEnabled:           *figs.Bool(argCapture),
		CaptureMax:               *figs.Int(argCaptureMax),
		CapturePerError:          *figs.Int(argCapturePerError),
		CaptureWorkers:           *figs.Int(argCaptureWorkers),
		CaptureTimeout:           *figs.Duration(argCaptureTimeout),
		CaptureFormat:            *figs.String(argCaptureFormat),
		ChromeBin:                *figs.String(argChromeBin),
		CDPURL:                   *figs.String(argCDPURL),
		AllowRemoteCDP:           *figs.Bool(argAllowRemoteCDP),
		IncludeRemoteScreenshots: *figs.Bool(argIncludeRemoteScreenshots),
		Scouts:                   *figs.Int(argScouts),
		RevealSessionCookies:     *figs.Bool(argRevealSessionCookies),
		ReviewMode:               *figs.Bool(argReview),
		DryRun:                   *figs.Bool(argDryRun),
		FailureGate:              failureRate >= 0,
		MaxFailureRate:           max(failureRate, 0),
		P95Budget:                *figs.Duration(argP95Budget),
		PlanPassGate:             minPlanPass >= 0,
		MinPlanPassRate:          max(minPlanPass, 0),
		MinQueueHeld:             *figs.Int64(argMinQueueHeld),
		MaxQueueWait:             *figs.Duration(argMaxQueueWait),
		TargetStrategy:           *figs.String(argTargetStrategy),
		ConnMode:                 *figs.String(argConnMode),
		LBHeaders:                parseCSVList(*figs.String(argLBHeader)),
		AuthBearer:               authBearer,
		ExtraHeaders:             extraHeaders,
		TLSCertFile:              *figs.String(argTLSCert),
		TLSKeyFile:               *figs.String(argTLSKey),
		TLSCAFile:                *figs.String(argTLSCAFile),
		TLSMinVersion:            *figs.String(argTLSMinVersion),
		TLSServerName:            *figs.String(argTLSServerName),
		Protocol:                 *figs.String(argProtocol),
		MCPTransport:             *figs.String(argMCPTransport),
		MCPCmd:                   mcpCmd,
		MCPEnv:                   parseCSVList(*figs.String(argMCPEnv)),
		MCPTools:                 parseCSVList(*figs.String(argMCPTools)),
		MCPArgs:                  mcpArgs,
		MCPAllowWrites:           *figs.Bool(argMCPAllowWrites),
		MCPIncludeResources:      *figs.Bool(argMCPIncludeResources),
		RPCMethod:                *figs.String(argRPCMethod),
		RPCParams:                *figs.String(argRPCParams),
		WSMessage:                *figs.String(argWSMessage),
		WSExpect:                 *figs.String(argWSExpect),
		SSEMaxEvents:             *figs.Int(argSSEMaxEvents),
		SSEDuration:              *figs.Duration(argSSEDuration),
		GRPCMethod:               *figs.String(argGRPCMethod),
		GRPCBody:                 *figs.String(argGRPCBody),
		GRPCPlaintext:            *figs.Bool(argGRPCPlaintext),
		GRPCAllowWrites:          *figs.Bool(argGRPCAllowWrites),
		RateMaxWorkers:           *figs.Int(argRateMaxWorkers),
		CapacityMode:             *figs.Bool(argCapacity),
		CapacityStart:            *figs.Int(argCapacityStart),
		CapacityMax:              *figs.Int(argCapacityMax),
		CapacityPrecision:        *figs.Int(argCapacityPrecision),
		CapacityLevel:            *figs.Duration(argCapacityLevel),
		CapacityCooldown:         *figs.Duration(argCapacityCooldown),
		CapacityConfirm:          *figs.Bool(argCapacityConfirm),
	}
	if err := applyCLIExtensions(
		&cfg,
		explicit,
		*figs.Int64(argVUs),
		*figs.Duration(argDuration),
		*figs.String(argRate),
		*figs.String(argRateRamp),
	); err != nil {
		return swarm.Config{}, false, err
	}
	if cfg.Assets && (cfg.AssetsPerPage < 1 || cfg.AssetsPerPage > 64) {
		return swarm.Config{}, false, fmt.Errorf("-assets-per-page must be 1..64 when -assets is enabled, got %d", cfg.AssetsPerPage)
	}
	return cfg, false, nil
}

// applyCLIExtensions parses open-model arrival-rate specs (-rate / -rate-ramp)
// and resolves the ergonomic -vus and -duration aliases while failing closed on
// conflicting flag combinations.
func applyCLIExtensions(
	cfg *swarm.Config,
	explicit explicitFlags,
	vus int64,
	duration time.Duration,
	rateRaw string,
	rateRampRaw string,
) error {
	rateRaw = strings.TrimSpace(rateRaw)
	rateRampRaw = strings.TrimSpace(rateRampRaw)
	hasRate := explicit.rate || rateRaw != ""
	hasRateRamp := explicit.rateRamp || rateRampRaw != ""

	if hasRate && hasRateRamp {
		return errors.New("-rate and -rate-ramp cannot both be specified")
	}
	if hasRate {
		rps, err := swarm.ParseRateSpec(rateRaw)
		if err != nil {
			return fmt.Errorf("-rate: %w", err)
		}
		cfg.Rate = rps
	}
	if hasRateRamp {
		startRPS, endRPS, err := swarm.ParseRateRampSpec(rateRampRaw)
		if err != nil {
			return fmt.Errorf("-rate-ramp: %w", err)
		}
		cfg.Rate = startRPS
		cfg.RateEnd = endRPS
	}

	hasDuration := explicit.duration || duration > 0
	if hasDuration {
		if explicit.until {
			return errors.New("-duration cannot be combined with -until")
		}
		if duration <= 0 {
			return fmt.Errorf("-duration must be positive, got %s", duration)
		}
		if duration >= 24*time.Hour {
			return fmt.Errorf("-duration must be less than 24h, got %s", duration)
		}
		cfg.Until = duration
	}

	hasVUs := explicit.vus || vus > 0
	if hasVUs {
		if vus < 1 || vus > 100_000 {
			return fmt.Errorf("-vus must be 1..100000, got %d", vus)
		}
		if explicit.terrain {
			return errors.New("-vus cannot be combined with -terrain")
		}
		if explicit.pack {
			return errors.New("-vus cannot be combined with -pack")
		}
		if explicit.limit {
			return errors.New("-vus cannot be combined with -limit")
		}
		if hasRate {
			return errors.New("-vus cannot be combined with -rate")
		}
		if hasRateRamp {
			return errors.New("-vus cannot be combined with -rate-ramp")
		}
		if explicit.capacity || cfg.CapacityMode {
			return errors.New("-vus cannot be combined with -capacity")
		}
		cfg.Terrain = 1
		cfg.Pack = vus
		cfg.Limit = int(vus)
		if !explicit.ramp {
			cfg.Ramp = 0
		}
	}

	return nil
}
