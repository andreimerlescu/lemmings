package swarm

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/events"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"golang.org/x/net/websocket"
)

func TestNewLemmingTransport_ConnModes(t *testing.T) {
	trReuse := newLemmingTransport(ConnModeReuse)
	if trReuse.DisableKeepAlives || !trReuse.ForceAttemptHTTP2 || trReuse.MaxIdleConns <= 0 {
		t.Errorf("unexpected reuse transport: DisableKeepAlives=%v ForceH2=%v MaxIdleConns=%d",
			trReuse.DisableKeepAlives, trReuse.ForceAttemptHTTP2, trReuse.MaxIdleConns)
	}

	trFresh := newLemmingTransport(ConnModeFresh)
	if !trFresh.DisableKeepAlives || trFresh.ForceAttemptHTTP2 || trFresh.MaxIdleConns != -1 {
		t.Errorf("unexpected fresh transport: DisableKeepAlives=%v ForceH2=%v MaxIdleConns=%d",
			trFresh.DisableKeepAlives, trFresh.ForceAttemptHTTP2, trFresh.MaxIdleConns)
	}

	trHTTP1 := newLemmingTransport(ConnModeHTTP1)
	if trHTTP1.DisableKeepAlives || trHTTP1.ForceAttemptHTTP2 || trHTTP1.TLSNextProto == nil {
		t.Errorf("unexpected http1 transport: DisableKeepAlives=%v ForceH2=%v TLSNextProto=%v",
			trHTTP1.DisableKeepAlives, trHTTP1.ForceAttemptHTTP2, trHTTP1.TLSNextProto)
	}
}

func TestJSONRPC_ConnModeFreshVsReuse(t *testing.T) {
	runMode := func(t *testing.T, mode string) (uniqueRemoteAddrs int, reusedVisits int) {
		t.Helper()
		var (
			mu    sync.Mutex
			addrs = make(map[string]struct{})
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			addrs[r.RemoteAddr] = struct{}{}
			mu.Unlock()

			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Served-By", "rpc-box-1")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"method": req.Method},
			})
		}))
		defer srv.Close()

		sink := &sliceLifeSink{}
		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/rpc"
		cfg.Protocol = protocol.JSONRPC
		cfg.RPCMethod = "math.ping"
		cfg.RPCParams = `{"n":1}`
		cfg.ConnMode = mode
		cfg.Terrain = 1
		cfg.Pack = 1
		cfg.Limit = 1
		cfg.MaxPages = 5
		cfg.Until = 5 * time.Second

		sw, err := New(context.Background(), cfg, Options{LifeSink: sink})
		if err != nil {
			t.Fatalf("New(%s): %v", mode, err)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("Run(%s): %v", mode, err)
		}
		if got := sw.Metrics().FailedVisits.Load(); got != 0 {
			t.Fatalf("mode %s had %d failed visits", mode, got)
		}
		for _, ll := range sink.snapshot() {
			for _, v := range ll.Visits {
				if v.Timing.Reused {
					reusedVisits++
				}
			}
		}
		mu.Lock()
		uniqueRemoteAddrs = len(addrs)
		mu.Unlock()
		return uniqueRemoteAddrs, reusedVisits
	}

	reuseConns, reuseCount := runMode(t, ConnModeReuse)
	if reuseConns != 1 || reuseCount < 4 {
		t.Errorf("ConnModeReuse: uniqueConns=%d (want 1), reusedVisits=%d (want >=4)", reuseConns, reuseCount)
	}

	freshConns, freshCount := runMode(t, ConnModeFresh)
	if freshConns != 5 || freshCount != 0 {
		t.Errorf("ConnModeFresh: uniqueConns=%d (want 5), reusedVisits=%d (want 0)", freshConns, freshCount)
	}
}

func TestJSONRPC_MultiTarget_RoundRobinStickyAndLBHeader(t *testing.T) {
	newRPCBackend := func(backendName string, hits *atomic.Int64) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Node-Id", backendName)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  backendName,
			})
		}))
	}

	var hitsA, hitsB atomic.Int64
	srvA := newRPCBackend("backend-alpha", &hitsA)
	defer srvA.Close()
	srvB := newRPCBackend("backend-beta", &hitsB)
	defer srvB.Close()

	multiHit := srvA.URL + "/rpc, " + srvB.URL + "/rpc"

	t.Run("round-robin balances across backends and tracks LBHeader", func(t *testing.T) {
		hitsA.Store(0)
		hitsB.Store(0)

		bus := events.NewBus()
		evLog := events.NewLog(128)
		bus.Subscribe(evLog.AsSubscriber())
		sink := &sliceLifeSink{}

		cfg := DefaultConfig()
		cfg.Hit = multiHit
		cfg.TargetStrategy = TargetStrategyRoundRobin
		cfg.LBHeaders = []string{"X-Node-Id"}
		cfg.RPCMethod = "math.add"
		cfg.RPCParams = `[1,2]`
		cfg.Terrain = 1
		cfg.Pack = 2
		cfg.Limit = 2
		cfg.MaxPages = 4
		cfg.Until = 5 * time.Second

		sw, err := New(context.Background(), cfg, Options{Bus: bus, LifeSink: sink})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("Run: %v", err)
		}

		if hitsA.Load() != 4 || hitsB.Load() != 4 {
			t.Errorf("round-robin hits: A=%d B=%d, want 4 and 4", hitsA.Load(), hitsB.Load())
		}
		if sw.Metrics().FailedVisits.Load() != 0 {
			t.Errorf("FailedVisits = %d, want 0", sw.Metrics().FailedVisits.Load())
		}

		backendCounts := map[string]int{}
		for _, ll := range sink.snapshot() {
			for _, v := range ll.Visits {
				if v.Protocol != protocol.JSONRPC || v.Operation != "rpc:math.add" {
					t.Errorf("unexpected visit: proto=%q op=%q", v.Protocol, v.Operation)
				}
				if v.PeerAddr == "" {
					t.Error("expected non-empty PeerAddr")
				}
				backendCounts[v.Backend]++
			}
		}
		if backendCounts["backend-alpha"] != 4 || backendCounts["backend-beta"] != 4 {
			t.Errorf("visit backend counts = %v, want alpha:4 beta:4", backendCounts)
		}

		evBackends := map[string]int{}
		for _, ev := range evLog.Snapshot() {
			if ev.Kind == events.VisitComplete {
				evBackends[ev.Backend]++
			}
		}
		if evBackends["backend-alpha"] != 4 || evBackends["backend-beta"] != 4 {
			t.Errorf("event backend counts = %v, want alpha:4 beta:4", evBackends)
		}
	})

	t.Run("sticky-lemming pins each lemming to one backend", func(t *testing.T) {
		hitsA.Store(0)
		hitsB.Store(0)

		sink := &sliceLifeSink{}
		cfg := DefaultConfig()
		cfg.Hit = multiHit
		cfg.TargetStrategy = TargetStrategyStickyLemming
		cfg.LBHeaders = []string{"X-Node-Id"}
		cfg.RPCMethod = "math.add"
		cfg.Terrain = 1
		cfg.Pack = 4
		cfg.Limit = 4
		cfg.MaxPages = 3
		cfg.Until = 5 * time.Second

		sw, err := New(context.Background(), cfg, Options{LifeSink: sink})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("Run: %v", err)
		}

		if hitsA.Load() != 6 || hitsB.Load() != 6 {
			t.Errorf("sticky-lemming hits: A=%d B=%d, want 6 and 6", hitsA.Load(), hitsB.Load())
		}
		for _, ll := range sink.snapshot() {
			seen := map[string]bool{}
			for _, v := range ll.Visits {
				seen[v.Backend] = true
			}
			if len(seen) != 1 {
				t.Errorf("lemming #%d hit multiple backends under sticky-lemming: %v", ll.Identity.Number, seen)
			}
			wantBackend := "backend-alpha"
			if (ll.Identity.Number-1)%2 == 1 {
				wantBackend = "backend-beta"
			}
			if !seen[wantBackend] {
				t.Errorf("lemming #%d hit %v, want %q", ll.Identity.Number, seen, wantBackend)
			}
		}
	})

	t.Run("random strategy succeeds across multi-target pool", func(t *testing.T) {
		sink := &sliceLifeSink{}
		cfg := DefaultConfig()
		cfg.Hit = multiHit
		cfg.TargetStrategy = TargetStrategyRandom
		cfg.LBHeaders = []string{"X-Node-Id"}
		cfg.RPCMethod = "math.add"
		cfg.Terrain = 1
		cfg.Pack = 2
		cfg.Limit = 2
		cfg.MaxPages = 8
		cfg.Until = 5 * time.Second

		sw, err := New(context.Background(), cfg, Options{LifeSink: sink})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := sw.Run(context.Background()); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if sw.Metrics().TotalVisits.Load() != 16 || sw.Metrics().FailedVisits.Load() != 0 {
			t.Errorf("TotalVisits=%d FailedVisits=%d", sw.Metrics().TotalVisits.Load(), sw.Metrics().FailedVisits.Load())
		}
	})
}

func TestHTTP_AuthHeadersStepOverrideAndLBBackend(t *testing.T) {
	var seenAuth, seenCustom, seenOverride atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/global":
			seenAuth.Store(r.Header.Get("Authorization"))
			seenCustom.Store(r.Header.Get("X-Tenant"))
			w.Header().Set("X-Backend-Node", "http-edge-9")
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "ok-global")
		case "/override":
			seenOverride.Store(r.Header.Get("X-Tenant"))
			// No LB header -> must fall back to PeerAddr!
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "ok-override")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	yamlDoc := `
name: auth-lb
plan:
  - name: global
    path: /global
  - name: override
    path: /override
    with-headers:
      - key: X-Tenant
        value: tenant-override
`
	plans, err := plan.ParsePlanYAML(strings.NewReader(yamlDoc), "auth", srv.URL, 10)
	if err != nil {
		t.Fatalf("ParsePlanYAML: %v", err)
	}
	suite, err := plan.NewSuite(plans)
	if err != nil {
		t.Fatalf("NewSuite: %v", err)
	}

	sink := &sliceLifeSink{}
	cfg := DefaultConfig()
	cfg.Hit = srv.URL + "/global"
	cfg.Terrain = 1
	cfg.Pack = 1
	cfg.Limit = 1
	cfg.Until = 5 * time.Second
	cfg.Plan = suite
	cfg.RogueRate = 0
	cfg.AuthBearer = secrets.New("fake-http-bearer-val")
	cfg.ExtraHeaders = []secrets.Header{{Key: "X-Tenant", Value: secrets.New("tenant-global")}}
	cfg.LBHeaders = []string{"X-Backend-Node"}

	sw, err := New(context.Background(), cfg, Options{LifeSink: sink})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := sw.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if got, _ := seenAuth.Load().(string); got != "Bearer fake-http-bearer-val" {
		t.Errorf("Authorization = %q, want Bearer fake-http-bearer-val", got)
	}
	if got, _ := seenCustom.Load().(string); got != "tenant-global" {
		t.Errorf("X-Tenant on /global = %q, want tenant-global", got)
	}
	if got, _ := seenOverride.Load().(string); got != "tenant-override" {
		t.Errorf("X-Tenant on /override = %q, want tenant-override", got)
	}

	logs := sink.snapshot()
	if len(logs) != 1 || len(logs[0].Visits) != 2 {
		t.Fatalf("unexpected logs: %+v", logs)
	}
	v1, v2 := logs[0].Visits[0], logs[0].Visits[1]
	if v1.Backend != "http-edge-9" || v1.PeerAddr == "" {
		t.Errorf("v1 Backend=%q PeerAddr=%q, want http-edge-9 + non-empty PeerAddr", v1.Backend, v1.PeerAddr)
	}
	if v2.PeerAddr == "" || v2.Backend != v2.PeerAddr {
		t.Errorf("v2 without LB header: Backend=%q PeerAddr=%q, want Backend==PeerAddr", v2.Backend, v2.PeerAddr)
	}
}

func TestJSONRPC_OverWebSocket_Persistent(t *testing.T) {
	var handshakes atomic.Int64

	wsServer := websocket.Server{
		Handshake: func(cfg *websocket.Config, req *http.Request) error {
			if cfg.Header == nil {
				cfg.Header = make(http.Header)
			}
			cfg.Header.Set("X-Served-By", "ws-rpc-1")
			return nil
		},
		Handler: func(conn *websocket.Conn) {
			handshakes.Add(1)
			defer conn.Close()
			for {
				var raw string
				if err := websocket.Message.Receive(conn, &raw); err != nil {
					return
				}
				var req struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
				}
				if err := json.Unmarshal([]byte(raw), &req); err != nil {
					return
				}
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"pong": req.Method},
				})
				if err := websocket.Message.Send(conn, string(resp)); err != nil {
					return
				}
			}
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Served-By", "ws-rpc-1")
		wsServer.ServeHTTP(w, r)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/rpc"
	cfg := DefaultConfig()
	cfg.Hit = wsURL
	cfg.RPCMethod = "eth_blockNumber"
	cfg.Terrain = 1
	cfg.Pack = 2
	cfg.Limit = 2
	cfg.MaxPages = 3
	cfg.Until = 5 * time.Second

	sw, err := New(context.Background(), cfg, Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if sw.Config().Protocol != protocol.JSONRPC {
		t.Fatalf("Protocol = %q, want jsonrpc", sw.Config().Protocol)
	}
	if err := sw.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if got := handshakes.Load(); got != 2 {
		t.Errorf("WS handshakes = %d, want 2 (persistent per lemming)", got)
	}
	if got := sw.Metrics().TotalVisits.Load(); got != 6 {
		t.Errorf("TotalVisits = %d, want 6", got)
	}
	if got := sw.Metrics().FailedVisits.Load(); got != 0 {
		t.Errorf("FailedVisits = %d, want 0", got)
	}
	if got := sw.Metrics().WSFramesSent.Load(); got != 6 || sw.Metrics().WSFramesRecv.Load() != 6 {
		t.Errorf("WSFramesSent=%d WSFramesRecv=%d, want 6 and 6",
			sw.Metrics().WSFramesSent.Load(), sw.Metrics().WSFramesRecv.Load())
	}
}

type swarmTestPKI struct {
	caPool         *x509.CertPool
	caCertPath     string
	serverCert     tls.Certificate
	clientCertPath string
	clientKeyPath  string
}

// newSwarmTestPKI generates an ephemeral runtime ECDSA P-256 CA, server cert
// (for 127.0.0.1 / localhost), and client mTLS cert in t.TempDir() with 0600
// key permissions (S1, S8).
func newSwarmTestPKI(t *testing.T, serverCN string) swarmTestPKI {
	t.Helper()

	dir := t.TempDir()
	now := time.Now().Add(-time.Hour)
	exp := time.Now().Add(48 * time.Hour)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Lemmings Swarm Test CA"},
		NotBefore:             now,
		NotAfter:              exp,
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
	caCertPath := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caCertPath, caPEM, 0o600); err != nil {
		t.Fatalf("write CA cert: %v", err)
	}
	caPool := x509.NewCertPool()
	caPool.AddCert(caCert)

	signLeaf := func(serial int64, cn string, extUsage []x509.ExtKeyUsage, ips []net.IP, dns []string) ([]byte, []byte, tls.Certificate) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate leaf key %s: %v", cn, err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    now,
			NotAfter:     exp,
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  extUsage,
			IPAddresses:  ips,
			DNSNames:     dns,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
		if err != nil {
			t.Fatalf("create leaf cert %s: %v", cn, err)
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatalf("marshal leaf key %s: %v", cn, err)
		}
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			t.Fatalf("X509KeyPair %s: %v", cn, err)
		}
		return certPEM, keyPEM, pair
	}

	_, _, srvPair := signLeaf(2, serverCN, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, []net.IP{net.ParseIP("127.0.0.1")}, []string{"localhost", serverCN})
	cliCertPEM, cliKeyPEM, _ := signLeaf(3, "swarm-mtls-client", []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, nil, nil)

	clientCertPath := filepath.Join(dir, "client-cert.pem")
	clientKeyPath := filepath.Join(dir, "client-key.pem")
	if err := os.WriteFile(clientCertPath, cliCertPEM, 0o600); err != nil {
		t.Fatalf("write client cert: %v", err)
	}
	if err := os.WriteFile(clientKeyPath, cliKeyPEM, 0o600); err != nil {
		t.Fatalf("write client key: %v", err)
	}

	return swarmTestPKI{
		caPool:         caPool,
		caCertPath:     caCertPath,
		serverCert:     srvPair,
		clientCertPath: clientCertPath,
		clientKeyPath:  clientKeyPath,
	}
}

func TestNewHTTPTransport_TLSConfigHardeningAndMTLSTelemetry(t *testing.T) {
	t.Run("NewHTTPTransport clones and clamps TLSConfig", func(t *testing.T) {
		in := &tls.Config{
			InsecureSkipVerify: true, // intentional test input verifying fail-closed clamping
			MinVersion:         tls.VersionTLS10,
			ServerName:         "edge.example.test",
		}
		tr := NewHTTPTransport(ConnModeReuse, in)
		if tr.TLSClientConfig == in {
			t.Fatal("expected cloned TLSClientConfig")
		}
		if tr.TLSClientConfig.InsecureSkipVerify {
			t.Error("expected InsecureSkipVerify forced false")
		}
		if tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
			t.Errorf("MinVersion = %x, want TLS 1.2", tr.TLSClientConfig.MinVersion)
		}
		if wantSuites := discovery.MinTLSConfig().CipherSuites; !slices.Equal(tr.TLSClientConfig.CipherSuites, wantSuites) {
			t.Errorf("TLS 1.2 CipherSuites = %v, want MinTLSConfig suites %v", tr.TLSClientConfig.CipherSuites, wantSuites)
		}
		if tr.TLSClientConfig.ServerName != "edge.example.test" {
			t.Errorf("ServerName = %q, want edge.example.test", tr.TLSClientConfig.ServerName)
		}

		// Caller-supplied TLS 1.2 config with explicit CipherSuites preserves them.
		customSuites := []uint16{tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384}
		trCustom := NewHTTPTransport(ConnModeReuse, &tls.Config{
			MinVersion:   tls.VersionTLS12,
			CipherSuites: customSuites,
		})
		if !slices.Equal(trCustom.TLSClientConfig.CipherSuites, customSuites) {
			t.Errorf("custom CipherSuites = %v, want %v", trCustom.TLSClientConfig.CipherSuites, customSuites)
		}

		// Caller-supplied TLS 1.3 config keeps CipherSuites empty.
		tr13 := NewHTTPTransport(ConnModeReuse, &tls.Config{MinVersion: tls.VersionTLS13})
		if len(tr13.TLSClientConfig.CipherSuites) != 0 {
			t.Errorf("TLS 1.3 CipherSuites = %v, want empty", tr13.TLSClientConfig.CipherSuites)
		}

		trNil := NewHTTPTransport(ConnModeHTTP1, nil)
		if trNil.TLSClientConfig == nil || trNil.TLSClientConfig.MinVersion != tls.VersionTLS12 {
			t.Errorf("nil tlsCfg should default to MinTLSConfig, got %+v", trNil.TLSClientConfig)
		}
		if wantSuites := discovery.MinTLSConfig().CipherSuites; !slices.Equal(trNil.TLSClientConfig.CipherSuites, wantSuites) {
			t.Errorf("nil tlsCfg CipherSuites = %v, want MinTLSConfig suites %v", trNil.TLSClientConfig.CipherSuites, wantSuites)
		}
	})

	t.Run("HTTPS TLS 1.3 mTLS telemetry on fresh and reused connections", func(t *testing.T) {
		pki := newSwarmTestPKI(t, "swarm-mtls-server")

		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("X-Served-By", "https-mtls-1")
			_, _ = fmt.Fprint(w, "secure-ok")
		}))
		srv.EnableHTTP2 = true
		srv.TLS = &tls.Config{
			Certificates: []tls.Certificate{pki.serverCert},
			ClientCAs:    pki.caPool,
			ClientAuth:   tls.RequireAndVerifyClientCert,
			MinVersion:   tls.VersionTLS13,
		}
		srv.StartTLS()
		defer srv.Close()

		bus := events.NewBus()
		evLog := events.NewLog(64)
		bus.Subscribe(evLog.AsSubscriber())
		sink := &sliceLifeSink{}

		cfg := DefaultConfig()
		cfg.Hit = srv.URL + "/"
		cfg.TLSCertFile = pki.clientCertPath
		cfg.TLSKeyFile = pki.clientKeyPath
		cfg.TLSCAFile = pki.caCertPath
		cfg.TLSMinVersion = "1.3"
		cfg.ConnMode = ConnModeReuse
		cfg.Terrain = 1
		cfg.Pack = 1
		cfg.Limit = 1
		cfg.MaxPages = 3
		cfg.Until = 5 * time.Second

		sw, err := New(t.Context(), cfg, Options{Bus: bus, LifeSink: sink})
		if err != nil {
			t.Fatalf("New(mTLS): %v", err)
		}
		if err := sw.Run(t.Context()); err != nil {
			t.Fatalf("Run(mTLS): %v", err)
		}
		if sw.Metrics().Total2xx.Load() != 3 || sw.Metrics().FailedVisits.Load() != 0 {
			t.Fatalf("Total2xx=%d FailedVisits=%d, want 3 and 0",
				sw.Metrics().Total2xx.Load(), sw.Metrics().FailedVisits.Load())
		}

		logs := sink.snapshot()
		if len(logs) != 1 || len(logs[0].Visits) != 3 {
			t.Fatalf("unexpected logs: %+v", logs)
		}
		reusedCount := 0
		for i, v := range logs[0].Visits {
			if v.Timing.Reused {
				reusedCount++
			}
			if v.TLS == nil {
				t.Fatalf("visit %d: TLS info is nil (reused=%v)", i, v.Timing.Reused)
			}
			if v.TLS.Version != "TLS 1.3" || !v.TLS.MutualTLS || v.TLS.CertSubject != "swarm-mtls-server" ||
				v.TLS.CertIssuer != "Lemmings Swarm Test CA" || v.TLS.CipherSuite == "" || v.TLS.CertDaysLeft <= 0 {
				t.Errorf("visit %d: unexpected TLS info %+v", i, v.TLS)
			}
		}
		if reusedCount < 2 {
			t.Errorf("expected >= 2 reused TLS visits under ConnModeReuse, got %d", reusedCount)
		}

		tlsEvents := 0
		for _, ev := range evLog.Snapshot() {
			if ev.Kind == events.VisitComplete {
				if ev.TLSVersion != "TLS 1.3" || ev.TLSCipher == "" {
					t.Errorf("VisitComplete missing TLS telemetry: version=%q cipher=%q", ev.TLSVersion, ev.TLSCipher)
				}
				tlsEvents++
			}
		}
		if tlsEvents != 3 {
			t.Errorf("TLS VisitComplete events = %d, want 3", tlsEvents)
		}

		// Missing client certificate must fail closed.
		caOnly := DefaultConfig()
		caOnly.Hit = srv.URL + "/"
		caOnly.TLSCAFile = pki.caCertPath
		caOnly.TLSMinVersion = "1.3"
		caOnly.Terrain = 1
		caOnly.Pack = 1
		caOnly.Limit = 1
		caOnly.MaxPages = 1
		caOnly.Until = 3 * time.Second
		caOnly.RequestTimeout = 2 * time.Second

		swFail, err := New(t.Context(), caOnly, Options{
			Pool: &discovery.URLPool{Origin: srv.URL, URLs: []string{srv.URL + "/"}, Checksums: map[string]string{}},
		})
		if err != nil {
			t.Fatalf("New(caOnly): %v", err)
		}
		if err := swFail.Run(t.Context()); err != nil {
			t.Fatalf("Run(caOnly): %v", err)
		}
		if swFail.Metrics().Total2xx.Load() != 0 || swFail.Metrics().FailedVisits.Load() == 0 {
			t.Errorf("mTLS without client cert should fail closed: Total2xx=%d FailedVisits=%d",
				swFail.Metrics().Total2xx.Load(), swFail.Metrics().FailedVisits.Load())
		}
	})
}
