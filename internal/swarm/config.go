// Package swarm implements Lemmings' core load simulation bounded context:
// Swarm orchestration, Terrain goroutine groups, stateful Lemming visitors
// with isolated InspectingJar cookie jars, configurable ramp shapes, and exact
// atomic Metrics.
package swarm

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
)

// Ramp shapes supported by -ramp-shape.
const (
	RampLinear    = "linear"
	RampFibonacci = "fibonacci"
	RampStep      = "step"
)

// Target selection strategies supported by -target-strategy.
const (
	TargetStrategyRoundRobin    = "round-robin"
	TargetStrategyRandom        = "random"
	TargetStrategyStickyLemming = "sticky-lemming"
)

// HTTP connection modes supported by -conn-mode.
const (
	ConnModeReuse = "reuse"
	ConnModeFresh = "fresh"
	ConnModeHTTP1 = "http1"
)

// Capture image formats supported by -capture-format.
const (
	CaptureFormatJPEG = "jpeg"
	CaptureFormatPNG  = "png"
)

// DefaultAssetsPerPage bounds the number of uncached same-origin assets fetched
// per HTML page visit when -assets is enabled.
const DefaultAssetsPerPage = 8

var validReportSlug = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// DefaultConfig returns a Config populated with safe default values.
func DefaultConfig() Config {
	return Config{
		Terrain:                  1,
		Pack:                     1,
		Limit:                    1,
		Until:                    time.Minute,
		RampShape:                RampLinear,
		TargetStrategy:           TargetStrategyRoundRobin,
		ConnMode:                 ConnModeReuse,
		Protocol:                 protocol.Auto,
		MCPTransport:             protocol.MCPAuto,
		RequestTimeout:           DefaultRequestTimeout,
		MaxBodyBytes:             DefaultMaxBodyBytes,
		Navigation:               plan.NavigationLinks,
		Assets:                   false,
		AssetsPerPage:            DefaultAssetsPerPage,
		MaxPlanItems:             plan.DefaultMaxPlanItems,
		RogueRate:                -1,
		CaptureMax:               50,
		CapturePerError:          3,
		CaptureWorkers:           2,
		CaptureTimeout:           8 * time.Second,
		CaptureFormat:            CaptureFormatJPEG,
		AllowRemoteCDP:           false,
		IncludeRemoteScreenshots: false,
	}
}

// Config is the validated configuration value object shared across bounded contexts.
// Delivery credentials and paths are marked json:"-" so they can never serialize
// into shared JSON reports.
type Config struct {
	Hit             string        `json:"hit"`
	Terrain         int64         `json:"terrain"`
	Pack            int64         `json:"pack"`
	Limit           int           `json:"limit"`
	Until           time.Duration `json:"until_ns"`
	Ramp            time.Duration `json:"ramp_ns"`
	RampShape       string        `json:"ramp_shape"`
	Crawl           bool          `json:"crawl"`
	CrawlDepth      int           `json:"crawl_depth"`
	DashboardPort   int           `json:"-"`
	TTY             bool          `json:"-"`
	Color           bool          `json:"-"`
	Version         string        `json:"version"`
	Observe         bool          `json:"observe"`
	MetricsPort     int           `json:"-"`
	MetricsURLLabel string        `json:"metrics_url_label"`

	// Delivery settings never appear in reports (S5/S6).
	SaveTo         []string       `json:"-"`
	UniqueReport   bool           `json:"-"`
	ReportName     string         `json:"-"`
	SMTPHost       string         `json:"-"`
	SMTPPort       int            `json:"-"`
	SMTPUser       string         `json:"-"`
	SMTPPass       secrets.Secret `json:"-"`
	SMTPFrom       string         `json:"-"`
	SMTPRequireTLS bool           `json:"-"`

	// Lemming behaviour.
	ThinkMin       time.Duration `json:"think_min_ns"`
	ThinkMax       time.Duration `json:"think_max_ns"`
	RequestTimeout time.Duration `json:"request_timeout_ns"`
	MaxBodyBytes   int64         `json:"max_body_bytes"`
	MaxPages       int           `json:"max_pages"`
	Navigation     string        `json:"navigation"`
	StrictChecksum bool          `json:"strict_checksum"`
	Assets         bool          `json:"assets"`
	AssetsPerPage  int           `json:"assets_per_page"`
	PlanFile       string        `json:"-"`
	Plan           *plan.Suite   `json:"-"`
	MaxPlanItems   int           `json:"max_plan_items,omitempty"`
	RogueRate      float64       `json:"rogue_rate,omitempty"`
	TraceFile      string        `json:"-"`

	// Error forensics, CDP screenshots, browser Scouts & Admin Portal review.
	CaptureEnabled           bool          `json:"capture_enabled"`
	CaptureMax               int           `json:"capture_max"`
	CapturePerError          int           `json:"capture_per_error"`
	CaptureWorkers           int           `json:"capture_workers"`
	CaptureTimeout           time.Duration `json:"capture_timeout_ns"`
	CaptureFormat            string        `json:"capture_format"`
	ChromeBin                string        `json:"-"`
	CDPURL                   string        `json:"-"`
	AllowRemoteCDP           bool          `json:"-"`
	IncludeRemoteScreenshots bool          `json:"-"`
	Scouts                   int           `json:"scouts"`
	RevealSessionCookies     bool          `json:"-"`
	ReviewMode               bool          `json:"-"`
	DryRun                   bool          `json:"-"`

	// CI gates.
	FailureGate     bool          `json:"failure_gate"`
	MaxFailureRate  float64       `json:"max_failure_rate"`
	P95Budget       time.Duration `json:"p95_budget_ns"`
	PlanPassGate    bool          `json:"plan_pass_gate,omitempty"`
	MinPlanPassRate float64       `json:"min_plan_pass_rate,omitempty"`
	MinQueueHeld    int64         `json:"min_queue_held,omitempty"`
	MaxQueueWait    time.Duration `json:"max_queue_wait_ns,omitempty"`

	// Multi-target load balancing & transport settings.
	Targets        []string         `json:"targets,omitempty"`
	TargetStrategy string           `json:"target_strategy,omitempty"`
	ConnMode       string           `json:"conn_mode,omitempty"`
	LBHeaders      []string         `json:"lb_headers,omitempty"`
	AuthBearer     secrets.Secret   `json:"-"`
	ExtraHeaders   []secrets.Header `json:"-"`

	// TLS / mTLS settings. Secret/key paths and *tls.Config never serialize (S5).
	TLSCertFile   string      `json:"-"`
	TLSKeyFile    string      `json:"-"`
	TLSCAFile     string      `json:"-"`
	TLSMinVersion string      `json:"tls_min_version,omitempty"`
	TLSServerName string      `json:"tls_server_name,omitempty"`
	TLSConfig     *tls.Config `json:"-"`

	// Multi-protocol settings (HTTP, MCP, JSON-RPC, WebSocket, SSE, gRPC).
	Protocol            string                 `json:"protocol,omitempty"`
	MCPTransport        string                 `json:"mcp_transport,omitempty"`
	MCPCmd              string                 `json:"-"`
	MCPEnv              []string               `json:"-"`
	MCPTools            []string               `json:"mcp_tools,omitempty"`
	MCPArgs             map[string]string      `json:"-"`
	MCPAllowWrites      bool                   `json:"mcp_allow_writes,omitempty"`
	MCPIncludeResources bool                   `json:"mcp_include_resources,omitempty"`
	MCPWorkload         *protocol.MCPWorkload  `json:"-"`
	RPCMethod           string                 `json:"rpc_method,omitempty"`
	RPCParams           string                 `json:"-"`
	WSMessage           string                 `json:"-"`
	WSExpect            string                 `json:"ws_expect,omitempty"`
	SSEMaxEvents        int                    `json:"sse_max_events,omitempty"`
	SSEDuration         time.Duration          `json:"sse_duration_ns,omitempty"`
	GRPCMethod          string                 `json:"grpc_method,omitempty"`
	GRPCBody            string                 `json:"-"`
	GRPCPlaintext       bool                   `json:"grpc_plaintext,omitempty"`
	GRPCAllowWrites     bool                   `json:"grpc_allow_writes,omitempty"`
	GRPCWorkload        *protocol.GRPCWorkload `json:"-"`

	// Open-model arrival-rate pacing settings.
	Rate           float64 `json:"rate_rps,omitempty"`
	RateEnd        float64 `json:"rate_end_rps,omitempty"`
	RateMaxWorkers int     `json:"rate_max_workers,omitempty"`

	// Capacity search settings.
	CapacityMode      bool          `json:"capacity_mode,omitempty"`
	CapacityStart     int           `json:"capacity_start,omitempty"`
	CapacityMax       int           `json:"capacity_max,omitempty"`
	CapacityPrecision int           `json:"capacity_precision,omitempty"`
	CapacityLevel     time.Duration `json:"capacity_level_ns,omitempty"`
	CapacityCooldown  time.Duration `json:"capacity_cooldown_ns,omitempty"`
	CapacityConfirm   bool          `json:"capacity_confirm,omitempty"`
}

const (
	maxArrivalRateRPS = 100_000.0
	maxRateWorkers    = 32768
)

// ParseRateSpec parses an arrival-rate specification such as "200/s", "120/m",
// "3600/h", or bare "50" (defaulting to /s) into requests per second.
// Values <= 0, NaN, Inf, or > 100000/s are rejected.
func ParseRateSpec(raw string) (float64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("rate spec must not be empty")
	}

	numStr := s
	divisor := 1.0
	if left, unit, hasSlash := strings.Cut(s, "/"); hasSlash {
		numStr = strings.TrimSpace(left)
		switch strings.ToLower(strings.TrimSpace(unit)) {
		case "s":
			divisor = 1.0
		case "m":
			divisor = 60.0
		case "h":
			divisor = 3600.0
		default:
			return 0, fmt.Errorf("invalid rate unit %q in %q (allowed: /s, /m, /h)", unit, raw)
		}
	}

	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, fmt.Errorf("invalid rate value %q", raw)
	}
	if val <= 0 {
		return 0, fmt.Errorf("rate must be positive, got %q", raw)
	}

	rps := val / divisor
	if math.IsNaN(rps) || math.IsInf(rps, 0) || rps <= 0 {
		return 0, fmt.Errorf("rate must be positive, got %q", raw)
	}
	if rps > maxArrivalRateRPS {
		return 0, fmt.Errorf("rate %.2f/s exceeds maximum %.0f/s", rps, maxArrivalRateRPS)
	}
	return rps, nil
}

// ParseRateRampSpec parses a linear arrival-rate ramp specification of the form
// "<start>:<end>" (for example, "50/s:500/s") into start and end rates in RPS.
func ParseRateRampSpec(raw string) (start, end float64, err error) {
	s := strings.TrimSpace(raw)
	left, right, ok := strings.Cut(s, ":")
	if !ok || strings.ContainsRune(right, ':') {
		return 0, 0, fmt.Errorf("invalid rate ramp %q (expected <start>:<end>, e.g. 50/s:500/s)", raw)
	}
	start, err = ParseRateSpec(left)
	if err != nil {
		return 0, 0, fmt.Errorf("rate ramp start: %w", err)
	}
	end, err = ParseRateSpec(right)
	if err != nil {
		return 0, 0, fmt.Errorf("rate ramp end: %w", err)
	}
	return start, end, nil
}

// IsRateMode reports whether c runs in open-model arrival-rate mode.
func (c Config) IsRateMode() bool {
	return c.Rate > 0
}

// IsNonHTTP reports whether c targets a non-HTTP protocol (mcp, jsonrpc, ws, sse, or grpc).
func (c Config) IsNonHTTP() bool {
	p := strings.ToLower(strings.TrimSpace(c.Protocol))
	return p != "" && p != protocol.Auto && p != protocol.HTTP
}

// AuthConfig builds a protocol.AuthConfig snapshot from c without exposing raw
// secret values. Returned header slices and TLSConfig are freshly cloned to
// prevent aliasing.
func (c Config) AuthConfig() protocol.AuthConfig {
	timeout := c.RequestTimeout
	if timeout <= 0 {
		timeout = DefaultRequestTimeout
	}
	maxBody := c.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxBodyBytes
	}
	var headers []secrets.Header
	if len(c.ExtraHeaders) > 0 {
		headers = slices.Clone(c.ExtraHeaders)
	}
	var lbHeaders []string
	if len(c.LBHeaders) > 0 {
		lbHeaders = slices.Clone(c.LBHeaders)
	}
	var tlsCfg *tls.Config
	if c.TLSConfig != nil {
		tlsCfg = c.TLSConfig.Clone()
	}
	return protocol.AuthConfig{
		Bearer:       c.AuthBearer,
		Headers:      headers,
		LBHeaders:    lbHeaders,
		TLSConfig:    tlsCfg,
		MaxBodyBytes: maxBody,
		Timeout:      timeout,
	}
}

func (c Config) hasMCPFlags() bool {
	mt := strings.ToLower(strings.TrimSpace(c.MCPTransport))
	return (mt != "" && mt != protocol.MCPAuto) ||
		strings.TrimSpace(c.MCPCmd) != "" ||
		len(c.MCPEnv) > 0 ||
		len(c.MCPTools) > 0 ||
		len(c.MCPArgs) > 0 ||
		c.MCPAllowWrites ||
		c.MCPIncludeResources ||
		c.MCPWorkload != nil
}

func (c Config) hasGRPCFlags() bool {
	return strings.TrimSpace(c.GRPCMethod) != "" ||
		c.GRPCAllowWrites ||
		c.GRPCWorkload != nil
}

func (c Config) hasTLSOptions() bool {
	return c.TLSCertFile != "" ||
		c.TLSKeyFile != "" ||
		c.TLSCAFile != "" ||
		c.TLSMinVersion != "" ||
		c.TLSServerName != ""
}

// Validate applies safe defaults and rejects impossible configurations.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Hit) == "" && strings.TrimSpace(c.MCPCmd) != "" {
		c.Hit = "stdio://local"
	}
	targets, err := discovery.ParseTargets(c.Hit)
	if err != nil {
		if strings.Contains(c.Hit, ",") {
			return fmt.Errorf("-hit: %w", err)
		}
		return fmt.Errorf("-hit %q: %w", discovery.SafeURL(c.Hit), err)
	}
	c.Targets = targets

	switch {
	case c.Terrain < 1 || c.Terrain > 10_000:
		return fmt.Errorf("-terrain must be 1..10000, got %d", c.Terrain)
	case c.Pack < 0 || c.Pack > 100_000:
		return fmt.Errorf("-pack must be 0..100000, got %d", c.Pack)
	case c.Limit == 0 || c.Limit < -1:
		return fmt.Errorf("-limit must be positive or -1, got %d", c.Limit)
	case c.Until <= 0:
		return fmt.Errorf("-until must be positive, got %s", c.Until)
	case c.Ramp < 0:
		return fmt.Errorf("-ramp must not be negative, got %s", c.Ramp)
	case c.ThinkMin < 0 || c.ThinkMax < 0:
		return errors.New("-think-min and -think-max must not be negative")
	case c.ThinkMax < c.ThinkMin:
		return fmt.Errorf("-think-max (%s) must be at least -think-min (%s)", c.ThinkMax, c.ThinkMin)
	case c.RequestTimeout < 0:
		return errors.New("-request-timeout must not be negative")
	case c.MaxBodyBytes < 0 || c.MaxBodyBytes > 64<<20:
		return errors.New("-max-body-bytes must be 0..64MiB")
	case c.MaxPages < 0:
		return errors.New("-max-pages must not be negative")
	case c.AssetsPerPage < 0 || c.AssetsPerPage > 64:
		return fmt.Errorf("-assets-per-page must be 0..64, got %d", c.AssetsPerPage)
	case c.MaxPlanItems < 0 || c.MaxPlanItems > 1_000_000:
		return fmt.Errorf("-max-plan-items must be 0..1000000, got %d", c.MaxPlanItems)
	case c.P95Budget < 0:
		return errors.New("-p95-budget must not be negative")
	case c.MinQueueHeld < 0:
		return errors.New("-min-queue-held must not be negative")
	case c.MaxQueueWait < 0:
		return errors.New("-max-queue-wait must not be negative")
	case c.FailureGate && (math.IsNaN(c.MaxFailureRate) || c.MaxFailureRate < 0 || c.MaxFailureRate > 1):
		return fmt.Errorf("-max-failure-rate must be 0..1, got %v", c.MaxFailureRate)
	case c.CaptureMax < 0 || c.CaptureMax > 500:
		return fmt.Errorf("-capture-max must be 0..500, got %d", c.CaptureMax)
	case c.CapturePerError < 0 || c.CapturePerError > 50:
		return fmt.Errorf("-capture-per-error must be 0..50, got %d", c.CapturePerError)
	case c.CaptureWorkers < 0 || c.CaptureWorkers > 8:
		return fmt.Errorf("-capture-workers must be 0..8, got %d", c.CaptureWorkers)
	case c.CaptureTimeout < 0:
		return errors.New("-capture-timeout must not be negative")
	case c.Scouts < 0 || c.Scouts > 8:
		return fmt.Errorf("-scouts must be 0..8, got %d", c.Scouts)
	case c.SSEMaxEvents < 0:
		return fmt.Errorf("-sse-max-events must not be negative, got %d", c.SSEMaxEvents)
	case c.SSEDuration < 0:
		return fmt.Errorf("-sse-duration must not be negative, got %s", c.SSEDuration)
	case c.CapacityStart < 0 || c.CapacityStart > 100_000:
		return fmt.Errorf("-capacity-start must be 0..100000, got %d", c.CapacityStart)
	case c.CapacityMax < 0 || c.CapacityMax > 100_000:
		return fmt.Errorf("-capacity-max must be 0..100000, got %d", c.CapacityMax)
	case c.CapacityStart > 0 && c.CapacityMax > 0 && c.CapacityMax < c.CapacityStart:
		return fmt.Errorf("-capacity-max (%d) must be at least -capacity-start (%d)", c.CapacityMax, c.CapacityStart)
	case c.CapacityPrecision < 0 || c.CapacityPrecision > 100_000:
		return fmt.Errorf("-capacity-precision must be 0..100000, got %d", c.CapacityPrecision)
	case c.CapacityLevel < 0:
		return fmt.Errorf("-capacity-level must not be negative, got %s", c.CapacityLevel)
	case c.CapacityCooldown < 0:
		return fmt.Errorf("-capacity-cooldown must not be negative, got %s", c.CapacityCooldown)
	case math.IsNaN(c.Rate) || math.IsInf(c.Rate, 0) || c.Rate < 0 || c.Rate > maxArrivalRateRPS:
		return fmt.Errorf("-rate must be 0..%.0f/s, got %v", maxArrivalRateRPS, c.Rate)
	case math.IsNaN(c.RateEnd) || math.IsInf(c.RateEnd, 0) || c.RateEnd < 0 || c.RateEnd > maxArrivalRateRPS:
		return fmt.Errorf("-rate-ramp end must be 0..%.0f/s, got %v", maxArrivalRateRPS, c.RateEnd)
	case c.RateEnd > 0 && c.Rate <= 0:
		return errors.New("-rate-ramp requires a positive starting rate")
	case c.RateMaxWorkers < 0 || c.RateMaxWorkers > maxRateWorkers:
		return fmt.Errorf("-rate-max-workers must be 0..%d, got %d", maxRateWorkers, c.RateMaxWorkers)
	case c.IsRateMode() && c.CapacityMode:
		return errors.New("-rate / -rate-ramp cannot be combined with -capacity")
	}

	if c.hasTLSOptions() || c.TLSConfig == nil {
		tlsCfg, err := discovery.BuildTLSConfig(discovery.TLSOptions{
			CertFile:   c.TLSCertFile,
			KeyFile:    c.TLSKeyFile,
			CAFile:     c.TLSCAFile,
			MinVersion: c.TLSMinVersion,
			ServerName: c.TLSServerName,
		})
		if err != nil {
			return fmt.Errorf("tls config: %w", err)
		}
		c.TLSConfig = tlsCfg
	} else {
		cloned := c.TLSConfig.Clone()
		cloned.InsecureSkipVerify = false
		if cloned.MinVersion < tls.VersionTLS12 {
			cloned.MinVersion = tls.VersionTLS12
		}
		if cloned.MinVersion == tls.VersionTLS12 && len(cloned.CipherSuites) == 0 {
			cloned.CipherSuites = discovery.MinTLSConfig().CipherSuites
		}
		c.TLSConfig = cloned
	}

	if c.CapacityMode {
		if c.CapacityStart == 0 {
			c.CapacityStart = 1
		}
		if c.CapacityMax == 0 {
			c.CapacityMax = 1024
		}
		if c.CapacityMax < c.CapacityStart {
			return fmt.Errorf("-capacity-max (%d) must be at least -capacity-start (%d)", c.CapacityMax, c.CapacityStart)
		}
		if c.CapacityPrecision == 0 {
			c.CapacityPrecision = 1
		}
		if c.CapacityLevel == 0 {
			c.CapacityLevel = 20 * time.Second
		}
	}

	switch strings.ToLower(strings.TrimSpace(c.TargetStrategy)) {
	case "", TargetStrategyRoundRobin:
		c.TargetStrategy = TargetStrategyRoundRobin
	case TargetStrategyRandom:
		c.TargetStrategy = TargetStrategyRandom
	case TargetStrategyStickyLemming:
		c.TargetStrategy = TargetStrategyStickyLemming
	default:
		return fmt.Errorf("-target-strategy must be %s, %s, or %s, got %q", TargetStrategyRoundRobin, TargetStrategyRandom, TargetStrategyStickyLemming, c.TargetStrategy)
	}

	switch strings.ToLower(strings.TrimSpace(c.ConnMode)) {
	case "", ConnModeReuse:
		c.ConnMode = ConnModeReuse
	case ConnModeFresh:
		c.ConnMode = ConnModeFresh
	case ConnModeHTTP1:
		c.ConnMode = ConnModeHTTP1
	default:
		return fmt.Errorf("-conn-mode must be %s, %s, or %s, got %q", ConnModeReuse, ConnModeFresh, ConnModeHTTP1, c.ConnMode)
	}

	if len(c.LBHeaders) > 0 {
		cleaned := make([]string, 0, len(c.LBHeaders))
		for _, h := range c.LBHeaders {
			if strings.ContainsAny(h, "\r\n\x00") {
				return errors.New("-lb-header must not contain CR, LF, or NUL")
			}
			if trimmed := strings.TrimSpace(h); trimmed != "" {
				cleaned = append(cleaned, trimmed)
			}
		}
		c.LBHeaders = cleaned
	}

	if strings.TrimSpace(c.RPCParams) != "" && !json.Valid([]byte(c.RPCParams)) {
		return errors.New("-rpc-params must be valid JSON")
	}
	if strings.TrimSpace(c.GRPCBody) != "" && !json.Valid([]byte(c.GRPCBody)) {
		return errors.New("-grpc-body must be valid JSON")
	}

	switch strings.ToLower(strings.TrimSpace(c.MCPTransport)) {
	case "", protocol.MCPAuto:
		c.MCPTransport = protocol.MCPAuto
	case protocol.MCPStreamableHTTP:
		c.MCPTransport = protocol.MCPStreamableHTTP
	case protocol.MCPLegacySSE:
		c.MCPTransport = protocol.MCPLegacySSE
	case protocol.MCPStdio:
		c.MCPTransport = protocol.MCPStdio
	default:
		return fmt.Errorf("-mcp-transport must be auto, streamable-http, legacy-sse, or stdio, got %q", c.MCPTransport)
	}

	switch c.Navigation {
	case "":
		c.Navigation = plan.NavigationLinks
	case plan.NavigationLinks, plan.NavigationRandom:
	default:
		return fmt.Errorf("-navigation must be %q or %q, got %q", plan.NavigationLinks, plan.NavigationRandom, c.Navigation)
	}

	switch strings.ToLower(c.RampShape) {
	case "", RampLinear:
		c.RampShape = RampLinear
	case RampFibonacci:
		c.RampShape = RampFibonacci
	case RampStep:
		c.RampShape = RampStep
	default:
		return fmt.Errorf("-ramp-shape must be linear, fibonacci, or step, got %q", c.RampShape)
	}

	switch strings.ToLower(c.CaptureFormat) {
	case "", CaptureFormatJPEG:
		c.CaptureFormat = CaptureFormatJPEG
	case CaptureFormatPNG:
		c.CaptureFormat = CaptureFormatPNG
	default:
		return fmt.Errorf("-capture-format must be jpeg or png, got %q", c.CaptureFormat)
	}

	if c.AssetsPerPage == 0 {
		c.AssetsPerPage = DefaultAssetsPerPage
	}
	if c.MaxPlanItems == 0 {
		c.MaxPlanItems = plan.DefaultMaxPlanItems
	}
	if c.CaptureMax == 0 {
		c.CaptureMax = 50
	}
	if c.CapturePerError == 0 {
		c.CapturePerError = 3
	}
	if c.CaptureWorkers == 0 {
		c.CaptureWorkers = 2
	}
	if c.CaptureTimeout == 0 {
		c.CaptureTimeout = 8 * time.Second
	}

	if c.ReportName != "" {
		if !validReportSlug.MatchString(c.ReportName) || strings.Contains(c.ReportName, "..") {
			return fmt.Errorf("-report-name %q must match [a-zA-Z0-9._-] without '..'", c.ReportName)
		}
	}

	if c.PlanFile != "" && c.Plan == nil {
		suite, err := plan.LoadSuite(c.PlanFile, c.Hit, c.MaxPlanItems)
		if err != nil {
			return err
		}
		c.Plan = suite
	}

	firstTarget := strings.ToLower(c.Targets[0])
	isHTTPTarget := strings.HasPrefix(firstTarget, "http://") || strings.HasPrefix(firstTarget, "https://")
	isWSTarget := strings.HasPrefix(firstTarget, "ws://") || strings.HasPrefix(firstTarget, "wss://")
	isGRPCTarget := strings.HasPrefix(firstTarget, "grpc://") || strings.HasPrefix(firstTarget, "grpcs://")
	isStdioTarget := strings.HasPrefix(firstTarget, "stdio://")

	proto := strings.ToLower(strings.TrimSpace(c.Protocol))
	if proto == "" || proto == protocol.Auto {
		switch {
		case isStdioTarget || strings.TrimSpace(c.MCPCmd) != "":
			proto = protocol.MCP
			if c.MCPTransport == "" || c.MCPTransport == protocol.MCPAuto {
				c.MCPTransport = protocol.MCPStdio
			}
		case isGRPCTarget || c.hasGRPCFlags():
			proto = protocol.GRPC
		case isWSTarget:
			if strings.TrimSpace(c.RPCMethod) != "" {
				proto = protocol.JSONRPC
			} else {
				proto = protocol.WS
			}
		case c.hasMCPFlags():
			proto = protocol.MCP
		case strings.TrimSpace(c.RPCMethod) != "":
			proto = protocol.JSONRPC
		case c.SSEMaxEvents > 0 || c.SSEDuration > 0:
			proto = protocol.SSE
		case c.Plan != nil && len(c.Plan.Plans) > 0 && strings.TrimSpace(c.Plan.Plans[0].Protocol) != "":
			proto = strings.ToLower(strings.TrimSpace(c.Plan.Plans[0].Protocol))
		default:
			proto = protocol.HTTP
		}
	}
	switch proto {
	case protocol.HTTP, protocol.MCP, protocol.JSONRPC, protocol.WS, protocol.SSE, protocol.GRPC:
		c.Protocol = proto
	default:
		return fmt.Errorf("-protocol must be auto, http, mcp, jsonrpc, ws, sse, or grpc, got %q", c.Protocol)
	}

	if c.Protocol == protocol.MCP && (isStdioTarget || strings.TrimSpace(c.MCPCmd) != "") &&
		(c.MCPTransport == "" || c.MCPTransport == protocol.MCPAuto) {
		c.MCPTransport = protocol.MCPStdio
	}

	switch c.Protocol {
	case protocol.HTTP:
		if !isHTTPTarget {
			return errors.New("-protocol http requires http:// or https:// target")
		}
	case protocol.SSE:
		if !isHTTPTarget {
			return errors.New("-protocol sse requires http:// or https:// target")
		}
	case protocol.WS:
		if !isWSTarget {
			return errors.New("-protocol ws requires ws:// or wss:// target")
		}
	case protocol.JSONRPC:
		if !isHTTPTarget && !isWSTarget {
			return errors.New("-protocol jsonrpc requires http(s):// or ws(s):// target")
		}
	case protocol.GRPC:
		if !isGRPCTarget {
			return errors.New("-protocol grpc requires grpc:// or grpcs:// target")
		}
		for _, target := range c.Targets {
			if strings.HasPrefix(strings.ToLower(target), "grpc://") && !c.GRPCPlaintext {
				return fmt.Errorf("-protocol grpc: %w", protocol.ErrGRPCPlaintextDisallowed)
			}
		}
		if m := strings.TrimSpace(c.GRPCMethod); m != "" {
			if strings.ContainsAny(m, "\r\n\x00 \t") {
				return errors.New("-grpc-method must not contain whitespace or control characters")
			}
			trimmed := strings.TrimPrefix(m, "/")
			svc, meth, ok := strings.Cut(trimmed, "/")
			if !ok || svc == "" || meth == "" || strings.Contains(meth, "/") {
				return fmt.Errorf("-grpc-method %q must use pkg.Service/Method format", c.GRPCMethod)
			}
		}
	case protocol.MCP:
		if c.MCPTransport == protocol.MCPStdio {
			cmdStr := strings.TrimSpace(c.MCPCmd)
			if cmdStr == "" && isStdioTarget {
				raw := strings.TrimSpace(c.Targets[0][len("stdio://"):])
				if raw != "" && !strings.EqualFold(raw, "local") {
					cmdStr = raw
				}
			}
			if cmdStr == "" {
				return errors.New("-mcp-transport stdio requires -mcp-cmd")
			}
			if _, err := protocol.SplitCommand(cmdStr); err != nil {
				return fmt.Errorf("-mcp-cmd: %w", err)
			}
		} else if !isHTTPTarget {
			return fmt.Errorf("-protocol mcp with %s transport requires http:// or https:// target", c.MCPTransport)
		}
	}

	if math.IsNaN(c.RogueRate) || c.RogueRate < -1 || c.RogueRate > 1 {
		return fmt.Errorf("-rogue-rate must be -1 (auto) or 0..1, got %v", c.RogueRate)
	}
	if c.RogueRate < 0 {
		if c.Plan != nil && !c.IsNonHTTP() && !c.Plan.HasNonHTTP() {
			c.RogueRate = 0.05
		} else {
			c.RogueRate = 0
		}
	}

	if c.PlanPassGate {
		if c.Plan == nil {
			return errors.New("-min-plan-pass-rate requires -plan")
		}
		if math.IsNaN(c.MinPlanPassRate) || c.MinPlanPassRate < 0 || c.MinPlanPassRate > 1 {
			return fmt.Errorf("-min-plan-pass-rate must be 0..1, got %v", c.MinPlanPassRate)
		}
	}
	return nil
}

// EstimateWallClock predicts total wall-clock runtime: cfg.Until in open-model
// rate mode, or the ramp plus as many back-to-back lifespan waves as the
// concurrency ceiling forces.
func EstimateWallClock(cfg Config) time.Duration {
	if cfg.IsRateMode() {
		return cfg.Until
	}
	total := max(cfg.Terrain*cfg.Pack, 1)
	limit := int64(cfg.Limit)
	if limit <= 0 || limit > total {
		limit = total
	}
	waves := (total + limit - 1) / limit
	return cfg.Ramp + time.Duration(waves)*cfg.Until
}
