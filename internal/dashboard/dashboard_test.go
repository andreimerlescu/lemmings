package dashboard

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/events"
	"github.com/andreimerlescu/lemmings/v2/internal/forensics"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
	"github.com/andreimerlescu/lemmings/v2/internal/report"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"github.com/andreimerlescu/lemmings/v2/internal/swarm"
)

func newTestDash(t *testing.T, revealCookies bool) (*Dashboard, *events.Bus, *forensics.Store, string) {
	t.Helper()
	bus := events.NewBus()
	t.Cleanup(bus.Close)

	store := forensics.NewStore(20, 5)
	cfg := swarm.Config{
		Hit:                  "http://127.0.0.1:8080/",
		Terrain:              2,
		Pack:                 3,
		Limit:                6,
		Until:                10 * time.Second,
		Ramp:                 time.Second,
		Version:              "2.0.0",
		RevealSessionCookies: revealCookies,
	}
	rawToken, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	rep := report.New(cfg)
	d, err := New(cfg, bus, &swarm.Metrics{}, rawToken, rep, store)
	if err != nil {
		t.Fatal(err)
	}
	return d, bus, store, rawToken
}

func authCookieFor(t *testing.T, h http.Handler, rawToken string) *http.Cookie {
	t.Helper()
	form := url.Values{"token": {rawToken}}.Encode()
	req := httptest.NewRequest(http.MethodPost, "http://localhost:4000/auth", strings.NewReader(form))
	req.Host = "localhost:4000"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "127.0.0.1:50001"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("/auth status = %d, want 303", w.Code)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	t.Fatal("missing session cookie after /auth")
	return nil
}

func TestDashboard_AuthHMACRateLimitLocalOnlyAndCSRF(t *testing.T) {
	d, _, store, rawToken := newTestDash(t, false)
	h := d.Handler()

	// 1. LocalOnly rejects non-loopback Host (DNS rebinding guard).
	evilReq := httptest.NewRequest(http.MethodGet, "http://evil.example.test/", nil)
	evilReq.Host = "evil.example.test"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, evilReq)
	if w.Code != http.StatusForbidden {
		t.Errorf("non-loopback Host status = %d, want 403", w.Code)
	}

	// 2. Successful auth issues signed HMAC cookie (NOT the tokenHash itself!).
	cookie := authCookieFor(t, h, rawToken)
	if cookie.Value == d.TokenHash() || cookie.Value == rawToken {
		t.Error("SEC-05: session cookie must be signed random session ID, not raw token or tokenHash")
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie hardening missing: HttpOnly=%v SameSite=%v", cookie.HttpOnly, cookie.SameSite)
	}

	// 3. Forged/tampered cookie is rejected.
	forgedReq := httptest.NewRequest(http.MethodGet, "http://localhost:4000/api/artifacts", nil)
	forgedReq.Host = "localhost:4000"
	forgedReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: d.TokenHash()})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, forgedReq)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("forged tokenHash cookie status = %d, want 401", w.Code)
	}

	// 4. Cross-origin POST to /api/artifacts/{id}/review is rejected by CSRF protection.
	sum := store.Save(forensics.Artifact{Path: "/err", StatusCode: 500, TriggerReason: "status 500"})
	csrfReq := httptest.NewRequest(http.MethodPost, "http://localhost:4000/api/artifacts/"+sum.ID+"/review",
		strings.NewReader(`{"status":"bug","note":"csrf"}`))
	csrfReq.Host = "localhost:4000"
	csrfReq.Header.Set("Origin", "https://attacker.example")
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfReq.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, csrfReq)
	if w.Code != http.StatusForbidden {
		t.Errorf("SEC-05: cross-origin POST status = %d, want 403", w.Code)
	}

	// 5. Brute-force auth failures trigger 429 rate limit.
	var saw429 bool
	for range 20 {
		bad := httptest.NewRequest(http.MethodPost, "http://localhost:4000/auth", strings.NewReader("token=wrong"))
		bad.Host = "localhost:4000"
		bad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		bad.RemoteAddr = "127.0.0.1:59999"
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, bad)
		if rw.Code == http.StatusTooManyRequests {
			saw429 = true
			break
		}
	}
	if !saw429 {
		t.Error("SEC-05: expected 429 rate limit after repeated failed /auth attempts")
	}
}

func TestDashboard_ForensicsEndpointsReviewAndFinalize(t *testing.T) {
	d, _, store, rawToken := newTestDash(t, true)
	h := d.Handler()
	cookie := authCookieFor(t, h, rawToken)

	jpgBytes := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 0x4a, 0x46, 0x49, 0x46}
	sum := store.Save(forensics.Artifact{
		Fingerprint:   forensics.Fingerprint("/tokens", 500, "status 500"),
		URL:           "http://127.0.0.1:8080/tokens",
		Path:          "/tokens",
		StatusCode:    500,
		TriggerReason: "status 500",
		CaptureMode:   forensics.ModeCDPReplay,
		Session: forensics.SessionSnapshot{
			LemmingNumber: 3,
			LemmingID:     "t0-p2",
			LemmingName:   "Arcade Lemming",
			CookieJar: forensics.CookieJarSnapshot{
				TotalCookies: 1,
				Cookies:      []forensics.CookieStatus{{Name: "player", Fingerprint: "abc", RawValue: "p99"}},
			},
		},
		Screenshot: &forensics.Screenshot{MIMEType: "image/jpeg", Bytes: len(jpgBytes), Data: jpgBytes},
	})

	// GET /api/artifacts
	req := httptest.NewRequest(http.MethodGet, "http://localhost:4000/api/artifacts?kind=5xx", nil)
	req.Host = "localhost:4000"
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), sum.ID) {
		t.Fatalf("GET /api/artifacts failed: %d %s", w.Code, w.Body.String())
	}

	// GET /api/artifacts/{id} (with RevealSessionCookies=true)
	req = httptest.NewRequest(http.MethodGet, "http://localhost:4000/api/artifacts/"+sum.ID, nil)
	req.Host = "localhost:4000"
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var pv forensics.PortalView
	if err := json.NewDecoder(w.Body).Decode(&pv); err != nil {
		t.Fatal(err)
	}
	if !pv.RevealCookies || len(pv.PortalCookies) != 1 || pv.PortalCookies[0].Value != "p99" {
		t.Errorf("expected revealed cookie in PortalView: %+v", pv)
	}

	// GET /api/artifacts/{id}/image
	req = httptest.NewRequest(http.MethodGet, "http://localhost:4000/api/artifacts/"+sum.ID+"/image", nil)
	req.Host = "localhost:4000"
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), jpgBytes) {
		t.Fatalf("GET image failed: code=%d len=%d", w.Code, w.Body.Len())
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("missing image security headers: %v", w.Header())
	}

	// POST /api/artifacts/{id}/review
	req = httptest.NewRequest(http.MethodPost, "http://localhost:4000/api/artifacts/"+sum.ID+"/review",
		strings.NewReader(`{"status":"bug","note":"Reproduced on staging"}`))
	req.Host = "localhost:4000"
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST review failed: %d %s", w.Code, w.Body.String())
	}
	if st := store.Stats(); st.Bug != 1 {
		t.Errorf("expected Bug=1 after review, got %+v", st)
	}

	// EnterReviewMode + POST /api/finalize unblocks channel.
	finCh := d.EnterReviewMode()
	req = httptest.NewRequest(http.MethodPost, "http://localhost:4000/api/finalize", nil)
	req.Host = "localhost:4000"
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/finalize failed: %d", w.Code)
	}
	select {
	case <-finCh:
	case <-time.After(time.Second):
		t.Fatal("finalizeCh did not close after POST /api/finalize")
	}
}

func TestDashboard_CSPAllowsExactlyTheInlineAssets(t *testing.T) {
	checkPage := func(name, htmlDoc, csp string) {
		t.Helper()
		if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
			t.Errorf("%s CSP must not contain unsafe-inline/unsafe-eval: %s", name, csp)
		}
		if strings.Contains(htmlDoc, "innerHTML") || strings.Contains(htmlDoc, "outerHTML") || strings.Contains(htmlDoc, "document.write") {
			t.Errorf("%s HTML/JS must never use innerHTML/outerHTML/document.write", name)
		}
		if regexp.MustCompile(`\sstyle=`).MatchString(htmlDoc) {
			t.Errorf("%s HTML must not contain inline style= attributes", name)
		}
		blockRe := regexp.MustCompile(`(?s)<(script|style)([^>]*)>(.*?)</(?:script|style)>`)
		for _, m := range blockRe.FindAllStringSubmatch(htmlDoc, -1) {
			if m[1] == "script" && strings.Contains(m[2], `type="application/json"`) {
				continue // inert JSON config data block, not executed by browser
			}
			sum := sha256.Sum256([]byte(m[3]))
			hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
			if !strings.Contains(csp, hash) {
				t.Errorf("%s inline <%s> hash %s not found in CSP %q", name, m[1], hash, csp)
			}
		}
	}

	cfg := swarm.Config{Hit: "http://127.0.0.1:8080/", Version: "2.0.0"}
	checkPage("dashboard", DashboardHTML(cfg), pages.dashboardCSP)
	checkPage("login", AuthHTML(), pages.loginCSP)
}

func TestDashboard_StartAndShutdownClean(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	d, _, _, _ := newTestDash(t, false)
	d.cfg.DashboardPort = port

	addr, err := d.Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	resp, err := http.Get(fmt.Sprintf("http://%s/", addr))
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET / status = %d, want 200", resp.StatusCode)
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := d.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func FuzzHandleAuth(f *testing.F) {
	f.Add("token=abc")
	f.Add("")
	f.Add("token=" + strings.Repeat("a", 64))
	f.Fuzz(func(t *testing.T, body string) {
		d, _, _, _ := newTestDash(t, false)
		req := httptest.NewRequest(http.MethodPost, "http://localhost:4000/auth", strings.NewReader(body))
		req.Host = "localhost:4000"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "127.0.0.1:41234"
		w := httptest.NewRecorder()
		d.handleAuth(w, req)
	})
}

func FuzzDashboardHTML(f *testing.F) {
	f.Add("http://localhost:8080/", "2.0.0")
	f.Add(`https://evil.test/"><script>alert(1)</script>`, "1.0")
	f.Fuzz(func(t *testing.T, hit, ver string) {
		out := DashboardHTML(swarm.Config{Hit: hit, Version: ver})
		if strings.Contains(out, "<script>alert(1)</script>") {
			t.Fatal("XSS unescaped in DashboardHTML")
		}
	})
}

func TestObservatory_ScaleInvariants(t *testing.T) {
	t.Run("StageSlotsAreBoundedAndReused", func(t *testing.T) {
		obs := NewObservatory(4)
		for i := 1; i <= StageSize+80; i++ {
			id := fmt.Sprintf("lem-%04d", i)
			ident := swarm.Identity{Number: int64(i), ID: id, Name: "Runner"}
			obs.Handle(events.Event{Kind: events.LemmingBorn, LemmingID: id, LemmingNumber: int64(i), Payload: &ident})
		}
		_, _, stage, _, _ := obs.snapshot()
		if len(stage) != StageSize {
			t.Fatalf("stage slots = %d, want cap %d", len(stage), StageSize)
		}
		// Kill one staged lemming and verify the freed slot is reused.
		victim := stage[0].ID
		obs.Handle(events.Event{Kind: events.LemmingDied, LemmingID: victim, Payload: &swarm.LifeLog{Identity: swarm.Identity{ID: victim}}})
		newID := "lem-reused"
		ident := swarm.Identity{Number: 999, ID: newID, Name: "Fresh"}
		obs.Handle(events.Event{Kind: events.LemmingBorn, LemmingID: newID, LemmingNumber: 999, Payload: &ident})
		life, ok := obs.Life(newID)
		if !ok || life.Slot < 0 {
			t.Fatalf("expected reused stage slot for %s, got ok=%v slot=%d", newID, ok, life.Slot)
		}
	})

	t.Run("CollapsesVisitsPerFrame", func(t *testing.T) {
		obs := NewObservatory(1)
		ident := swarm.Identity{Number: 1, ID: "fast-1", Name: "Sprinter"}
		obs.Handle(events.Event{Kind: events.LemmingBorn, LemmingID: "fast-1", LemmingNumber: 1, Payload: &ident})
		obs.frame(0, false) // clear birth event
		for i := range 25 {
			v := &swarm.Visit{Sequence: i + 1, URL: "http://127.0.0.1/ok", StatusCode: 200, Duration: time.Millisecond}
			obs.Handle(events.Event{Kind: events.VisitComplete, LemmingID: "fast-1", StatusCode: 200, URL: v.URL, Payload: v})
		}
		f, _ := obs.frame(0, false)
		if len(f.Events) != 1 || f.Events[0].Count != 25 {
			t.Errorf("expected 25 visits collapsed into 1 event with count=25, got %+v", f.Events)
		}
	})

	t.Run("TracksLivesAndGraveyardEviction", func(t *testing.T) {
		obs := NewObservatory(1)
		for i := 0; i < graveyardSize+10; i++ {
			id := fmt.Sprintf("dead-%04d", i)
			ident := swarm.Identity{Number: int64(i + 1), ID: id, Name: "Ghost"}
			obs.Handle(events.Event{Kind: events.LemmingBorn, LemmingID: id, LemmingNumber: int64(i + 1), Payload: &ident})
			obs.Handle(events.Event{Kind: events.LemmingDied, LemmingID: id, Payload: &swarm.LifeLog{Identity: ident, ExitReason: swarm.ExitLifespan}})
		}
		if _, exists := obs.Life("dead-0000"); exists {
			t.Error("oldest buried lemming should have been evicted from graveyard")
		}
		if _, exists := obs.Life(fmt.Sprintf("dead-%04d", graveyardSize+9)); !exists {
			t.Error("most recent dead lemming should remain inspectable in graveyard")
		}
	})

	t.Run("FeedIsRateLimited", func(t *testing.T) {
		obs := NewObservatory(1)
		for i := range 50 {
			v := &swarm.Visit{Sequence: i + 1, URL: "http://127.0.0.1/err", StatusCode: 500, Failed: true}
			obs.Handle(events.Event{Kind: events.VisitError, LemmingID: "l1", StatusCode: 500, Failed: true, URL: v.URL, Payload: v})
		}
		f, _ := obs.frame(0, false)
		if len(f.Feed) > feedBudget["fail"] {
			t.Errorf("feed burst exceeded per-second budget: got %d > %d", len(f.Feed), feedBudget["fail"])
		}
	})

	t.Run("TerrainTilesGroupLargeSwarms", func(t *testing.T) {
		obs := NewObservatory(1000)
		obs.Handle(events.Event{Kind: events.TerrainOnline, Terrain: 0})
		obs.Handle(events.Event{Kind: events.TerrainDone, Terrain: 999})
		tiles := obs.terrainTiles()
		if len(tiles) != maxTerrainTiles {
			t.Fatalf("expected %d grouped tiles for 1000 terrains, got %d", maxTerrainTiles, len(tiles))
		}
		if tiles[0].From != 0 || tiles[len(tiles)-1].To != 999 {
			t.Errorf("tiles did not span 0..999: first=%+v last=%+v", tiles[0], tiles[len(tiles)-1])
		}
	})
}

func TestDashboard_ConfigCannotBreakOutOfItsScriptTag(t *testing.T) {
	suite, err := plan.NewSuite([]*plan.Plan{{
		Name:   `</script><script>alert(1)</script>`,
		Weight: 1,
		Items:  []plan.PlanItem{{Name: "s1", Path: "/"}},
	}})
	if err != nil {
		t.Fatalf("NewSuite: %v", err)
	}
	cfg := swarm.Config{
		Hit:             "http://127.0.0.1:8080/",
		Version:         "2.0.0",
		Plan:            suite,
		RogueRate:       0.05,
		PlanPassGate:    true,
		MinPlanPassRate: 0.9,
	}
	out := DashboardHTML(cfg)
	if strings.Contains(out, `</script><script>alert(1)</script>`) {
		t.Fatal("plan name broke out of JSON <script id=\"config\"> tag")
	}
	if !strings.Contains(out, `\u003c/script\u003e`) {
		t.Error("expected Go json.Marshal HTML escaping (\\u003c/script\\u003e) inside config JSON")
	}
	if !strings.Contains(out, `"rogue_rate":0.05`) || !strings.Contains(out, `"min_plan_pass_gate":0.9`) {
		t.Errorf("expected rogue_rate and min_plan_pass_gate in config JSON")
	}

	disabled := DashboardHTML(swarm.Config{Hit: "http://127.0.0.1:8080/", Version: "2.0.0"})
	if !strings.Contains(disabled, `"min_plan_pass_gate":-1`) {
		t.Error("expected min_plan_pass_gate:-1 when PlanPassGate is false")
	}
}

func TestDashboard_SSEAndLemmingAPI(t *testing.T) {
	d, bus, store, rawToken := newTestDash(t, false)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	d.cfg.DashboardPort = port

	addr, err := d.Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = d.Shutdown(shutCtx)
	})

	base := "http://" + addr
	form := url.Values{"token": {rawToken}}.Encode()
	authClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       5 * time.Second,
	}
	resp, err := authClient.Post(base+"/auth", "application/x-www-form-urlencoded", strings.NewReader(form))
	if err != nil {
		t.Fatal(err)
	}
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	_ = resp.Body.Close()
	if sessionCookie == nil {
		t.Fatal("missing session cookie")
	}

	// Emit birth and verify /api/lemming (200) and missing id (404).
	ident := swarm.Identity{Number: 5, ID: "lem-api-5", Name: "Laser Fox"}
	bus.Emit(events.Event{Kind: events.LemmingBorn, LemmingID: ident.ID, LemmingNumber: 5, Payload: &ident})

	req, _ := http.NewRequest(http.MethodGet, base+"/api/lemming?id="+ident.ID, nil)
	req.AddCookie(sessionCookie)
	r1, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var life LemmingLife
	_ = json.NewDecoder(r1.Body).Decode(&life)
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusOK || life.Number != 5 || life.ID != ident.ID {
		t.Fatalf("GET /api/lemming failed: status=%d life=%+v", r1.StatusCode, life)
	}

	req404, _ := http.NewRequest(http.MethodGet, base+"/api/lemming?id=missing", nil)
	req404.AddCookie(sessionCookie)
	r404, err := http.DefaultClient.Do(req404)
	if err != nil {
		t.Fatal(err)
	}
	_ = r404.Body.Close()
	if r404.StatusCode != http.StatusNotFound {
		t.Errorf("missing lemming status = %d, want 404", r404.StatusCode)
	}

	// Open SSE stream and deterministically wait for an ArtifactCaptured event.
	sseReq, _ := http.NewRequest(http.MethodGet, base+"/events", nil)
	sseReq.AddCookie(sessionCookie)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()

	gotArtifact := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data: ") && strings.Contains(line, `"kind":"artifact"`) {
				gotArtifact <- line
				return
			}
		}
	}()

	sum := store.Save(forensics.Artifact{Path: "/sse-boom", StatusCode: 500, TriggerReason: "status 500"})
	bus.Emit(events.Event{Kind: events.ArtifactCaptured, ArtifactID: sum.ID, Payload: sum})

	select {
	case line := <-gotArtifact:
		if !strings.Contains(line, sum.ID) {
			t.Errorf("SSE artifact event missing ID %s: %s", sum.ID, line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE artifact event")
	}
}

func TestDashboard_AuthLimiterPerIPGlobalCeilingAndMapCap(t *testing.T) {
	t.Run("PerIPIsolationAndIgnoreXFF", func(t *testing.T) {
		d, _, _, rawToken := newTestDash(t, false)
		h := d.Handler()

		postAuth := func(remoteAddr, xff, tok string) int {
			req := httptest.NewRequest(http.MethodPost, "http://localhost:4000/auth", strings.NewReader("token="+tok))
			req.Host = "localhost:4000"
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.RemoteAddr = remoteAddr
			if xff != "" {
				req.Header.Set("X-Forwarded-For", xff)
			}
			rw := httptest.NewRecorder()
			h.ServeHTTP(rw, req)
			return rw.Code
		}

		// Exhaust IP A's 15/min budget using rotating ephemeral ports & spoofed XFF.
		for i := range maxAuthFailuresPerIPPerMin {
			code := postAuth(fmt.Sprintf("127.0.0.1:%d", 40000+i), fmt.Sprintf("203.0.113.%d", i+1), "wrong")
			if code != http.StatusUnauthorized {
				t.Fatalf("attempt %d from IP A: status = %d, want 401", i+1, code)
			}
		}
		// 16th attempt from IP A (even with fresh spoofed XFF) must be 429.
		if code := postAuth("127.0.0.1:49999", "198.51.100.77", rawToken); code != http.StatusTooManyRequests {
			t.Fatalf("IP A after %d failures: status = %d, want 429", maxAuthFailuresPerIPPerMin, code)
		}
		// IP B (distinct RemoteAddr) must remain unaffected.
		if code := postAuth("[::1]:51000", "127.0.0.1", rawToken); code != http.StatusSeeOther {
			t.Fatalf("IP B must not be blocked by IP A failures: status = %d, want 303", code)
		}
	})

	t.Run("Global60PerMinCeiling", func(t *testing.T) {
		d, _, _, rawToken := newTestDash(t, false)
		h := d.Handler()

		// Spread 60 failures across 5 distinct IPs (12 each, all under per-IP cap 15).
		for ipIdx := range 5 {
			for j := range 12 {
				req := httptest.NewRequest(http.MethodPost, "http://localhost:4000/auth", strings.NewReader("token=bad"))
				req.Host = "localhost:4000"
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.RemoteAddr = fmt.Sprintf("127.0.0.%d:%d", ipIdx+10, 50000+j)
				rw := httptest.NewRecorder()
				h.ServeHTTP(rw, req)
				if rw.Code != http.StatusUnauthorized {
					t.Fatalf("ip %d attempt %d: status = %d, want 401", ipIdx, j+1, rw.Code)
				}
			}
		}

		// A brand-new 6th IP with 0 prior failures must hit the 60/min global ceiling.
		req := httptest.NewRequest(http.MethodPost, "http://localhost:4000/auth", strings.NewReader("token="+rawToken))
		req.Host = "localhost:4000"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "127.0.0.99:55555"
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, req)
		if rw.Code != http.StatusTooManyRequests {
			t.Fatalf("6th IP after 60 global failures: status = %d, want 429", rw.Code)
		}
		if rw.Header().Get("Retry-After") != "60" {
			t.Errorf("Retry-After = %q, want 60", rw.Header().Get("Retry-After"))
		}
	})

	t.Run("Bounded1024IPMapCapAndExpiredEviction", func(t *testing.T) {
		var lim authLimiter
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

		// Fill 1024 active IPs at distinct instants.
		for i := range maxAuthTrackedIPs {
			ip := fmt.Sprintf("10.0.%d.%d", i/256, i%256)
			lim.recordFailure(ip, base.Add(time.Duration(i)*time.Millisecond))
		}
		if got := len(lim.byIP); got != maxAuthTrackedIPs {
			t.Fatalf("tracked IPs = %d, want %d", got, maxAuthTrackedIPs)
		}

		// Adding 200 more IPs within the window must never exceed maxAuthTrackedIPs (1024).
		for i := range 200 {
			ip := fmt.Sprintf("10.1.%d.%d", i/256, i%256)
			lim.recordFailure(ip, base.Add(2*time.Second+time.Duration(i)*time.Millisecond))
			if len(lim.byIP) > maxAuthTrackedIPs {
				t.Fatalf("tracked IPs exceeded cap: %d > %d", len(lim.byIP), maxAuthTrackedIPs)
			}
		}
		// Oldest entry 10.0.0.0 should have been evicted.
		if _, exists := lim.byIP["10.0.0.0"]; exists {
			t.Error("expected oldest IP 10.0.0.0 to be evicted once cap was reached")
		}

		// After >1 minute, expired entries are purged cleanly on the next record.
		later := base.Add(2 * time.Minute)
		lim.recordFailure("10.9.9.9", later)
		if got := len(lim.byIP); got != 1 {
			t.Fatalf("expected expired IPs purged leaving 1 active IP, got %d", got)
		}
		if !lim.allow("10.9.9.9", later) {
			t.Error("expected single failure after window reset to still be allowed")
		}
	})
}

func TestDashboard_LiveMetricsJSONIncludesConcertAndAssets(t *testing.T) {
	bus := events.NewBus()
	t.Cleanup(bus.Close)

	suite, err := plan.NewSuite([]*plan.Plan{{
		Name:   "checkout",
		Weight: 1,
		Items: []plan.PlanItem{
			{Name: "home", Path: "/", Method: "GET"},
			{Name: "login", Path: "/login", Method: "POST"},
		},
	}})
	if err != nil {
		t.Fatalf("NewSuite: %v", err)
	}
	cfg := swarm.Config{
		Hit:           "http://127.0.0.1:8080/",
		Terrain:       2,
		Pack:          3,
		Limit:         6,
		Until:         10 * time.Second,
		Ramp:          time.Second,
		Version:       "2.0.0",
		Assets:        true,
		AssetsPerPage: 8,
		Plan:          suite,
		RogueRate:     0.05,
	}
	rawToken, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	rep := report.New(cfg)
	rep.Attach(bus)
	d, err := New(cfg, bus, &swarm.Metrics{}, rawToken, rep, forensics.NewStore(20, 5))
	if err != nil {
		t.Fatal(err)
	}

	// Populate Swarm.Metrics, Reporter, and Observatory to confirm full wiring.
	d.metrics.LemmingsStarted.Store(14)
	d.metrics.LemmingsCompleted.Store(10)
	d.metrics.LemmingsAlive.Store(4)
	d.metrics.AssetRequests.Store(22)
	d.metrics.AssetFailed.Store(3)
	d.metrics.AssetDenied403.Store(2)
	d.metrics.AssetBytes.Store(48120)
	d.metrics.QueuePolls.Store(19)
	d.metrics.Bans429.Store(4)
	d.metrics.Bans403.Store(1)
	d.metrics.ScoutVisits.Store(7)
	d.metrics.ScoutFailures.Store(2)
	d.metrics.PlanLemmingsPassed.Store(5)
	d.metrics.PlanLemmingsFailed.Store(1)
	d.metrics.RogueLemmings.Store(1)

	// Emit plan and rogue lifecycle/visit events to verify Observatory + LiveStats.Plan + max reconciliation.
	ident := swarm.Identity{Number: 1, ID: "plan-1", Name: "Neon Fox", Role: swarm.RolePlan, PlanName: "checkout"}
	bus.Emit(events.Event{Kind: events.LemmingBorn, LemmingID: ident.ID, LemmingNumber: 1, Role: swarm.RolePlan, PlanName: "checkout", Payload: &ident})
	v := &swarm.Visit{
		Sequence: 1, Method: http.MethodPost, PlanName: "checkout", Step: "login", StepIndex: 2, Role: swarm.RolePlan,
		URL: "http://127.0.0.1:8080/login", StatusCode: 200, Duration: 12 * time.Millisecond,
	}
	bus.Emit(events.Event{
		Kind: events.VisitComplete, LemmingID: ident.ID, LemmingNumber: 1, Method: v.Method,
		PlanName: v.PlanName, StepIndex: v.StepIndex, Role: v.Role, URL: v.URL, StatusCode: 200, Duration: v.Duration, Payload: v,
	})
	// Fallback role/plan_name from event fields when Payload is nil.
	bus.Emit(events.Event{Kind: events.LemmingBorn, LemmingID: "rogue-2", LemmingNumber: 2, Role: swarm.RoleRogue})

	// Ingest 2 rogue sessions so live.Plan.RogueLemmings (2) exceeds d.metrics.RogueLemmings (1) and tests max().
	rep.Ingest(swarm.LifeLog{Identity: ident, Role: swarm.RolePlan, PlanName: "checkout", PlanPassed: true, TotalVisits: 1})
	rep.Ingest(swarm.LifeLog{Identity: swarm.Identity{Number: 2, ID: "rogue-2"}, Role: swarm.RoleRogue, TotalVisits: 1})
	rep.Ingest(swarm.LifeLog{Identity: swarm.Identity{Number: 3, ID: "rogue-3"}, Role: swarm.RoleRogue, TotalVisits: 1})

	h := d.Handler()
	cookie := authCookieFor(t, h, rawToken)

	req := httptest.NewRequest(http.MethodGet, "http://localhost:4000/metrics", nil)
	req.Host = "localhost:4000"
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d", w.Code)
	}

	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode /metrics: %v", err)
	}
	want := map[string]float64{
		"lemmings_started": 14,
		"asset_requests":   22,
		"asset_failed":     3,
		"asset_denied_403": 2,
		"asset_bytes":      48120,
		"queue_polls":      19,
		"bans_429":         4,
		"bans_403":         1,
		"scout_visits":     7,
		"scout_failures":   2,
		"plan_passed":      5,
		"plan_failed":      1,
		"rogue_lemmings":   2,
	}
	for k, wantVal := range want {
		got, ok := raw[k].(float64)
		if !ok || got != wantVal {
			t.Errorf("/metrics[%q] = %v (present=%v), want %v", k, raw[k], ok, wantVal)
		}
	}

	// Verify /api/state embeds expanded metricsSnapshot and live.plan.
	req = httptest.NewRequest(http.MethodGet, "http://localhost:4000/api/state", nil)
	req.Host = "localhost:4000"
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/state status = %d", w.Code)
	}
	stateBody := w.Body.String()
	for _, needle := range []string{
		`"lemmings_started":14`,
		`"asset_denied_403":2`,
		`"plan_passed":5`,
		`"plan_failed":1`,
		`"rogue_lemmings":2`,
		`"plan":{`,
		`"name":"checkout"`,
		`"method":"POST"`,
	} {
		if !strings.Contains(stateBody, needle) {
			t.Errorf("/api/state missing %s: %s", needle, stateBody)
		}
	}

	// Verify /api/lemming exposes role, plan_name, and visit HTTP method ("m").
	req = httptest.NewRequest(http.MethodGet, "http://localhost:4000/api/lemming?id=plan-1", nil)
	req.Host = "localhost:4000"
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/lemming plan-1 status = %d", w.Code)
	}
	var life LemmingLife
	if err := json.NewDecoder(w.Body).Decode(&life); err != nil {
		t.Fatalf("decode /api/lemming: %v", err)
	}
	if life.Role != swarm.RolePlan || life.PlanName != "checkout" {
		t.Errorf("plan-1 role/plan_name = %q/%q, want plan/checkout", life.Role, life.PlanName)
	}
	if len(life.History) != 1 || life.History[0].Method != http.MethodPost {
		t.Errorf("plan-1 history = %+v, want 1 visit with Method=POST", life.History)
	}

	rogueLife, ok := d.obs.Life("rogue-2")
	if !ok || rogueLife.Role != swarm.RoleRogue {
		t.Errorf("rogue-2 fallback role = %q (ok=%v), want rogue", rogueLife.Role, ok)
	}
}

func TestObservatory_CapacityLevelCapAndConcurrency(t *testing.T) {
	t.Run("CapAt256AndAuthoritativeDone", func(t *testing.T) {
		obs := NewObservatory(1)
		const total = maxCapacityLevels + 44
		for i := 1; i <= total; i++ {
			obs.Handle(events.Event{
				Kind:        events.CapacityLevel,
				Concurrency: i,
				P95:         time.Duration(i) * time.Millisecond,
				RPS:         float64(i) * 1.5,
				FailureRate: 0.005,
				LevelPassed: i <= 280,
				LevelPhase:  "doubling",
				Duration:    10 * time.Second,
			})
		}

		snap := obs.CapacitySnapshot()
		if len(snap.Levels) != maxCapacityLevels {
			t.Fatalf("len(CapacitySnapshot.Levels) = %d, want cap %d", len(snap.Levels), maxCapacityLevels)
		}
		if snap.Levels[0].Concurrency != total-maxCapacityLevels+1 {
			t.Errorf("oldest retained concurrency = %d, want %d", snap.Levels[0].Concurrency, total-maxCapacityLevels+1)
		}
		if snap.Levels[len(snap.Levels)-1].Concurrency != total {
			t.Errorf("newest retained concurrency = %d, want %d", snap.Levels[len(snap.Levels)-1].Concurrency, total)
		}
		if snap.Best != 280 || snap.Done {
			t.Errorf("before CapacityDone: Best=%d Done=%v, want 280/false", snap.Best, snap.Done)
		}

		// Defensive copy ownership: mutating caller's slice must not affect Observatory.
		snap.Levels[0].Concurrency = 999999
		snap2 := obs.CapacitySnapshot()
		if snap2.Levels[0].Concurrency == 999999 {
			t.Fatal("CapacitySnapshot aliased Observatory internal slice")
		}

		// Authoritative CapacityDone overrides provisional Best (e.g. confirmation fallback)
		// and sanitizes non-finite floats so JSON encoding never fails.
		obs.Handle(events.Event{
			Kind:        events.CapacityDone,
			Concurrency: 240,
			P95:         42 * time.Millisecond,
			RPS:         math.NaN(),
			FailureRate: math.Inf(1),
		})
		doneSnap := obs.CapacitySnapshot()
		if !doneSnap.Done || doneSnap.Best != 240 {
			t.Errorf("after CapacityDone: Best=%d Done=%v, want 240/true", doneSnap.Best, doneSnap.Done)
		}
		if _, err := json.Marshal(doneSnap); err != nil {
			t.Fatalf("json.Marshal(CapacitySnapshot) with NaN/Inf input failed: %v", err)
		}
	})

	t.Run("ConcurrentWritersAndReaders", func(t *testing.T) {
		obs := NewObservatory(2)
		start := make(chan struct{})
		var wg sync.WaitGroup

		for w := range 6 {
			wg.Go(func() {
				<-start
				for i := range 60 {
					obs.Handle(events.Event{
						Kind:        events.CapacityLevel,
						Concurrency: w*60 + i + 1,
						P95:         15 * time.Millisecond,
						RPS:         120.5,
						FailureRate: 0.001,
						LevelPassed: i%2 == 0,
						LevelPhase:  "narrowing",
						Duration:    5 * time.Second,
					})
				}
			})
		}
		for range 4 {
			wg.Go(func() {
				<-start
				for range 80 {
					s := obs.CapacitySnapshot()
					if len(s.Levels) > maxCapacityLevels {
						t.Errorf("snapshot exceeded cap: %d > %d", len(s.Levels), maxCapacityLevels)
					}
					_, _ = obs.phaseAndCapacity()
				}
			})
		}

		close(start)
		wg.Wait()

		obs.Handle(events.Event{Kind: events.CapacityDone, Concurrency: 128, P95: 25 * time.Millisecond, RPS: 400})
		final := obs.CapacitySnapshot()
		if !final.Done || final.Best != 128 || len(final.Levels) != maxCapacityLevels {
			t.Errorf("final concurrent snapshot = done:%v best:%d levels:%d, want true/128/%d",
				final.Done, final.Best, len(final.Levels), maxCapacityLevels)
		}
	})
}

func TestDashboard_CapacitySSEStreamingAndStateSnapshot(t *testing.T) {
	bus := events.NewBus()
	t.Cleanup(bus.Close)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	cfg := swarm.Config{
		Hit:           "http://127.0.0.1:8080/",
		Terrain:       2,
		Pack:          4,
		Limit:         8,
		Until:         10 * time.Second,
		Ramp:          time.Second,
		Version:       "2.1.0",
		Protocol:      "http",
		CapacityMode:  true,
		CapacityMax:   128,
		DashboardPort: port,
	}
	rawToken, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	rep := report.New(cfg)
	rep.Attach(bus)
	d, err := New(cfg, bus, &swarm.Metrics{}, rawToken, rep, forensics.NewStore(10, 5))
	if err != nil {
		t.Fatal(err)
	}

	addr, err := d.Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = d.Shutdown(shutCtx)
	})

	base := "http://" + addr
	form := url.Values{"token": {rawToken}}.Encode()
	authClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       5 * time.Second,
	}
	resp, err := authClient.Post(base+"/auth", "application/x-www-form-urlencoded", strings.NewReader(form))
	if err != nil {
		t.Fatal(err)
	}
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	_ = resp.Body.Close()
	if sessionCookie == nil {
		t.Fatal("missing session cookie")
	}

	sseReq, _ := http.NewRequest(http.MethodGet, base+"/events", nil)
	sseReq.AddCookie(sessionCookie)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()

	levelLines := make(chan string, 4)
	doneLines := make(chan string, 2)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			switch {
			case strings.Contains(line, `"kind":"capacity_level"`):
				levelLines <- line
			case strings.Contains(line, `"kind":"capacity_done"`):
				doneLines <- line
				return
			}
		}
	}()

	bus.Emit(events.Event{
		Kind:        events.CapacityLevel,
		Concurrency: 16,
		P95:         45 * time.Millisecond,
		RPS:         320.5,
		FailureRate: 0.002,
		LevelPassed: true,
		LevelPhase:  "doubling",
		Duration:    10 * time.Second,
	})
	bus.Emit(events.Event{
		Kind:        events.CapacityLevel,
		Concurrency: 32,
		P95:         2500 * time.Millisecond,
		RPS:         290.0,
		FailureRate: 0.08,
		LevelPassed: false,
		LevelPhase:  "doubling",
		Duration:    10 * time.Second,
	})
	bus.Emit(events.Event{
		Kind:        events.CapacityDone,
		Concurrency: 16,
		P95:         45 * time.Millisecond,
		RPS:         320.5,
		FailureRate: 0.002,
	})

	for i := range 2 {
		select {
		case line := <-levelLines:
			if i == 0 && !strings.Contains(line, `"concurrency":16`) {
				t.Errorf("first capacity_level SSE line missing concurrency 16: %s", line)
			}
			if i == 1 && !strings.Contains(line, `"concurrency":32`) {
				t.Errorf("second capacity_level SSE line missing concurrency 32: %s", line)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for SSE capacity_level #%d", i+1)
		}
	}
	select {
	case line := <-doneLines:
		if !strings.Contains(line, `"done":true`) || !strings.Contains(line, `"best":16`) {
			t.Errorf("capacity_done SSE line = %s, want done:true and best:16", line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE capacity_done event")
	}

	// Simulate browser refresh via GET /api/state: all prior levels and verdict must persist.
	stateReq, _ := http.NewRequest(http.MethodGet, base+"/api/state", nil)
	stateReq.AddCookie(sessionCookie)
	stateResp, err := http.DefaultClient.Do(stateReq)
	if err != nil {
		t.Fatal(err)
	}
	defer stateResp.Body.Close()
	if stateResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/state status = %d, want 200", stateResp.StatusCode)
	}

	var st struct {
		Capacity *CapacitySnapshot `json:"capacity"`
		Stats    struct {
			Capacity *CapacitySnapshot `json:"capacity"`
		} `json:"stats"`
	}
	if err := json.NewDecoder(stateResp.Body).Decode(&st); err != nil {
		t.Fatalf("decode /api/state: %v", err)
	}
	for label, snap := range map[string]*CapacitySnapshot{"top-level": st.Capacity, "stats": st.Stats.Capacity} {
		if snap == nil {
			t.Fatalf("%s capacity snapshot is nil", label)
		}
		if !snap.Done || snap.Best != 16 || len(snap.Levels) != 2 {
			t.Errorf("%s capacity snapshot = %+v, want Done=true Best=16 2 levels", label, snap)
		}
		if snap.Levels[0].Phase != "doubling" || !snap.Levels[0].Passed || snap.Levels[0].DurationMS != 10000 {
			t.Errorf("%s level[0] = %+v, want doubling/passed/10000ms", label, snap.Levels[0])
		}
		if snap.Levels[1].Concurrency != 32 || snap.Levels[1].Passed {
			t.Errorf("%s level[1] = %+v, want concurrency=32 passed=false", label, snap.Levels[1])
		}
	}

	// Verify /replay includes capacity lifecycle events.
	repReq, _ := http.NewRequest(http.MethodGet, base+"/replay", nil)
	repReq.AddCookie(sessionCookie)
	repResp, err := http.DefaultClient.Do(repReq)
	if err != nil {
		t.Fatal(err)
	}
	defer repResp.Body.Close()
	var replay struct {
		Events []events.Event `json:"events"`
	}
	if err := json.NewDecoder(repResp.Body).Decode(&replay); err != nil {
		t.Fatalf("decode /replay: %v", err)
	}
	var sawLvl, sawDone bool
	for _, ev := range replay.Events {
		if ev.Kind == events.CapacityLevel {
			sawLvl = true
		}
		if ev.Kind == events.CapacityDone {
			sawDone = true
		}
	}
	if !sawLvl || !sawDone {
		t.Errorf("/replay missing capacity events: sawLevel=%v sawDone=%v", sawLvl, sawDone)
	}
}

func TestDashboard_LiveLBProtocolAndStreamingMetrics(t *testing.T) {
	bus := events.NewBus()
	t.Cleanup(bus.Close)

	cfg := swarm.Config{
		Hit:            "http://127.0.0.1:8080/mcp",
		Terrain:        1,
		Pack:           2,
		Limit:          2,
		Until:          10 * time.Second,
		Ramp:           time.Second,
		Version:        "2.1.0",
		Protocol:       "mcp",
		TargetStrategy: swarm.TargetStrategyRoundRobin,
		ConnMode:       swarm.ConnModeFresh,
	}
	rawToken, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	rep := report.New(cfg)
	rep.Attach(bus)
	metrics := &swarm.Metrics{}
	d, err := New(cfg, bus, metrics, rawToken, rep, forensics.NewStore(10, 5))
	if err != nil {
		t.Fatal(err)
	}

	metrics.WSFramesSent.Store(42)
	metrics.WSFramesRecv.Store(39)
	metrics.SSEEvents.Store(17)

	visits := []*swarm.Visit{
		{Sequence: 1, Protocol: "mcp", Operation: "tools/call:search", Backend: "node-a", URL: "http://127.0.0.1:8080/mcp", StatusCode: 200, Duration: 15 * time.Millisecond},
		{Sequence: 2, Protocol: "mcp", Operation: "tools/call:search", Backend: "node-a", URL: "http://127.0.0.1:8080/mcp", StatusCode: 200, Duration: 25 * time.Millisecond},
		{Sequence: 3, Protocol: "mcp", Operation: "tools/list", Backend: "node-b", URL: "http://127.0.0.1:8080/mcp", StatusCode: 500, Failed: true, Duration: 80 * time.Millisecond},
	}
	for _, v := range visits {
		kind := events.VisitComplete
		if v.Failed {
			kind = events.VisitError
		}
		bus.Emit(events.Event{
			Kind:       kind,
			LemmingID:  "mcp-1",
			Protocol:   v.Protocol,
			Operation:  v.Operation,
			Backend:    v.Backend,
			URL:        v.URL,
			StatusCode: v.StatusCode,
			Duration:   v.Duration,
			Failed:     v.Failed,
			Payload:    v,
		})
	}

	h := d.Handler()
	cookie := authCookieFor(t, h, rawToken)

	// Verify /metrics carries WS and SSE streaming counters.
	mReq := httptest.NewRequest(http.MethodGet, "http://localhost:4000/metrics", nil)
	mReq.Host = "localhost:4000"
	mReq.AddCookie(cookie)
	mw := httptest.NewRecorder()
	h.ServeHTTP(mw, mReq)
	if mw.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", mw.Code)
	}
	var mSnap metricsSnapshot
	if err := json.NewDecoder(mw.Body).Decode(&mSnap); err != nil {
		t.Fatalf("decode /metrics: %v", err)
	}
	if mSnap.WSFramesSent != 42 || mSnap.WSFramesRecv != 39 || mSnap.SSEEvents != 17 {
		t.Errorf("streaming metrics = sent:%d recv:%d sse:%d, want 42/39/17",
			mSnap.WSFramesSent, mSnap.WSFramesRecv, mSnap.SSEEvents)
	}

	// Verify /api/state propagates Backends, Operations, BackendSkew, JainFairness, and streaming counters.
	sReq := httptest.NewRequest(http.MethodGet, "http://localhost:4000/api/state", nil)
	sReq.Host = "localhost:4000"
	sReq.AddCookie(cookie)
	sw := httptest.NewRecorder()
	h.ServeHTTP(sw, sReq)
	if sw.Code != http.StatusOK {
		t.Fatalf("GET /api/state status = %d, want 200", sw.Code)
	}
	var statePayload struct {
		Stats dashboardStats `json:"stats"`
	}
	if err := json.NewDecoder(sw.Body).Decode(&statePayload); err != nil {
		t.Fatalf("decode /api/state: %v", err)
	}
	ds := statePayload.Stats
	if ds.Metrics.WSFramesSent != 42 || ds.Metrics.WSFramesRecv != 39 || ds.Metrics.SSEEvents != 17 {
		t.Errorf("stats.m streaming counters = %d/%d/%d, want 42/39/17",
			ds.Metrics.WSFramesSent, ds.Metrics.WSFramesRecv, ds.Metrics.SSEEvents)
	}
	if len(ds.Backends) != 2 {
		t.Fatalf("len(stats.backends) = %d, want 2: %+v", len(ds.Backends), ds.Backends)
	}
	if ds.Backends[0].Backend != "node-a" || ds.Backends[0].Hits != 2 {
		t.Errorf("backends[0] = %+v, want node-a with 2 hits", ds.Backends[0])
	}
	if ds.Backends[1].Backend != "node-b" || ds.Backends[1].Failed != 1 {
		t.Errorf("backends[1] = %+v, want node-b with 1 failed", ds.Backends[1])
	}
	if ds.JainFairness <= 0 || ds.JainFairness > 1.0001 {
		t.Errorf("jain_fairness = %v, want in (0, 1]", ds.JainFairness)
	}
	if ds.BackendSkew <= 0 {
		t.Errorf("backend_skew = %v, want > 0 for 2:1 split", ds.BackendSkew)
	}
	if len(ds.Operations) != 2 {
		t.Fatalf("len(stats.operations) = %d, want 2: %+v", len(ds.Operations), ds.Operations)
	}
	if ds.Operations[0].Operation != "tools/call:search" || ds.Operations[0].Hits != 2 {
		t.Errorf("operations[0] = %+v, want tools/call:search with 2 hits", ds.Operations[0])
	}

	// Concurrent reads and event emission under -race.
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		for i := range 30 {
			v := &swarm.Visit{Sequence: 10 + i, Protocol: "mcp", Operation: "tools/call:search", Backend: "node-a", URL: "http://127.0.0.1:8080/mcp", StatusCode: 200, Duration: 5 * time.Millisecond}
			bus.Emit(events.Event{Kind: events.VisitComplete, LemmingID: "mcp-1", Protocol: v.Protocol, Operation: v.Operation, Backend: v.Backend, URL: v.URL, StatusCode: 200, Duration: v.Duration, Payload: v})
		}
	})
	for range 3 {
		wg.Go(func() {
			<-start
			for range 20 {
				r := httptest.NewRequest(http.MethodGet, "http://localhost:4000/api/state", nil)
				r.Host = "localhost:4000"
				r.AddCookie(cookie)
				rw := httptest.NewRecorder()
				h.ServeHTTP(rw, r)
				if rw.Code != http.StatusOK {
					t.Errorf("concurrent /api/state status = %d, want 200", rw.Code)
				}
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestDashboard_ZeroSecretExposureInConfigAndState(t *testing.T) {
	canary := func(label string) string {
		return "canary-" + label + "-do-not-expose"
	}
	cBearer := canary("bearer")
	cHeader := canary("hdr-01")
	cMCPCmd := canary("mcp-cmd-02")
	cMCPEnv := canary("mcp-env-03")
	cMCPArg := canary("mcp-arg-04")
	cRPC := canary("rpc-param-05")
	cWS := canary("ws-msg-06")
	cSMTP := canary("smtp-07")
	cURL1 := canary("url-08")
	cURL2 := canary("url-09")
	cQuery := canary("query-10")

	sentinels := []string{
		cBearer, cHeader, cMCPCmd, cMCPEnv, cMCPArg,
		cRPC, cWS, cSMTP, cURL1, cURL2, cQuery,
	}

	u1 := (&url.URL{
		Scheme:   "https",
		User:     url.UserPassword("u1", cURL1),
		Host:     "node1.example",
		Path:     "/mcp",
		RawQuery: url.Values{"k": {cQuery}}.Encode(),
	}).String()
	u2 := (&url.URL{
		Scheme: "https",
		User:   url.UserPassword("u2", cURL2),
		Host:   "node2.example",
		Path:   "/mcp",
	}).String()
	rpcBytes, err := json.Marshal(map[string]string{"payload": cRPC})
	if err != nil {
		t.Fatal(err)
	}

	cfg := swarm.Config{
		Hit:            u1 + "," + u2,
		Targets:        []string{u1, u2},
		Terrain:        1,
		Pack:           2,
		Limit:          2,
		Until:          10 * time.Second,
		Ramp:           time.Second,
		Version:        "2.1.0",
		Protocol:       "mcp",
		CapacityMode:   true,
		CapacityMax:    64,
		TargetStrategy: swarm.TargetStrategyStickyLemming,
		ConnMode:       swarm.ConnModeHTTP1,
		AuthBearer:     secrets.New(cBearer),
		ExtraHeaders:   []secrets.Header{{Key: "X-Custom-Auth", Value: secrets.New(cHeader)}},
		MCPCmd:         cMCPCmd + " --serve",
		MCPEnv:         []string{"LEM_TEST_VAR=" + cMCPEnv},
		MCPArgs:        map[string]string{"arg": cMCPArg},
		RPCParams:      string(rpcBytes),
		WSMessage:      cWS,
		SMTPPass:       secrets.New(cSMTP),
	}

	bus := events.NewBus()
	t.Cleanup(bus.Close)
	rawToken, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	rep := report.New(cfg)
	rep.Attach(bus)
	d, err := New(cfg, bus, &swarm.Metrics{}, rawToken, rep, forensics.NewStore(10, 5))
	if err != nil {
		t.Fatal(err)
	}

	h := d.Handler()
	cookie := authCookieFor(t, h, rawToken)

	// Check rendered HTML (#config) and all authenticated JSON endpoints.
	checkBody := func(surface, body string) {
		t.Helper()
		for _, s := range sentinels {
			if strings.Contains(body, s) {
				t.Errorf("S5 violation: secret sentinel leaked in %s", surface)
			}
		}
		if strings.Contains(body, rawToken) {
			t.Errorf("S5 violation: raw dashboard boot token leaked in %s", surface)
		}
	}

	htmlDoc := DashboardHTML(cfg)
	checkBody("DashboardHTML", htmlDoc)

	// Verify safe v2.1 metadata IS present in #config and required DOM panels exist.
	for _, want := range []string{
		`"protocol":"mcp"`,
		`"capacity_mode":true`,
		`"capacity_max":64`,
		`"target_strategy":"sticky-lemming"`,
		`"conn_mode":"http1"`,
		`id="proto-pill"`,
		`id="cap-pill"`,
		`id="capacity-section"`,
		`id="chart-capacity"`,
		`id="cap-levels"`,
		`id="lb-section"`,
		`id="proto-section"`,
		`id="ws-frames-badge"`,
		`id="sse-events-badge"`,
	} {
		if !strings.Contains(htmlDoc, want) {
			t.Errorf("DashboardHTML missing expected v2.1 element/metadata %q", want)
		}
	}
	if strings.Contains(htmlDoc, "insertAdjacentHTML") {
		t.Error("DashboardHTML must never use insertAdjacentHTML")
	}

	// Untrusted protocol strings must be allowlist-normalized to "http".
	injected := DashboardHTML(swarm.Config{Hit: "http://127.0.0.1:8080/", Version: "2.1.0", Protocol: `<script>alert(1)</script>`})
	if !strings.Contains(injected, `"protocol":"http"`) {
		t.Error("expected untrusted Protocol value to normalize to http")
	}

	for _, ep := range []string{"/", "/api/state", "/metrics", "/replay"} {
		req := httptest.NewRequest(http.MethodGet, "http://localhost:4000"+ep, nil)
		req.Host = "localhost:4000"
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", ep, w.Code)
		}
		checkBody("GET "+ep, w.Body.String())
	}
}

func TestDashboard_V21TLSRateMultiTerrainAndZeroSecrets(t *testing.T) {
	bus := events.NewBus()
	t.Cleanup(bus.Close)

	fakeCertPath := "/tmp/not-real-dash-cert.pem"
	fakeKeyPath := "/tmp/not-real-dash-key.pem"
	fakeCAPath := "/tmp/not-real-dash-ca.pem"
	fakeGRPCBody := `{"field":"placeholder-grpc-not-real"}`
	pemHdr := strings.Repeat("-", 5) + "BEGIN " + "PRIVATE KEY" + strings.Repeat("-", 5)
	pemFtr := strings.Repeat("-", 5) + "END " + "PRIVATE KEY" + strings.Repeat("-", 5)

	cfg := swarm.Config{
		Hit:            "grpcs://api.example.test:443",
		Terrain:        4,
		Pack:           2,
		Limit:          8,
		Until:          10 * time.Second,
		Ramp:           time.Second,
		Version:        "2.1.0",
		Protocol:       "grpc",
		TLSCertFile:    fakeCertPath,
		TLSKeyFile:     fakeKeyPath,
		TLSCAFile:      fakeCAPath,
		TLSMinVersion:  discovery.TLSVersion13,
		GRPCBody:       fakeGRPCBody,
		Rate:           150,
		RateEnd:        300,
		RateMaxWorkers: 64,
		CapacityMode:   true,
		CapacityMax:    16,
	}
	rawToken, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	rep := report.New(cfg)
	rep.Attach(bus)
	metrics := &swarm.Metrics{}
	metrics.RateScheduled.Store(400)
	metrics.RateCompleted.Store(360)
	metrics.RateDropped.Store(40)
	metrics.RateActiveWorkers.Store(12)
	metrics.RatePeakWorkers.Store(48)

	d, err := New(cfg, bus, metrics, rawToken, rep, forensics.NewStore(10, 5))
	if err != nil {
		t.Fatal(err)
	}

	expSoon := time.Now().UTC().Add(10 * 24 * time.Hour).Truncate(time.Second)
	v1 := &swarm.Visit{
		Sequence:         1,
		URL:              "grpcs://api.example.test:443",
		Protocol:         "grpc",
		Operation:        "pkg.Catalog/Get",
		StatusCode:       200,
		Duration:         15 * time.Millisecond,
		QueueDelay:       120 * time.Millisecond,
		CorrectedLatency: 135 * time.Millisecond,
		TLS: &discovery.TLSInfo{
			Version:      "TLS 1.3",
			CipherSuite:  "TLS_AES_128_GCM_SHA256",
			ALPN:         "h2",
			CertSubject:  "api.example.test",
			CertIssuer:   "CA " + pemHdr + "\nNOTREAL\n" + pemFtr,
			CertNotAfter: expSoon,
			CertDaysLeft: 10,
			MutualTLS:    true,
		},
	}
	bus.Emit(events.Event{
		Kind:             events.VisitComplete,
		LemmingID:        "g-1",
		Protocol:         v1.Protocol,
		Operation:        v1.Operation,
		URL:              v1.URL,
		StatusCode:       200,
		Duration:         v1.Duration,
		QueueDelay:       v1.QueueDelay,
		CorrectedLatency: v1.CorrectedLatency,
		TLSVersion:       v1.TLS.Version,
		TLSCipher:        v1.TLS.CipherSuite,
		Payload:          v1,
	})
	// Multi-terrain capacity events.
	bus.Emit(events.Event{
		Kind:        events.CapacityLevel,
		Concurrency: 24,
		PerTerrain:  6,
		Terrains:    4,
		P95:         45 * time.Millisecond,
		RPS:         320,
		FailureRate: 0.001,
		LevelPassed: true,
		LevelPhase:  "doubling",
		Duration:    5 * time.Second,
	})
	bus.Emit(events.Event{
		Kind:        events.CapacityDone,
		Concurrency: 24,
		PerTerrain:  6,
		Terrains:    4,
		P95:         45 * time.Millisecond,
		RPS:         320,
		FailureRate: 0.001,
	})

	// 1. Check DashboardHTML panels, #config safe metadata, and zero secrets/inline-style/innerHTML.
	htmlDoc := DashboardHTML(cfg)
	for _, want := range []string{
		`"protocol":"grpc"`,
		`"tls_min_version":"TLS 1.3"`,
		`"mutual_tls":true`,
		`"rate_rps":150`,
		`"rate_end_rps":300`,
		`"rate_max_workers":64`,
		`id="rate-pill"`,
		`id="mtls-pill"`,
		`id="rate-section"`,
		`id="tls-section"`,
	} {
		if !strings.Contains(htmlDoc, want) {
			t.Errorf("DashboardHTML missing %q", want)
		}
	}

	h := d.Handler()
	cookie := authCookieFor(t, h, rawToken)

	// 2. Verify /metrics exposes rate counters.
	mReq := httptest.NewRequest(http.MethodGet, "http://localhost:4000/metrics", nil)
	mReq.Host = "localhost:4000"
	mReq.AddCookie(cookie)
	mw := httptest.NewRecorder()
	h.ServeHTTP(mw, mReq)
	if mw.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d", mw.Code)
	}
	var mSnap metricsSnapshot
	if err := json.NewDecoder(mw.Body).Decode(&mSnap); err != nil {
		t.Fatalf("decode /metrics: %v", err)
	}
	if mSnap.RateScheduled != 400 || mSnap.RateCompleted != 360 || mSnap.RateDropped != 40 || mSnap.RateActiveWorkers != 12 || mSnap.RatePeakWorkers != 48 {
		t.Errorf("rate metricsSnapshot = %+v, want 400/360/40/12/48", mSnap)
	}

	// 3. Verify /api/state exposes tls, rate, and multi-terrain capacity fields cleanly.
	sReq := httptest.NewRequest(http.MethodGet, "http://localhost:4000/api/state", nil)
	sReq.Host = "localhost:4000"
	sReq.AddCookie(cookie)
	sw := httptest.NewRecorder()
	h.ServeHTTP(sw, sReq)
	if sw.Code != http.StatusOK {
		t.Fatalf("GET /api/state status = %d", sw.Code)
	}
	stateRaw := sw.Body.String()
	var stateResp struct {
		Stats    dashboardStats     `json:"stats"`
		Capacity *CapacitySnapshot  `json:"capacity"`
		TLS      *report.TLSReport  `json:"tls"`
		Rate     *report.RateReport `json:"rate"`
	}
	if err := json.Unmarshal([]byte(stateRaw), &stateResp); err != nil {
		t.Fatalf("decode /api/state: %v", err)
	}
	if stateResp.TLS == nil || !stateResp.TLS.MutualTLS || !stateResp.TLS.ExpiryWarning || stateResp.TLS.Handshakes != 1 || stateResp.TLS.MinVersionConfigured != "TLS 1.3" {
		t.Fatalf("unexpected /api/state tls: %+v", stateResp.TLS)
	}
	if stateResp.Rate == nil || stateResp.Rate.TargetRPS != 150 || stateResp.Rate.Dropped != 40 || stateResp.Rate.PeakWorkers != 48 || stateResp.Rate.MaxQueueDelay != 120*time.Millisecond || stateResp.Rate.CorrectedP95 == 0 {
		t.Fatalf("unexpected /api/state rate: %+v", stateResp.Rate)
	}
	if stateResp.Capacity == nil || stateResp.Capacity.Terrains != 4 || stateResp.Capacity.BestPerTerrain != 6 || stateResp.Capacity.Best != 24 || len(stateResp.Capacity.Levels) != 1 || stateResp.Capacity.Levels[0].PerTerrain != 6 {
		t.Fatalf("unexpected /api/state multi-terrain capacity: %+v", stateResp.Capacity)
	}

	// 4. Verify zero secret/key-path/PEM leakage across all surfaces (S5).
	forbidden := []string{fakeCertPath, fakeKeyPath, fakeCAPath, fakeGRPCBody, rawToken, pemHdr, "NOTREAL"}
	for _, surface := range []struct {
		name string
		body string
	}{
		{"DashboardHTML", htmlDoc},
		{"/api/state", stateRaw},
		{"/metrics", mw.Body.String()},
	} {
		for _, needle := range forbidden {
			if strings.Contains(surface.body, needle) {
				t.Errorf("S5 violation: %s leaked sensitive string %q", surface.name, needle)
			}
		}
	}
}

func BenchmarkObservatory_Frame(b *testing.B) {
	obs := NewObservatory(16)
	for i := range StageSize {
		id := fmt.Sprintf("bench-%03d", i)
		ident := swarm.Identity{Number: int64(i + 1), ID: id, Name: "Runner"}
		obs.Handle(events.Event{Kind: events.LemmingBorn, LemmingID: id, LemmingNumber: int64(i + 1), Payload: &ident})
	}
	v := &swarm.Visit{Sequence: 1, URL: "http://127.0.0.1/games", StatusCode: 200, Duration: 5 * time.Millisecond}
	b.ResetTimer()
	for i := range b.N {
		obs.Handle(events.Event{Kind: events.VisitComplete, LemmingID: fmt.Sprintf("bench-%03d", i%StageSize), StatusCode: 200, URL: v.URL, Payload: v})
		if i%50 == 0 {
			obs.frame(0, false)
		}
	}
}
