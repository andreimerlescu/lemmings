// Neon Arcade is a local demo target for lemmings. It includes healthy pages,
// a slow flaky leaderboard (503 + Retry-After), a soft error page (200 OK error),
// a structured JSON 500 endpoint (/api/tokens), a JS-fault page (/arcade-glitch)
// for real-browser Scouts & console capture, a blank page, a broken link, a
// redirect, a waiting room, workflow endpoints (/api/seed, /api/cleanup,
// /api/jobs, /api/upload), and multi-protocol endpoints for MCP (Streamable HTTP
// and legacy HTTP+SSE), JSON-RPC 2.0, WebSocket, SSE telemetry, and optional
// pure-Go gRPC with Server Reflection v1/v1alpha and Health (-grpc-addr).
//
//	go run ./examples/demo                   # http://127.0.0.1:8080
//	go run ./examples/demo -chaos 0          # everything healthy
//	go run ./examples/demo -chaos 1 -room 3  # more failures, a busier queue
//	go run ./examples/demo -mcp-slots 8 -lb-skew 0.5 -grpc-addr 127.0.0.1:9095
//
// It only listens on the loopback interface.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"log"
	"math"
	mrand "math/rand/v2"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/net/websocket"
	"google.golang.org/grpc"
)

const (
	defaultMCPSlots       = 8
	maxMCPSlots           = 65536
	defaultMCPWorkDelay   = 15 * time.Millisecond
	maxJSONRPCBodyBytes   = 1 << 20 // 1 MiB
	maxWSPayloadBytes     = 64 << 10
	defaultMaxSSESessions = 512
	sseSessionQueueDepth  = 64
	maxMCPSessions        = 4096
	maxWSConns            = 1024
	maxEventStreams       = 512
	maxEventsLimit        = 1000
	defaultEventInterval  = 25 * time.Millisecond
	maxSessionIDLen       = 128
	maxJobs               = 1024
	maxUploadBytes        = 8 << 20 // 8 MiB
	maxUploadParts        = 128

	mcpProtocolVersion = "2025-06-18"
	mcpServerName      = "neon-arcade-mcp"
	mcpServerVersion   = "2.1.0"
)

var backendNodes = [3]string{"arcade-node-1", "arcade-node-2", "arcade-node-3"}

var games = []struct{ slug, name, blurb string }{
	{"outrun", "Outrun Horizon", "Chase the sunset down an endless neon highway."},
	{"laser", "Laser Lagoon", "Bounce photons across a midnight lagoon."},
	{"pixel", "Pixel Drift", "Drift a chrome hovercar through a pixel storm."},
	{"vapor", "Vapor Knights", "Duel in the marble halls of a vaporwave castle."},
	{"cosmic", "Cosmic Cassette", "Rewind time before the tape runs out."},
}

type scoreEntry struct {
	Game   string `json:"game"`
	Player string `json:"player"`
	Score  int    `json:"score"`
}

// gameScores is immutable after package init and safe for concurrent reads.
var gameScores = map[string][]scoreEntry{
	"outrun": {
		{Game: "outrun", Player: "AAA", Score: 999999},
		{Game: "outrun", Player: "LEM", Score: 842100},
		{Game: "outrun", Player: "RAD", Score: 777777},
	},
	"laser": {
		{Game: "laser", Player: "PHX", Score: 915420},
		{Game: "laser", Player: "LEM", Score: 801200},
		{Game: "laser", Player: "ZAP", Score: 654320},
	},
	"pixel": {
		{Game: "pixel", Player: "DRF", Score: 884200},
		{Game: "pixel", Player: "LEM", Score: 790500},
		{Game: "pixel", Player: "BIT", Score: 712000},
	},
	"vapor": {
		{Game: "vapor", Player: "KNT", Score: 950100},
		{Game: "vapor", Player: "LEM", Score: 825000},
		{Game: "vapor", Player: "SYN", Score: 731880},
	},
	"cosmic": {
		{Game: "cosmic", Player: "REW", Score: 972340},
		{Game: "cosmic", Player: "LEM", Score: 860450},
		{Game: "cosmic", Player: "TAP", Score: 749990},
	},
}

type demoConfig struct {
	addr     string
	grpcAddr string
	chaos    float64
	room     int
	mcpSlots int
	lbSkew   float64
}

func parseFlags(args []string) (demoConfig, error) {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8080", "listen address (loopback only)")
	grpcAddr := fs.String("grpc-addr", "", "optional gRPC listen address (loopback only, e.g. 127.0.0.1:9095; empty disables gRPC)")
	chaos := fs.Float64("chaos", 0.5, "how often things break, 0 (never) to 1 (often)")
	room := fs.Int("room", 6, "visitors the checkout serves at once before queueing; 0 disables the waiting room")
	mcpSlots := fs.Int("mcp-slots", defaultMCPSlots, "max concurrent MCP/gRPC executions")
	lbSkew := fs.Float64("lb-skew", 0.0, "backend skew toward arcade-node-1, 0 (balanced) to 1 (all node-1)")
	if err := fs.Parse(args); err != nil {
		return demoConfig{}, err
	}
	cfg := demoConfig{
		addr:     *addr,
		grpcAddr: strings.TrimSpace(*grpcAddr),
		chaos:    *chaos,
		room:     *room,
		mcpSlots: *mcpSlots,
		lbSkew:   *lbSkew,
	}
	if err := cfg.validate(); err != nil {
		return demoConfig{}, err
	}
	return cfg, nil
}

func (c demoConfig) validate() error {
	if err := validateLoopbackAddr(c.addr); err != nil {
		return fmt.Errorf("-addr: %w", err)
	}
	if c.grpcAddr != "" {
		if err := validateLoopbackAddr(c.grpcAddr); err != nil {
			return fmt.Errorf("-grpc-addr: %w", err)
		}
	}
	if math.IsNaN(c.chaos) || math.IsInf(c.chaos, 0) || c.chaos < 0 || c.chaos > 1 {
		return fmt.Errorf("-chaos must be between 0 and 1, got %v", c.chaos)
	}
	if c.room < 0 {
		return fmt.Errorf("-room must be >= 0, got %d", c.room)
	}
	if c.mcpSlots < 1 || c.mcpSlots > maxMCPSlots {
		return fmt.Errorf("-mcp-slots must be between 1 and %d, got %d", maxMCPSlots, c.mcpSlots)
	}
	if math.IsNaN(c.lbSkew) || math.IsInf(c.lbSkew, 0) || c.lbSkew < 0 || c.lbSkew > 1 {
		return fmt.Errorf("-lb-skew must be between 0 and 1, got %v", c.lbSkew)
	}
	return nil
}

func validateLoopbackAddr(addr string) error {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid host:port %q: %w", addr, err)
	}
	if portStr == "" {
		return errors.New("port must not be empty")
	}
	if port, err := strconv.Atoi(portStr); err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("invalid port %q", portStr)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() {
		return fmt.Errorf("host %q is not a loopback address", host)
	}
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := parseFlags(args)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a := &arcade{
		chaos:    cfg.chaos,
		capacity: cfg.room,
		mcpSlots: cfg.mcpSlots,
		lbSkew:   cfg.lbSkew,
	}
	a.room.served.Store(int64(cfg.room))

	var wg sync.WaitGroup
	wg.Go(func() {
		a.admit(ctx)
	})
	defer wg.Wait()

	var (
		grpcSrv  *grpc.Server
		grpcErrc <-chan error
	)
	if cfg.grpcAddr != "" {
		gs, gln, gerrc, gerr := startGRPCServer(a, cfg.grpcAddr)
		if gerr != nil {
			stop()
			return gerr
		}
		grpcSrv = gs
		grpcErrc = gerrc
		log.Printf("Neon Arcade gRPC is open at grpc://%s (reflection v1+v1alpha, health)", gln.Addr().String())
	}

	log.Printf("Neon Arcade is open at http://%s (chaos %.2f, room %d, mcp-slots %d, lb-skew %.2f)",
		cfg.addr, cfg.chaos, cfg.room, cfg.mcpSlots, cfg.lbSkew)
	srv := &http.Server{
		Addr:              cfg.addr,
		Handler:           a.routes(),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errc := make(chan error, 1)
	go func() {
		errc <- srv.ListenAndServe()
	}()

	stopGRPC := func() error {
		if grpcSrv == nil {
			return nil
		}
		stopGRPCServer(grpcSrv, grpcShutdownTimeout)
		if gerr := <-grpcErrc; gerr != nil && !errors.Is(gerr, grpc.ErrServerStopped) {
			return gerr
		}
		return nil
	}

	select {
	case err := <-errc:
		stop()
		gerr := stopGRPC()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return errors.Join(err, gerr)
		}
		return gerr
	case gerr := <-grpcErrc:
		stop()
		a.closeAllWS()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		shutErr := srv.Shutdown(shutCtx)
		if shutErr != nil {
			shutErr = errors.Join(fmt.Errorf("shutdown: %w", shutErr), srv.Close())
		}
		if herr := <-errc; herr != nil && !errors.Is(herr, http.ErrServerClosed) {
			shutErr = errors.Join(shutErr, herr)
		}
		return errors.Join(gerr, shutErr)
	case <-ctx.Done():
	}

	a.closeAllWS()
	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	shutErr := srv.Shutdown(shutCtx)
	if shutErr != nil {
		shutErr = errors.Join(fmt.Errorf("shutdown: %w", shutErr), srv.Close())
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		shutErr = errors.Join(shutErr, err)
	}
	if gerr := stopGRPC(); gerr != nil {
		shutErr = errors.Join(shutErr, gerr)
	}
	return shutErr
}

type arcade struct {
	chaos          float64
	capacity       int
	mcpSlots       int
	lbSkew         float64
	mcpWorkDelay   time.Duration // zero uses defaultMCPWorkDelay (15ms); negative disables delay
	eventInterval  time.Duration // zero uses defaultEventInterval (25ms)
	maxSSESessions int           // zero uses defaultMaxSSESessions (512)

	visitors     atomic.Int64
	nodeSeq      atomic.Uint64
	resetCount   atomic.Int64
	eventStreams atomic.Int64
	room         waitingRoom

	initOnce sync.Once
	mcpSem   chan struct{} // initialized once in init(); bounds concurrent tools/call

	mcpMu       sync.Mutex
	mcpSessions map[string]uint64 // guarded by mcpMu; value is insertion seq for oldest eviction
	mcpSeq      uint64            // guarded by mcpMu

	sseMu       sync.Mutex
	sseSessions map[string]*sseSession // guarded by sseMu; bounded by sseSessionCap()

	wsMu    sync.Mutex
	wsConns map[*websocket.Conn]struct{} // guarded by wsMu; bounded by maxWSConns

	jobsMu   sync.Mutex
	jobs     map[string]*arcadeJob // guarded by jobsMu; bounded by maxJobs (FIFO ring eviction)
	jobSeq   uint64                // guarded by jobsMu
	jobRing  [maxJobs]string       // guarded by jobsMu
	jobHead  int                   // guarded by jobsMu
	jobCount int                   // guarded by jobsMu

	grpcMu         sync.Mutex
	grpcScores     map[grpcScoreKey]int32      // guarded by grpcMu; bounded by maxGRPCScores (FIFO ring eviction)
	grpcScoreRing  [maxGRPCScores]grpcScoreKey // guarded by grpcMu
	grpcScoreHead  int                         // guarded by grpcMu
	grpcScoreCount int                         // guarded by grpcMu
}

type arcadeJob struct {
	id    string
	polls int
}

type sseSession struct {
	id string
	// ch carries immutable serialized JSON-RPC response strings from
	// POST /mcp/messages to GET /mcp/sse. ch is never closed; done signals close.
	ch   chan string
	done chan struct{}
	once sync.Once
}

func (s *sseSession) close() {
	s.once.Do(func() {
		close(s.done)
	})
}

func (a *arcade) init() {
	a.initOnce.Do(func() {
		slots := a.mcpSlots
		if slots <= 0 {
			slots = defaultMCPSlots
		}
		if slots > maxMCPSlots {
			slots = maxMCPSlots
		}
		a.mcpSem = make(chan struct{}, slots)
		a.mcpSessions = make(map[string]uint64)
		a.sseSessions = make(map[string]*sseSession)
		a.wsConns = make(map[*websocket.Conn]struct{})
		a.jobs = make(map[string]*arcadeJob)
		a.grpcScores = make(map[grpcScoreKey]int32)
	})
}

func (a *arcade) sseSessionCap() int {
	if a.maxSSESessions > 0 {
		return a.maxSSESessions
	}
	return defaultMaxSSESessions
}

func (a *arcade) pickNode() string {
	n := a.nodeSeq.Add(1) - 1
	skew := a.lbSkew
	if skew >= 1 {
		return backendNodes[0]
	}
	if skew > 0 && mrand.Float64() < skew {
		return backendNodes[0]
	}
	return backendNodes[n%uint64(len(backendNodes))]
}

func (a *arcade) closeAllWS() {
	a.wsMu.Lock()
	conns := make([]*websocket.Conn, 0, len(a.wsConns))
	for c := range a.wsConns {
		conns = append(conns, c)
	}
	a.wsMu.Unlock()
	for _, c := range conns {
		_ = c.Close() // best-effort unblock during shutdown
	}
}

type waitingRoom struct {
	mu      sync.Mutex
	tickets map[string]int64
	next    atomic.Int64
	served  atomic.Int64
}

func (a *arcade) admit(ctx context.Context) {
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if a.room.served.Load() < a.room.next.Load()+int64(a.capacity) {
				a.room.served.Add(1)
			}
		}
	}
}

func (a *arcade) broken(p float64) bool {
	return mrand.Float64() < p*a.chaos*2
}

func (a *arcade) routes() http.Handler {
	a.init()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		var b []byte
		b = fmt.Appendf(b, `<h1>Insert coin.</h1><p class="lead">The arcade at the end of the highway. %s visitors and counting.</p><div class="grid">`, strconv.FormatInt(a.visitors.Load(), 10))
		for _, g := range games {
			b = fmt.Appendf(b, `<a class="tile" href="/games/%s"><b>%s</b><span>%s</span></a>`, g.slug, g.name, g.blurb)
		}
		b = append(b, `</div>`...)
		a.page(w, r, "Neon Arcade", string(b))
	})
	mux.HandleFunc("GET /games", func(w http.ResponseWriter, r *http.Request) {
		body := `<h1>All games</h1><ul>`
		for _, g := range games {
			body += fmt.Sprintf(`<li><a href="/games/%s">%s</a> — %s</li>`, g.slug, g.name, g.blurb)
		}
		a.page(w, r, "Games", body+`</ul><p><a href="/games/lost-highway">Lost Highway</a> (coming soon)</p>`)
	})
	mux.HandleFunc("GET /games/{slug}", func(w http.ResponseWriter, r *http.Request) {
		for _, g := range games {
			if g.slug == r.PathValue("slug") {
				a.page(w, r, g.name, fmt.Sprintf(`<h1>%s</h1><p class="lead">%s</p><p>High score: %d</p><p><a href="/checkout?game=%s">Buy tokens</a> · <a href="/scores">Leaderboard</a></p>`,
					g.name, g.blurb, mrand.IntN(999_999), g.slug))
				return
			}
		}
		w.Header().Set("X-Request-Id", "req-404-"+strconv.Itoa(mrand.IntN(99999)))
		w.WriteHeader(http.StatusNotFound)
		a.page(w, r, "Not found", `<div class="errbox"><h1>404 — Cabinet Unplugged</h1><p>That cabinet was unplugged in 1987.</p></div>`)
	})
	mux.HandleFunc("GET /scores", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Duration(150+mrand.IntN(int(600*a.chaos)+50)) * time.Millisecond)
		if a.broken(0.06) {
			w.Header().Set("Retry-After", "2")
			w.Header().Set("X-Request-Id", "req-503-"+strconv.Itoa(mrand.IntN(99999)))
			w.WriteHeader(http.StatusServiceUnavailable)
			a.page(w, r, "Leaderboard Unavailable", `<div class="errbox"><h1>503 — Leaderboard Overloaded</h1><p>The leaderboard is recalculating. Try again shortly.</p></div>`)
			return
		}
		a.page(w, r, "Leaderboard", `<h1>Leaderboard</h1><ol><li>AAA — 999,999</li><li>LEM — 812,440</li><li>RAD — 777,777</li></ol>`)
	})
	mux.HandleFunc("GET /tokens", func(w http.ResponseWriter, r *http.Request) {
		if a.broken(0.12) {
			// A soft error: 200 OK with an error page.
			a.page(w, r, "Tokens", `<div class="errbox"><h1>Something went wrong</h1><p>Token machine jammed. Please flag an attendant.</p></div>`)
			return
		}
		a.page(w, r, "Tokens", `<h1>Tokens</h1><p>10 tokens for $5. Welcome back, player one.</p><p><a href="/api/tokens">Inspect token API</a></p>`)
	})
	mux.HandleFunc("GET /api/tokens", func(w http.ResponseWriter, r *http.Request) {
		reqID := "req-api-" + strconv.Itoa(10000+mrand.IntN(89999))
		w.Header().Set("X-Request-Id", reqID)
		if a.broken(0.35) || a.chaos > 0 {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":       "https://neon-arcade.local/errors/coin-hopper-fault",
				"title":      "Coin Hopper Fault",
				"status":     500,
				"code":       "E_HOPPER_JAM",
				"error":      "Token dispenser coil timed out while reading balance",
				"detail":     "Upstream coin-ledger service did not acknowledge slot #7 within 250ms.",
				"request_id": reqID,
			})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"tokens": 10, "currency": "USD", "price": 5})
	})
	mux.HandleFunc("GET /arcade-glitch", func(w http.ResponseWriter, r *http.Request) {
		// Returns HTTP 200 OK while triggering real client-side console errors,
		// an uncaught TypeError, and a 404 subresource so headless browser Scouts
		// and CDP screenshots demonstrate frontend forensics.
		a.page(w, r, "CRT Diagnostics", `<div class="errbox">
<h1>Arcade Cabinet Glitch</h1>
<p class="lead">HTTP 200 OK — but client-side JavaScript is crashing on render.</p>
<img src="/assets/missing-sprite.png" alt="Missing cabinet sprite" width="120" height="60">
<p id="status">Booting diagnostics…</p>
</div>
<script>
console.warn("CRT horizontal hold drifting (+14Hz)");
console.error("CRT phosphor sync fault on cabinet #4: framebuffer checksum mismatch");
document.getElementById("status").textContent = "Diagnostics halted: JS runtime fault";
window.arcadeCabinet.insertCoin();
</script>`)
	})
	mux.HandleFunc("GET /checkout", func(w http.ResponseWriter, r *http.Request) {
		if pos := a.queuePosition(w, r); pos > 0 {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, queueHTML, pos)
			return
		}
		a.page(w, r, "Checkout", `<h1>Checkout</h1><p>You're in. Tokens are on the way.</p><p><a href="/tokens">View tokens</a></p>`)
	})
	mux.HandleFunc("GET /queue/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"position":%d}`, a.queuePosition(w, r))
	})
	mux.HandleFunc("GET /blank", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>Neon Arcade</title></head><body></body></html>`)
	})
	mux.HandleFunc("GET /old-arcade", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/games", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /about", func(w http.ResponseWriter, r *http.Request) {
		a.page(w, r, "About", `<h1>About</h1><p>Neon Arcade is a demo target for lemmings. Nothing here is real, including the high scores.</p><p><a href="/old-arcade">The old arcade</a> · <a href="/blank">The back room</a> · <a href="/arcade-glitch">CRT Diagnostics</a> · <a href="/api/tokens">Token API</a> · <a href="/login">Sign in</a> · <a href="/profile">Profile</a> · <a href="/logout">Log out</a></p>`)
	})
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		a.page(w, r, "Sign in", `<h1>Sign in</h1><p class="lead">Enter your arcade handle and password.</p><form method="post" action="/login"><p><label>Username <input type="text" name="username" autocomplete="username"></label></p><p><label>Password <input type="password" name="password" autocomplete="current-password"></label></p><p><button type="submit">Insert Coin &amp; Sign In</button></p></form>`)
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		var username, password string
		mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if strings.EqualFold(mediaType, "application/json") || strings.HasSuffix(strings.ToLower(mediaType), "+json") {
			var payload struct {
				Username string `json:"username"`
				Password string `json:"password"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&payload); err != nil {
				w.WriteHeader(http.StatusUnauthorized)
				a.page(w, r, "Unauthorized", `<div class="errbox"><h1>401 — Sign in failed</h1><p>Invalid login payload.</p></div>`)
				return
			}
			username, password = payload.Username, payload.Password
		} else {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusUnauthorized)
				a.page(w, r, "Unauthorized", `<div class="errbox"><h1>401 — Sign in failed</h1><p>Invalid form payload.</p></div>`)
				return
			}
			username = r.FormValue("username")
			password = r.FormValue("password")
		}
		username = strings.TrimSpace(username)
		if username == "" || password == "" || strings.ContainsAny(username, "\r\n\x00;") {
			w.WriteHeader(http.StatusUnauthorized)
			a.page(w, r, "Unauthorized", `<div class="errbox"><h1>401 — Sign in failed</h1><p>Username and password are required.</p></div>`)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     "cookiejar_identity",
			Value:    "user-" + username,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
		http.SetCookie(w, &http.Cookie{
			Name:     "member_logged_in",
			Value:    "1",
			Path:     "/",
			SameSite: http.SameSiteLaxMode,
		})
		w.Header().Set("X-Arcade-Session", "arcade-"+username)
		a.page(w, r, "Welcome", fmt.Sprintf(`<h1>Welcome %s!</h1><p class="lead">You are signed in to Neon Arcade.</p><p><a href="/profile">View profile</a> · <a href="/tokens">Tokens</a> · <a href="/logout">Log out</a></p>`, html.EscapeString(username)))
	})
	mux.HandleFunc("GET /profile", func(w http.ResponseWriter, r *http.Request) {
		loggedIn, errLogged := r.Cookie("member_logged_in")
		identity, errID := r.Cookie("cookiejar_identity")
		if errLogged == nil && loggedIn.Value == "1" && errID == nil && strings.HasPrefix(identity.Value, "user-") {
			user := strings.TrimPrefix(identity.Value, "user-")
			if user != "" {
				a.page(w, r, "Profile", fmt.Sprintf(`<h1>Welcome %s!</h1><p class="lead">Arcade member profile.</p><p><a href="/tokens">Tokens</a> · <a href="/logout">Log out</a></p>`, html.EscapeString(user)))
				return
			}
		}
		a.page(w, r, "Profile", `<h1>Profile</h1><p>You must be signed in to perform this action.</p><p><a href="/login">Sign in</a></p>`)
	})
	mux.HandleFunc("GET /logout", func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"player", "cookiejar_identity", "member_logged_in"} {
			http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1})
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /assets/arcade.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
		fmt.Fprint(w, arcadeCSS)
	})
	mux.HandleFunc("GET /assets/logo.svg", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=300")
		fmt.Fprint(w, arcadeLogoSVG)
	})
	mux.HandleFunc("GET /sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		base := "http://" + r.Host
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
		for _, p := range []string{"/", "/games", "/scores", "/tokens", "/about", "/arcade-glitch"} {
			fmt.Fprintf(w, "<url><loc>%s%s</loc></url>", base, p)
		}
		for _, g := range games {
			fmt.Fprintf(w, "<url><loc>%s/games/%s</loc></url>", base, g.slug)
		}
		fmt.Fprint(w, `</urlset>`)
	})
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "User-agent: *\nDisallow: /logout\nSitemap: http://%s/sitemap.xml\n", r.Host)
	})

	// Advanced -plan workflow showcase endpoints.
	mux.HandleFunc("POST /api/seed", a.handleAPISeed)
	mux.HandleFunc("DELETE /api/cleanup", a.handleAPICleanup)
	mux.HandleFunc("POST /api/jobs", a.handleAPIJobsCreate)
	mux.HandleFunc("GET /api/jobs/{id}", a.handleAPIJobsGet)
	mux.HandleFunc("POST /api/upload", a.handleAPIUpload)

	// Multi-protocol Lemmings v2.1.0 endpoints.
	mux.HandleFunc("POST /mcp", a.handleMCPPost)
	mux.HandleFunc("DELETE /mcp", a.handleMCPDelete)
	mux.HandleFunc("GET /mcp/sse", a.handleMCPSSE)
	mux.HandleFunc("POST /mcp/messages", a.handleMCPMessages)
	mux.HandleFunc("POST /rpc", a.handleRPC)
	mux.HandleFunc("GET /ws", a.handleWSEndpoint)
	mux.HandleFunc("GET /events", a.handleEvents)

	return a.session(mux)
}

func isStatelessPath(p string) bool {
	return strings.HasPrefix(p, "/assets/") ||
		p == "/mcp" ||
		p == "/mcp/sse" ||
		p == "/mcp/messages" ||
		p == "/rpc" ||
		p == "/ws" ||
		p == "/events" ||
		p == "/api/seed" ||
		p == "/api/cleanup" ||
		p == "/api/jobs" ||
		strings.HasPrefix(p, "/api/jobs/") ||
		p == "/api/upload"
}

func (a *arcade) session(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Keep /assets/* and protocol endpoints stateless and exempt from player cookie minting.
		if !isStatelessPath(r.URL.Path) {
			if _, err := r.Cookie("player"); err != nil {
				n := a.visitors.Add(1)
				http.SetCookie(w, &http.Cookie{Name: "player", Value: "p" + strconv.FormatInt(n, 36), Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (a *arcade) queuePosition(_ http.ResponseWriter, r *http.Request) int64 {
	if a.capacity <= 0 {
		return 0
	}
	id := r.RemoteAddr
	if c, err := r.Cookie("player"); err == nil {
		id = c.Value
	}
	a.room.mu.Lock()
	if a.room.tickets == nil {
		a.room.tickets = make(map[string]int64)
	}
	ticket, ok := a.room.tickets[id]
	if !ok {
		ticket = a.room.next.Add(1)
		a.room.tickets[id] = ticket
	}
	a.room.mu.Unlock()
	return max(ticket-a.room.served.Load(), 0)
}

func (a *arcade) page(w http.ResponseWriter, _ *http.Request, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, pageHTML, html.EscapeString(title), body)
}

const pageHTML = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s · Neon Arcade</title><link rel="stylesheet" href="/assets/arcade.css"><style>
body{margin:0;min-height:100vh;font:17px/1.6 system-ui,sans-serif;color:#f7f1ff;background:linear-gradient(#171520,#2a1747 60%%,#4b1d52)}
nav{display:flex;align-items:center;gap:18px;padding:18px 28px;border-bottom:1px solid #ff7edb44}nav a{color:#36f9f6;text-decoration:none}
main{max-width:860px;margin:0 auto;padding:36px 28px}h1{font-style:italic;letter-spacing:.06em;color:#ff7edb;text-shadow:0 0 8px #f92aad}
a{color:#fede5d}.lead{color:#b893ce}.grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(220px,1fr));gap:14px}
.tile{display:block;padding:16px;border:1px solid #36f9f666;border-radius:12px;text-decoration:none;color:#f7f1ff}.tile b{display:block;color:#36f9f6}
.errbox{padding:20px 24px;border:1px solid #fe4450aa;border-radius:12px;background:#3a1426cc}
</style></head><body><nav><img class="arcade-logo" src="/assets/logo.svg" alt="Neon Arcade" width="24" height="24"><a href="/">Neon Arcade</a><a href="/games">Games</a><a href="/scores">Leaderboard</a><a href="/tokens">Tokens</a><a href="/checkout">Checkout</a><a href="/arcade-glitch">Diagnostics</a><a href="/login">Sign in</a><a href="/profile">Profile</a><a href="/about">About</a></nav>
<main>%s</main></body></html>`

const arcadeCSS = `/* Neon Arcade Synthwave static stylesheet */
.arcade-logo{display:inline-block;vertical-align:middle;filter:drop-shadow(0 0 6px #ff7edb)}
.tile{transition:transform .15s ease,border-color .15s ease;background:rgba(29,23,39,.55)}
.tile:hover{transform:translateY(-2px);border-color:#ff7edb}
nav a:hover{color:#fede5d}
`

const arcadeLogoSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" role="img" aria-label="Neon Arcade">
<defs><linearGradient id="g" x1="0" y1="0" x2="0" y2="1"><stop offset="0%" stop-color="#fede5d"/><stop offset="55%" stop-color="#ff8b39"/><stop offset="100%" stop-color="#f92aad"/></linearGradient></defs>
<circle cx="12" cy="12" r="10" fill="url(#g)"/>
<rect x="2" y="13" width="20" height="1.5" fill="#171520"/>
<rect x="2" y="16" width="20" height="1.5" fill="#171520"/>
<rect x="2" y="19" width="20" height="2" fill="#171520"/>
</svg>`

const queueHTML = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Waiting room · Neon Arcade</title>
<style>body{font:18px system-ui;background:#241b2f;color:#f7f1ff;display:grid;place-items:center;min-height:100vh;margin:0}b{color:#ff8b39;font-size:48px}</style></head>
<body><main><h1>You're in line for checkout</h1><p>Your position: <b id="position">%d</b></p>
<script>setInterval(()=>fetch('/queue/status').then(r=>r.json()).then(s=>{if(!s.position)location.reload();else document.getElementById('position').textContent=s.position}),3000)</script>
</main></body></html>`

// --- JSON-RPC 2.0 & MCP types ---

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type mcpInitializeResult struct {
	ProtocolVersion string          `json:"protocolVersion"`
	Capabilities    mcpCapabilities `json:"capabilities"`
	ServerInfo      mcpServerInfo   `json:"serverInfo"`
}

type mcpCapabilities struct {
	Tools     map[string]any `json:"tools"`
	Resources map[string]any `json:"resources"`
}

type mcpServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type mcpTool struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	InputSchema mcpInputSchema     `json:"inputSchema"`
	Annotations mcpToolAnnotations `json:"annotations"`
}

type mcpInputSchema struct {
	Type       string                   `json:"type"`
	Properties map[string]mcpPropSchema `json:"properties"`
	Required   []string                 `json:"required"`
}

type mcpPropSchema struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
}

type mcpToolAnnotations struct {
	ReadOnlyHint    *bool `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool `json:"destructiveHint,omitempty"`
}

type mcpToolsListResult struct {
	Tools []mcpTool `json:"tools"`
}

type mcpToolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpToolCallResult struct {
	Content []mcpContent `json:"content"`
	IsError bool         `json:"isError,omitempty"`
}

type mcpResource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MimeType    string `json:"mimeType"`
}

type mcpResourcesListResult struct {
	Resources []mcpResource `json:"resources"`
}

type mcpResourceReadParams struct {
	URI string `json:"uri"`
}

type mcpResourceContent struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
}

type mcpResourcesReadResult struct {
	Contents []mcpResourceContent `json:"contents"`
}

type catalogEntry struct {
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	Blurb string `json:"blurb"`
}

type rpcPingResult struct {
	Pong bool   `json:"pong"`
	Node string `json:"node"`
}

type rpcLeaderboardResult struct {
	Node   string       `json:"node"`
	Game   string       `json:"game,omitempty"`
	Scores []scoreEntry `json:"scores"`
}

type wsEchoJSON struct {
	Echo json.RawMessage `json:"echo"`
	Node string          `json:"node"`
}

type wsEchoString struct {
	Echo string `json:"echo"`
	Node string `json:"node"`
}

type sseScoreEvent struct {
	Game  string `json:"game"`
	Score int    `json:"score"`
	Node  string `json:"node"`
}

var (
	errBodyTooLarge = errors.New("request body exceeds limit")
	errParseJSON    = errors.New("malformed JSON body")
	errInvalidRPC   = errors.New("invalid JSON-RPC 2.0 request")
)

func boolPtr(v bool) *bool { return &v }

func isNotification(id json.RawMessage) bool {
	return len(bytes.TrimSpace(id)) == 0
}

func responseID(id json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) == 0 {
		return json.RawMessage("null")
	}
	return trimmed
}

func isValidRPCID(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) == 0 {
		return true
	}
	switch trimmed[0] {
	case '{', '[':
		return false
	default:
		return true
	}
}

func isValidSessionID(id string) bool {
	if len(id) == 0 || len(id) > maxSessionIDLen {
		return false
	}
	for i := range len(id) {
		c := id[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' && c != '.' && c != ':' {
			return false
		}
	}
	return true
}

func randomSessionID(prefix string) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate session id: %w", err)
	}
	return prefix + "-" + hex.EncodeToString(raw[:]), nil
}

func readBoundedJSONRPC(r io.Reader) (jsonRPCRequest, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxJSONRPCBodyBytes+1))
	if err != nil {
		return jsonRPCRequest{}, fmt.Errorf("read request body: %w", err)
	}
	if len(body) > maxJSONRPCBodyBytes {
		return jsonRPCRequest{}, errBodyTooLarge
	}
	return decodeJSONRPCBytes(body)
}

func decodeJSONRPCBytes(body []byte) (jsonRPCRequest, error) {
	var req jsonRPCRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&req); err != nil {
		return jsonRPCRequest{}, errParseJSON
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return jsonRPCRequest{}, errParseJSON
	}
	if req.JSONRPC != "2.0" || req.Method == "" || !isValidRPCID(req.ID) {
		return req, errInvalidRPC
	}
	return req, nil
}

func writeJSONRPC(w http.ResponseWriter, status int, resp jsonRPCResponse) {
	payload, err := json.Marshal(resp)
	if err != nil {
		http.Error(w, "internal serialization error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(payload, '\n')) // client disconnect cannot be recovered
}

func writeJSONRPCDecodeError(w http.ResponseWriter, req jsonRPCRequest, err error) {
	switch {
	case errors.Is(err, errBodyTooLarge):
		writeJSONRPC(w, http.StatusRequestEntityTooLarge, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &jsonRPCError{Code: -32600, Message: "request body too large"},
		})
	case errors.Is(err, errParseJSON):
		writeJSONRPC(w, http.StatusBadRequest, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &jsonRPCError{Code: -32700, Message: "parse error"},
		})
	default:
		writeJSONRPC(w, http.StatusBadRequest, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      responseID(req.ID),
			Error:   &jsonRPCError{Code: -32600, Message: "invalid request"},
		})
	}
}

func acceptsSSE(acceptHeader string) bool {
	return strings.Contains(strings.ToLower(acceptHeader), "text/event-stream")
}

// --- Streamable HTTP MCP (/mcp) ---

func (a *arcade) registerMCPSession(id string) {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	if a.mcpSessions == nil {
		a.mcpSessions = make(map[string]uint64)
	}
	if _, exists := a.mcpSessions[id]; !exists && len(a.mcpSessions) >= maxMCPSessions {
		// Evict the oldest session to keep memory strictly bounded (R3).
		var oldestID string
		var oldestSeq uint64
		first := true
		for k, seq := range a.mcpSessions {
			if first || seq < oldestSeq {
				oldestID = k
				oldestSeq = seq
				first = false
			}
		}
		if !first {
			delete(a.mcpSessions, oldestID)
		}
	}
	a.mcpSeq++
	a.mcpSessions[id] = a.mcpSeq
}

func (a *arcade) deleteMCPSession(id string) {
	a.mcpMu.Lock()
	defer a.mcpMu.Unlock()
	delete(a.mcpSessions, id)
}

func (a *arcade) handleMCPDelete(w http.ResponseWriter, r *http.Request) {
	a.init()
	w.Header().Set("X-Served-By", a.pickNode())
	if sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id")); sid != "" {
		if !isValidSessionID(sid) {
			http.Error(w, "invalid Mcp-Session-Id", http.StatusBadRequest)
			return
		}
		a.deleteMCPSession(sid)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *arcade) handleMCPPost(w http.ResponseWriter, r *http.Request) {
	a.init()
	node := a.pickNode()
	w.Header().Set("X-Served-By", node)

	incomingSID := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
	if incomingSID != "" && !isValidSessionID(incomingSID) {
		writeJSONRPC(w, http.StatusBadRequest, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &jsonRPCError{Code: -32600, Message: "invalid Mcp-Session-Id header"},
		})
		return
	}

	req, err := readBoundedJSONRPC(r.Body)
	if err != nil {
		writeJSONRPCDecodeError(w, req, err)
		return
	}

	if req.Method == "notifications/initialized" || (strings.HasPrefix(req.Method, "notifications/") && isNotification(req.ID)) {
		if incomingSID != "" {
			w.Header().Set("Mcp-Session-Id", incomingSID)
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}

	sessionID := incomingSID
	if req.Method == "initialize" {
		if sessionID == "" {
			sessionID, err = randomSessionID("mcp")
			if err != nil {
				http.Error(w, "failed to create session", http.StatusInternalServerError)
				return
			}
		}
		a.registerMCPSession(sessionID)
	}
	if sessionID != "" {
		w.Header().Set("Mcp-Session-Id", sessionID)
	}

	resp, err := a.handleMCPMethod(r.Context(), req, node)
	if err != nil {
		// Context cancelled while waiting for semaphore or simulated work.
		return
	}
	if isNotification(req.ID) {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	if r.URL.Query().Get("sse") == "1" && acceptsSSE(r.Header.Get("Accept")) {
		payload, err := json.Marshal(resp)
		if err != nil {
			http.Error(w, "internal serialization error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if _, err := fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload); err != nil {
			return
		}
		rc := http.NewResponseController(w)
		_ = rc.Flush() // best-effort flush; response is complete
		return
	}

	writeJSONRPC(w, http.StatusOK, resp)
}

func mcpToolCatalog() []mcpTool {
	return []mcpTool{
		{
			Name:        "arcade_list_games",
			Description: "List all games available in Neon Arcade.",
			InputSchema: mcpInputSchema{
				Type:       "object",
				Properties: map[string]mcpPropSchema{},
				Required:   []string{},
			},
			Annotations: mcpToolAnnotations{
				ReadOnlyHint: boolPtr(true),
			},
		},
		{
			Name:        "arcade_query_scores",
			Description: "Query high scores for a specific Neon Arcade game.",
			InputSchema: mcpInputSchema{
				Type: "object",
				Properties: map[string]mcpPropSchema{
					"game": {
						Type:        "string",
						Description: "Game slug to query scores for.",
						Enum:        []string{"outrun", "laser", "pixel", "vapor", "cosmic"},
					},
				},
				Required: []string{"game"},
			},
			Annotations: mcpToolAnnotations{
				ReadOnlyHint: boolPtr(true),
			},
		},
		{
			Name:        "arcade_cabinet_info",
			Description: "Look up Neon Arcade cabinet information matching a query.",
			InputSchema: mcpInputSchema{
				Type: "object",
				Properties: map[string]mcpPropSchema{
					"query": {
						Type:        "string",
						Description: "Search query matching a game slug, name, or blurb.",
					},
				},
				Required: []string{"query"},
			},
			Annotations: mcpToolAnnotations{
				ReadOnlyHint: boolPtr(true),
			},
		},
		{
			Name:        "arcade_reset_scores",
			Description: "Reset all Neon Arcade leaderboard scores (destructive operation).",
			InputSchema: mcpInputSchema{
				Type:       "object",
				Properties: map[string]mcpPropSchema{},
				Required:   []string{},
			},
			Annotations: mcpToolAnnotations{
				ReadOnlyHint:    boolPtr(false),
				DestructiveHint: boolPtr(true),
			},
		},
	}
}

func (a *arcade) handleMCPMethod(ctx context.Context, req jsonRPCRequest, node string) (jsonRPCResponse, error) {
	id := responseID(req.ID)
	switch req.Method {
	case "initialize":
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: mcpInitializeResult{
				ProtocolVersion: mcpProtocolVersion,
				Capabilities: mcpCapabilities{
					Tools:     map[string]any{},
					Resources: map[string]any{},
				},
				ServerInfo: mcpServerInfo{
					Name:    mcpServerName,
					Version: mcpServerVersion,
				},
			},
		}, nil

	case "ping":
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  map[string]any{},
		}, nil

	case "tools/list":
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  mcpToolsListResult{Tools: mcpToolCatalog()},
		}, nil

	case "resources/list":
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: mcpResourcesListResult{
				Resources: []mcpResource{
					{
						URI:         "arcade://catalog",
						Name:        "Neon Arcade Catalog",
						Description: "JSON catalog of playable Neon Arcade games.",
						MimeType:    "application/json",
					},
				},
			},
		}, nil

	case "resources/read":
		var params mcpResourceReadParams
		if len(bytes.TrimSpace(req.Params)) == 0 || json.Unmarshal(req.Params, &params) != nil || params.URI == "" {
			return jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &jsonRPCError{Code: -32602, Message: "invalid params: uri is required"},
			}, nil
		}
		if params.URI != "arcade://catalog" {
			return jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &jsonRPCError{Code: -32002, Message: "resource not found"},
			}, nil
		}
		catalog := make([]catalogEntry, 0, len(games))
		for _, g := range games {
			catalog = append(catalog, catalogEntry{Slug: g.slug, Name: g.name, Blurb: g.blurb})
		}
		raw, err := json.Marshal(catalog)
		if err != nil {
			return jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &jsonRPCError{Code: -32603, Message: "internal error"},
			}, nil
		}
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: mcpResourcesReadResult{
				Contents: []mcpResourceContent{
					{
						URI:      "arcade://catalog",
						MimeType: "application/json",
						Text:     string(raw),
					},
				},
			},
		}, nil

	case "tools/call":
		var params mcpToolCallParams
		if len(bytes.TrimSpace(req.Params)) == 0 || json.Unmarshal(req.Params, &params) != nil || params.Name == "" {
			return jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &jsonRPCError{Code: -32602, Message: "invalid params: name is required"},
			}, nil
		}
		res, err := a.execMCPTool(ctx, params, node)
		if err != nil {
			return jsonRPCResponse{}, err
		}
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  res,
		}, nil

	default:
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &jsonRPCError{Code: -32601, Message: "method not found"},
		}, nil
	}
}

func marshalToolJSON(v any) mcpToolCallResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return mcpToolCallResult{
			Content: []mcpContent{{Type: "text", Text: "internal serialization error"}},
			IsError: true,
		}
	}
	return mcpToolCallResult{
		Content: []mcpContent{{Type: "text", Text: string(raw)}},
	}
}

func (a *arcade) acquireWorkSlot(ctx context.Context) (func(), error) {
	a.init()
	// Acquire bounded concurrency slot, honoring cancellation (R2, R3, C6).
	select {
	case a.mcpSem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release := func() { <-a.mcpSem }

	work := a.mcpWorkDelay
	if work == 0 {
		work = defaultMCPWorkDelay
	}
	if work > 0 {
		timer := time.NewTimer(work)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			release()
			return nil, ctx.Err()
		}
	}
	return release, nil
}

func (a *arcade) execMCPTool(ctx context.Context, params mcpToolCallParams, node string) (mcpToolCallResult, error) {
	release, err := a.acquireWorkSlot(ctx)
	if err != nil {
		return mcpToolCallResult{}, err
	}
	defer release()

	switch params.Name {
	case "arcade_list_games":
		catalog := make([]catalogEntry, 0, len(games))
		for _, g := range games {
			catalog = append(catalog, catalogEntry{Slug: g.slug, Name: g.name, Blurb: g.blurb})
		}
		return marshalToolJSON(struct {
			Node  string         `json:"node"`
			Games []catalogEntry `json:"games"`
		}{Node: node, Games: catalog}), nil

	case "arcade_query_scores":
		game, _ := params.Arguments["game"].(string)
		scores, ok := gameScores[game]
		if !ok {
			return mcpToolCallResult{
				Content: []mcpContent{{Type: "text", Text: fmt.Sprintf("unknown game %q", game)}},
				IsError: true,
			}, nil
		}
		return marshalToolJSON(rpcLeaderboardResult{Node: node, Game: game, Scores: scores}), nil

	case "arcade_cabinet_info":
		query, _ := params.Arguments["query"].(string)
		query = strings.TrimSpace(query)
		if query == "" {
			return mcpToolCallResult{
				Content: []mcpContent{{Type: "text", Text: "query argument is required"}},
				IsError: true,
			}, nil
		}
		lower := strings.ToLower(query)
		matches := make([]catalogEntry, 0)
		for _, g := range games {
			if strings.Contains(strings.ToLower(g.slug), lower) ||
				strings.Contains(strings.ToLower(g.name), lower) ||
				strings.Contains(strings.ToLower(g.blurb), lower) {
				matches = append(matches, catalogEntry{Slug: g.slug, Name: g.name, Blurb: g.blurb})
			}
		}
		return marshalToolJSON(struct {
			Node    string         `json:"node"`
			Query   string         `json:"query"`
			Matches []catalogEntry `json:"matches"`
		}{Node: node, Query: query, Matches: matches}), nil

	case "arcade_reset_scores":
		count := a.resetCount.Add(1)
		return marshalToolJSON(struct {
			Reset bool   `json:"reset"`
			Count int64  `json:"count"`
			Node  string `json:"node"`
		}{Reset: true, Count: count, Node: node}), nil

	default:
		return mcpToolCallResult{
			Content: []mcpContent{{Type: "text", Text: fmt.Sprintf("unknown tool: %s", params.Name)}},
			IsError: true,
		}, nil
	}
}

// --- Legacy HTTP+SSE MCP (/mcp/sse & /mcp/messages) ---

func (a *arcade) createSSESession() (*sseSession, bool, error) {
	id, err := randomSessionID("sse")
	if err != nil {
		return nil, false, err
	}
	sess := &sseSession{
		id:   id,
		ch:   make(chan string, sseSessionQueueDepth),
		done: make(chan struct{}),
	}
	a.sseMu.Lock()
	defer a.sseMu.Unlock()
	if a.sseSessions == nil {
		a.sseSessions = make(map[string]*sseSession)
	}
	if len(a.sseSessions) >= a.sseSessionCap() {
		return nil, false, nil
	}
	a.sseSessions[id] = sess
	return sess, true, nil
}

func (a *arcade) getSSESession(id string) (*sseSession, bool) {
	a.sseMu.Lock()
	defer a.sseMu.Unlock()
	sess, ok := a.sseSessions[id]
	return sess, ok
}

func (a *arcade) removeSSESession(sess *sseSession) {
	a.sseMu.Lock()
	delete(a.sseSessions, sess.id)
	a.sseMu.Unlock()
	sess.close()
}

func (a *arcade) handleMCPSSE(w http.ResponseWriter, r *http.Request) {
	a.init()
	w.Header().Set("X-Served-By", a.pickNode())

	sess, ok, err := a.createSSESession()
	if err != nil {
		http.Error(w, "failed to create SSE session", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "too many active SSE sessions", http.StatusServiceUnavailable)
		return
	}
	defer a.removeSSESession(sess)

	rc := http.NewResponseController(w)
	// Clear http.Server WriteTimeout for long-lived SSE streams; ResponseRecorder returns ErrNotSupported.
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)

	if _, err := fmt.Fprintf(w, "event: endpoint\ndata: /mcp/messages?session=%s\n\n", sess.id); err != nil {
		return
	}
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-sess.ch:
			if _, err := fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg); err != nil {
				return
			}
			if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return
			}
		}
	}
}

func (a *arcade) handleMCPMessages(w http.ResponseWriter, r *http.Request) {
	a.init()
	node := a.pickNode()
	w.Header().Set("X-Served-By", node)

	sessionID := strings.TrimSpace(r.URL.Query().Get("session"))
	if !isValidSessionID(sessionID) {
		http.Error(w, "missing or invalid session parameter", http.StatusBadRequest)
		return
	}
	sess, ok := a.getSSESession(sessionID)
	if !ok {
		http.Error(w, "unknown SSE session", http.StatusNotFound)
		return
	}

	req, err := readBoundedJSONRPC(r.Body)
	if err != nil {
		writeJSONRPCDecodeError(w, req, err)
		return
	}

	if req.Method == "notifications/initialized" || (strings.HasPrefix(req.Method, "notifications/") && isNotification(req.ID)) {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	resp, err := a.handleMCPMethod(r.Context(), req, node)
	if err != nil {
		return
	}
	if isNotification(req.ID) {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	payload, err := json.Marshal(resp)
	if err != nil {
		http.Error(w, "internal serialization error", http.StatusInternalServerError)
		return
	}

	// Fast-check closure before racing with buffered send.
	select {
	case <-sess.done:
		http.Error(w, "session closed", http.StatusGone)
		return
	default:
	}

	select {
	case sess.ch <- string(payload):
		w.WriteHeader(http.StatusAccepted)
	case <-sess.done:
		http.Error(w, "session closed", http.StatusGone)
	case <-r.Context().Done():
		return
	}
}

// --- JSON-RPC 2.0 (/rpc) ---

func (a *arcade) dispatchRPC(req jsonRPCRequest, node string) jsonRPCResponse {
	id := responseID(req.ID)
	switch req.Method {
	case "arcade.ping":
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  rpcPingResult{Pong: true, Node: node},
		}

	case "arcade.echo":
		echo := json.RawMessage("null")
		if trimmed := bytes.TrimSpace(req.Params); len(trimmed) > 0 {
			echo = trimmed
		}
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  echo,
		}

	case "arcade.leaderboard":
		var filter struct {
			Game string `json:"game"`
		}
		if trimmed := bytes.TrimSpace(req.Params); len(trimmed) > 0 && trimmed[0] == '{' {
			if err := json.Unmarshal(trimmed, &filter); err != nil {
				return jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      id,
					Error:   &jsonRPCError{Code: -32602, Message: "invalid params"},
				}
			}
		}
		if filter.Game != "" {
			scores, ok := gameScores[filter.Game]
			if !ok {
				return jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      id,
					Error:   &jsonRPCError{Code: -32602, Message: fmt.Sprintf("unknown game %q", filter.Game)},
				}
			}
			return jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Result:  rpcLeaderboardResult{Node: node, Game: filter.Game, Scores: scores},
			}
		}
		all := make([]scoreEntry, 0, len(games)*3)
		for _, g := range games {
			all = append(all, gameScores[g.slug]...)
		}
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  rpcLeaderboardResult{Node: node, Scores: all},
		}

	case "arcade.fail":
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &jsonRPCError{Code: -32000, Message: "simulated arcade fault"},
		}

	default:
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &jsonRPCError{Code: -32601, Message: "method not found"},
		}
	}
}

func (a *arcade) handleRPC(w http.ResponseWriter, r *http.Request) {
	a.init()
	node := a.pickNode()
	w.Header().Set("X-Served-By", node)

	req, err := readBoundedJSONRPC(r.Body)
	if err != nil {
		writeJSONRPCDecodeError(w, req, err)
		return
	}
	if isNotification(req.ID) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSONRPC(w, http.StatusOK, a.dispatchRPC(req, node))
}

// --- WebSocket (/ws) ---

func (a *arcade) handleWSEndpoint(w http.ResponseWriter, r *http.Request) {
	a.init()
	node := a.pickNode()

	a.wsMu.Lock()
	atCap := len(a.wsConns) >= maxWSConns
	a.wsMu.Unlock()
	if atCap {
		w.Header().Set("X-Served-By", node)
		http.Error(w, "too many active websocket connections", http.StatusServiceUnavailable)
		return
	}

	// Clear http.Server deadlines before hijack so long-lived WS connections do not timeout.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})

	wsSrv := websocket.Server{
		Handshake: func(cfg *websocket.Config, _ *http.Request) error {
			if cfg.Header == nil {
				cfg.Header = make(http.Header)
			}
			cfg.Header.Set("X-Served-By", node)
			if len(cfg.Protocol) > 1 {
				cfg.Protocol = cfg.Protocol[:1]
			}
			return nil
		},
		Handler: func(ws *websocket.Conn) {
			a.handleWSConn(ws, node)
		},
	}
	wsSrv.ServeHTTP(w, r)
}

func (a *arcade) handleWSConn(ws *websocket.Conn, node string) {
	a.wsMu.Lock()
	if len(a.wsConns) >= maxWSConns {
		a.wsMu.Unlock()
		_ = ws.Close() // over cap; drop connection cleanly
		return
	}
	a.wsConns[ws] = struct{}{}
	a.wsMu.Unlock()

	defer func() {
		a.wsMu.Lock()
		delete(a.wsConns, ws)
		a.wsMu.Unlock()
		_ = ws.Close() // best-effort close on handler exit
	}()

	_ = ws.SetDeadline(time.Time{})
	ws.MaxPayloadBytes = maxWSPayloadBytes

	for {
		var msg string
		if err := websocket.Message.Receive(ws, &msg); err != nil {
			return
		}
		if len(msg) > maxWSPayloadBytes {
			return
		}
		reply, ok := a.processWSMessage(msg, node)
		if !ok {
			continue
		}
		if err := websocket.Message.Send(ws, reply); err != nil {
			return
		}
	}
}

func (a *arcade) processWSMessage(msg, node string) (string, bool) {
	trimmed := bytes.TrimSpace([]byte(msg))
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var probe struct {
			JSONRPC string `json:"jsonrpc"`
		}
		if json.Unmarshal(trimmed, &probe) == nil && probe.JSONRPC == "2.0" {
			req, err := decodeJSONRPCBytes(trimmed)
			if err != nil {
				out, merr := json.Marshal(jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      responseID(req.ID),
					Error:   &jsonRPCError{Code: -32600, Message: "invalid request"},
				})
				if merr != nil {
					return "", false
				}
				return string(out), true
			}
			if isNotification(req.ID) {
				return "", false
			}
			out, merr := json.Marshal(a.dispatchRPC(req, node))
			if merr != nil {
				return "", false
			}
			return string(out), true
		}
	}

	if len(trimmed) > 0 && json.Valid(trimmed) {
		out, err := json.Marshal(wsEchoJSON{Echo: json.RawMessage(trimmed), Node: node})
		if err == nil {
			return string(out), true
		}
	}
	out, err := json.Marshal(wsEchoString{Echo: msg, Node: node})
	if err != nil {
		return "", false
	}
	return string(out), true
}

// --- SSE Telemetry (/events) ---

func (a *arcade) handleEvents(w http.ResponseWriter, r *http.Request) {
	a.init()
	node := a.pickNode()
	w.Header().Set("X-Served-By", node)

	maxEvents := 0
	if rawMax := strings.TrimSpace(r.URL.Query().Get("max")); rawMax != "" {
		n, err := strconv.Atoi(rawMax)
		if err != nil || n < 0 {
			http.Error(w, "invalid max parameter", http.StatusBadRequest)
			return
		}
		if n > maxEventsLimit {
			n = maxEventsLimit
		}
		maxEvents = n
	}

	if a.eventStreams.Add(1) > maxEventStreams {
		a.eventStreams.Add(-1)
		http.Error(w, "too many active event streams", http.StatusServiceUnavailable)
		return
	}
	defer a.eventStreams.Add(-1)

	var id uint64
	if lastID := strings.TrimSpace(r.Header.Get("Last-Event-ID")); lastID != "" {
		if parsed, err := strconv.ParseUint(lastID, 10, 64); err == nil {
			id = parsed
		}
	}

	rc := http.NewResponseController(w)
	// Clear http.Server WriteTimeout for streaming SSE telemetry; ResponseRecorder returns ErrNotSupported.
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}

	interval := a.eventInterval
	if interval <= 0 {
		interval = defaultEventInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	sent := 0
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			id++
			g := games[int((id-1)%uint64(len(games)))]
			payload, err := json.Marshal(sseScoreEvent{
				Game:  g.slug,
				Score: 10000 + int(((id%990000)*7919)%990000),
				Node:  node,
			})
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "id: %d\nevent: score\ndata: %s\n\n", id, payload); err != nil {
				return
			}
			if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return
			}
			sent++
			if maxEvents > 0 && sent >= maxEvents {
				return
			}
		}
	}
}

// --- Advanced -plan Workflow Endpoints (/api/seed, /api/cleanup, /api/jobs, /api/upload) ---

func writeDemoJSON(w http.ResponseWriter, status int, v any) {
	payload, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "internal serialization error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(payload, '\n')) // client disconnect cannot be recovered
}

func (a *arcade) handleAPISeed(w http.ResponseWriter, _ *http.Request) {
	a.init()
	w.Header().Set("X-Served-By", a.pickNode())
	writeDemoJSON(w, http.StatusCreated, struct {
		SeedID string `json:"seed_id"`
		Status string `json:"status"`
	}{
		SeedID: "seed-arcade-01",
		Status: "seeded",
	})
}

func (a *arcade) handleAPICleanup(w http.ResponseWriter, _ *http.Request) {
	a.init()
	w.Header().Set("X-Served-By", a.pickNode())
	a.jobsMu.Lock()
	clear(a.jobs)
	clear(a.jobRing[:])
	a.jobHead = 0
	a.jobCount = 0
	a.jobsMu.Unlock()
	writeDemoJSON(w, http.StatusOK, struct {
		Cleaned bool `json:"cleaned"`
	}{
		Cleaned: true,
	})
}

func (a *arcade) handleAPIJobsCreate(w http.ResponseWriter, r *http.Request) {
	a.init()
	w.Header().Set("X-Served-By", a.pickNode())

	if r.Body != nil {
		n, err := io.Copy(io.Discard, io.LimitReader(r.Body, maxJSONRPCBodyBytes+1))
		if err != nil {
			writeDemoJSON(w, http.StatusBadRequest, map[string]string{"error": "failed reading request body"})
			return
		}
		if n > maxJSONRPCBodyBytes {
			writeDemoJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body exceeds limit"})
			return
		}
	}

	a.jobsMu.Lock()
	if a.jobs == nil {
		a.jobs = make(map[string]*arcadeJob)
	}
	a.jobSeq++
	id := "job-" + strconv.FormatUint(a.jobSeq, 10)
	if len(a.jobs) >= maxJobs {
		evictID := a.jobRing[a.jobHead]
		delete(a.jobs, evictID)
		a.jobRing[a.jobHead] = id
		a.jobHead = (a.jobHead + 1) % maxJobs
	} else {
		idx := (a.jobHead + a.jobCount) % maxJobs
		a.jobRing[idx] = id
		a.jobCount++
	}
	a.jobs[id] = &arcadeJob{id: id}
	a.jobsMu.Unlock()

	writeDemoJSON(w, http.StatusAccepted, struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}{
		JobID:  id,
		Status: "pending",
	})
}

func (a *arcade) handleAPIJobsGet(w http.ResponseWriter, r *http.Request) {
	a.init()
	w.Header().Set("X-Served-By", a.pickNode())

	id := strings.TrimSpace(r.PathValue("id"))
	if !isValidSessionID(id) {
		writeDemoJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid job id"})
		return
	}

	a.jobsMu.Lock()
	job, ok := a.jobs[id]
	if !ok {
		a.jobsMu.Unlock()
		writeDemoJSON(w, http.StatusNotFound, map[string]string{"error": "job not found", "job_id": id})
		return
	}
	job.polls++
	polls := job.polls
	a.jobsMu.Unlock()

	st := "pending"
	if polls >= 2 {
		st = "ready"
	}
	writeDemoJSON(w, http.StatusOK, struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
		Polls  int    `json:"polls"`
	}{
		JobID:  id,
		Status: st,
		Polls:  polls,
	})
}

func (a *arcade) handleAPIUpload(w http.ResponseWriter, r *http.Request) {
	a.init()
	w.Header().Set("X-Served-By", a.pickNode())

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		writeDemoJSON(w, http.StatusBadRequest, map[string]string{"error": "expected multipart/form-data"})
		return
	}

	var fields int
	var totalBytes int64
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				writeDemoJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "upload exceeds 8 MiB limit"})
				return
			}
			writeDemoJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid multipart payload"})
			return
		}
		fields++
		if fields > maxUploadParts {
			_ = part.Close()
			writeDemoJSON(w, http.StatusBadRequest, map[string]string{"error": "too many multipart fields"})
			return
		}
		n, copyErr := io.Copy(io.Discard, part)
		_ = part.Close() // read-side part close
		if copyErr != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](copyErr); ok {
				writeDemoJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "upload exceeds 8 MiB limit"})
				return
			}
			writeDemoJSON(w, http.StatusBadRequest, map[string]string{"error": "failed reading multipart part"})
			return
		}
		totalBytes += n
	}

	writeDemoJSON(w, http.StatusOK, struct {
		Uploaded bool  `json:"uploaded"`
		Fields   int   `json:"fields"`
		Bytes    int64 `json:"bytes"`
	}{
		Uploaded: true,
		Fields:   fields,
		Bytes:    totalBytes,
	})
}
