package report

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"github.com/andreimerlescu/lemmings/v2/internal/swarm"
)

const (
	maxReportTLSVersions = 16
	maxReportTLSCiphers  = 64
	maxReportTLSALPNs    = 32
	otherTLSValue        = "[other]"
	tlsExpiryWarningDays = 30
	maxTLSFieldBytes     = 256
)

// TLSReport summarizes negotiated TLS versions, cipher suites, ALPN protocols,
// peer certificate expiry telemetry, mTLS status, and handshake errors.
// It never contains private keys, key paths, or raw PEM blocks (S5).
type TLSReport struct {
	MinVersionConfigured string     `json:"min_version_configured,omitempty"`
	MutualTLS            bool       `json:"mutual_tls"`
	Handshakes           int64      `json:"handshakes"`
	Versions             []CountRow `json:"versions,omitempty"`
	Ciphers              []CountRow `json:"ciphers,omitempty"`
	ALPNs                []CountRow `json:"alpns,omitempty"`
	CertSubject          string     `json:"cert_subject,omitempty"`
	CertIssuer           string     `json:"cert_issuer,omitempty"`
	CertNotAfter         time.Time  `json:"cert_not_after,omitempty"`
	CertDaysLeft         int        `json:"cert_days_left"`
	ExpiryWarning        bool       `json:"expiry_warning"`
	HandshakeErrors      int64      `json:"handshake_errors"`
}

// RateReport summarizes open-model arrival-rate pacing, worker utilization,
// shed dispatches, and coordinated-omission-corrected latency percentiles.
type RateReport struct {
	TargetRPS     float64       `json:"target_rps"`
	EndRPS        float64       `json:"end_rps,omitempty"`
	AchievedRPS   float64       `json:"achieved_rps"`
	Scheduled     int64         `json:"scheduled"`
	Completed     int64         `json:"completed"`
	Dropped       int64         `json:"dropped"`
	MaxWorkers    int           `json:"max_workers"`
	PeakWorkers   int64         `json:"peak_workers"`
	CorrectedP50  time.Duration `json:"corrected_p50_ns"`
	CorrectedP95  time.Duration `json:"corrected_p95_ns"`
	CorrectedP99  time.Duration `json:"corrected_p99_ns"`
	MaxQueueDelay time.Duration `json:"max_queue_delay_ns"`
}

// SetGRPCWorkload attaches gRPC server reflection metadata and method counts
// to the report. Slices are copied and the protobuf descriptor registry is
// omitted so caller mutations cannot race. Passing nil clears any previously
// attached workload. Safe for concurrent use.
func (r *Reporter) SetGRPCWorkload(w *protocol.GRPCWorkload) {
	cp := cloneGRPCWorkload(w)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.grpcWorkload = cp
}

func cloneGRPCWorkload(w *protocol.GRPCWorkload) *protocol.GRPCWorkload {
	if w == nil {
		return nil
	}
	return &protocol.GRPCWorkload{
		Services: slices.Clone(w.Services),
		Kept:     slices.Clone(w.Kept),
		Skipped:  slices.Clone(w.Skipped),
	}
}

func sanitizeTLSText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.ContainsAny(s, "\r\n\x00") {
		s = strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(s)
	}
	s = secrets.ScrubText(s)
	if strings.Contains(s, "-----BEGIN ") {
		return secrets.Placeholder
	}
	return discovery.Clip(strings.TrimSpace(s), maxTLSFieldBytes)
}

func incBoundedCount(m map[string]int64, raw string, maxKeys int, overflow string) {
	key := sanitizeTLSText(raw)
	if key == "" {
		return
	}
	if _, exists := m[key]; !exists && key != overflow && len(m) >= maxKeys {
		key = overflow
	}
	m[key]++
}

func (r *Reporter) recordTLSLocked(info *discovery.TLSInfo) {
	if info == nil {
		return
	}
	r.tlsHandshakes++
	if info.MutualTLS {
		r.tlsMutual = true
	}
	incBoundedCount(r.tlsVersions, info.Version, maxReportTLSVersions, otherTLSValue)
	incBoundedCount(r.tlsCiphers, info.CipherSuite, maxReportTLSCiphers, otherTLSValue)
	incBoundedCount(r.tlsALPNs, info.ALPN, maxReportTLSALPNs, otherTLSValue)

	subj := sanitizeTLSText(info.CertSubject)
	iss := sanitizeTLSText(info.CertIssuer)
	if !info.CertNotAfter.IsZero() {
		notAfter := info.CertNotAfter.UTC()
		daysLeft := info.CertDaysLeft
		if daysLeft == 0 {
			if hours := time.Until(notAfter).Hours(); math.Abs(hours) >= 24 {
				daysLeft = int(math.Floor(hours / 24))
			}
		}
		if r.tlsCertNotAfter.IsZero() || notAfter.Before(r.tlsCertNotAfter) {
			r.tlsCertNotAfter = notAfter
			r.tlsCertDaysLeft = daysLeft
			if subj != "" {
				r.tlsCertSubject = subj
			}
			if iss != "" {
				r.tlsCertIssuer = iss
			}
		}
	}
	if r.tlsCertSubject == "" && subj != "" {
		r.tlsCertSubject = subj
	}
	if r.tlsCertIssuer == "" && iss != "" {
		r.tlsCertIssuer = iss
	}
}

func configuredTLSMinVersion(raw string) string {
	switch strings.TrimSpace(raw) {
	case "", discovery.TLSVersion12:
		return "TLS 1.2"
	case discovery.TLSVersion13:
		return "TLS 1.3"
	default:
		return sanitizeTLSText(raw)
	}
}

func (r *Reporter) buildTLSReportLocked() *TLSReport {
	if r.tlsHandshakes == 0 &&
		r.tlsHandshakeErrors == 0 &&
		r.cfg.TLSCertFile == "" &&
		r.cfg.TLSCAFile == "" &&
		r.cfg.TLSMinVersion == "" {
		return nil
	}

	tr := &TLSReport{
		MinVersionConfigured: configuredTLSMinVersion(r.cfg.TLSMinVersion),
		MutualTLS:            r.tlsMutual || r.cfg.TLSCertFile != "",
		Handshakes:           r.tlsHandshakes,
		CertSubject:          r.tlsCertSubject,
		CertIssuer:           r.tlsCertIssuer,
		CertNotAfter:         r.tlsCertNotAfter,
		CertDaysLeft:         r.tlsCertDaysLeft,
		ExpiryWarning:        !r.tlsCertNotAfter.IsZero() && r.tlsCertDaysLeft < tlsExpiryWarningDays,
		HandshakeErrors:      r.tlsHandshakeErrors,
	}
	if len(r.tlsVersions) > 0 {
		tr.Versions = countRows(r.tlsVersions, func(s string) string { return s })
	}
	if len(r.tlsCiphers) > 0 {
		tr.Ciphers = countRows(r.tlsCiphers, func(s string) string { return s })
	}
	if len(r.tlsALPNs) > 0 {
		tr.ALPNs = countRows(r.tlsALPNs, func(s string) string { return s })
	}
	return tr
}

func effectiveRateMaxWorkers(cfg swarm.Config) int {
	if cfg.RateMaxWorkers > 0 {
		return cfg.RateMaxWorkers
	}
	peakRate := max(cfg.Rate, cfg.RateEnd)
	n := int(math.Ceil(peakRate * 4))
	return min(max(n, 64), 4096)
}

func (r *Reporter) buildRateReportLocked(dur time.Duration, live bool) *RateReport {
	if !r.cfg.IsRateMode() {
		return nil
	}

	var achievedRPS float64
	if secs := dur.Seconds(); secs > 0 {
		completed := r.rateCompleted
		if completed == 0 {
			completed = r.visits - r.cancelled
		}
		if completed > 0 {
			achievedRPS = float64(completed) / secs
		}
	}

	rr := &RateReport{
		TargetRPS:     r.cfg.Rate,
		EndRPS:        r.cfg.RateEnd,
		AchievedRPS:   achievedRPS,
		Scheduled:     r.rateScheduled,
		Completed:     r.rateCompleted,
		Dropped:       r.rateDropped,
		MaxWorkers:    effectiveRateMaxWorkers(r.cfg),
		PeakWorkers:   r.ratePeakWorkers,
		MaxQueueDelay: r.maxQueueDelay,
	}
	if r.correctedLatency.hist.count > 0 {
		if live {
			rr.CorrectedP50 = r.correctedLatency.hist.Quantile(50)
			rr.CorrectedP95 = r.correctedLatency.hist.Quantile(95)
			rr.CorrectedP99 = r.correctedLatency.hist.Quantile(99)
		} else {
			rr.CorrectedP50 = r.correctedLatency.Quantile(50)
			rr.CorrectedP95 = r.correctedLatency.Quantile(95)
			rr.CorrectedP99 = r.correctedLatency.Quantile(99)
		}
	}
	return rr
}
