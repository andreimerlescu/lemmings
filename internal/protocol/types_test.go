package protocol_test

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
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"golang.org/x/net/websocket"
)

func TestResolveLBBackend(t *testing.T) {
	t.Parallel()

	hdr := http.Header{}
	hdr.Set("X-Served-By", "arcade-node-2")
	hdr.Set("X-Custom-Edge", "edge-west-9")

	tests := []struct {
		name      string
		headers   http.Header
		lbHeaders []string
		peerAddr  string
		want      string
	}{
		{
			name:      "explicit LB headers checked in order",
			headers:   hdr,
			lbHeaders: []string{"X-Missing", "X-Custom-Edge", "X-Served-By"},
			peerAddr:  "127.0.0.1:8080",
			want:      "edge-west-9",
		},
		{
			name:      "explicit LB headers fall back to peerAddr when absent",
			headers:   hdr,
			lbHeaders: []string{"X-Missing"},
			peerAddr:  "127.0.0.1:8080",
			want:      "127.0.0.1:8080",
		},
		{
			name:      "default LB headers match X-Served-By when lbHeaders empty",
			headers:   hdr,
			lbHeaders: nil,
			peerAddr:  "127.0.0.1:8080",
			want:      "arcade-node-2",
		},
		{
			name:      "fallback to peerAddr when headers nil",
			headers:   nil,
			lbHeaders: nil,
			peerAddr:  "10.0.0.5:443",
			want:      "10.0.0.5:443",
		},
		{
			name:      "strips control chars",
			headers:   http.Header{"X-Node": []string{"  node-1\r\ninjected  "}},
			lbHeaders: []string{"X-Node"},
			peerAddr:  "127.0.0.1:80",
			want:      "node-1injected",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := protocol.ResolveLBBackend(tt.headers, tt.lbHeaders, tt.peerAddr)
			if got != tt.want {
				t.Errorf("ResolveLBBackend() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyAuthHeaders(t *testing.T) {
	t.Parallel()

	t.Run("applies headers, skips Host, sets Bearer when Authorization absent", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/test", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		auth := protocol.AuthConfig{
			Bearer: secrets.New("unit-bearer-value-alpha"),
			Headers: []secrets.Header{
				{Key: "Host", Value: secrets.New("spoofed.example")},
				{Key: "host", Value: secrets.New("spoofed2.example")},
				{Key: "X-API-Key", Value: secrets.New("unit-api-value-beta")},
				{Key: "X-Bad\r\nKey", Value: secrets.New("ignored")},
			},
			UserAgent: "lemmings-test/2.1.0",
		}

		protocol.ApplyAuthHeaders(req, auth)

		if got := req.Header.Get("Host"); got != "" {
			t.Errorf("Host header should be skipped, got %q", got)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer unit-bearer-value-alpha" {
			t.Errorf("Authorization = %q, want Bearer token", got)
		}
		if got := req.Header.Get("X-API-Key"); got != "unit-api-value-beta" {
			t.Errorf("X-API-Key = %q, want %q", got, "unit-api-value-beta")
		}
		if got := req.Header.Get("User-Agent"); got != "lemmings-test/2.1.0" {
			t.Errorf("User-Agent = %q, want %q", got, "lemmings-test/2.1.0")
		}
	})

	t.Run("Authorization in Headers overrides Bearer", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/test", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		auth := protocol.AuthConfig{
			Bearer: secrets.New("should-not-win-value"),
			Headers: []secrets.Header{
				{Key: "authorization", Value: secrets.New("Custom scheme-value")},
			},
		}

		protocol.ApplyAuthHeaders(req, auth)

		if got := req.Header.Get("Authorization"); got != "Custom scheme-value" {
			t.Errorf("Authorization = %q, want %q", got, "Custom scheme-value")
		}
	})

	t.Run("nil request does not panic", func(t *testing.T) {
		protocol.ApplyAuthHeaders(nil, protocol.AuthConfig{Bearer: secrets.New("unit-value")})
	})
}

func TestAuthConfig_NoSecretLeak(t *testing.T) {
	t.Parallel()

	const sentinelBearer = "SENTINEL-do-not-print-bearer-0123"
	const sentinelHeader = "SENTINEL-do-not-print-header-4567"

	pki := newProtocolTestPKI(t, "no-leak-server")
	tlsCfg, err := discovery.BuildTLSConfig(discovery.TLSOptions{
		CAFile:   pki.caCertPath,
		CertFile: pki.clientCertPath,
		KeyFile:  pki.clientKeyPath,
	})
	if err != nil {
		t.Fatalf("BuildTLSConfig: %v", err)
	}

	auth := protocol.AuthConfig{
		Bearer: secrets.New(sentinelBearer),
		Headers: []secrets.Header{
			{Key: "X-Custom-Auth", Value: secrets.New(sentinelHeader)},
		},
		LBHeaders:    []string{"X-Served-By"},
		TLSConfig:    tlsCfg,
		MaxBodyBytes: 4096,
		Timeout:      2 * time.Second,
		UserAgent:    "lemmings-test",
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	logger.Info("auth check", "auth", auth, "bearer", auth.Bearer, "headers", auth.Headers)

	jsonBytes, err := json.Marshal(auth)
	if err != nil {
		t.Fatalf("json.Marshal(auth): %v", err)
	}

	outputs := []struct {
		name string
		text string
	}{
		{"fmt %v", fmt.Sprintf("%v", auth)},
		{"fmt %+v", fmt.Sprintf("%+v", auth)},
		{"fmt %#v", fmt.Sprintf("%#v", auth)},
		{"json.Marshal", string(jsonBytes)},
		{"slog", logBuf.String()},
	}

	for _, out := range outputs {
		if strings.Contains(out.text, sentinelBearer) {
			t.Errorf("%s leaked bearer sentinel", out.name)
		}
		if strings.Contains(out.text, sentinelHeader) {
			t.Errorf("%s leaked header sentinel", out.name)
		}
	}
}

// protocolTestPKI holds ephemeral runtime-generated ECDSA certificates and keys
// inside t.TempDir() so no private key material is ever hardcoded in source.
type protocolTestPKI struct {
	caPool         *x509.CertPool
	caCertPath     string
	serverCert     tls.Certificate
	clientCertPath string
	clientKeyPath  string
}

func newProtocolTestPKI(t *testing.T, serverCN string) protocolTestPKI {
	t.Helper()
	dir := t.TempDir()
	now := time.Now().UTC()
	notBefore := now.Add(-time.Hour)
	notAfter := now.Add(30 * 24 * time.Hour)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Lemmings Protocol Test CA"},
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
		t.Fatal("append CA cert failed")
	}

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: serverCN},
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

	cliKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	cliTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "lemmings-test-client"},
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

	return protocolTestPKI{
		caPool:         caPool,
		caCertPath:     caCertPath,
		serverCert:     srvCert,
		clientCertPath: clientCertPath,
		clientKeyPath:  clientKeyPath,
	}
}

func assertMTLS13Info(t *testing.T, label string, info *discovery.TLSInfo, wantSubject string) {
	t.Helper()
	if info == nil {
		t.Fatalf("%s: TLSInfo is nil, want populated telemetry", label)
	}
	if info.Version != "TLS 1.3" {
		t.Errorf("%s: TLS.Version = %q, want %q", label, info.Version, "TLS 1.3")
	}
	if !info.MutualTLS {
		t.Errorf("%s: TLS.MutualTLS = false, want true", label)
	}
	if info.CertSubject != wantSubject {
		t.Errorf("%s: TLS.CertSubject = %q, want %q", label, info.CertSubject, wantSubject)
	}
	if info.CertIssuer != "Lemmings Protocol Test CA" {
		t.Errorf("%s: TLS.CertIssuer = %q, want %q", label, info.CertIssuer, "Lemmings Protocol Test CA")
	}
	if info.CipherSuite == "" {
		t.Errorf("%s: TLS.CipherSuite is empty", label)
	}
	if info.CertDaysLeft <= 0 {
		t.Errorf("%s: TLS.CertDaysLeft = %d, want > 0", label, info.CertDaysLeft)
	}
}

func TestTLSInfoAndMTLS_HTTPAndWSS(t *testing.T) {
	t.Parallel()

	pki := newProtocolTestPKI(t, "proto-mtls-server")

	wsEcho := websocket.Server{
		Handler: func(conn *websocket.Conn) {
			for {
				var msg string
				if err := websocket.Message.Receive(conn, &msg); err != nil {
					return
				}
				// Handle JSON-RPC requests as well as plain text echo.
				var req struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
				}
				if json.Unmarshal([]byte(msg), &req) == nil && req.Method != "" {
					resp, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result":  map[string]any{"ok": true},
					})
					if err := websocket.Message.Send(conn, string(resp)); err != nil {
						return
					}
					continue
				}
				if err := websocket.Message.Send(conn, "tls-echo:"+msg); err != nil {
					return
				}
			}
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Served-By", "mcp-tls-node")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"ok": true},
		})
	})
	mux.HandleFunc("/legacy/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Served-By", "legacy-tls-node")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, "event: endpoint\ndata: /legacy/msg\n\n")
		flusher.Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("/legacy/msg", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID any `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"legacy": true},
		})
	})
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID any `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Served-By", "rpc-tls-node")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  "pong",
		})
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Served-By", "sse-tls-node")
		_, _ = fmt.Fprint(w, "event: tick\ndata: hello-tls\n\n")
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Served-By", "ws-tls-node")
		wsEcho.ServeHTTP(w, r)
	})

	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    pki.caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS13,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	mtlsCfg, err := discovery.BuildTLSConfig(discovery.TLSOptions{
		CAFile:     pki.caCertPath,
		CertFile:   pki.clientCertPath,
		KeyFile:    pki.clientKeyPath,
		MinVersion: discovery.TLSVersion13,
	})
	if err != nil {
		t.Fatalf("BuildTLSConfig(mTLS): %v", err)
	}
	caOnlyCfg, err := discovery.BuildTLSConfig(discovery.TLSOptions{
		CAFile:     pki.caCertPath,
		MinVersion: discovery.TLSVersion13,
	})
	if err != nil {
		t.Fatalf("BuildTLSConfig(CA-only): %v", err)
	}

	t.Run("MCP Streamable HTTP captures TLSInfo on fresh and reused connections", func(t *testing.T) {
		auth := protocol.AuthConfig{TLSConfig: mtlsCfg.Clone(), Timeout: 3 * time.Second}
		c, err := protocol.NewMCPClient(protocol.MCPClientConfig{
			Transport: protocol.MCPStreamableHTTP,
			URL:       srv.URL + "/mcp",
			Auth:      auth,
		})
		if err != nil {
			t.Fatalf("NewMCPClient: %v", err)
		}
		t.Cleanup(func() { _ = c.Close(t.Context()) })

		// Mutating caller's TLSConfig after construction must not break client (cloneAuthConfig).
		auth.TLSConfig.Certificates = nil
		auth.TLSConfig.RootCAs = nil

		out1 := c.CallRPC(t.Context(), "ping", map[string]any{}, false)
		if out1.Err != nil {
			t.Fatalf("MCP first call failed: %v", out1.Err)
		}
		assertMTLS13Info(t, "mcp-1", out1.TLS, "proto-mtls-server")

		out2 := c.CallRPC(t.Context(), "ping", map[string]any{}, false)
		if out2.Err != nil {
			t.Fatalf("MCP second call failed: %v", out2.Err)
		}
		assertMTLS13Info(t, "mcp-2-reused", out2.TLS, "proto-mtls-server")
	})

	t.Run("MCP Legacy SSE captures TLSInfo", func(t *testing.T) {
		c, err := protocol.NewMCPClient(protocol.MCPClientConfig{
			Transport: protocol.MCPLegacySSE,
			URL:       srv.URL + "/legacy/sse",
			Auth:      protocol.AuthConfig{TLSConfig: mtlsCfg.Clone(), Timeout: 3 * time.Second},
		})
		if err != nil {
			t.Fatalf("NewMCPClient(legacy-sse): %v", err)
		}
		t.Cleanup(func() { _ = c.Close(t.Context()) })

		out := c.CallRPC(t.Context(), "ping", map[string]any{}, false)
		if out.Err != nil {
			t.Fatalf("MCP legacy SSE call failed: %v", out.Err)
		}
		assertMTLS13Info(t, "mcp-legacy-sse", out.TLS, "proto-mtls-server")
	})

	t.Run("JSONRPC HTTP captures TLSInfo and enforces mTLS/CA", func(t *testing.T) {
		c, err := protocol.NewJSONRPCClient(srv.URL+"/rpc", nil, nil, protocol.AuthConfig{
			TLSConfig: mtlsCfg.Clone(),
			Timeout:   3 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewJSONRPCClient: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })

		out1 := c.Call(t.Context(), "ping", nil)
		if out1.Err != nil {
			t.Fatalf("JSONRPC first call failed: %v", out1.Err)
		}
		assertMTLS13Info(t, "jsonrpc-1", out1.TLS, "proto-mtls-server")

		out2 := c.Call(t.Context(), "ping", nil)
		if out2.Err != nil {
			t.Fatalf("JSONRPC second call failed: %v", out2.Err)
		}
		assertMTLS13Info(t, "jsonrpc-2", out2.TLS, "proto-mtls-server")

		// Missing client cert fails closed.
		cNoCert, err := protocol.NewJSONRPCClient(srv.URL+"/rpc", nil, nil, protocol.AuthConfig{
			TLSConfig: caOnlyCfg.Clone(),
			Timeout:   3 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewJSONRPCClient(ca-only): %v", err)
		}
		t.Cleanup(func() { _ = cNoCert.Close() })
		if out := cNoCert.Call(t.Context(), "ping", nil); out.Err == nil {
			t.Fatal("JSONRPC without client cert unexpectedly succeeded")
		}

		// Untrusted CA fails closed with ErrorKind "tls".
		cUntrusted, err := protocol.NewJSONRPCClient(srv.URL+"/rpc", nil, nil, protocol.AuthConfig{
			Timeout: 3 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewJSONRPCClient(untrusted): %v", err)
		}
		t.Cleanup(func() { _ = cUntrusted.Close() })
		outUntrusted := cUntrusted.Call(t.Context(), "ping", nil)
		if outUntrusted.Err == nil {
			t.Fatal("JSONRPC with untrusted CA unexpectedly succeeded")
		}
		if outUntrusted.ErrorKind != "tls" {
			t.Errorf("JSONRPC untrusted CA ErrorKind = %q, want %q", outUntrusted.ErrorKind, "tls")
		}
	})

	t.Run("SSEClient captures TLSInfo", func(t *testing.T) {
		c := protocol.NewSSEClient(nil, protocol.AuthConfig{
			TLSConfig: mtlsCfg.Clone(),
			Timeout:   3 * time.Second,
		})
		out, evs := c.Stream(t.Context(), srv.URL+"/events", 1, 2*time.Second, "tick", "")
		if out.Err != nil {
			t.Fatalf("SSE Stream failed: %v", out.Err)
		}
		if len(evs) != 1 || evs[0].Data != "hello-tls" {
			t.Fatalf("SSE events = %+v, want 1 event with hello-tls", evs)
		}
		assertMTLS13Info(t, "sse", out.TLS, "proto-mtls-server")
	})

	t.Run("DialWS and JSONRPC over wss capture TLSInfo and enforce mTLS", func(t *testing.T) {
		wssURL := "wss" + strings.TrimPrefix(srv.URL, "https") + "/ws"

		ws, err := protocol.DialWS(t.Context(), wssURL, nil, protocol.AuthConfig{
			TLSConfig: mtlsCfg.Clone(),
			Timeout:   3 * time.Second,
		})
		if err != nil {
			t.Fatalf("DialWS(wss mTLS): %v", err)
		}
		t.Cleanup(func() { _ = ws.Close() })

		hs := ws.HandshakeOutcome()
		assertMTLS13Info(t, "ws-handshake", hs.TLS, "proto-mtls-server")

		ex := ws.Exchange(t.Context(), "hi", time.Second, "tls-echo:hi")
		if ex.Err != nil {
			t.Fatalf("WS Exchange failed: %v", ex.Err)
		}
		assertMTLS13Info(t, "ws-exchange", ex.TLS, "proto-mtls-server")

		// JSONRPC over wss:// inherits TLSInfo.
		rpcWS, err := protocol.NewJSONRPCClient(wssURL, nil, nil, protocol.AuthConfig{
			TLSConfig: mtlsCfg.Clone(),
			Timeout:   3 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewJSONRPCClient(wss): %v", err)
		}
		t.Cleanup(func() { _ = rpcWS.Close() })
		rpcOut := rpcWS.Call(t.Context(), "ping", nil)
		if rpcOut.Err != nil {
			t.Fatalf("JSONRPC wss Call failed: %v", rpcOut.Err)
		}
		assertMTLS13Info(t, "jsonrpc-wss", rpcOut.TLS, "proto-mtls-server")

		// Missing client cert fails on wss:// (TLS 1.3 alert arrives on handshake/first read).
		badWS, err := protocol.DialWS(t.Context(), wssURL, nil, protocol.AuthConfig{
			TLSConfig: caOnlyCfg.Clone(),
			Timeout:   2 * time.Second,
		})
		if err == nil {
			t.Cleanup(func() { _ = badWS.Close() })
			t.Fatal("DialWS(wss) without client cert unexpectedly succeeded")
		}

		// Untrusted CA fails on wss://.
		untrustedWS, err := protocol.DialWS(t.Context(), wssURL, nil, protocol.AuthConfig{
			Timeout: 2 * time.Second,
		})
		if err == nil {
			t.Cleanup(func() { _ = untrustedWS.Close() })
			t.Fatal("DialWS(wss) with untrusted CA unexpectedly succeeded")
		}
	})
}

func TestTLSConfigForAuth_TLS12CipherSuitesAndHardening(t *testing.T) {
	t.Parallel()

	pki := newProtocolTestPKI(t, "tls12-cipher-server")
	rpcHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID any `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  "ok",
		})
	})

	filterTLS12Suites := func(offered []uint16) []uint16 {
		out := make([]uint16, 0, len(offered))
		for _, id := range offered {
			// Skip TLS 1.3 cipher suites (0x1301..0x1305) and SCSV markers.
			if (id >= 0x1301 && id <= 0x1305) || id == 0x00ff || id == 0x5600 {
				continue
			}
			out = append(out, id)
		}
		return out
	}

	var offeredMu sync.Mutex
	var lastOffered []uint16
	aeadSrv := httptest.NewUnstartedServer(rpcHandler)
	aeadSrv.TLS = &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		MinVersion:   tls.VersionTLS12,
		MaxVersion:   tls.VersionTLS12,
		CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			offeredMu.Lock()
			lastOffered = slices.Clone(hello.CipherSuites)
			offeredMu.Unlock()
			return nil, nil
		},
	}
	aeadSrv.StartTLS()
	t.Cleanup(aeadSrv.Close)

	cbcSrv := httptest.NewUnstartedServer(rpcHandler)
	cbcSrv.TLS = &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		MinVersion:   tls.VersionTLS12,
		MaxVersion:   tls.VersionTLS12,
		CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA},
	}
	cbcSrv.StartTLS()
	t.Cleanup(cbcSrv.Close)

	wantSuites := discovery.MinTLSConfig().CipherSuites

	t.Run("defaults modern TLS 1.2 cipher suites when caller TLSConfig omits CipherSuites", func(t *testing.T) {
		for _, minVer := range []uint16{0, tls.VersionTLS10, tls.VersionTLS12} {
			callerCfg := &tls.Config{
				RootCAs:            pki.caPool,
				MinVersion:         minVer,
				InsecureSkipVerify: true, // must be forced false
			}
			c, err := protocol.NewJSONRPCClient(aeadSrv.URL, nil, nil, protocol.AuthConfig{
				TLSConfig: callerCfg,
				Timeout:   3 * time.Second,
			})
			if err != nil {
				t.Fatalf("NewJSONRPCClient(minVer=%#x): %v", minVer, err)
			}
			t.Cleanup(func() { _ = c.Close() })

			out := c.Call(t.Context(), "ping", nil)
			if out.Err != nil {
				t.Fatalf("Call(minVer=%#x) against AEAD TLS 1.2 server failed: %v", minVer, out.Err)
			}
			if out.TLS == nil || out.TLS.Version != "TLS 1.2" {
				t.Fatalf("Call(minVer=%#x) TLS = %+v, want TLS 1.2", minVer, out.TLS)
			}

			offeredMu.Lock()
			gotTLS12 := filterTLS12Suites(lastOffered)
			offeredMu.Unlock()
			if !slices.Equal(gotTLS12, wantSuites) {
				t.Errorf("minVer=%#x offered TLS 1.2 CipherSuites = %v, want %v", minVer, gotTLS12, wantSuites)
			}

			// Legacy CBC-only TLS 1.2 server must fail closed.
			cbcClient, err := protocol.NewJSONRPCClient(cbcSrv.URL, nil, nil, protocol.AuthConfig{
				TLSConfig: callerCfg,
				Timeout:   3 * time.Second,
			})
			if err != nil {
				t.Fatalf("NewJSONRPCClient(cbc, minVer=%#x): %v", minVer, err)
			}
			t.Cleanup(func() { _ = cbcClient.Close() })
			cbcOut := cbcClient.Call(t.Context(), "ping", nil)
			if cbcOut.Err == nil || !strings.Contains(cbcOut.Err.Error(), "tls:") {
				t.Errorf("minVer=%#x against CBC-only server = (err=%v, kind=%q), want TLS handshake failure", minVer, cbcOut.Err, cbcOut.ErrorKind)
			}
		}
	})

	t.Run("forces InsecureSkipVerify false on untrusted server", func(t *testing.T) {
		c, err := protocol.NewJSONRPCClient(aeadSrv.URL, nil, nil, protocol.AuthConfig{
			TLSConfig: &tls.Config{InsecureSkipVerify: true},
			Timeout:   3 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewJSONRPCClient: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })

		out := c.Call(t.Context(), "ping", nil)
		if out.Err == nil || out.ErrorKind != "tls" {
			t.Fatalf("untrusted server with InsecureSkipVerify=true = (err=%v, kind=%q), want tls error", out.Err, out.ErrorKind)
		}
	})

	t.Run("preserves explicit non-empty TLS 1.2 CipherSuites and TLS 1.3 MinVersion", func(t *testing.T) {
		customSuites := []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384}
		cCustom, err := protocol.NewJSONRPCClient(aeadSrv.URL, nil, nil, protocol.AuthConfig{
			TLSConfig: &tls.Config{
				RootCAs:      pki.caPool,
				MinVersion:   tls.VersionTLS12,
				CipherSuites: customSuites,
			},
			Timeout: 3 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewJSONRPCClient(custom suites): %v", err)
		}
		t.Cleanup(func() { _ = cCustom.Close() })

		// aeadSrv only accepts AES_128_GCM_SHA256, so custom AES_256_GCM_SHA384 fails
		// handshake while offering strictly the caller's explicit suite.
		outCustom := cCustom.Call(t.Context(), "ping", nil)
		if outCustom.Err == nil || !strings.Contains(outCustom.Err.Error(), "tls:") {
			t.Fatalf("custom non-matching cipher suite = (err=%v, kind=%q), want TLS handshake failure", outCustom.Err, outCustom.ErrorKind)
		}
		offeredMu.Lock()
		gotCustom := filterTLS12Suites(lastOffered)
		offeredMu.Unlock()
		if !slices.Equal(gotCustom, customSuites) {
			t.Errorf("explicit TLS 1.2 CipherSuites offered = %v, want %v", gotCustom, customSuites)
		}

		// MinVersion TLS 1.3 must not be downgraded to TLS 1.2.
		c13, err := protocol.NewJSONRPCClient(aeadSrv.URL, nil, nil, protocol.AuthConfig{
			TLSConfig: &tls.Config{
				RootCAs:    pki.caPool,
				MinVersion: tls.VersionTLS13,
			},
			Timeout: 3 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewJSONRPCClient(TLS 1.3): %v", err)
		}
		t.Cleanup(func() { _ = c13.Close() })
		out13 := c13.Call(t.Context(), "ping", nil)
		if out13.Err == nil || !strings.Contains(out13.Err.Error(), "tls:") {
			t.Fatalf("TLS 1.3 client against TLS 1.2-max server = (err=%v, kind=%q), want TLS handshake failure", out13.Err, out13.ErrorKind)
		}
	})
}
