package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/forensics"
	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/report"
	"github.com/andreimerlescu/lemmings/v2/internal/version"
	"golang.org/x/net/websocket"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/reflection/grpc_reflection_v1alpha"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

var buildBinary = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "lemmings-e2e-")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "lemmings")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("go build: %v\n%s", err, out)
	}
	return bin, nil
})

func e2eBinary(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("end-to-end tests are skipped with -short")
	}
	bin, err := buildBinary()
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

func exitCode(t *testing.T, cmd *exec.Cmd) (int, string) {
	t.Helper()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, out.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), out.String()
	}
	t.Fatalf("exec failed: %v\n%s", err, out.String())
	return -1, ""
}

func e2eSite(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	page := func(title, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "e2e-secret-val", Path: "/", HttpOnly: true})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title></head><body><nav><a href="/">home</a><a href="/a">a</a><a href="/b">b</a></nav><main>%s</main></body></html>`, title, body)
		}
	}
	mux.HandleFunc("/{$}", page("Home", "Welcome home"))
	mux.HandleFunc("/a", page("Page A", "Alpha"))
	mux.HandleFunc("/b", page("Page B", "Bravo"))
	mux.HandleFunc("/boom", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.Header().Set("X-Request-Id", "req-e2e-500")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"title":"Boom Fault","code":"E_E2E_BOOM","error":"Exploded during checkout","request_id":"req-e2e-500"}`)
	})
	mux.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<urlset><url><loc>http://%[1]s/</loc></url><url><loc>http://%[1]s/a</loc></url><url><loc>http://%[1]s/b</loc></url></urlset>`, r.Host)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func writePlan(t *testing.T, y string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "plan.yaml")
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func e2eArgs(t *testing.T, hit, saveTo, until string, extra ...string) []string {
	port := freePort(t)
	return append([]string{
		"-hit", hit + "/", "-terrain", "2", "-pack", "3", "-limit", "6",
		"-until", until, "-ramp", "100ms", "-think-min", "10ms", "-think-max", "30ms",
		"-tty=false", "-capture=false", "-save-to", saveTo, "-dashboard-port", fmt.Sprint(port),
	}, extra...)
}

func readReport(t *testing.T, dir string) (report.Data, string) {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(dir, "lemmings", "*", "*.json"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 JSON report under %s, found %v", dir, matches)
	}
	for _, ext := range []string{".md", ".html"} {
		if _, err := os.Stat(strings.TrimSuffix(matches[0], ".json") + ext); err != nil {
			t.Fatalf("missing %s report: %v", ext, err)
		}
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var d report.Data
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatalf("JSON decode: %v", err)
	}
	return d, matches[0]
}

func TestE2E_VersionAndNoSecretCLIFlag(t *testing.T) {
	bin := e2eBinary(t)
	code, out := exitCode(t, exec.Command(bin, "-version", "-cd", "2"))
	if code != exitOK || strings.TrimSpace(out) != version.String() {
		t.Fatalf("exit %d, output %q, want %q", code, out, version.String())
	}

	_, helpOut := exitCode(t, exec.Command(bin, "-help"))
	if strings.Contains(helpOut, "-smtp-pass ") || strings.Contains(helpOut, "-spw") {
		t.Fatalf("S4 violation: insecure -smtp-pass/-spw flag still present in -help:\n%s", helpOut)
	}
	if !strings.Contains(helpOut, "smtp-pass-file") {
		t.Fatalf("expected -smtp-pass-file in -help:\n%s", helpOut)
	}
	if strings.Contains(helpOut, "-journey") {
		t.Fatalf("legacy -journey flag still present in -help:\n%s", helpOut)
	}
	for _, wantFlag := range []string{"plan", "max-plan-items", "rogue-rate", "min-plan-pass-rate"} {
		if !strings.Contains(helpOut, wantFlag) {
			t.Fatalf("expected %q flag in -help:\n%s", wantFlag, helpOut)
		}
	}
}

func TestE2E_DryRun(t *testing.T) {
	bin := e2eBinary(t)
	site := e2eSite(t)
	code, out := exitCode(t, exec.Command(bin, "-hit", site.URL+"/", "-dry-run", "-capture=false", "-tty=false"))
	if code != exitOK {
		t.Fatalf("dry-run exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "DRY RUN") || !strings.Contains(out, "3 URLs indexed") {
		t.Fatalf("unexpected dry-run output:\n%s", out)
	}
}

func TestE2E_PassingRunWritesEveryFormat(t *testing.T) {
	bin := e2eBinary(t)
	site := e2eSite(t)
	dir := t.TempDir()
	pPath := writePlan(t, `name: tour
plan:
  - name: home
    path: /
    want-status: 200
    want-body:
      - contains: Welcome
    want-selectors:
      - nav
      - main
  - name: a
    path: /a
    want-title: Page A
`)
	trace := filepath.Join(t.TempDir(), "visits.jsonl")

	code, out := exitCode(t, exec.Command(bin, e2eArgs(t, site.URL, dir, "3s",
		"-plan", pPath, "-rogue-rate", "0", "-max-failure-rate", "0", "-p95-budget", "5s",
		"-trace-file", trace, "-unique-report")...))
	if code != exitOK {
		t.Fatalf("exit %d, want 0\n%s", code, out)
	}
	d, _ := readReport(t, dir)
	if d.Verdict != "PASSED" || d.Sessions != 6 || d.TotalVisits != 12 || d.FailedVisits != 0 || d.RescuedPercent != 100 {
		t.Fatalf("verdict=%s sessions=%d visits=%d failed=%d rescued=%.1f", d.Verdict, d.Sessions, d.TotalVisits, d.FailedVisits, d.RescuedPercent)
	}
	if d.Plan == nil || d.Plan.PlanLemmings != 6 || d.Plan.PlanPassed != 6 || d.Plan.RogueLemmings != 0 {
		t.Fatalf("unexpected plan report: %+v", d.Plan)
	}
	if !strings.Contains(out, "All lemmings accounted for.") || !strings.Contains(out, "PASSED") {
		t.Fatalf("missing verdict:\n%s", out)
	}
	lines, err := os.ReadFile(trace)
	if err != nil || bytes.Count(lines, []byte("\n")) != 12 {
		t.Fatalf("trace should have 12 visits: err=%v lines=%d", err, bytes.Count(lines, []byte("\n")))
	}
}

func TestE2E_ReviewModeTriageAndCompare(t *testing.T) {
	bin := e2eBinary(t)
	site := e2eSite(t)

	// 1. Baseline healthy run.
	baseDir := t.TempDir()
	goodP := writePlan(t, `name: good
plan:
  - name: home
    path: /
    want-status: 200
`)
	code, out := exitCode(t, exec.Command(bin, e2eArgs(t, site.URL, baseDir, "2s", "-plan", goodP, "-rogue-rate", "0")...))
	if code != exitOK {
		t.Fatalf("baseline exit %d:\n%s", code, out)
	}
	_, baseJSON := readReport(t, baseDir)

	// 2. Failing run with -review mode: admin signs in, triages artifact as "bug", clicks Finalize.
	badDir := t.TempDir()
	badP := writePlan(t, `name: broken
plan:
  - name: home
    path: /
  - name: boom
    path: /boom
    want-status: 200
`)
	cmd := exec.Command(bin, e2eArgs(t, site.URL, badDir, "2s",
		"-plan", badP, "-rogue-rate", "0", "-max-failure-rate", "0.1", "-review")...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	linkRe := regexp.MustCompile(`dashboard:\s+(http://localhost:\d+)/#token=([0-9a-f]{64})`)
	foundLink := make(chan []string, 1)
	reviewReady := make(chan struct{}, 1)
	var logBuf bytes.Buffer
	var logMu sync.Mutex
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			logMu.Lock()
			logBuf.WriteString(line + "\n")
			logMu.Unlock()
			if m := linkRe.FindStringSubmatch(line); m != nil {
				select {
				case foundLink <- m:
				default:
				}
			}
			if strings.Contains(line, "REVIEW MODE") {
				select {
				case reviewReady <- struct{}{}:
				default:
				}
			}
		}
	}()

	var baseURL, token string
	select {
	case m := <-foundLink:
		baseURL, token = m[1], m[2]
	case <-time.After(15 * time.Second):
		t.Fatalf("dashboard link never printed:\n%s", logBuf.String())
	}
	select {
	case <-reviewReady:
	case <-time.After(15 * time.Second):
		t.Fatalf("review mode never activated:\n%s", logBuf.String())
	}

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	resp, err := client.PostForm(baseURL+"/auth", url.Values{"token": {token}})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	resp, err = client.Get(baseURL + "/api/artifacts")
	if err != nil {
		t.Fatal(err)
	}
	var listResp struct {
		Artifacts []forensics.Summary `json:"artifacts"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&listResp)
	_ = resp.Body.Close()
	if len(listResp.Artifacts) == 0 {
		t.Fatalf("expected captured error artifacts in portal during -review mode")
	}

	// Admin triages the first artifact as "bug".
	artID := listResp.Artifacts[0].ID
	revResp, err := client.Post(baseURL+"/api/artifacts/"+artID+"/review", "application/json",
		strings.NewReader(`{"status":"bug","note":"e2e-verified-hopper-bug"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK {
		t.Fatalf("review status = %d, want 200", revResp.StatusCode)
	}

	// Admin clicks Finalize & Write Report.
	finResp, err := client.Post(baseURL+"/api/finalize", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = finResp.Body.Close()

	err = cmd.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != exitGateFailed {
		logMu.Lock()
		defer logMu.Unlock()
		t.Fatalf("expected exit 2 after finalize, got %v\n%s", err, logBuf.String())
	}

	candData, candJSON := readReport(t, badDir)
	var triaged bool
	for _, a := range candData.Forensics.Artifacts {
		if a.ID == artID && a.ReviewStatus == forensics.ReviewBug && a.ReviewNote == "e2e-verified-hopper-bug" {
			triaged = true
			break
		}
	}
	if !triaged {
		t.Fatalf("admin triage note for %s missing from final report: %+v", artID, candData.Forensics)
	}
	rawJSON, _ := os.ReadFile(candJSON)
	if strings.Contains(string(rawJSON), "e2e-secret-val") {
		t.Fatal("raw session cookie value leaked into final JSON report")
	}

	// 3. `lemmings compare` must detect the regression and exit 2.
	cmpCode, cmpOut := exitCode(t, exec.Command(bin, "compare", "-max-failure-delta", "0.05", "-tty=false", baseJSON, candJSON))
	if cmpCode != exitGateFailed || !strings.Contains(cmpOut, "REGRESSED") {
		t.Fatalf("compare exit=%d want 2:\n%s", cmpCode, cmpOut)
	}
}

func TestE2E_DashboardAndInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Interrupt not supported on Windows")
	}
	bin := e2eBinary(t)
	site := e2eSite(t)
	dir := t.TempDir()
	cmd := exec.Command(bin, e2eArgs(t, site.URL, dir, "60s")...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	linkRe := regexp.MustCompile(`dashboard:\s+(http://localhost:\d+)/#token=([0-9a-f]{64})`)
	found := make(chan []string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			if m := linkRe.FindStringSubmatch(sc.Text()); m != nil {
				select {
				case found <- m:
				default:
				}
			}
		}
	}()

	var baseURL, token string
	select {
	case m := <-found:
		baseURL, token = m[1], m[2]
	case <-time.After(15 * time.Second):
		t.Fatal("dashboard link never printed")
	}

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	resp, err := client.PostForm(baseURL+"/auth", url.Values{"token": {token}})
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(page), `id="scene"`) || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("dashboard HTML or CSP missing (status %d)", resp.StatusCode)
	}

	// Verify SSE delivers a live frame.
	sseResp, err := client.Get(baseURL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	gotFrame := make(chan bool, 1)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "data: ") && strings.Contains(sc.Text(), `"kind":"frame"`) {
				gotFrame <- true
				return
			}
		}
		gotFrame <- false
	}()
	select {
	case ok := <-gotFrame:
		if !ok {
			t.Fatal("SSE closed before frame")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no SSE frame received")
	}
	_ = sseResp.Body.Close()

	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != exitInterrupted {
		t.Fatalf("expected exit %d after SIGINT, got %v", exitInterrupted, err)
	}
	d, _ := readReport(t, dir)
	if d.TotalVisits == 0 {
		t.Fatalf("expected interrupted run to still deliver visits, got %+v", d)
	}
}

func TestE2E_ConcertWaitingRoomAndAssetsTier(t *testing.T) {
	bin := e2eBinary(t)

	var mu sync.Mutex
	ticketSeq := 0
	admittedTickets := make(map[string]bool)

	serveConcertPage := func(w http.ResponseWriter, r *http.Request, title, body string) {
		if c, err := r.Cookie("concert_admit"); err == nil && strings.HasPrefix(c.Value, "pass-") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title><link rel="stylesheet" href="/assets/app.css"></head><body><img src="/assets/logo.svg" alt="logo"><nav><a href="/">Home</a><a href="/about">About</a></nav><main>%s</main></body></html>`, title, body)
			return
		}

		// If the visitor has an admitted room_ticket, mint concert_admit and serve origin page.
		if tc, err := r.Cookie("room_ticket"); err == nil && tc.Value != "" {
			mu.Lock()
			isAdmitted := admittedTickets[tc.Value]
			mu.Unlock()
			if isAdmitted {
				http.SetCookie(w, &http.Cookie{Name: "concert_admit", Value: "pass-" + tc.Value, Path: "/", HttpOnly: true})
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title><link rel="stylesheet" href="/assets/app.css"></head><body><img src="/assets/logo.svg" alt="logo"><nav><a href="/">Home</a><a href="/about">About</a></nav><main>%s</main></body></html>`, title, body)
				return
			}
		}

		// Issue a room_ticket and render Concert waiting.html.
		mu.Lock()
		ticketSeq++
		ticket := fmt.Sprintf("tk-%d", ticketSeq)
		mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "room_ticket", Value: ticket, Path: "/", HttpOnly: true})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Retry-After", "1")
		fmt.Fprint(w, `<!doctype html><html><head><title>Waiting Room</title><script src="/_concert/waiting.js" defer></script></head><body class="queue-page"><h1>Please wait</h1><p>Position: <b id="position">2</b></p></body></html>`)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		serveConcertPage(w, r, "Concert Origin", "Admitted home content")
	})
	mux.HandleFunc("/about", func(w http.ResponseWriter, r *http.Request) {
		serveConcertPage(w, r, "Concert About", "Admitted about content")
	})
	mux.HandleFunc("/queue/status", func(w http.ResponseWriter, r *http.Request) {
		tc, err := r.Cookie("room_ticket")
		if err != nil || tc.Value == "" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"ready":false,"waiting":false,"cookies_required":true}`)
			return
		}
		mu.Lock()
		admittedTickets[tc.Value] = true
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ready":true,"waiting":false,"position":0}`)
	})
	mux.HandleFunc("/assets/app.css", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("concert_admit")
		if err != nil || !strings.HasPrefix(c.Value, "pass-") {
			http.Error(w, "concert pass required", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		fmt.Fprint(w, `body{color:#f7f1ff;background:#1d1727}`)
	})
	mux.HandleFunc("/assets/logo.svg", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("concert_admit")
		if err != nil || !strings.HasPrefix(c.Value, "pass-") {
			http.Error(w, "concert pass required", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><circle cx="8" cy="8" r="7" fill="#ff7edb"/></svg>`)
	})
	mux.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<urlset><url><loc>http://%[1]s/</loc></url><url><loc>http://%[1]s/about</loc></url></urlset>`, r.Host)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// Confirm the mock Concert asset gate rejects unauthenticated requests with 403.
	unauthResp, err := http.Get(srv.URL + "/assets/app.css")
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthenticated /assets/app.css status = %d, want 403", unauthResp.StatusCode)
	}

	dir := t.TempDir()
	args := []string{
		"-hit", srv.URL + "/",
		"-terrain", "2", "-pack", "2", "-limit", "4",
		"-until", "10s", "-ramp", "100ms",
		"-think-min", "10ms", "-think-max", "30ms",
		"-max-pages", "2",
		"-assets", "-assets-per-page", "8",
		"-tty=false", "-capture=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	}
	code, out := exitCode(t, exec.Command(bin, args...))
	if code != exitOK {
		t.Fatalf("Concert E2E exit %d, want 0:\n%s", code, out)
	}

	d, _ := readReport(t, dir)
	if d.Room.Held <= 0 || d.Room.Admitted <= 0 || d.Room.TotalPolls <= 0 {
		t.Fatalf("expected Concert waiting room admission telemetry, got %+v\n%s", d.Room, out)
	}
	if d.Assets.Requests <= 0 || d.Assets.Denied403 != 0 || d.Assets.Failed != 0 {
		t.Fatalf("expected admitted asset fetches with zero 403s, got %+v\n%s", d.Assets, out)
	}
	if d.Concert.AdmitPasses <= 0 || d.Concert.RoomTickets <= 0 {
		t.Fatalf("expected Concert passes and room tickets recorded, got %+v\n%s", d.Concert, out)
	}
	if !strings.Contains(out, "assets:") || !strings.Contains(out, "concert:") {
		t.Errorf("expected CLI final summary to render assets and concert sections:\n%s", out)
	}
}

func TestE2E_NonLoopbackCDPRejectedFailClosed(t *testing.T) {
	bin := e2eBinary(t)
	site := e2eSite(t)

	code, out := exitCode(t, exec.Command(bin,
		"-hit", site.URL+"/",
		"-cdp-url", "http://198.51.100.10:9222",
		"-dry-run",
		"-tty=false",
	))
	if code != exitError {
		t.Fatalf("non-loopback -cdp-url without -allow-remote-cdp exited %d, want %d:\n%s", code, exitError, out)
	}
	if !strings.Contains(out, "-allow-remote-cdp") {
		t.Fatalf("expected fail-closed error mentioning -allow-remote-cdp:\n%s", out)
	}

	// Also verify -assets-per-page 0 is rejected when -assets is enabled.
	code, out = exitCode(t, exec.Command(bin,
		"-hit", site.URL+"/",
		"-assets", "-assets-per-page", "0",
		"-dry-run", "-capture=false", "-tty=false",
	))
	if code != exitError || !strings.Contains(out, "-assets-per-page") {
		t.Fatalf("-assets with -assets-per-page 0 exited %d, want %d:\n%s", code, exitError, out)
	}
}

func TestE2E_YAMLPlanAuthFlowAndRogueSplit(t *testing.T) {
	bin := e2eBinary(t)

	const (
		secretPass    = "super-secret-e2e-password-999"
		secretHeader  = "header-secret-token-888"
		secretCookie  = "cookie-seed-secret-777"
		secretSession = "arcade-alice-sess-555"
	)

	mux := http.NewServeMux()
	render := func(w http.ResponseWriter, title, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title></head><body><nav><a href="/">Home</a><a href="/about">About</a><a href="/login">Login</a><a href="/profile">Profile</a></nav><main>%s</main></body></html>`, title, body)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		render(w, "Neon Arcade", "<h1>Insert coin.</h1>")
	})
	mux.HandleFunc("GET /about", func(w http.ResponseWriter, _ *http.Request) {
		render(w, "About", "<h1>About Neon Arcade</h1>")
	})
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, _ *http.Request) {
		render(w, "Sign in", `<form method="post" action="/login"><input name="username"><input name="password"></form>`)
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		if seed, err := r.Cookie("pre_seed"); err != nil || seed.Value != secretCookie {
			http.Error(w, "missing seed cookie", http.StatusBadRequest)
			return
		}
		if r.Header.Get("X-Client-Secret") != secretHeader {
			http.Error(w, "missing client header", http.StatusForbidden)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if r.FormValue("username") != "alice" || r.FormValue("password") != secretPass {
			http.Error(w, "invalid credentials", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "cookiejar_identity", Value: "user-alice", Path: "/", HttpOnly: true})
		http.SetCookie(w, &http.Cookie{Name: "member_logged_in", Value: "1", Path: "/"})
		w.Header().Set("X-Arcade-Session", secretSession)
		render(w, "Welcome", "<h1>Welcome alice!</h1>")
	})
	mux.HandleFunc("GET /profile", func(w http.ResponseWriter, r *http.Request) {
		c1, err1 := r.Cookie("member_logged_in")
		c2, err2 := r.Cookie("cookiejar_identity")
		if err1 == nil && c1.Value == "1" && err2 == nil && strings.HasPrefix(c2.Value, "user-") {
			user := strings.TrimPrefix(c2.Value, "user-")
			render(w, "Profile", fmt.Sprintf("<h1>Welcome %s!</h1>", user))
			return
		}
		render(w, "Profile", "<p>You must be signed in to perform this action.</p>")
	})
	mux.HandleFunc("GET /logout", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "cookiejar_identity", Value: "", Path: "/", MaxAge: -1})
		http.SetCookie(w, &http.Cookie{Name: "member_logged_in", Value: "", Path: "/", MaxAge: -1})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<urlset><url><loc>http://%[1]s/</loc></url><url><loc>http://%[1]s/about</loc></url><url><loc>http://%[1]s/login</loc></url></urlset>`, r.Host)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	planYAML := fmt.Sprintf(`name: issue1-auth-flow
stop-on-fail: true
plan:
  - name: home
    path: /
    want-status: 200
    want-body:
      - contains: Insert coin
  - name: about
    path: /about
    want-status: 200
  - name: login-page
    path: /login
    method: GET
    want-status: 200
    want-selectors:
      - form
  - name: profile-anon
    path: /profile
    want-status: 200
    want-cookies:
      - name: member_logged_in
        absent: true
    want-body:
      - contains: You must be signed in to perform this action.
  - name: submit-login
    path: /login
    method: POST
    with-cookies:
      - name: pre_seed
        value: %s
    with-headers:
      - key: X-Client-Secret
        value: %s
    with-body:
      - key: username
        value: alice
      - key: password
        value: ${E2E_LOGIN_PASS}
    want-status: 200
    want-headers:
      - key: X-Arcade-Session
        begins-with: arcade-
    want-cookies:
      - name: cookiejar_identity
        begins-with: user-
      - name: member_logged_in
        value: 1
    want-body:
      - contains: Welcome alice!
  - name: home-authed
    path: /
    want-status: 200
    want-cookies:
      - name: cookiejar_identity
      - name: member_logged_in
        value: 1
  - name: profile-authed
    path: /profile
    want-status: 200
    want-body:
      - contains: Welcome alice!
      - not-contains: You must be signed in to perform this action.
  - name: logout
    path: /logout
    want-status: 200
    want-cookies:
      - name: cookiejar_identity
        absent: true
      - name: member_logged_in
        absent: true
  - name: missing-404
    path: /magic-unicorn-pixie-dust
    method: POST
    want-status: 404
`, secretCookie, secretHeader)

	pPath := writePlan(t, planYAML)
	dir := t.TempDir()
	trace := filepath.Join(t.TempDir(), "auth-trace.jsonl")

	cmd := exec.Command(bin,
		"-hit", srv.URL+"/",
		"-terrain", "2", "-pack", "10", "-limit", "20",
		"-until", "1500ms", "-ramp", "50ms",
		"-think-min", "5ms", "-think-max", "15ms",
		"-plan", pPath,
		"-min-plan-pass-rate", "1.0",
		"-trace-file", trace,
		"-tty=false", "-capture=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	)
	cmd.Env = append(os.Environ(), "E2E_LOGIN_PASS="+secretPass)

	code, out := exitCode(t, cmd)
	if code != exitOK {
		t.Fatalf("auth flow exit %d, want 0:\n%s", code, out)
	}

	d, jsonPath := readReport(t, dir)
	if d.Plan == nil {
		t.Fatalf("expected non-nil PlanReport:\n%s", out)
	}
	if d.Plan.PlanLemmings != 19 || d.Plan.PlanPassed != 19 || d.Plan.PlanFailed != 0 || d.Plan.RogueLemmings != 1 {
		t.Fatalf("unexpected cohort split: %+v\n%s", d.Plan, out)
	}
	if len(d.Plan.Personas) != 1 || len(d.Plan.Personas[0].Steps) != 9 {
		t.Fatalf("expected 1 persona with 9 steps, got %+v", d.Plan.Personas)
	}
	for _, st := range d.Plan.Personas[0].Steps {
		if st.Hits != 19 || st.Passed != 19 || st.Failed != 0 {
			t.Errorf("step #%d %q: hits=%d passed=%d failed=%d, want 19/19/0", st.Index, st.Name, st.Hits, st.Passed, st.Failed)
		}
	}

	// Verify per-step table appears in JSON, HTML, and Markdown reports, and no secret leaks.
	base := strings.TrimSuffix(jsonPath, ".json")
	artifacts := map[string]string{
		"cli":   out,
		"json":  mustReadString(t, jsonPath),
		"html":  mustReadString(t, base+".html"),
		"md":    mustReadString(t, base+".md"),
		"trace": mustReadString(t, trace),
	}
	for _, fmtName := range []string{"json", "html", "md"} {
		body := artifacts[fmtName]
		for _, want := range []string{"issue1-auth-flow", "submit-login", "missing-404", "/magic-unicorn-pixie-dust", "POST"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s report missing %q", fmtName, want)
			}
		}
	}
	for label, content := range artifacts {
		for _, secret := range []string{secretPass, secretHeader, secretCookie, "user-alice", secretSession} {
			if strings.Contains(content, secret) {
				t.Errorf("SEC-10 violation: secret %q leaked into %s output", secret, label)
			}
		}
	}
}

func TestE2E_MultiPersonaDirectorySuite(t *testing.T) {
	bin := e2eBinary(t)
	site := e2eSite(t)
	planDir := t.TempDir()

	files := map[string]string{
		"01-browser.yaml": `name: casual-browser
weight: 5
plan:
  - name: home
    path: /
    want-status: 200
  - name: page-a
    path: /a
    want-status: 200
`,
		"02-buyer.yaml": `name: token-buyer
weight: 3
plan:
  - name: home
    path: /
    want-status: 200
  - name: page-b
    path: /b
    want-status: 200
`,
		"03-member.yaml": `name: returning-member
weight: 2
plan:
  - name: page-a
    path: /a
    want-status: 200
  - name: page-b
    path: /b
    want-status: 200
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(planDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	dir := t.TempDir()
	code, out := exitCode(t, exec.Command(bin,
		"-hit", site.URL+"/",
		"-terrain", "2", "-pack", "10", "-limit", "20",
		"-until", "5s", "-ramp", "50ms",
		"-think-min", "5ms", "-think-max", "15ms",
		"-plan", planDir,
		"-rogue-rate", "0",
		"-tty=false", "-capture=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if code != exitOK {
		t.Fatalf("multi-persona dir exit %d, want 0:\n%s", code, out)
	}

	d, _ := readReport(t, dir)
	if d.Plan == nil {
		t.Fatalf("expected non-nil PlanReport:\n%s", out)
	}
	if d.Plan.PlanLemmings != 20 || d.Plan.PlanPassed != 20 || d.Plan.PlanFailed != 0 || d.Plan.RogueLemmings != 0 {
		t.Fatalf("unexpected plan cohort totals: %+v", d.Plan)
	}
	if len(d.Plan.Personas) != 3 {
		t.Fatalf("expected 3 personas, got %d: %+v", len(d.Plan.Personas), d.Plan.Personas)
	}

	wantDist := []struct {
		name     string
		weight   int
		lemmings int64
	}{
		{"casual-browser", 5, 10},
		{"token-buyer", 3, 6},
		{"returning-member", 2, 4},
	}
	for i, w := range wantDist {
		p := d.Plan.Personas[i]
		if p.Name != w.name || p.Weight != w.weight || p.Lemmings != w.lemmings || p.Passed != w.lemmings || p.Failed != 0 {
			t.Errorf("persona[%d] = %+v, want name=%s weight=%d lemmings=%d passed=%d", i, p, w.name, w.weight, w.lemmings, w.lemmings)
		}
		for _, st := range p.Steps {
			if st.Hits != w.lemmings || st.Passed != w.lemmings {
				t.Errorf("persona %s step %s: hits=%d passed=%d, want %d", p.Name, st.Name, st.Hits, st.Passed, w.lemmings)
			}
		}
	}
}

func TestE2E_YAMLPlanValidationAndGates(t *testing.T) {
	bin := e2eBinary(t)
	site := e2eSite(t)

	// 1. -max-plan-items 2 rejects a 3-step plan with exit 1.
	threeStep := writePlan(t, `name: three-step
plan:
  - name: s1
    path: /
  - name: s2
    path: /a
  - name: s3
    path: /b
`)
	code, out := exitCode(t, exec.Command(bin,
		"-hit", site.URL+"/",
		"-plan", threeStep,
		"-max-plan-items", "2",
		"-dry-run", "-capture=false", "-tty=false",
	))
	if code != exitError || !strings.Contains(out, "max-plan-items") {
		t.Fatalf("-max-plan-items 2 exited %d, want %d:\n%s", code, exitError, out)
	}

	// 2. Unknown YAML field fails strictly with exit 1.
	unknownField := writePlan(t, `name: unknown-field
plan:
  - name: s1
    path: /
    bogus-extra-field: true
`)
	code, out = exitCode(t, exec.Command(bin,
		"-hit", site.URL+"/",
		"-plan", unknownField,
		"-dry-run", "-capture=false", "-tty=false",
	))
	if code != exitError {
		t.Fatalf("unknown YAML field exited %d, want %d:\n%s", code, exitError, out)
	}

	// 3. Unset ${ENV_VAR} fails closed with exit 1 naming the variable.
	unsetEnv := writePlan(t, `name: missing-env
plan:
  - name: s1
    path: /
    with-headers:
      - key: X-Token
        value: ${E2E_UNSET_PLAN_SECRET}
`)
	code, out = exitCode(t, exec.Command(bin,
		"-hit", site.URL+"/",
		"-plan", unsetEnv,
		"-dry-run", "-capture=false", "-tty=false",
	))
	if code != exitError || !strings.Contains(out, "E2E_UNSET_PLAN_SECRET") {
		t.Fatalf("unset env var exited %d, want %d mentioning var:\n%s", code, exitError, out)
	}

	// 4. -dry-run prints persona details, HTTP methods, paths, and chill duration.
	dryPlan := writePlan(t, `name: dry-preview
stop-on-fail: true
plan:
  - name: arrive
    path: /
    method: GET
  - name: submit
    path: /a
    method: POST
    chill: 250ms
`)
	code, out = exitCode(t, exec.Command(bin,
		"-hit", site.URL+"/",
		"-plan", dryPlan,
		"-dry-run", "-capture=false", "-tty=false",
	))
	if code != exitOK {
		t.Fatalf("plan -dry-run exited %d, want 0:\n%s", code, out)
	}
	for _, want := range []string{"DRY RUN", "dry-preview", "GET", "POST", "/a", "submit", "chill 250ms", "stop-on-fail=true"} {
		if !strings.Contains(out, want) {
			t.Errorf("plan -dry-run missing %q:\n%s", want, out)
		}
	}

	// 5. -min-plan-pass-rate 0.9 trips CI gate (exit 2) on a failing plan.
	failPlan := writePlan(t, `name: failing-plan
plan:
  - name: home
    path: /
    want-status: 200
  - name: boom
    path: /boom
    want-status: 200
`)
	dir := t.TempDir()
	code, out = exitCode(t, exec.Command(bin, e2eArgs(t, site.URL, dir, "3s",
		"-plan", failPlan,
		"-rogue-rate", "0",
		"-min-plan-pass-rate", "0.9",
	)...))
	if code != exitGateFailed {
		t.Fatalf("-min-plan-pass-rate gate exited %d, want %d:\n%s", code, exitGateFailed, out)
	}
	d, _ := readReport(t, dir)
	if d.Verdict != "FAILED" || !d.GatesFailed() {
		t.Fatalf("expected FAILED verdict with tripped gate, got verdict=%s gates=%+v", d.Verdict, d.Gates)
	}
	var foundPlanGate bool
	for _, g := range d.Gates {
		if g.Name == "plan pass rate" && !g.Passed {
			foundPlanGate = true
			break
		}
	}
	if !foundPlanGate {
		t.Fatalf("expected failed 'plan pass rate' gate in report, got %+v", d.Gates)
	}
}

func mustReadString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func syntheticE2EValue(t *testing.T, prefix string) string {
	t.Helper()
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		t.Fatal(err)
	}
	return prefix + "-" + hex.EncodeToString(buf[:])
}

func writeModeFile(t *testing.T, dir, name, content string, perm os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, perm); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestE2E_V21FlagsAndAuthSecurityGuards(t *testing.T) {
	bin := e2eBinary(t)

	_, helpOut := exitCode(t, exec.Command(bin, "-help"))
	for _, forbidden := range []string{"-auth-bearer ", "-api-key"} {
		if strings.Contains(helpOut, forbidden) {
			t.Fatalf("S4 violation: raw credential flag %q present in -help:\n%s", forbidden, helpOut)
		}
	}
	for _, wantFlag := range []string{
		"protocol", "target-strategy", "conn-mode", "lb-header",
		"auth-bearer-file", "auth-bearer-stdin", "header-file",
		"mcp-transport", "mcp-cmd", "mcp-env", "mcp-tools", "mcp-arg",
		"mcp-allow-writes", "mcp-include-resources",
		"rpc-method", "rpc-params", "ws-message", "ws-expect",
		"sse-max-events", "sse-duration",
		"capacity", "capacity-start", "capacity-max", "capacity-precision",
		"capacity-level", "capacity-cooldown", "capacity-confirm",
	} {
		if !strings.Contains(helpOut, wantFlag) {
			t.Errorf("expected v2.1 flag %q in -help:\n%s", wantFlag, helpOut)
		}
	}

	// Reject combining -auth-bearer-stdin with -smtp-pass-stdin.
	code, out := exitCode(t, exec.Command(bin, "-hit", "http://127.0.0.1:8080/", "-auth-bearer-stdin", "-smtp-pass-stdin", "-dry-run", "-capture=false", "-tty=false"))
	if code != exitError || !strings.Contains(out, "-auth-bearer-stdin") {
		t.Fatalf("dual stdin flags exited %d, want %d:\n%s", code, exitError, out)
	}

	// Reject world-readable 0644 auth bearer file on Unix without leaking content.
	if runtime.GOOS != "windows" {
		val := syntheticE2EValue(t, "e2e-openperm")
		openFile := writeModeFile(t, t.TempDir(), "open-auth.txt", val+"\n", 0o644)
		code, out = exitCode(t, exec.Command(bin, "-hit", "http://127.0.0.1:8080/", "-auth-bearer-file", openFile, "-dry-run", "-capture=false", "-tty=false"))
		if code != exitError {
			t.Fatalf("world-readable -auth-bearer-file exited %d, want %d:\n%s", code, exitError, out)
		}
		if strings.Contains(out, val) {
			t.Fatalf("S5 violation: credential file content leaked in error output:\n%s", out)
		}
	}
}

func TestE2E_AutoMCPStreamableHTTP(t *testing.T) {
	bin := e2eBinary(t)
	authVal := syntheticE2EValue(t, "e2e-mcp-auth")
	bearerFile := writeModeFile(t, t.TempDir(), "bearer.txt", authVal+"\n", 0o600)

	var (
		sawSessionID     atomic.Bool
		sawDestructive   atomic.Bool
		sawSeededProject atomic.Bool
	)
	const sessionID = "mcp-e2e-sess-01"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+authVal {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-Served-By", "mcp-stream-1")
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", sessionID)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "graphicle-e2e", "version": "2.1.0"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "list_projects",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
							"annotations": map[string]any{"readOnlyHint": true},
						},
						{
							"name": "query_graph",
							"inputSchema": map[string]any{
								"type":     "object",
								"required": []string{"project_id", "query"},
								"properties": map[string]any{
									"project_id": map[string]any{"type": "string"},
									"query":      map[string]any{"type": "string"},
								},
							},
							"annotations": map[string]any{"readOnlyHint": true},
						},
						{
							"name":        "delete_project",
							"inputSchema": map[string]any{"type": "object", "required": []string{"project_id"}},
							"annotations": map[string]any{"destructiveHint": true},
						},
					},
				},
			})
		case "tools/call":
			if r.Header.Get("Mcp-Session-Id") == sessionID {
				sawSessionID.Store(true)
			}
			name, _ := req.Params["name"].(string)
			args, _ := req.Params["arguments"].(map[string]any)
			switch name {
			case "delete_project":
				sawDestructive.Store(true)
				http.Error(w, "destructive call forbidden", http.StatusForbidden)
			case "list_projects":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{
							{"type": "text", "text": `{"projects":[{"id":"proj-graphicle-42"}]}`},
						},
					},
				})
			case "query_graph":
				if args["project_id"] == "proj-graphicle-42" {
					sawSeededProject.Store(true)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{{"type": "text", "text": "graph-ok"}},
					},
				})
			default:
				http.Error(w, "unknown tool", http.StatusBadRequest)
			}
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)

	// Verify -dry-run probes MCP discovery and reports kept/skipped tools cleanly.
	dryCode, dryOut := exitCode(t, exec.Command(bin,
		"-hit", srv.URL+"/mcp",
		"-protocol", "mcp",
		"-auth-bearer-file", bearerFile,
		"-dry-run", "-capture=false", "-tty=false",
	))
	if dryCode != exitOK {
		t.Fatalf("mcp -dry-run exit %d:\n%s", dryCode, dryOut)
	}
	for _, want := range []string{"DRY RUN", "graphicle-e2e", "list_projects", "query_graph", "delete_project"} {
		if !strings.Contains(dryOut, want) {
			t.Errorf("mcp -dry-run missing %q:\n%s", want, dryOut)
		}
	}
	if strings.Contains(dryOut, authVal) {
		t.Fatalf("S5 violation: bearer value leaked in dry-run output")
	}

	dir := t.TempDir()
	code, out := exitCode(t, exec.Command(bin,
		"-hit", srv.URL+"/mcp",
		"-protocol", "mcp",
		"-auth-bearer-file", bearerFile,
		"-terrain", "1", "-pack", "2", "-limit", "2",
		"-until", "600ms", "-ramp", "0s",
		"-think-min", "5ms", "-think-max", "10ms",
		"-tty=false", "-capture=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if code != exitOK {
		t.Fatalf("auto-MCP streamable-http exit %d:\n%s", code, out)
	}
	if !sawSessionID.Load() {
		t.Error("expected Mcp-Session-Id header on tools/call")
	}
	if sawDestructive.Load() {
		t.Fatal("read-only safety violated: destructive tool delete_project was called")
	}
	if !sawSeededProject.Load() {
		t.Error("expected Graphicle list_projects auto-seeding to pass project_id=proj-graphicle-42 to query_graph")
	}

	d, jsonPath := readReport(t, dir)
	if d.SchemaVersion != "2.1" {
		t.Errorf("schema_version = %q, want 2.1", d.SchemaVersion)
	}
	if d.TotalVisits == 0 || d.FailedVisits != 0 {
		t.Fatalf("visits=%d failed=%d, want >0 and 0\n%s", d.TotalVisits, d.FailedVisits, out)
	}
	if d.Protocol == nil || d.Protocol.Name != protocol.MCP || d.Protocol.Transport != protocol.MCPStreamableHTTP {
		t.Fatalf("unexpected Protocol report: %+v", d.Protocol)
	}
	if d.Protocol.ServerName != "graphicle-e2e" {
		t.Errorf("ServerName = %q, want graphicle-e2e", d.Protocol.ServerName)
	}
	var skippedDelete bool
	for _, sk := range d.Protocol.SkippedTools {
		if sk.Name == "delete_project" {
			skippedDelete = true
			break
		}
	}
	if !skippedDelete {
		t.Errorf("expected delete_project in SkippedTools, got %+v", d.Protocol.SkippedTools)
	}

	base := strings.TrimSuffix(jsonPath, ".json")
	for label, content := range map[string]string{
		"cli":  out,
		"json": mustReadString(t, jsonPath),
		"html": mustReadString(t, base+".html"),
		"md":   mustReadString(t, base+".md"),
	} {
		if strings.Contains(content, authVal) {
			t.Errorf("S5 violation: auth bearer leaked into %s output", label)
		}
	}
}

func TestE2E_AutoMCPLegacySSE(t *testing.T) {
	bin := e2eBinary(t)

	var (
		mu       sync.Mutex
		nextSeq  int
		sessions = make(map[string]chan []byte)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "no flusher", http.StatusInternalServerError)
				return
			}
			mu.Lock()
			nextSeq++
			sid := fmt.Sprintf("sse-%d", nextSeq)
			ch := make(chan []byte, 32)
			sessions[sid] = ch
			mu.Unlock()
			defer func() {
				mu.Lock()
				delete(sessions, sid)
				mu.Unlock()
			}()

			fmt.Fprintf(w, "event: endpoint\ndata: /mcp/messages?sid=%s\n\n", sid)
			flusher.Flush()

			for {
				select {
				case <-r.Context().Done():
					return
				case payload := <-ch:
					fmt.Fprintf(w, "event: message\ndata: %s\n\n", string(payload))
					flusher.Flush()
				}
			}

		case "/mcp/messages":
			sid := r.URL.Query().Get("sid")
			mu.Lock()
			ch := sessions[sid]
			mu.Unlock()
			if ch == nil {
				http.Error(w, "unknown session", http.StatusNotFound)
				return
			}
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params map[string]any  `json:"params"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			if req.Method == "notifications/initialized" {
				return
			}
			var result any
			switch req.Method {
			case "initialize":
				result = map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "legacy-e2e-mcp", "version": "1.0.0"},
				}
			case "tools/list":
				result = map[string]any{
					"tools": []map[string]any{
						{
							"name":        "status_check",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
							"annotations": map[string]any{"readOnlyHint": true},
						},
					},
				}
			case "tools/call":
				result = map[string]any{
					"content": []map[string]any{{"type": "text", "text": "legacy-ok"}},
				}
			}
			payload, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  result,
			})
			select {
			case ch <- payload:
			case <-r.Context().Done():
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	code, out := exitCode(t, exec.Command(bin,
		"-hit", srv.URL+"/mcp/sse",
		"-protocol", "mcp",
		"-terrain", "1", "-pack", "2", "-limit", "2",
		"-until", "600ms", "-ramp", "0s",
		"-think-min", "5ms", "-think-max", "10ms",
		"-tty=false", "-capture=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if code != exitOK {
		t.Fatalf("auto-MCP legacy-sse exit %d:\n%s", code, out)
	}
	d, _ := readReport(t, dir)
	if d.TotalVisits == 0 || d.FailedVisits != 0 {
		t.Fatalf("legacy-sse visits=%d failed=%d:\n%s", d.TotalVisits, d.FailedVisits, out)
	}
	if d.Protocol == nil || d.Protocol.Name != protocol.MCP || d.Protocol.Transport != protocol.MCPLegacySSE {
		t.Fatalf("unexpected legacy-sse Protocol report: %+v", d.Protocol)
	}
}

func TestE2E_AutoMCPStdio(t *testing.T) {
	bin := e2eBinary(t)

	// Build a minimal hermetic stdio MCP server in t.TempDir().
	helperDir := t.TempDir()
	helperSrc := filepath.Join(helperDir, "main.go")
	helperBin := filepath.Join(helperDir, "mcp-stdio-helper")
	if runtime.GOOS == "windows" {
		helperBin += ".exe"
	}
	src := `package main

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
)

func main() {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.RawMessage ` + "`json:\"id\"`" + `
			Method string          ` + "`json:\"method\"`" + `
		}
		if json.Unmarshal([]byte(line), &req) != nil {
			continue
		}
		if req.Method == "notifications/initialized" {
			continue
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "stdio-e2e-mcp", "version": "2.1.0"},
			}
		case "tools/list":
			result = map[string]any{
				"tools": []map[string]any{
					{
						"name":        "read_status",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
						"annotations": map[string]any{"readOnlyHint": true},
					},
				},
			}
		case "tools/call":
			if os.Getenv("LEMMINGS_E2E_STDIO_ALLOW") != "enabled" || os.Getenv("LEMMINGS_E2E_STDIO_DENY") != "" {
				result = map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": "env isolation failed"}},
				}
			} else {
				result = map[string]any{
					"content": []map[string]any{{"type": "text", "text": "stdio-ok"}},
				}
			}
		}
		_ = enc.Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
	}
}
`
	if err := os.WriteFile(helperSrc, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if buildOut, err := exec.Command("go", "build", "-o", helperBin, helperSrc).CombinedOutput(); err != nil {
		t.Fatalf("build stdio helper: %v\n%s", err, buildOut)
	}

	dir := t.TempDir()
	// Omit -hit to confirm -mcp-cmd auto-resolves stdio://local and protocol=mcp.
	cmd := exec.Command(bin,
		"-mcp-cmd", helperBin,
		"-mcp-env", "LEMMINGS_E2E_STDIO_ALLOW",
		"-terrain", "1", "-pack", "2", "-limit", "2",
		"-until", "600ms", "-ramp", "0s",
		"-think-min", "5ms", "-think-max", "10ms",
		"-tty=false", "-capture=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	)
	cmd.Env = append(os.Environ(),
		"LEMMINGS_E2E_STDIO_ALLOW=enabled",
		"LEMMINGS_E2E_STDIO_DENY=must-not-inherit",
	)
	code, out := exitCode(t, cmd)
	if code != exitOK {
		t.Fatalf("auto-MCP stdio exit %d:\n%s", code, out)
	}

	d, jsonPath := readReport(t, dir)
	if d.TotalVisits == 0 || d.FailedVisits != 0 {
		t.Fatalf("stdio visits=%d failed=%d:\n%s", d.TotalVisits, d.FailedVisits, out)
	}
	if d.Protocol == nil || d.Protocol.Name != protocol.MCP || d.Protocol.Transport != protocol.MCPStdio {
		t.Fatalf("unexpected stdio Protocol report: %+v", d.Protocol)
	}
	if strings.Contains(mustReadString(t, jsonPath), helperBin) {
		t.Errorf("-mcp-cmd value must never appear in shared JSON report")
	}
}

func TestE2E_JSONRPCLoadBalancer(t *testing.T) {
	bin := e2eBinary(t)

	newRPCServer := func(backendName string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Served-By", backendName)
			w.Header().Set("Content-Type", "application/json")
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"backend": backendName, "method": req.Method},
			})
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	srvA := newRPCServer("rpc-backend-a")
	srvB := newRPCServer("rpc-backend-b")

	dir := t.TempDir()
	code, out := exitCode(t, exec.Command(bin,
		"-hit", srvA.URL+"/rpc,"+srvB.URL+"/rpc",
		"-protocol", "jsonrpc",
		"-rpc-method", "arcade.echo",
		"-rpc-params", `{"msg":"hi"}`,
		"-target-strategy", "round-robin",
		"-conn-mode", "fresh",
		"-lb-header", "X-Served-By",
		"-terrain", "1", "-pack", "4", "-limit", "4",
		"-until", "5s", "-max-pages", "10", "-ramp", "0s",
		"-think-min", "2ms", "-think-max", "5ms",
		"-tty=false", "-capture=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if code != exitOK {
		t.Fatalf("jsonrpc LB exit %d:\n%s", code, out)
	}

	d, _ := readReport(t, dir)
	if d.TotalVisits == 0 || d.FailedVisits != 0 {
		t.Fatalf("jsonrpc visits=%d failed=%d:\n%s", d.TotalVisits, d.FailedVisits, out)
	}
	if d.Protocol == nil || d.Protocol.Name != protocol.JSONRPC {
		t.Fatalf("unexpected Protocol report: %+v", d.Protocol)
	}
	if d.LoadBalancer == nil || d.LoadBalancer.BackendsCount < 2 || d.LoadBalancer.BalanceVerdict != "balanced" {
		t.Fatalf("unexpected LoadBalancer report: %+v\n%s", d.LoadBalancer, out)
	}
}

func TestE2E_WebSocketQuickRun(t *testing.T) {
	bin := e2eBinary(t)

	wsSrv := websocket.Server{
		Handler: func(conn *websocket.Conn) {
			for {
				var msg string
				if err := websocket.Message.Receive(conn, &msg); err != nil {
					return
				}
				if err := websocket.Message.Send(conn, "pong:"+msg); err != nil {
					return
				}
			}
		},
	}
	srv := httptest.NewServer(wsSrv)
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	dir := t.TempDir()
	code, out := exitCode(t, exec.Command(bin,
		"-hit", wsURL,
		"-ws-message", "ping",
		"-ws-expect", "pong:ping",
		"-terrain", "1", "-pack", "2", "-limit", "2",
		"-until", "3s", "-max-pages", "5", "-ramp", "0s",
		"-think-min", "5ms", "-think-max", "10ms",
		"-tty=false", "-capture=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if code != exitOK {
		t.Fatalf("ws quick run exit %d:\n%s", code, out)
	}

	d, _ := readReport(t, dir)
	if d.TotalVisits == 0 || d.FailedVisits != 0 {
		t.Fatalf("ws visits=%d failed=%d:\n%s", d.TotalVisits, d.FailedVisits, out)
	}
	if d.Protocol == nil || d.Protocol.Name != protocol.WS || d.Protocol.WSFramesSent <= 0 || d.Protocol.WSFramesRecv <= 0 {
		t.Fatalf("unexpected WS Protocol report: %+v", d.Protocol)
	}
}

func TestE2E_SSEQuickRun(t *testing.T) {
	bin := e2eBinary(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		for i := 1; i <= 3; i++ {
			fmt.Fprintf(w, "id: %d\nevent: score\ndata: {\"tick\":%d}\n\n", i, i)
			flusher.Flush()
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	code, out := exitCode(t, exec.Command(bin,
		"-hit", srv.URL+"/events",
		"-protocol", "sse",
		"-sse-max-events", "3",
		"-terrain", "1", "-pack", "2", "-limit", "2",
		"-until", "600ms", "-ramp", "0s",
		"-think-min", "5ms", "-think-max", "10ms",
		"-tty=false", "-capture=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if code != exitOK {
		t.Fatalf("sse quick run exit %d:\n%s", code, out)
	}

	d, _ := readReport(t, dir)
	if d.TotalVisits == 0 || d.FailedVisits != 0 {
		t.Fatalf("sse visits=%d failed=%d:\n%s", d.TotalVisits, d.FailedVisits, out)
	}
	if d.Protocol == nil || d.Protocol.Name != protocol.SSE || d.Protocol.SSEEvents <= 0 || d.Protocol.TTFEP50 <= 0 {
		t.Fatalf("unexpected SSE Protocol report: %+v", d.Protocol)
	}
}

func TestE2E_CapacityBenchmarkAndCompare(t *testing.T) {
	bin := e2eBinary(t)

	// Simulated 4-slot MCP server: concurrency <= 4 responds fast (~5ms);
	// concurrency > 4 stalls (>180ms) so p95 reliably crosses -p95-budget 120ms.
	var inflight atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "cap-sess-1")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "cap-4slot-mcp", "version": "2.1.0"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "work",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
							"annotations": map[string]any{"readOnlyHint": true},
						},
					},
				},
			})
		case "tools/call":
			cur := inflight.Add(1)
			defer inflight.Add(-1)
			delay := 5 * time.Millisecond
			if cur > 4 {
				delay = 320 * time.Millisecond
			}
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "done"}},
				},
			})
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	code, out := exitCode(t, exec.Command(bin,
		"capacity",
		"-hit", srv.URL+"/mcp",
		"-protocol", "mcp",
		"-capacity-level", "600ms",
		"-capacity-cooldown", "50ms",
		"-capacity-max", "16",
		"-p95-budget", "200ms",
		"-capture=false",
		"-tty=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if code != exitOK {
		t.Fatalf("lemmings capacity exit %d, want 0:\n%s", code, out)
	}

	d, jsonPath := readReport(t, dir)
	if d.Capacity == nil || d.Capacity.RecommendedMax < 1 {
		t.Fatalf("expected capacity.recommended_max >= 1, got %+v\n%s", d.Capacity, out)
	}
	if len(d.Capacity.Levels) < 2 {
		t.Fatalf("expected multiple capacity probe levels, got %+v", d.Capacity.Levels)
	}

	htmlBody := mustReadString(t, strings.TrimSuffix(jsonPath, ".json")+".html")
	if !strings.Contains(htmlBody, "cap-chart") || !strings.Contains(htmlBody, "<svg") {
		t.Errorf("capacity HTML report missing SVG capacity curve")
	}
	if !strings.Contains(htmlBody, "can handle") {
		t.Errorf("capacity HTML report missing verdict text 'can handle'")
	}

	// `lemmings compare -max-capacity-drop 1` must pass on equal reports.
	eqCode, eqOut := exitCode(t, exec.Command(bin, "compare", "-max-capacity-drop", "1", "-tty=false", jsonPath, jsonPath))
	if eqCode != exitOK || strings.Contains(eqOut, "REGRESSED") {
		t.Fatalf("compare equal reports exited %d, want 0:\n%s", eqCode, eqOut)
	}
	if !strings.Contains(eqOut, "capacity:") {
		t.Errorf("compare output missing capacity comparison line:\n%s", eqOut)
	}

	// Build a higher-capacity baseline from the real report and confirm drop > 1 exits 2.
	higher := d
	capCopy := *d.Capacity
	capCopy.RecommendedMax = d.Capacity.RecommendedMax + 3
	capCopy.Best.Concurrency = capCopy.RecommendedMax
	higher.Capacity = &capCopy
	rawHigher, err := json.MarshalIndent(higher, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	higherPath := writeModeFile(t, t.TempDir(), "higher-baseline.json", string(rawHigher), 0o600)

	regCode, regOut := exitCode(t, exec.Command(bin, "compare", "-max-capacity-drop", "1", "-tty=false", higherPath, jsonPath))
	if regCode != exitGateFailed || !strings.Contains(regOut, "REGRESSED") {
		t.Fatalf("compare capacity regression exited %d, want %d:\n%s", regCode, exitGateFailed, regOut)
	}
}

func TestE2E_YAMLPlanExtractVarsAndHeaderFile(t *testing.T) {
	bin := e2eBinary(t)
	hdrVal := syntheticE2EValue(t, "e2e-hdr-val")
	headerFile := writeModeFile(t, t.TempDir(), "headers.txt", "X-E2E-Auth: "+hdrVal+"\n", 0o600)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>API Root</title></head><body>ok</body></html>`)
	})
	mux.HandleFunc("POST /session", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-E2E-Auth") != hdrVal {
			http.Error(w, "missing auth header", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Session-Tag", "tag-e2e-77")
		fmt.Fprint(w, `{"session":{"item_id":"item-99"}}`)
	})
	mux.HandleFunc("GET /items/item-99", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-E2E-Auth") != hdrVal {
			http.Error(w, "missing auth header", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-Tag-Echo") != "tag-e2e-77" {
			http.Error(w, "missing extracted header var", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"ok","item":"item-99"}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	pPath := writePlan(t, `name: extract-chain
stop-on-fail: true
plan:
  - name: create-session
    path: /session
    method: POST
    want-status: 200
    extract:
      - name: sess_tag
        header: X-Session-Tag
      - name: item_id
        json: session.item_id
  - name: fetch-item
    path: /items/{{item_id}}
    method: GET
    with-headers:
      - key: X-Tag-Echo
        value: "{{sess_tag}}"
    want-status: 200
    want-json:
      - path: status
        is: ok
      - path: item
        is: item-99
`)

	dir := t.TempDir()
	code, out := exitCode(t, exec.Command(bin,
		"-hit", srv.URL+"/",
		"-plan", pPath,
		"-header-file", headerFile,
		"-rogue-rate", "0",
		"-min-plan-pass-rate", "1.0",
		"-terrain", "1", "-pack", "3", "-limit", "3",
		"-until", "1500ms", "-ramp", "0s",
		"-think-min", "5ms", "-think-max", "10ms",
		"-tty=false", "-capture=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if code != exitOK {
		t.Fatalf("extract+header-file plan exit %d:\n%s", code, out)
	}

	d, jsonPath := readReport(t, dir)
	if d.Plan == nil || d.Plan.PlanPassed != 3 || d.Plan.PlanFailed != 0 {
		t.Fatalf("unexpected plan results: %+v\n%s", d.Plan, out)
	}
	base := strings.TrimSuffix(jsonPath, ".json")
	for label, content := range map[string]string{
		"cli":  out,
		"json": mustReadString(t, jsonPath),
		"html": mustReadString(t, base+".html"),
		"md":   mustReadString(t, base+".md"),
	} {
		if strings.Contains(content, hdrVal) {
			t.Errorf("S5 violation: header-file value leaked into %s output", label)
		}
	}
}

type e2eDescriptorResolver struct {
	primary *protoregistry.Files
}

func (r e2eDescriptorResolver) FindFileByPath(path string) (protoreflect.FileDescriptor, error) {
	if fd, err := r.primary.FindFileByPath(path); err == nil {
		return fd, nil
	}
	return protoregistry.GlobalFiles.FindFileByPath(path)
}

func (r e2eDescriptorResolver) FindDescriptorByName(name protoreflect.FullName) (protoreflect.Descriptor, error) {
	if d, err := r.primary.FindDescriptorByName(name); err == nil {
		return d, nil
	}
	return protoregistry.GlobalFiles.FindDescriptorByName(name)
}

type e2eGRPCServiceIface interface{}
type e2eGRPCServiceImpl struct{}

func startE2EGRPCReflectionServer(t *testing.T) string {
	t.Helper()

	fdp := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("e2e/catalog.proto"),
		Package: proto.String("e2e"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("ItemReq"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("id"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("id"),
					},
				},
			},
			{
				Name: proto.String("ItemResp"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("id"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("id"),
					},
					{
						Name:     proto.String("status"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("status"),
					},
				},
			},
		},
		Service: []*descriptorpb.ServiceDescriptorProto{
			{
				Name: proto.String("Catalog"),
				Method: []*descriptorpb.MethodDescriptorProto{
					{
						Name:       proto.String("GetItem"),
						InputType:  proto.String(".e2e.ItemReq"),
						OutputType: proto.String(".e2e.ItemResp"),
					},
					{
						Name:       proto.String("DeleteItem"),
						InputType:  proto.String(".e2e.ItemReq"),
						OutputType: proto.String(".e2e.ItemResp"),
					},
				},
			},
		},
	}

	reg, err := protodesc.NewFiles(&descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{fdp}})
	if err != nil {
		t.Fatalf("protodesc.NewFiles: %v", err)
	}
	reqD, err := reg.FindDescriptorByName("e2e.ItemReq")
	if err != nil {
		t.Fatal(err)
	}
	respD, err := reg.FindDescriptorByName("e2e.ItemResp")
	if err != nil {
		t.Fatal(err)
	}
	reqMD := reqD.(protoreflect.MessageDescriptor)
	respMD := respD.(protoreflect.MessageDescriptor)

	handler := func(statusVal string) func(any, context.Context, func(any) error, grpc.UnaryServerInterceptor) (any, error) {
		return func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
			req := dynamicpb.NewMessage(reqMD)
			if err := dec(req); err != nil {
				return nil, err
			}
			_ = grpc.SetHeader(ctx, metadata.Pairs("x-served-by", "grpc-e2e-node-1"))
			resp := dynamicpb.NewMessage(respMD)
			resp.Set(respMD.Fields().ByName("id"), req.Get(reqMD.Fields().ByName("id")))
			resp.Set(respMD.Fields().ByName("status"), protoreflect.ValueOfString(statusVal))
			return resp, nil
		}
	}

	srv := grpc.NewServer()
	hs := health.NewServer()
	hs.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	hs.SetServingStatus("e2e.Catalog", grpc_health_v1.HealthCheckResponse_SERVING)
	grpc_health_v1.RegisterHealthServer(srv, hs)

	srv.RegisterService(&grpc.ServiceDesc{
		ServiceName: "e2e.Catalog",
		HandlerType: (*e2eGRPCServiceIface)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "GetItem", Handler: handler("ok")},
			{MethodName: "DeleteItem", Handler: handler("deleted")},
		},
		Metadata: "e2e/catalog.proto",
	}, &e2eGRPCServiceImpl{})

	reflOpts := reflection.ServerOptions{
		Services:           srv,
		DescriptorResolver: e2eDescriptorResolver{primary: reg},
	}
	grpc_reflection_v1.RegisterServerReflectionServer(srv, reflection.NewServerV1(reflOpts))
	grpc_reflection_v1alpha.RegisterServerReflectionServer(srv, reflection.NewServer(reflOpts))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		_ = srv.Serve(ln)
	})
	t.Cleanup(func() {
		srv.Stop()
		wg.Wait()
	})
	return ln.Addr().String()
}

func TestE2E_GRPCReflection(t *testing.T) {
	bin := e2eBinary(t)
	addr := startE2EGRPCReflectionServer(t)

	// Plaintext grpc:// must fail closed without -grpc-plaintext.
	failCode, failOut := exitCode(t, exec.Command(bin,
		"-hit", "grpc://"+addr,
		"-dry-run", "-tty=false", "-capture=false",
	))
	if failCode != exitError {
		t.Fatalf("grpc:// without -grpc-plaintext exited %d, want %d:\n%s", failCode, exitError, failOut)
	}

	// Dry-run Server Reflection auto-discovery discovers services, keeps read-only, skips DeleteItem.
	dryCode, dryOut := exitCode(t, exec.Command(bin,
		"-hit", "grpc://"+addr,
		"-grpc-plaintext",
		"-dry-run", "-tty=false", "-capture=false",
	))
	if dryCode != exitOK {
		t.Fatalf("grpc dry-run exit %d, want 0:\n%s", dryCode, dryOut)
	}
	for _, want := range []string{
		"grpc (plaintext)",
		"grpc services:",
		"e2e.Catalog",
		"e2e.Catalog/GetItem",
		"grpc skipped:",
		"e2e.Catalog/DeleteItem",
	} {
		if !strings.Contains(dryOut, want) {
			t.Errorf("grpc dry-run missing %q:\n%s", want, dryOut)
		}
	}

	// Live unary call via auto-discovery produces JSON report with protocol == "grpc" and reflected services.
	dirAuto := t.TempDir()
	autoCode, autoOut := exitCode(t, exec.Command(bin,
		"-hit", "grpc://"+addr,
		"-grpc-plaintext",
		"-lb-header", "x-served-by",
		"-vus", "2", "-duration", "700ms",
		"-think-min", "5ms", "-think-max", "10ms",
		"-tty=false", "-capture=false",
		"-save-to", dirAuto,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if autoCode != exitOK {
		t.Fatalf("grpc auto-discovery run exit %d, want 0:\n%s", autoCode, autoOut)
	}
	dAuto, _ := readReport(t, dirAuto)
	if dAuto.TotalVisits == 0 || dAuto.FailedVisits != 0 {
		t.Fatalf("grpc auto visits=%d failed=%d:\n%s", dAuto.TotalVisits, dAuto.FailedVisits, autoOut)
	}
	if dAuto.Protocol == nil || dAuto.Protocol.Name != protocol.GRPC || len(dAuto.Protocol.GRPCServices) == 0 {
		t.Fatalf("unexpected grpc Protocol report: %+v\n%s", dAuto.Protocol, autoOut)
	}
	if dAuto.LoadBalancer == nil || dAuto.LoadBalancer.BackendsCount < 1 {
		t.Fatalf("expected x-served-by LB attribution, got %+v", dAuto.LoadBalancer)
	}

	// Live quick single-method unary call via -grpc-method & -grpc-body.
	dirMethod := t.TempDir()
	methCode, methOut := exitCode(t, exec.Command(bin,
		"-hit", "grpc://"+addr,
		"-protocol", "grpc",
		"-grpc-plaintext",
		"-grpc-method", "e2e.Catalog/GetItem",
		"-grpc-body", `{"id":"e2e-42"}`,
		"-vus", "2", "-duration", "600ms",
		"-think-min", "5ms", "-think-max", "10ms",
		"-tty=false", "-capture=false",
		"-save-to", dirMethod,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if methCode != exitOK {
		t.Fatalf("grpc -grpc-method run exit %d, want 0:\n%s", methCode, methOut)
	}
	dMeth, _ := readReport(t, dirMethod)
	if dMeth.TotalVisits == 0 || dMeth.FailedVisits != 0 {
		t.Fatalf("grpc method visits=%d failed=%d:\n%s", dMeth.TotalVisits, dMeth.FailedVisits, methOut)
	}
	if dMeth.Protocol == nil || dMeth.Protocol.Name != protocol.GRPC {
		t.Fatalf("unexpected grpc method Protocol report: %+v", dMeth.Protocol)
	}
}

type e2ePKI struct {
	caPool        *x509.CertPool
	caPath        string
	serverCert    tls.Certificate
	clientCrtPath string
	clientKeyPath string
	openKeyPath   string
	canary        string
}

func generateE2EPKI(t *testing.T) e2ePKI {
	t.Helper()
	dir := t.TempDir()
	now := time.Now().UTC()
	notBefore := now.Add(-time.Hour)
	notAfter := now.Add(15 * 24 * time.Hour) // < 30 days so ExpiryWarning triggers

	caPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Lemmings E2E CA"},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caPriv.PublicKey, caPriv)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	caPath := writeModeFile(t, dir, "ca.pem", string(caPEM), 0o600)
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		t.Fatal("failed to append CA PEM")
	}

	srvPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "e2e-tls13.local"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost", "e2e-tls13.local"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvPriv.PublicKey, caPriv)
	if err != nil {
		t.Fatal(err)
	}
	srvCrtPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER})
	srvKeyDER, err := x509.MarshalECPrivateKey(srvPriv)
	if err != nil {
		t.Fatal(err)
	}
	srvKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: srvKeyDER})
	srvCert, err := tls.X509KeyPair(srvCrtPEM, srvKeyPEM)
	if err != nil {
		t.Fatal(err)
	}

	cliPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cliTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "e2e-client"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	cliDER, err := x509.CreateCertificate(rand.Reader, cliTmpl, caCert, &cliPriv.PublicKey, caPriv)
	if err != nil {
		t.Fatal(err)
	}
	cliCrtPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cliDER})
	cliKeyDER, err := x509.MarshalECPrivateKey(cliPriv)
	if err != nil {
		t.Fatal(err)
	}
	cliKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: cliKeyDER})
	cliCrtPath := writeModeFile(t, dir, "client.crt", string(cliCrtPEM), 0o600)
	cliKeyPath := writeModeFile(t, dir, "client.key", string(cliKeyPEM), 0o600)
	openKeyPath := writeModeFile(t, dir, "client-open.key", string(cliKeyPEM), 0o644)
	canary := string(bytes.TrimSpace(bytes.Split(cliKeyPEM, []byte("\n"))[1]))

	return e2ePKI{
		caPool:        caPool,
		caPath:        caPath,
		serverCert:    srvCert,
		clientCrtPath: cliCrtPath,
		clientKeyPath: cliKeyPath,
		openKeyPath:   openKeyPath,
		canary:        canary,
	}
}

func TestE2E_TLS13AndMTLS(t *testing.T) {
	bin := e2eBinary(t)
	pki := generateE2EPKI(t)

	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "client cert required", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>mTLS OK</title></head><body><a href="/">Home</a></body></html>`)
	})
	mux.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<urlset><url><loc>https://%s/</loc></url></urlset>`, r.Host)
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

	// Succeeds with strict TLS 1.3 + mTLS (0600 private key) + custom CA.
	dir := t.TempDir()
	code, out := exitCode(t, exec.Command(bin,
		"-hit", srv.URL+"/",
		"-tls-min-version", "1.3",
		"-tls-ca-file", pki.caPath,
		"-tls-cert", pki.clientCrtPath,
		"-tls-key", pki.clientKeyPath,
		"-vus", "2", "-duration", "700ms",
		"-think-min", "10ms", "-think-max", "20ms",
		"-tty=false", "-capture=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if code != exitOK {
		t.Fatalf("TLS 1.3 + mTLS run exit %d, want 0:\n%s", code, out)
	}

	d, jsonPath := readReport(t, dir)
	if d.TotalVisits == 0 || d.FailedVisits != 0 {
		t.Fatalf("TLS 1.3 + mTLS visits=%d failed=%d:\n%s", d.TotalVisits, d.FailedVisits, out)
	}
	if d.TLS == nil || !d.TLS.MutualTLS || d.TLS.Handshakes == 0 || d.TLS.MinVersionConfigured != "TLS 1.3" || !d.TLS.ExpiryWarning {
		t.Fatalf("unexpected TLS telemetry in JSON report: %+v\n%s", d.TLS, out)
	}
	if !strings.Contains(out, "TLS >= 1.3") || !strings.Contains(out, "mTLS") || !strings.Contains(out, "<30d") {
		t.Errorf("CLI output missing TLS compliance / <30d warning:\n%s", out)
	}

	// Verify private key bytes never leak into CLI or report files (S5).
	base := strings.TrimSuffix(jsonPath, ".json")
	for label, content := range map[string]string{
		"cli":  out,
		"json": mustReadString(t, jsonPath),
		"html": mustReadString(t, base+".html"),
		"md":   mustReadString(t, base+".md"),
	} {
		if strings.Contains(content, pki.canary) {
			t.Errorf("S5 violation: client private key material leaked into %s output", label)
		}
	}

	// Must fail closed with exit 1 when client private key has 0644 permissions (Unix).
	if runtime.GOOS != "windows" {
		badCode, badOut := exitCode(t, exec.Command(bin,
			"-hit", srv.URL+"/",
			"-tls-min-version", "1.3",
			"-tls-ca-file", pki.caPath,
			"-tls-cert", pki.clientCrtPath,
			"-tls-key", pki.openKeyPath,
			"-dry-run", "-tty=false", "-capture=false",
		))
		if badCode != exitError {
			t.Fatalf("0644 -tls-key exited %d, want %d:\n%s", badCode, exitError, badOut)
		}
	}

	// Verify -tls-insecure does not exist (S9).
	insecCode, insecOut := exitCode(t, exec.Command(bin, "-hit", srv.URL+"/", "-tls-insecure", "-dry-run"))
	if insecCode != exitError {
		t.Fatalf("-tls-insecure exited %d, want %d:\n%s", insecCode, exitError, insecOut)
	}
}

func TestE2E_RateModeAndVUs(t *testing.T) {
	bin := e2eBinary(t)
	site := e2eSite(t)

	// 1. Open-model arrival rate mode: -rate 40/s -duration 2s
	rateDir := t.TempDir()
	rateCode, rateOut := exitCode(t, exec.Command(bin,
		"-hit", site.URL+"/",
		"-rate", "40/s",
		"-duration", "2s",
		"-rate-max-workers", "16",
		"-tty=false", "-capture=false",
		"-save-to", rateDir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if rateCode != exitOK {
		t.Fatalf("rate mode exit %d, want 0:\n%s", rateCode, rateOut)
	}
	dRate, _ := readReport(t, rateDir)
	if dRate.TotalVisits == 0 || dRate.FailedVisits != 0 {
		t.Fatalf("rate mode visits=%d failed=%d:\n%s", dRate.TotalVisits, dRate.FailedVisits, rateOut)
	}
	if dRate.Rate == nil || dRate.Rate.TargetRPS != 40 || dRate.Rate.Scheduled == 0 || dRate.Rate.Completed == 0 || dRate.Rate.CorrectedP95 <= 0 {
		t.Fatalf("unexpected RateReport in JSON: %+v\n%s", dRate.Rate, rateOut)
	}
	if !strings.Contains(rateOut, "arrival rate:") || !strings.Contains(rateOut, "corrected lat:") {
		t.Errorf("CLI summary missing arrival-rate / corrected-latency sections:\n%s", rateOut)
	}

	// 2. Ergonomic -vus 2 -duration 1s
	vusDir := t.TempDir()
	vusCode, vusOut := exitCode(t, exec.Command(bin,
		"-hit", site.URL+"/",
		"-vus", "2",
		"-duration", "1s",
		"-think-min", "10ms", "-think-max", "20ms",
		"-tty=false", "-capture=false",
		"-save-to", vusDir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if vusCode != exitOK {
		t.Fatalf("-vus run exit %d, want 0:\n%s", vusCode, vusOut)
	}
	dVUs, _ := readReport(t, vusDir)
	if dVUs.TotalVisits == 0 || dVUs.FailedVisits != 0 {
		t.Fatalf("-vus visits=%d failed=%d:\n%s", dVUs.TotalVisits, dVUs.FailedVisits, vusOut)
	}
	if dVUs.Config.Terrain != 1 || dVUs.Config.Pack != 2 || dVUs.Config.Limit != 2 || dVUs.Config.Ramp != 0 || dVUs.Config.Until != time.Second {
		t.Fatalf("unexpected -vus/-duration Config: terrain=%d pack=%d limit=%d ramp=%s until=%s",
			dVUs.Config.Terrain, dVUs.Config.Pack, dVUs.Config.Limit, dVUs.Config.Ramp, dVUs.Config.Until)
	}

	// 3. Conflict rejection via compiled binary.
	badCode, _ := exitCode(t, exec.Command(bin, "-hit", site.URL+"/", "-vus", "2", "-terrain", "2", "-dry-run"))
	if badCode != exitError {
		t.Fatalf("-vus + -terrain exited %d, want %d", badCode, exitError)
	}
}

func TestE2E_ImportSubcommand(t *testing.T) {
	bin := e2eBinary(t)
	site := e2eSite(t)
	synthBearer := syntheticE2EValue(t, "e2e-imp-bearer")
	dir := t.TempDir()

	// 1. cURL via stdin -> clean stdout YAML, stripped auth.
	curlCmd := exec.Command(bin, "import", "curl")
	curlCmd.Stdin = strings.NewReader(fmt.Sprintf("curl -k -H 'Authorization: Bearer %s' %s/a\n", synthBearer, site.URL))
	var curlStdout, curlStderr bytes.Buffer
	curlCmd.Stdout = &curlStdout
	curlCmd.Stderr = &curlStderr
	if err := curlCmd.Run(); err != nil {
		t.Fatalf("lemmings import curl failed: %v\nstderr=%s", err, curlStderr.String())
	}
	if curlStderr.Len() != 0 {
		t.Errorf("expected empty stderr on stdout import, got: %q", curlStderr.String())
	}
	curlYAML := curlStdout.String()
	if !strings.Contains(curlYAML, "path: /a") || strings.Contains(curlYAML, synthBearer) {
		t.Fatalf("invalid or leaky cURL imported YAML:\n%s", curlYAML)
	}

	// 2. HAR file -> -o file, then verify imported YAML loads cleanly in `lemmings -dry-run`!
	harPath := writeModeFile(t, dir, "trace.har", fmt.Sprintf(`{"log":{"version":"1.2","entries":[{"request":{"method":"GET","url":"%s/b","headers":[{"name":"Authorization","value":"Bearer %s"}]},"response":{"status":200}}]}}`, site.URL, synthBearer), 0o600)
	harOutPath := filepath.Join(dir, "har-plan.yaml")
	harCode, harOut := exitCode(t, exec.Command(bin, "import", "har", "-o", harOutPath, harPath))
	if harCode != exitOK {
		t.Fatalf("lemmings import har exit %d:\n%s", harCode, harOut)
	}
	harYAML := mustReadString(t, harOutPath)
	if !strings.Contains(harYAML, "path: /b") || strings.Contains(harYAML, synthBearer) {
		t.Fatalf("invalid or leaky HAR imported YAML:\n%s", harYAML)
	}

	// Round-trip: imported plan loads cleanly in `lemmings -plan ... -dry-run`.
	dryCode, dryOut := exitCode(t, exec.Command(bin, "-hit", site.URL+"/", "-plan", harOutPath, "-dry-run", "-tty=false", "-capture=false"))
	if dryCode != exitOK {
		t.Fatalf("imported HAR plan failed -dry-run (exit %d):\n%s", dryCode, dryOut)
	}

	// 3. OpenAPI via -from/-in/-out flag syntax.
	oaSpec := fmt.Sprintf(`openapi: "3.0.3"
info:
  title: E2E Site
  version: "1.0"
servers:
  - url: %s
paths:
  /a:
    get:
      operationId: getA
      responses:
        "200":
          description: ok
`, site.URL)
	oaInPath := writeModeFile(t, dir, "spec.yaml", oaSpec, 0o600)
	oaOutPath := filepath.Join(dir, "openapi-plan.yaml")
	oaCode, oaOut := exitCode(t, exec.Command(bin, "import", "-from", "openapi", "-in", oaInPath, "-out", oaOutPath))
	if oaCode != exitOK {
		t.Fatalf("lemmings import openapi exit %d:\n%s", oaCode, oaOut)
	}
	oaYAML := mustReadString(t, oaOutPath)
	if !strings.Contains(oaYAML, "path: /a") {
		t.Fatalf("unexpected OpenAPI imported YAML:\n%s", oaYAML)
	}
}

func TestE2E_MultiTerrainCapacity(t *testing.T) {
	bin := e2eBinary(t)
	site := e2eSite(t)
	dir := t.TempDir()

	code, out := exitCode(t, exec.Command(bin,
		"capacity",
		"-hit", site.URL+"/",
		"-terrain", "2",
		"-capacity-start", "1",
		"-capacity-max", "2",
		"-capacity-level", "1s",
		"-capacity-cooldown", "0s",
		"-think-min", "5ms", "-think-max", "10ms",
		"-p95-budget", "1s",
		"-max-failure-rate", "0.05",
		"-capture=false",
		"-tty=false",
		"-save-to", dir,
		"-dashboard-port", fmt.Sprint(freePort(t)),
	))
	if code != exitOK {
		t.Fatalf("multi-terrain capacity exit %d, want 0:\n%s", code, out)
	}

	d, _ := readReport(t, dir)
	if d.Capacity == nil {
		t.Fatalf("expected non-nil Capacity summary:\n%s", out)
	}
	if d.Capacity.Options.Terrains != 2 {
		t.Fatalf("capacity.options.terrains = %d, want 2", d.Capacity.Options.Terrains)
	}
	if d.Capacity.RecommendedMax < 2 || d.Capacity.RecommendedPerTerrain < 1 {
		t.Fatalf("unexpected multi-terrain recommendation: max=%d perTerrain=%d\n%s",
			d.Capacity.RecommendedMax, d.Capacity.RecommendedPerTerrain, out)
	}
	if !strings.Contains(d.Capacity.Verdict, "× 2 terrains") {
		t.Errorf("capacity verdict missing '× 2 terrains': %q", d.Capacity.Verdict)
	}
	for _, lvl := range d.Capacity.Levels {
		if lvl.Terrains != 2 || lvl.Concurrency != lvl.PerTerrain*2 {
			t.Errorf("unexpected level terrain math: %+v", lvl)
		}
	}
	if !strings.Contains(out, "× 2 =") {
		t.Errorf("CLI capacity table missing '× 2 =' multi-terrain formatting:\n%s", out)
	}
}
