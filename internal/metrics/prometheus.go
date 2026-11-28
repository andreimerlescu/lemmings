// Package metrics implements the isolated Prometheus /metrics observer with
// synchronous loopback binding, DNS-rebinding host validation, and URL
// cardinality protection.
package metrics

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/andreimerlescu/lemmings/v2/internal/events"
	"github.com/andreimerlescu/lemmings/v2/internal/report"
	"github.com/andreimerlescu/lemmings/v2/internal/swarm"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const (
	maxURLLabelCardinality       = 999
	maxOperationLabelCardinality = 256
	maxBackendLabelCardinality   = 128
	maxLabelBytes                = 256
	overflowLabel                = "[other]"
)

// knownTLSCiphers is populated once at package init from Go's stdlib cipher
// suite tables and is strictly read-only thereafter (C2/R3).
var knownTLSCiphers = func() map[string]struct{} {
	m := make(map[string]struct{}, 32)
	for _, cs := range tls.CipherSuites() {
		m[cs.Name] = struct{}{}
	}
	for _, cs := range tls.InsecureCipherSuites() {
		m[cs.Name] = struct{}{}
	}
	return m
}()

// PrometheusObserver exposes 36 lemmings_* metrics on a loopback /metrics endpoint.
type PrometheusObserver struct {
	cfg      swarm.Config
	registry *prometheus.Registry
	server   *http.Server
	unsub    func()
	srvWg    sync.WaitGroup
	watchWg  sync.WaitGroup
	stopCh   chan struct{}
	stopOnce sync.Once
	mu       sync.Mutex // guards server, unsub, stopCh, addr
	addr     string

	// labelMu guards the bounded label cardinality sets and one-shot warning flags.
	// Never held across Prometheus metric calls or I/O.
	labelMu         sync.Mutex
	seenURLs        map[string]bool
	urlLabelCap     bool
	seenOps         map[string]bool
	opLabelCap      bool
	seenBackends    map[string]bool
	backendLabelCap bool

	alive               prometheus.Gauge
	completed           prometheus.Counter
	failed              prometheus.Counter
	visits              *prometheus.CounterVec
	failedVisits        prometheus.Counter
	cancelledVisits     prometheus.Counter
	visitDuration       *prometheus.HistogramVec
	bytesTotal          prometheus.Counter
	waitingRoom         prometheus.Counter
	waitingRoomDuration prometheus.Histogram
	terrainsOnline      prometheus.Gauge
	droppedLogs         prometheus.Counter
	overflowLogs        prometheus.Counter

	// v2.0 forensics, asset tier, Concert protocol & browser scout metrics.
	artifactsCaptured *prometheus.CounterVec
	artifactsDropped  *prometheus.CounterVec
	jsConsoleErrors   prometheus.Counter
	scoutsAlive       prometheus.Gauge
	assets            *prometheus.CounterVec
	assetDuration     prometheus.Histogram
	queuePolls        prometheus.Counter
	bans              *prometheus.CounterVec
	scoutVisits       *prometheus.CounterVec
	planLemmings      *prometheus.CounterVec
	rogueLemmings     prometheus.Counter

	// v2.1 capacity, protocol, streaming, load-balancer, rate, and TLS metrics.
	capacityCurrentConcurrency prometheus.Gauge
	capacityConfirmedMax       prometheus.Gauge
	capacityLevelP95Seconds    prometheus.Gauge
	capacityLevelRPS           prometheus.Gauge
	protocolOperations         *prometheus.CounterVec
	wsFrames                   *prometheus.CounterVec
	sseEvents                  prometheus.Counter
	lbBackendRequests          *prometheus.CounterVec
	rateTargetRPS              prometheus.Gauge
	rateDropped                prometheus.Counter
	latencyCorrected           prometheus.Histogram
	tlsHandshakes              *prometheus.CounterVec
}

// NewPrometheusObserver creates a PrometheusObserver backed by an isolated registry.
func NewPrometheusObserver(cfg swarm.Config) *PrometheusObserver {
	reg := prometheus.NewRegistry()
	o := &PrometheusObserver{
		cfg:          cfg,
		registry:     reg,
		seenURLs:     make(map[string]bool),
		seenOps:      make(map[string]bool),
		seenBackends: make(map[string]bool),
	}

	o.alive = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "lemmings_alive",
		Help: "Number of lemmings currently running.",
	})
	o.completed = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_completed_total",
		Help: "Total number of lemmings that completed their lifespan normally.",
	})
	o.failed = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_failed_total",
		Help: "Total number of lemmings that failed to start.",
	})
	o.visits = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "lemmings_visits_total",
		Help: "Total page visits by HTTP status class.",
	}, []string{"status_class"})
	o.visits.With(prometheus.Labels{"status_class": "000"}).Add(0)

	urlLabels := []string{"url"}
	if cfg.MetricsURLLabel == "none" {
		urlLabels = []string{}
	}
	o.visitDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "lemmings_visit_duration_seconds",
		Help:    "Visit latency distribution in seconds.",
		Buckets: prometheus.DefBuckets,
	}, urlLabels)
	if cfg.MetricsURLLabel == "none" {
		o.visitDuration.With(prometheus.Labels{})
	} else {
		o.visitDuration.With(prometheus.Labels{"url": ""})
	}

	o.bytesTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_bytes_total",
		Help: "Total bytes transferred across all visits.",
	})
	o.waitingRoom = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_waiting_room_total",
		Help: "Total number of waiting room stays.",
	})
	o.waitingRoomDuration = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "lemmings_waiting_room_duration_seconds",
		Help:    "Duration spent in waiting rooms before admission or expiry.",
		Buckets: prometheus.DefBuckets,
	})
	o.terrainsOnline = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "lemmings_terrains_online",
		Help: "Number of terrain goroutine groups currently active.",
	})
	o.droppedLogs = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_dropped_logs_total",
		Help: "LifeLogs dropped because both primary and overflow channels were full.",
	})
	o.overflowLogs = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_overflow_logs_total",
		Help: "LifeLogs routed to the overflow channel because primary was full.",
	})
	o.failedVisits = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_failed_visits_total",
		Help: "Page visits that failed transport, status, or page checks.",
	})
	o.cancelledVisits = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_cancelled_visits_total",
		Help: "Page visits cut short when a lemming's life or the run ended.",
	})
	o.artifactsCaptured = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "lemmings_artifacts_captured_total",
		Help: "Error forensic artifacts captured by capture mode.",
	}, []string{"mode"})
	o.artifactsDropped = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "lemmings_artifacts_dropped_total",
		Help: "Error forensic captures skipped or dropped by reason.",
	}, []string{"reason"})
	o.jsConsoleErrors = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_js_console_errors_total",
		Help: "Total JavaScript console errors and exceptions observed across captures.",
	})
	o.scoutsAlive = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "lemmings_scouts_alive",
		Help: "Number of live real-browser Scout lemmings currently active.",
	})
	o.assets = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "lemmings_assets_total",
		Help: "Total same-origin subresource asset fetches by class and HTTP status class.",
	}, []string{"class", "status_class"})
	o.assetDuration = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "lemmings_asset_duration_seconds",
		Help:    "Same-origin subresource asset fetch latency distribution in seconds.",
		Buckets: prometheus.DefBuckets,
	})
	o.queuePolls = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_queue_polls_total",
		Help: "Total waiting room queue status polls sent.",
	})
	o.bans = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "lemmings_bans_total",
		Help: "Total ban or rate-limit responses observed by HTTP status code.",
	}, []string{"status"})
	o.scoutVisits = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "lemmings_scout_visits_total",
		Help: "Total real-browser Scout page navigations by outcome.",
	}, []string{"outcome"})
	o.planLemmings = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "lemmings_plan_lemmings_total",
		Help: "Total plan lemmings completed by outcome.",
	}, []string{"outcome"})
	o.rogueLemmings = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_rogue_lemmings_total",
		Help: "Total rogue lemmings completed.",
	})
	o.capacityCurrentConcurrency = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "lemmings_capacity_current_concurrency",
		Help: "Current concurrency being tested in capacity mode.",
	})
	o.capacityConfirmedMax = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "lemmings_capacity_confirmed_max",
		Help: "Confirmed maximum concurrent lemmings found in capacity mode.",
	})
	o.capacityLevelP95Seconds = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "lemmings_capacity_level_p95_seconds",
		Help: "P95 latency in seconds of the most recent capacity level.",
	})
	o.capacityLevelRPS = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "lemmings_capacity_level_rps",
		Help: "Requests or visits per second of the most recent capacity level.",
	})
	o.protocolOperations = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "lemmings_protocol_operations_total",
		Help: "Total protocol operations by protocol, operation, and outcome.",
	}, []string{"protocol", "operation", "outcome"})
	o.wsFrames = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "lemmings_ws_frames_total",
		Help: "Total WebSocket frames transferred by direction.",
	}, []string{"direction"})
	o.sseEvents = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_sse_events_total",
		Help: "Total Server-Sent Events received across streams.",
	})
	o.lbBackendRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "lemmings_lb_backend_requests_total",
		Help: "Total requests routed to each observed load-balancer backend.",
	}, []string{"backend"})
	o.rateTargetRPS = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "lemmings_rate_target_rps",
		Help: "Configured open-model arrival rate target in requests per second.",
	})
	if cfg.IsRateMode() {
		o.rateTargetRPS.Set(nonNegativeFloat(cfg.Rate))
	}
	o.rateDropped = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "lemmings_rate_dropped_total",
		Help: "Total open-model arrival dispatches dropped due to worker pool saturation.",
	})
	o.latencyCorrected = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "lemmings_latency_corrected_seconds",
		Help:    "Coordinated-omission-corrected latency distribution in seconds.",
		Buckets: prometheus.DefBuckets,
	})
	o.tlsHandshakes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "lemmings_tls_handshakes_total",
		Help: "Total observed TLS handshakes by negotiated protocol version and cipher suite.",
	}, []string{"version", "cipher"})

	reg.MustRegister(
		o.alive, o.completed, o.failed, o.visits, o.failedVisits, o.cancelledVisits,
		o.visitDuration, o.bytesTotal, o.waitingRoom, o.waitingRoomDuration,
		o.terrainsOnline, o.droppedLogs, o.overflowLogs,
		o.artifactsCaptured, o.artifactsDropped, o.jsConsoleErrors, o.scoutsAlive,
		o.assets, o.assetDuration, o.queuePolls, o.bans, o.scoutVisits,
		o.planLemmings, o.rogueLemmings,
		o.capacityCurrentConcurrency, o.capacityConfirmedMax,
		o.capacityLevelP95Seconds, o.capacityLevelRPS,
		o.protocolOperations, o.wsFrames, o.sseEvents, o.lbBackendRequests,
		o.rateTargetRPS, o.rateDropped, o.latencyCorrected, o.tlsHandshakes,
	)
	return o
}

// Name satisfies swarm.Observer.
func (o *PrometheusObserver) Name() string { return "prometheus" }

// Registry exposes the isolated Prometheus registry for testing.
func (o *PrometheusObserver) Registry() *prometheus.Registry { return o.registry }

// Addr returns the bound TCP address after Attach succeeds.
func (o *PrometheusObserver) Addr() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.addr
}

// Attach subscribes to bus and synchronously binds 127.0.0.1:<MetricsPort> with
// a localOnly Host-header guard against DNS rebinding (SEC-04).
func (o *PrometheusObserver) Attach(ctx context.Context, bus *events.Bus) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	bindAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(o.cfg.MetricsPort))
	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		return fmt.Errorf("metrics listen %s: %w", bindAddr, err)
	}
	o.addr = ln.Addr().String()

	o.unsub = bus.Subscribe(events.Filter(
		o.handleEvent,
		events.SwarmStarted, events.SwarmDone,
		events.LemmingBorn, events.LemmingDied, events.LemmingFailed,
		events.VisitComplete, events.VisitError,
		events.AssetComplete, events.AssetError,
		events.WaitingRoom, events.QueuePoll,
		events.TerrainOnline, events.TerrainDone, events.LogDropped, events.LogOverflow,
		events.ArtifactCaptured, events.ArtifactDropped,
		events.ScoutStarted, events.ScoutVisit, events.ScoutDone,
		events.CapacityLevel, events.CapacityDone,
	))

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(o.registry, promhttp.HandlerOpts{
		EnableOpenMetrics: false,
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/metrics", http.StatusMovedPermanently)
	})

	srv := &http.Server{
		Handler:           localOnlyHost(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	o.server = srv
	stopCh := make(chan struct{})
	o.stopCh = stopCh
	o.stopOnce = sync.Once{}

	o.srvWg.Add(1)
	go func() {
		defer o.srvWg.Done()
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("prometheus observer server error: %v", err)
		}
	}()

	o.watchWg.Add(1)
	go func() {
		defer o.watchWg.Done()
		select {
		case <-ctx.Done():
			_ = o.stopServer()
		case <-stopCh:
		}
	}()
	return nil
}

func (o *PrometheusObserver) stopServer() error {
	o.mu.Lock()
	unsub := o.unsub
	o.unsub = nil
	srv := o.server
	o.server = nil
	o.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	var err error
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = srv.Shutdown(ctx)
		if err != nil {
			_ = srv.Close()
		}
	}
	o.srvWg.Wait()
	return err
}

// Detach unsubscribes from the bus, shuts down the HTTP server, and joins every goroutine.
func (o *PrometheusObserver) Detach() error {
	o.mu.Lock()
	stopCh := o.stopCh
	o.mu.Unlock()

	if stopCh != nil {
		o.stopOnce.Do(func() { close(stopCh) })
	}
	err := o.stopServer()
	o.watchWg.Wait()
	return err
}

func (o *PrometheusObserver) handleEvent(e events.Event) {
	if e.RateDropped > 0 {
		o.rateDropped.Add(float64(e.RateDropped))
	}
	switch e.Kind {
	case events.LemmingBorn:
		o.alive.Inc()
	case events.LemmingDied:
		o.alive.Dec()
		o.completed.Inc()
		switch e.Role {
		case swarm.RolePlan:
			outcome := "failed"
			if e.PlanPassed {
				outcome = "passed"
			}
			o.planLemmings.With(prometheus.Labels{"outcome": outcome}).Inc()
		case swarm.RoleRogue:
			o.rogueLemmings.Inc()
		}
	case events.LemmingFailed:
		o.failed.Inc()
	case events.VisitComplete, events.VisitError:
		o.recordVisit(e)
	case events.AssetComplete, events.AssetError:
		o.recordAsset(e)
	case events.WaitingRoom:
		o.waitingRoom.Inc()
		if e.Duration > 0 {
			o.waitingRoomDuration.Observe(e.Duration.Seconds())
		}
	case events.QueuePoll:
		o.queuePolls.Inc()
	case events.TerrainOnline:
		o.terrainsOnline.Inc()
	case events.TerrainDone:
		o.terrainsOnline.Dec()
	case events.LogDropped:
		o.droppedLogs.Inc()
	case events.LogOverflow:
		o.overflowLogs.Inc()
	case events.ArtifactCaptured:
		mode := e.CaptureMode
		if mode == "" {
			mode = "unknown"
		}
		o.artifactsCaptured.With(prometheus.Labels{"mode": mode}).Inc()
		if e.ConsoleErrors > 0 {
			o.jsConsoleErrors.Add(float64(e.ConsoleErrors))
		}
	case events.ArtifactDropped:
		reason := e.DropReason
		if reason == "" {
			reason = "unknown"
		}
		o.artifactsDropped.With(prometheus.Labels{"reason": reason}).Inc()
	case events.ScoutStarted:
		o.scoutsAlive.Inc()
	case events.ScoutVisit:
		outcome := "ok"
		if e.Failed {
			outcome = "failed"
		}
		o.scoutVisits.With(prometheus.Labels{"outcome": outcome}).Inc()
	case events.ScoutDone:
		o.scoutsAlive.Dec()
	case events.CapacityLevel:
		o.capacityCurrentConcurrency.Set(nonNegativeFloat(float64(e.Concurrency)))
		o.capacityLevelP95Seconds.Set(nonNegativeFloat(e.P95.Seconds()))
		o.capacityLevelRPS.Set(nonNegativeFloat(e.RPS))
	case events.CapacityDone:
		o.capacityConfirmedMax.Set(nonNegativeFloat(float64(e.Concurrency)))
	}
}

func (o *PrometheusObserver) recordVisit(e events.Event) {
	o.bytesTotal.Add(float64(e.BytesIn))
	if e.Protocol != "" || e.Operation != "" {
		outcome := "ok"
		switch {
		case e.Cancelled:
			outcome = "cancelled"
		case e.Failed || e.Kind == events.VisitError:
			outcome = "failed"
		}
		o.protocolOperations.With(prometheus.Labels{
			"protocol":  boundProtocol(e.Protocol),
			"operation": o.operationLabel(e.Operation),
			"outcome":   outcome,
		}).Inc()
	}
	if e.FramesSent > 0 {
		o.wsFrames.With(prometheus.Labels{"direction": "sent"}).Add(float64(e.FramesSent))
	}
	if e.FramesRecv > 0 {
		o.wsFrames.With(prometheus.Labels{"direction": "recv"}).Add(float64(e.FramesRecv))
	}
	if e.SSEEvents > 0 {
		o.sseEvents.Add(float64(e.SSEEvents))
	}
	if e.Backend != "" {
		if backend := o.backendLabel(e.Backend); backend != "" {
			o.lbBackendRequests.With(prometheus.Labels{"backend": backend}).Inc()
		}
	}
	if strings.TrimSpace(e.TLSVersion) != "" {
		o.tlsHandshakes.With(prometheus.Labels{
			"version": boundTLSVersion(e.TLSVersion),
			"cipher":  boundTLSCipher(e.TLSCipher),
		}).Inc()
	}
	if e.Cancelled {
		o.cancelledVisits.Inc()
		return
	}
	if e.Failed {
		o.failedVisits.Inc()
	}
	o.visits.With(prometheus.Labels{"status_class": report.StatusClass(e.StatusCode)}).Inc()

	if e.Banned {
		switch e.StatusCode {
		case http.StatusTooManyRequests:
			o.bans.With(prometheus.Labels{"status": "429"}).Inc()
		case http.StatusForbidden:
			o.bans.With(prometheus.Labels{"status": "403"}).Inc()
		}
	}

	if e.Duration > 0 {
		if o.cfg.MetricsURLLabel == "none" {
			o.visitDuration.With(prometheus.Labels{}).Observe(e.Duration.Seconds())
		} else {
			label := o.urlLabel(e.URL)
			o.visitDuration.With(prometheus.Labels{"url": label}).Observe(e.Duration.Seconds())
		}
	}
	if e.CorrectedLatency > 0 {
		o.latencyCorrected.Observe(e.CorrectedLatency.Seconds())
	}
}

func (o *PrometheusObserver) recordAsset(e events.Event) {
	class := e.AssetClass
	statusCode := e.StatusCode
	dur := e.Duration
	if av, ok := e.Payload.(*swarm.AssetVisit); ok && av != nil {
		if class == "" {
			class = av.Class
		}
		if statusCode == 0 {
			statusCode = av.StatusCode
		}
		if dur == 0 {
			dur = av.Duration
		}
	}
	o.assets.With(prometheus.Labels{
		"class":        boundAssetClass(class),
		"status_class": boundStatusClass(statusCode),
	}).Inc()
	if dur > 0 {
		o.assetDuration.Observe(dur.Seconds())
	}
}

func boundAssetClass(class string) string {
	switch strings.ToLower(strings.TrimSpace(class)) {
	case "style", "script", "image", "font", "audio", "video", "data":
		return strings.ToLower(strings.TrimSpace(class))
	default:
		return "other"
	}
}

func boundStatusClass(code int) string {
	switch {
	case code >= 200 && code < 300:
		return "2xx"
	case code >= 300 && code < 400:
		return "3xx"
	case code >= 400 && code < 500:
		return "4xx"
	case code >= 500 && code < 600:
		return "5xx"
	default:
		return "000"
	}
}

func boundProtocol(proto string) string {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "http":
		return "http"
	case "mcp":
		return "mcp"
	case "jsonrpc":
		return "jsonrpc"
	case "ws":
		return "ws"
	case "sse":
		return "sse"
	case "grpc":
		return "grpc"
	default:
		return "other"
	}
}

func boundTLSVersion(version string) string {
	switch strings.TrimSpace(version) {
	case "TLS 1.3":
		return "TLS 1.3"
	case "TLS 1.2":
		return "TLS 1.2"
	case "TLS 1.1":
		return "TLS 1.1"
	case "TLS 1.0":
		return "TLS 1.0"
	case "SSL 3.0":
		return "SSL 3.0"
	default:
		return "other"
	}
}

func boundTLSCipher(cipher string) string {
	c := strings.TrimSpace(cipher)
	if c == "" {
		return "unknown"
	}
	if _, ok := knownTLSCiphers[c]; ok {
		return c
	}
	return "other"
}

func nonNegativeFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}

func sanitizeLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	}
	if len(s) <= maxLabelBytes {
		return s
	}
	cut := 0
	for i := range s {
		if i > maxLabelBytes {
			break
		}
		cut = i
	}
	return s[:cut]
}

func (o *PrometheusObserver) operationLabel(rawOp string) string {
	op := sanitizeLabel(rawOp)
	if op == "" {
		return "unknown"
	}
	if op == overflowLabel {
		return overflowLabel
	}

	var shouldLog bool
	o.labelMu.Lock()
	if o.seenOps[op] {
		o.labelMu.Unlock()
		return op
	}
	if len(o.seenOps) >= maxOperationLabelCardinality {
		if !o.opLabelCap {
			o.opLabelCap = true
			shouldLog = true
		}
		o.labelMu.Unlock()
		if shouldLog {
			log.Printf("prometheus observer: operation label cardinality reached %d — recording additional operations as %q", maxOperationLabelCardinality, overflowLabel)
		}
		return overflowLabel
	}
	o.seenOps[op] = true
	o.labelMu.Unlock()
	return op
}

func (o *PrometheusObserver) backendLabel(rawBackend string) string {
	backend := sanitizeLabel(rawBackend)
	if backend == "" {
		return ""
	}
	if backend == overflowLabel {
		return overflowLabel
	}

	var shouldLog bool
	o.labelMu.Lock()
	if o.seenBackends[backend] {
		o.labelMu.Unlock()
		return backend
	}
	if len(o.seenBackends) >= maxBackendLabelCardinality {
		if !o.backendLabelCap {
			o.backendLabelCap = true
			shouldLog = true
		}
		o.labelMu.Unlock()
		if shouldLog {
			log.Printf("prometheus observer: backend label cardinality reached %d — recording additional backends as %q", maxBackendLabelCardinality, overflowLabel)
		}
		return overflowLabel
	}
	o.seenBackends[backend] = true
	o.labelMu.Unlock()
	return backend
}

func (o *PrometheusObserver) urlLabel(rawURL string) string {
	var label string
	switch o.cfg.MetricsURLLabel {
	case "full":
		label = rawURL
	case "path":
		parsed, err := url.Parse(rawURL)
		if err != nil || parsed.Path == "" {
			label = rawURL
		} else {
			label = parsed.Path
		}
	default:
		label = rawURL
	}

	var shouldLog bool
	o.labelMu.Lock()
	if o.seenURLs[label] {
		o.labelMu.Unlock()
		return label
	}
	if len(o.seenURLs) >= maxURLLabelCardinality {
		if !o.urlLabelCap {
			o.urlLabelCap = true
			shouldLog = true
		}
		o.labelMu.Unlock()
		if shouldLog {
			log.Printf("prometheus observer: url label cardinality reached %d — recording additional URLs as 'other'", maxURLLabelCardinality)
		}
		return "other"
	}
	o.seenURLs[label] = true
	o.labelMu.Unlock()
	return label
}

func localOnlyHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		switch strings.Trim(strings.ToLower(host), "[]") {
		case "localhost", "127.0.0.1", "::1":
			next.ServeHTTP(w, r)
		default:
			http.Error(w, "forbidden host", http.StatusForbidden)
		}
	})
}
