package discovery

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
)

// testPKI holds ephemeral runtime-generated ECDSA certificates and keys written
// inside t.TempDir() so no private key material is ever hardcoded in source.
type testPKI struct {
	caPool          *x509.CertPool
	caCertPath      string
	serverCert      tls.Certificate
	serverCertPath  string
	serverKeyPath   string
	clientCertPath  string
	clientKeyPath   string
	clientKeyCanary string
}

func newTestPKI(t *testing.T, caCN, serverCN, clientCN string, notBefore, notAfter time.Time) testPKI {
	t.Helper()
	dir := t.TempDir()

	// 1. Ephemeral CA key and self-signed root certificate.
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: caCN, Organization: []string{"Lemmings Test CA"}},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	caCertPath := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caCertPath, caPEM, 0o600); err != nil {
		t.Fatalf("write CA cert: %v", err)
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		t.Fatal("failed to append generated CA cert")
	}

	// 2. Ephemeral server key and leaf certificate valid for localhost / 127.0.0.1 / ::1.
	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: serverCN, Organization: []string{"Lemmings Test Server"}},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost", serverCN},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create server cert: %v", err)
	}
	srvCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER})
	srvKeyDER, err := x509.MarshalECPrivateKey(srvKey)
	if err != nil {
		t.Fatalf("marshal server key: %v", err)
	}
	srvKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: srvKeyDER})
	srvCert, err := tls.X509KeyPair(srvCertPEM, srvKeyPEM)
	if err != nil {
		t.Fatalf("load server key pair: %v", err)
	}
	serverCertPath := filepath.Join(dir, "server.crt")
	serverKeyPath := filepath.Join(dir, "server.key")
	if err := os.WriteFile(serverCertPath, srvCertPEM, 0o600); err != nil {
		t.Fatalf("write server cert: %v", err)
	}
	if err := os.WriteFile(serverKeyPath, srvKeyPEM, 0o600); err != nil {
		t.Fatalf("write server key: %v", err)
	}

	// 3. Ephemeral client key and mTLS certificate.
	cliKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	cliTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: clientCN, Organization: []string{"Lemmings Test Client"}},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	cliDER, err := x509.CreateCertificate(rand.Reader, cliTmpl, caCert, &cliKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create client cert: %v", err)
	}
	cliCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cliDER})
	cliKeyDER, err := x509.MarshalECPrivateKey(cliKey)
	if err != nil {
		t.Fatalf("marshal client key: %v", err)
	}
	cliKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: cliKeyDER})
	clientCertPath := filepath.Join(dir, "client.crt")
	clientKeyPath := filepath.Join(dir, "client.key")
	if err := os.WriteFile(clientCertPath, cliCertPEM, 0o600); err != nil {
		t.Fatalf("write client cert: %v", err)
	}
	if err := os.WriteFile(clientKeyPath, cliKeyPEM, 0o600); err != nil {
		t.Fatalf("write client key: %v", err)
	}
	canary := string(bytes.TrimSpace(bytes.Split(cliKeyPEM, []byte("\n"))[1]))

	return testPKI{
		caPool:          caPool,
		caCertPath:      caCertPath,
		serverCert:      srvCert,
		serverCertPath:  serverCertPath,
		serverKeyPath:   serverKeyPath,
		clientCertPath:  clientCertPath,
		clientKeyPath:   clientKeyPath,
		clientKeyCanary: canary,
	}
}

func newUnstartedTLSServer(t *testing.T, tlsCfg *tls.Config, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	if handler == nil {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}
	}
	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = tlsCfg
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestBuildTLSConfig_TLS12AEAD(t *testing.T) {
	now := time.Now().UTC()
	pki := newTestPKI(t, "Lemmings CA", "localhost", "client-a", now.Add(-time.Hour), now.Add(30*24*time.Hour))

	// Server pinned to TLS 1.2 with a modern AEAD suite succeeds.
	aeadSrv := newUnstartedTLSServer(t, &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		MinVersion:   tls.VersionTLS12,
		MaxVersion:   tls.VersionTLS12,
		CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
	}, nil)

	clientCfg, err := BuildTLSConfig(TLSOptions{
		CAFile:     pki.caCertPath,
		MinVersion: TLSVersion12,
	})
	if err != nil {
		t.Fatalf("BuildTLSConfig(1.2): %v", err)
	}
	if clientCfg.InsecureSkipVerify {
		t.Fatal("BuildTLSConfig must never set InsecureSkipVerify")
	}
	if clientCfg.MinVersion != tls.VersionTLS12 {
		t.Fatalf("MinVersion = %#x, want TLS 1.2 (%#x)", clientCfg.MinVersion, tls.VersionTLS12)
	}
	if !slices.Equal(clientCfg.CipherSuites, modernTLS12CipherSuites()) {
		t.Errorf("CipherSuites = %v, want modern PFS/AEAD suites %v", clientCfg.CipherSuites, modernTLS12CipherSuites())
	}

	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: clientCfg},
		Timeout:   5 * time.Second,
	}
	defer client.CloseIdleConnections()

	resp, err := client.Get(aeadSrv.URL)
	if err != nil {
		t.Fatalf("TLS 1.2 AEAD GET failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.TLS == nil || resp.TLS.Version != tls.VersionTLS12 {
		t.Fatalf("negotiated TLS = %+v, want TLS 1.2", resp.TLS)
	}
	if resp.TLS.CipherSuite != tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256 {
		t.Errorf("negotiated cipher = %s, want TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256", tls.CipherSuiteName(resp.TLS.CipherSuite))
	}

	// Server offering ONLY a legacy non-AEAD CBC cipher must be rejected.
	cbcSrv := newUnstartedTLSServer(t, &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		MinVersion:   tls.VersionTLS12,
		MaxVersion:   tls.VersionTLS12,
		CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA},
	}, nil)

	cbcClient := &http.Client{
		Transport: &http.Transport{TLSClientConfig: clientCfg.Clone()},
		Timeout:   5 * time.Second,
	}
	defer cbcClient.CloseIdleConnections()

	resp2, err := cbcClient.Get(cbcSrv.URL)
	if resp2 != nil {
		_ = resp2.Body.Close()
	}
	if err == nil {
		t.Fatal("expected TLS 1.2 non-AEAD CBC server to be rejected by BuildTLSConfig")
	}
}

func TestBuildTLSConfig_TLS13Enforcement(t *testing.T) {
	now := time.Now().UTC()
	pki := newTestPKI(t, "Lemmings CA", "localhost", "client-a", now.Add(-time.Hour), now.Add(30*24*time.Hour))

	clientCfg, err := BuildTLSConfig(TLSOptions{
		CAFile:     pki.caCertPath,
		MinVersion: TLSVersion13,
	})
	if err != nil {
		t.Fatalf("BuildTLSConfig(1.3): %v", err)
	}
	if clientCfg.MinVersion != tls.VersionTLS13 {
		t.Fatalf("MinVersion = %#x, want TLS 1.3 (%#x)", clientCfg.MinVersion, tls.VersionTLS13)
	}

	// TLS 1.3 server succeeds.
	srv13 := newUnstartedTLSServer(t, &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		MinVersion:   tls.VersionTLS13,
	}, nil)
	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: clientCfg.Clone()},
		Timeout:   5 * time.Second,
	}
	defer client.CloseIdleConnections()

	resp, err := client.Get(srv13.URL)
	if err != nil {
		t.Fatalf("TLS 1.3 GET failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13 {
		t.Fatalf("negotiated TLS = %+v, want TLS 1.3", resp.TLS)
	}

	// TLS 1.2-only server must fail when client enforces MinVersion TLS 1.3.
	srv12Only := newUnstartedTLSServer(t, &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		MinVersion:   tls.VersionTLS12,
		MaxVersion:   tls.VersionTLS12,
	}, nil)
	resp12, err := client.Get(srv12Only.URL)
	if resp12 != nil {
		_ = resp12.Body.Close()
	}
	if err == nil {
		t.Fatal("expected TLS 1.2-only server to fail when client requires TLS 1.3")
	}
}

func TestBuildTLSConfig_MutualTLS(t *testing.T) {
	now := time.Now().UTC()
	pki := newTestPKI(t, "Lemmings mTLS CA", "localhost", "lemming-client-1", now.Add(-time.Hour), now.Add(30*24*time.Hour))

	var sawClientCN string
	mtlsSrv := newUnstartedTLSServer(t, &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pki.caPool,
		MinVersion:   tls.VersionTLS12,
	}, func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
			sawClientCN = r.TLS.PeerCertificates[0].Subject.CommonName
		}
		w.WriteHeader(http.StatusOK)
	})

	// 1. Client with valid mTLS cert+key succeeds.
	mtlsCfg, err := BuildTLSConfig(TLSOptions{
		CAFile:   pki.caCertPath,
		CertFile: pki.clientCertPath,
		KeyFile:  pki.clientKeyPath,
	})
	if err != nil {
		t.Fatalf("BuildTLSConfig(mTLS): %v", err)
	}
	mtlsClient := &http.Client{
		Transport: &http.Transport{TLSClientConfig: mtlsCfg},
		Timeout:   5 * time.Second,
	}
	defer mtlsClient.CloseIdleConnections()

	resp, err := mtlsClient.Get(mtlsSrv.URL)
	if err != nil {
		t.Fatalf("mTLS GET failed: %v", err)
	}
	_ = resp.Body.Close()
	if sawClientCN != "lemming-client-1" {
		t.Errorf("server observed client CN %q, want %q", sawClientCN, "lemming-client-1")
	}

	// 2. Client without client certificate fails closed.
	noCertCfg, err := BuildTLSConfig(TLSOptions{CAFile: pki.caCertPath})
	if err != nil {
		t.Fatalf("BuildTLSConfig(CA only): %v", err)
	}
	noCertClient := &http.Client{
		Transport: &http.Transport{TLSClientConfig: noCertCfg},
		Timeout:   5 * time.Second,
	}
	defer noCertClient.CloseIdleConnections()

	resp2, err := noCertClient.Get(mtlsSrv.URL)
	if resp2 != nil {
		_ = resp2.Body.Close()
	}
	if err == nil {
		t.Fatal("expected mTLS server to reject client without client certificate")
	}
}

func TestBuildTLSConfig_CustomCAAndUntrustedRejection(t *testing.T) {
	now := time.Now().UTC()
	trustedPKI := newTestPKI(t, "Trusted CA", "localhost", "client-a", now.Add(-time.Hour), now.Add(30*24*time.Hour))
	otherPKI := newTestPKI(t, "Other CA", "localhost", "client-b", now.Add(-time.Hour), now.Add(30*24*time.Hour))

	srv := newUnstartedTLSServer(t, &tls.Config{
		Certificates: []tls.Certificate{trustedPKI.serverCert},
		MinVersion:   tls.VersionTLS12,
	}, nil)

	// Trusted custom CA succeeds.
	goodCfg, err := BuildTLSConfig(TLSOptions{CAFile: trustedPKI.caCertPath})
	if err != nil {
		t.Fatalf("BuildTLSConfig(trusted CA): %v", err)
	}
	goodClient := &http.Client{
		Transport: &http.Transport{TLSClientConfig: goodCfg},
		Timeout:   5 * time.Second,
	}
	defer goodClient.CloseIdleConnections()

	resp, err := goodClient.Get(srv.URL)
	if err != nil {
		t.Fatalf("custom CA GET failed: %v", err)
	}
	_ = resp.Body.Close()

	// Different CA fails closed.
	badCfg, err := BuildTLSConfig(TLSOptions{CAFile: otherPKI.caCertPath})
	if err != nil {
		t.Fatalf("BuildTLSConfig(other CA): %v", err)
	}
	badClient := &http.Client{
		Transport: &http.Transport{TLSClientConfig: badCfg},
		Timeout:   5 * time.Second,
	}
	defer badClient.CloseIdleConnections()

	resp2, err := badClient.Get(srv.URL)
	if resp2 != nil {
		_ = resp2.Body.Close()
	}
	if err == nil {
		t.Fatal("expected untrusted custom CA to fail TLS verification")
	}

	// Default config without custom CA also fails closed against self-signed CA.
	defaultCfg, err := BuildTLSConfig(TLSOptions{})
	if err != nil {
		t.Fatalf("BuildTLSConfig(default): %v", err)
	}
	defaultClient := &http.Client{
		Transport: &http.Transport{TLSClientConfig: defaultCfg},
		Timeout:   5 * time.Second,
	}
	defer defaultClient.CloseIdleConnections()

	resp3, err := defaultClient.Get(srv.URL)
	if resp3 != nil {
		_ = resp3.Body.Close()
	}
	if err == nil {
		t.Fatal("expected default BuildTLSConfig to reject unknown self-signed CA")
	}
}

func TestBuildTLSConfig_ValidationAndSecretSafety(t *testing.T) {
	now := time.Now().UTC()
	pkiA := newTestPKI(t, "CA A", "localhost", "client-a", now.Add(-time.Hour), now.Add(30*24*time.Hour))
	pkiB := newTestPKI(t, "CA B", "localhost", "client-b", now.Add(-time.Hour), now.Add(30*24*time.Hour))
	dir := t.TempDir()

	t.Run("default_matches_MinTLSConfig", func(t *testing.T) {
		built, err := BuildTLSConfig(TLSOptions{})
		if err != nil {
			t.Fatalf("BuildTLSConfig(empty): %v", err)
		}
		minCfg := MinTLSConfig()
		if built.MinVersion != tls.VersionTLS12 || minCfg.MinVersion != tls.VersionTLS12 {
			t.Fatalf("MinVersion mismatch: built=%#x minCfg=%#x", built.MinVersion, minCfg.MinVersion)
		}
		if built.InsecureSkipVerify || minCfg.InsecureSkipVerify {
			t.Fatal("InsecureSkipVerify must be false")
		}
		if !slices.Equal(built.CipherSuites, minCfg.CipherSuites) {
			t.Errorf("CipherSuites mismatch: built=%v minCfg=%v", built.CipherSuites, minCfg.CipherSuites)
		}
		// Mutating one returned slice must not affect subsequent calls.
		built.CipherSuites[0] = 0
		if !slices.Equal(MinTLSConfig().CipherSuites, modernTLS12CipherSuites()) {
			t.Error("mutating BuildTLSConfig().CipherSuites corrupted shared slice")
		}
	})

	t.Run("unsupported_min_versions", func(t *testing.T) {
		for _, v := range []string{"1.0", "1.1", "1.4", "tls1.2", "SSLv3", " 1.2 "} {
			if _, err := BuildTLSConfig(TLSOptions{MinVersion: v}); err == nil {
				t.Errorf("BuildTLSConfig(MinVersion=%q) succeeded, want error", v)
			}
		}
	})

	t.Run("server_name_validation", func(t *testing.T) {
		cfg, err := BuildTLSConfig(TLSOptions{ServerName: "api.internal.example"})
		if err != nil {
			t.Fatalf("valid ServerName failed: %v", err)
		}
		if cfg.ServerName != "api.internal.example" {
			t.Errorf("ServerName = %q, want %q", cfg.ServerName, "api.internal.example")
		}
		for _, bad := range []string{"api.example\r\nX-Injected: 1", "api\nexample", "api\rexample", "api\x00example"} {
			if _, err := BuildTLSConfig(TLSOptions{ServerName: bad}); err == nil {
				t.Errorf("BuildTLSConfig(ServerName=%q) succeeded, want error", bad)
			}
		}
	})

	t.Run("partial_mtls_rejected", func(t *testing.T) {
		if _, err := BuildTLSConfig(TLSOptions{CertFile: pkiA.clientCertPath}); err == nil {
			t.Error("CertFile without KeyFile should fail")
		}
		if _, err := BuildTLSConfig(TLSOptions{KeyFile: pkiA.clientKeyPath}); err == nil {
			t.Error("KeyFile without CertFile should fail")
		}
	})

	t.Run("mismatched_cert_and_key_rejected_without_leak", func(t *testing.T) {
		_, err := BuildTLSConfig(TLSOptions{
			CertFile: pkiA.clientCertPath,
			KeyFile:  pkiB.clientKeyPath,
		})
		if err == nil {
			t.Fatal("mismatched cert/key should fail")
		}
		if strings.Contains(err.Error(), pkiB.clientKeyCanary) {
			t.Errorf("mismatched key error leaked private key bytes: %v", err)
		}
	})

	t.Run("malformed_pem_header_in_key_does_not_leak", func(t *testing.T) {
		const pemLabelCanary = "BOGUS PEM BLOCK LABEL"
		badKeyPath := filepath.Join(dir, "bad-header.key")
		pemBytes := pem.EncodeToMemory(&pem.Block{Type: pemLabelCanary, Bytes: []byte("dummy")})
		if err := os.WriteFile(badKeyPath, pemBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := BuildTLSConfig(TLSOptions{
			CertFile: pkiA.clientCertPath,
			KeyFile:  badKeyPath,
		})
		if err == nil {
			t.Fatal("malformed key PEM should fail")
		}
		if strings.Contains(err.Error(), pemLabelCanary) {
			t.Errorf("malformed key error echoed PEM block type canary: %v", err)
		}
	})

	t.Run("world_readable_0644_key_rejected", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX file permissions are not enforced on Windows")
		}
		openKey := filepath.Join(dir, "open.key")
		rawKey, err := os.ReadFile(pkiA.clientKeyPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(openKey, rawKey, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(openKey, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err = BuildTLSConfig(TLSOptions{
			CertFile: pkiA.clientCertPath,
			KeyFile:  openKey,
		})
		if !errors.Is(err, secrets.ErrPermissions) {
			t.Errorf("BuildTLSConfig(0644 key) err = %v, want secrets.ErrPermissions", err)
		}
		if err != nil && strings.Contains(err.Error(), pkiA.clientKeyCanary) {
			t.Errorf("0644 key error leaked key bytes: %v", err)
		}
	})

	t.Run("invalid_ca_and_cert_files_rejected", func(t *testing.T) {
		emptyFile := filepath.Join(dir, "empty.pem")
		if err := os.WriteFile(emptyFile, []byte("   \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		garbageFile := filepath.Join(dir, "garbage.pem")
		if err := os.WriteFile(garbageFile, []byte("not a certificate"), 0o600); err != nil {
			t.Fatal(err)
		}
		oversizedFile := filepath.Join(dir, "oversized.pem")
		if err := os.WriteFile(oversizedFile, bytes.Repeat([]byte("A"), maxCertFileBytes+1), 0o600); err != nil {
			t.Fatal(err)
		}

		for _, caPath := range []string{dir, emptyFile, garbageFile, oversizedFile, filepath.Join(dir, "missing.pem")} {
			if _, err := BuildTLSConfig(TLSOptions{CAFile: caPath}); err == nil {
				t.Errorf("BuildTLSConfig(CAFile=%q) succeeded, want error", caPath)
			}
		}
		for _, certPath := range []string{dir, emptyFile, oversizedFile, filepath.Join(dir, "missing.crt")} {
			if _, err := BuildTLSConfig(TLSOptions{CertFile: certPath, KeyFile: pkiA.clientKeyPath}); err == nil {
				t.Errorf("BuildTLSConfig(CertFile=%q) succeeded, want error", certPath)
			}
		}
	})
}

func TestExtractTLSInfo(t *testing.T) {
	t.Run("incomplete_handshake_returns_nil", func(t *testing.T) {
		if got := ExtractTLSInfo(tls.ConnectionState{HandshakeComplete: false}, false); got != nil {
			t.Fatalf("ExtractTLSInfo(incomplete) = %+v, want nil", got)
		}
	})

	t.Run("live_handshake_telemetry", func(t *testing.T) {
		now := time.Now().UTC()
		notAfter := now.Add(45*24*time.Hour + 2*time.Hour)
		pki := newTestPKI(t, "Lemmings Telemetry CA", "telemetry.localhost", "client-tele", now.Add(-time.Hour), notAfter)

		srv := newUnstartedTLSServer(t, &tls.Config{
			Certificates: []tls.Certificate{pki.serverCert},
			MinVersion:   tls.VersionTLS13,
			NextProtos:   []string{"http/1.1"},
		}, nil)

		clientCfg, err := BuildTLSConfig(TLSOptions{
			CAFile:     pki.caCertPath,
			MinVersion: TLSVersion13,
			ServerName: "telemetry.localhost",
		})
		if err != nil {
			t.Fatalf("BuildTLSConfig: %v", err)
		}
		clientCfg.NextProtos = []string{"http/1.1"}

		client := &http.Client{
			Transport: &http.Transport{TLSClientConfig: clientCfg},
			Timeout:   5 * time.Second,
		}
		defer client.CloseIdleConnections()

		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatalf("GET: %v", err)
		}
		_ = resp.Body.Close()

		info := ExtractTLSInfo(*resp.TLS, true)
		if info == nil {
			t.Fatal("ExtractTLSInfo returned nil for completed handshake")
		}
		if info.Version != "TLS 1.3" {
			t.Errorf("Version = %q, want %q", info.Version, "TLS 1.3")
		}
		if info.CipherSuite == "" {
			t.Error("expected non-empty CipherSuite")
		}
		if info.ALPN != "http/1.1" {
			t.Errorf("ALPN = %q, want %q", info.ALPN, "http/1.1")
		}
		if info.ServerName != "telemetry.localhost" {
			t.Errorf("ServerName = %q, want %q", info.ServerName, "telemetry.localhost")
		}
		if info.CertSubject != "telemetry.localhost" {
			t.Errorf("CertSubject = %q, want %q", info.CertSubject, "telemetry.localhost")
		}
		if info.CertIssuer != "Lemmings Telemetry CA" {
			t.Errorf("CertIssuer = %q, want %q", info.CertIssuer, "Lemmings Telemetry CA")
		}
		if info.CertNotAfter.IsZero() {
			t.Error("expected non-zero CertNotAfter")
		}
		if info.CertDaysLeft < 44 || info.CertDaysLeft > 45 {
			t.Errorf("CertDaysLeft = %d, want 44 or 45", info.CertDaysLeft)
		}
		if !info.MutualTLS {
			t.Error("expected MutualTLS = true")
		}

		// Verify JSON tags and wire schema.
		raw, err := json.Marshal(info)
		if err != nil {
			t.Fatalf("json.Marshal(TLSInfo): %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		for _, k := range []string{"version", "cipher_suite", "alpn", "server_name", "cert_subject", "cert_issuer", "cert_not_after", "cert_days_left", "mutual_tls"} {
			if _, ok := m[k]; !ok {
				t.Errorf("JSON output missing key %q: %s", k, raw)
			}
		}
	})

	t.Run("expired_clipped_and_empty_cn_fallback", func(t *testing.T) {
		longOrg := strings.Repeat("OrgName", 60) + "\r\nInjected"
		leaf := &x509.Certificate{
			Subject:  pkix.Name{Organization: []string{longOrg}},
			Issuer:   pkix.Name{CommonName: strings.Repeat("Issuer", 60)},
			NotAfter: time.Now().UTC().Add(-2 * time.Hour),
		}
		info := ExtractTLSInfo(tls.ConnectionState{
			HandshakeComplete: true,
			Version:           tls.VersionTLS12,
			CipherSuite:       tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			PeerCertificates:  []*x509.Certificate{leaf},
		}, false)
		if info == nil {
			t.Fatal("expected non-nil TLSInfo")
		}
		if info.CertDaysLeft >= 0 {
			t.Errorf("expired cert CertDaysLeft = %d, want < 0", info.CertDaysLeft)
		}
		if len(info.CertSubject) > maxTLSInfoFieldSize || strings.ContainsAny(info.CertSubject, "\r\n\x00") {
			t.Errorf("CertSubject not clipped/sanitized: len=%d val=%q", len(info.CertSubject), info.CertSubject)
		}
		if len(info.CertIssuer) > maxTLSInfoFieldSize {
			t.Errorf("CertIssuer not clipped: len=%d", len(info.CertIssuer))
		}

		// Zero CertDaysLeft must still serialize (no omitempty tag).
		soon := &x509.Certificate{
			Subject:  pkix.Name{CommonName: "expiring.example"},
			NotAfter: time.Now().UTC().Add(6 * time.Hour),
		}
		soonInfo := ExtractTLSInfo(tls.ConnectionState{
			HandshakeComplete: true,
			Version:           tls.VersionTLS13,
			PeerCertificates:  []*x509.Certificate{soon},
		}, false)
		if soonInfo.CertDaysLeft != 0 {
			t.Fatalf("soon CertDaysLeft = %d, want 0", soonInfo.CertDaysLeft)
		}
		raw, err := json.Marshal(soonInfo)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		if !strings.Contains(string(raw), `"cert_days_left":0`) {
			t.Errorf("expected cert_days_left:0 in JSON, got %s", raw)
		}

		// Empty PeerCertificates must not panic.
		emptyInfo := ExtractTLSInfo(tls.ConnectionState{HandshakeComplete: true}, false)
		if emptyInfo == nil || emptyInfo.CertSubject != "" || !emptyInfo.CertNotAfter.IsZero() {
			t.Errorf("unexpected empty-peer TLSInfo: %+v", emptyInfo)
		}
	})
}
