package discovery

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
)

// Supported minimum TLS protocol versions for TLSOptions.MinVersion.
const (
	TLSVersion12 = "1.2"
	TLSVersion13 = "1.3"
)

const (
	maxCertFileBytes    = 1 << 20 // 1 MiB cap for CA bundles and leaf cert chains
	maxTLSInfoFieldSize = 256
)

// TLSOptions configures client TLS settings for outbound HTTP, WebSocket,
// and gRPC transports. Paths are read once and validated fail-closed;
// InsecureSkipVerify is never enabled.
type TLSOptions struct {
	CertFile   string
	KeyFile    string
	CAFile     string
	MinVersion string
	ServerName string
}

// TLSInfo holds scalar TLS handshake telemetry safe for logs, events,
// dashboards, and reports. It never contains private keys or raw PEM blocks.
type TLSInfo struct {
	Version      string    `json:"version,omitempty"`
	CipherSuite  string    `json:"cipher_suite,omitempty"`
	ALPN         string    `json:"alpn,omitempty"`
	ServerName   string    `json:"server_name,omitempty"`
	CertSubject  string    `json:"cert_subject,omitempty"`
	CertIssuer   string    `json:"cert_issuer,omitempty"`
	CertNotAfter time.Time `json:"cert_not_after,omitempty"`
	CertDaysLeft int       `json:"cert_days_left"`
	MutualTLS    bool      `json:"mutual_tls,omitempty"`
}

// modernTLS12CipherSuites returns a freshly allocated slice of modern
// forward-secret AEAD cipher suites for TLS 1.2.
func modernTLS12CipherSuites() []uint16 {
	return []uint16{
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
		tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
	}
}

// BuildTLSConfig constructs a hardened client *tls.Config from opts.
//
// MinVersion defaults to TLS 1.2 ("" or "1.2") and also accepts "1.3"; any
// other value fails closed. For TLS 1.2, CipherSuites is restricted strictly
// to modern ECDHE AEAD suites. InsecureSkipVerify is never set.
//
// When CAFile is set, it must be a regular file of at most 1 MiB containing
// at least one valid PEM certificate; those certs are appended to a clone of
// the system cert pool (falling back to an empty pool if unavailable).
//
// When either CertFile or KeyFile is set, both must be provided. CertFile must
// be a regular file of at most 1 MiB and KeyFile is loaded through
// secrets.ReadPrivateKeyFile (enforcing mode 0600 or stricter on Unix and a
// 256 KiB cap). Errors never echo private key bytes.
func BuildTLSConfig(opts TLSOptions) (*tls.Config, error) {
	var minVer uint16
	switch opts.MinVersion {
	case "", TLSVersion12:
		minVer = tls.VersionTLS12
	case TLSVersion13:
		minVer = tls.VersionTLS13
	default:
		return nil, fmt.Errorf("unsupported TLS min version %q (supported: %q, %q)", opts.MinVersion, TLSVersion12, TLSVersion13)
	}

	if strings.ContainsAny(opts.ServerName, "\r\n\x00") {
		return nil, errors.New("TLS server name must not contain CR, LF, or NUL characters")
	}

	if (opts.CertFile == "") != (opts.KeyFile == "") {
		return nil, errors.New("TLS client certificate and private key must both be specified for mTLS")
	}

	cfg := &tls.Config{
		MinVersion: minVer,
		ServerName: opts.ServerName,
	}
	if minVer == tls.VersionTLS12 {
		cfg.CipherSuites = modernTLS12CipherSuites()
	}

	if opts.CAFile != "" {
		caPEM, err := readRegularFileBounded(opts.CAFile, "TLS CA bundle file", maxCertFileBytes)
		if err != nil {
			return nil, err
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		} else {
			pool = pool.Clone()
		}
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("TLS CA bundle file %q contains no valid PEM certificates", opts.CAFile)
		}
		cfg.RootCAs = pool
	}

	if opts.CertFile != "" {
		certPEM, err := readRegularFileBounded(opts.CertFile, "TLS client certificate file", maxCertFileBytes)
		if err != nil {
			return nil, err
		}
		keyPEM, err := secrets.ReadPrivateKeyFile(opts.KeyFile)
		if err != nil {
			return nil, err
		}
		cert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, fmt.Errorf("load TLS client key pair (%q, %q): %s", opts.CertFile, opts.KeyFile, safeTLSKeyPairError(err))
		}
		cfg.Certificates = []tls.Certificate{cert}
	}

	return cfg, nil
}

// readRegularFileBounded opens path once, stats the open file descriptor to
// prevent stat/open TOCTOU races, verifies it is a regular file, enforces
// maxBytes via io.LimitReader, and rejects empty/whitespace-only files.
func readRegularFileBounded(path, label string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s %q: %w", label, path, err)
	}
	defer f.Close() // read-only handle

	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s %q: %w", label, path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s %q is not a regular file", label, path)
	}

	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s %q: %w", label, path, err)
	}
	if int64(len(b)) > maxBytes {
		return nil, fmt.Errorf("%s %q exceeds maximum size of %d bytes", label, path, maxBytes)
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, fmt.Errorf("%s %q is empty", label, path)
	}
	return b, nil
}

// safeTLSKeyPairError normalizes tls.X509KeyPair failures so malformed PEM
// block type strings originating from a key file can never be echoed in errors.
func safeTLSKeyPairError(err error) string {
	msg := err.Error()
	if strings.Contains(msg, "after skipping PEM blocks") {
		if strings.Contains(msg, "in key input") {
			return "private key file contains no valid PEM private key block"
		}
		return "certificate file contains no valid PEM certificate block"
	}
	return secrets.ScrubText(msg)
}

// ExtractTLSInfo extracts scalar telemetry from a completed TLS handshake.
// It returns nil when state.HandshakeComplete is false.
func ExtractTLSInfo(state tls.ConnectionState, mutual bool) *TLSInfo {
	if !state.HandshakeComplete {
		return nil
	}

	info := &TLSInfo{
		ALPN:       Clip(sanitizeTLSScalar(state.NegotiatedProtocol), maxTLSInfoFieldSize),
		ServerName: Clip(sanitizeTLSScalar(state.ServerName), maxTLSInfoFieldSize),
		MutualTLS:  mutual,
	}
	if state.Version != 0 {
		info.Version = tls.VersionName(state.Version)
	}
	if state.CipherSuite != 0 {
		info.CipherSuite = tls.CipherSuiteName(state.CipherSuite)
	}

	if len(state.PeerCertificates) > 0 && state.PeerCertificates[0] != nil {
		leaf := state.PeerCertificates[0]
		info.CertSubject = formatCertName(leaf.Subject)
		info.CertIssuer = formatCertName(leaf.Issuer)
		if !leaf.NotAfter.IsZero() {
			info.CertNotAfter = leaf.NotAfter.UTC()
			info.CertDaysLeft = int(math.Floor(time.Until(leaf.NotAfter).Hours() / 24))
		}
	}

	return info
}

func formatCertName(name pkix.Name) string {
	s := strings.TrimSpace(name.CommonName)
	if s == "" {
		s = strings.TrimSpace(name.String())
	}
	return Clip(sanitizeTLSScalar(s), maxTLSInfoFieldSize)
}

func sanitizeTLSScalar(s string) string {
	if !strings.ContainsAny(s, "\r\n\x00") {
		return s
	}
	return strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(s)
}
