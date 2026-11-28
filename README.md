# L E M M I N G S

**Stateful multi-protocol load simulation (HTTP, MCP, JSON-RPC 2.0, WebSockets, SSE), automated host capacity benchmarking, load-balancer diagnostics, live error screenshots, and CI regression gates — in one zero-Node Go binary.**

[![Go Version](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Release](https://img.shields.io/badge/version-v2.1.0-ff7edb)](CHANGELOG.md)
[![License](https://img.shields.io/badge/license-Apache--2.0-36f9f6)](LICENSE)

---

## Why Lemmings?

Most load testers blast stateless HTTP requests and hand you a table of response codes. When something breaks under real traffic — or when you need to know how many concurrent agents your MCP server, WebSocket hub, JSON-RPC API, or load-balanced cluster can actually sustain — you are left stitching together ad-hoc scripts and guessing what broke.

**Lemmings acts like a real crowd of stateful clients — and hands you the receipts, the capacity curve, and the backend skew:**

- **Native Multi-Protocol Engine (v2.1).** Load-test **HTTP/HTTPS**, **MCP (`2025-06-18`)** across Streamable HTTP, Legacy HTTP+SSE, and `stdio` (with safe read-only auto-discovery & Graphicle `list_projects` seeding), **JSON-RPC 2.0** (HTTP & WebSocket), **WebSockets (`ws://`/`wss://`)**, and **Server-Sent Events (`text/event-stream`)** from one binary with zero-Node secret-safe auth (`-auth-bearer-file`, `-header-file`, mode `0600`).
- **Automated Host Capacity Benchmarking (`lemmings capacity`).** Stop guessing concurrency limits: Lemmings runs **exponential doubling → binary-search narrowing → confirmation re-run** with throughput peak knee detection and delivers an exact verdict (`"Your host can handle N concurrent lemmings..."`), an inline SVG Capacity Curve, and `lemmings compare -max-capacity-drop` CI gating.
- **Load-Balancer Diagnostics & Multi-Target Pools.** Pass comma-separated `-hit` pools (`-target-strategy round-robin|random|sticky-lemming`), toggle `-conn-mode reuse|http1|fresh` to test L4 vs. L7 routing, track upstream nodes via `-lb-header`, and get **Jain's Fairness Index**, **Max Skew %**, per-backend latency/reuse breakdowns, and automated `balanced`/`skewed`/`pinned`/`single` verdicts.
- **Stateful Visitors & Strict Multi-Persona YAML Plans.** Every lemming has a sequential number (`#1..N`), RFC 6265 bounded cookie jar (`InspectingJar`), per-lemming `VarStore` (`extract:` `header`/`json`/`regex` → `{{var}}` chaining), `want-json:` path assertions, optional same-origin static asset loading (`-assets`), and native **Concert** waiting-room support. Script up to **100 weighted personas** across HTTP & non-HTTP protocols while an automatic **5% rogue cohort** (`-rogue-rate`) wanders HTTP origins for unscripted regressions.
- **Automatic 4-Part Error Forensics & Real-Browser Scouts (`-scouts N`).** On HTTP failures, captures (1) session state, cookie jar health & lemming `#number`, (2) JS console errors & exceptions, (3) isolated incognito pure-Go Chrome CDP screenshots, and (4) parsed & secret-scrubbed error bodies — streamed live into the **Admin Triage Portal** (`-review` hold mode) alongside live Capacity, LB, and Protocol Operations panels.
- **Reports Built for Humans & CI.** Generates self-contained Synthwave '84 HTML (inline SVG Capacity Curve + screenshots), GitHub-ready Markdown, `schema_version: "2.1"` JSON, `lemmings compare` regression diffs, and **32** isolated Prometheus metrics (`-observe`).

---

## Watch the Swarm & Triage Errors Live

| Admin Portal — Dark Mode (Synthwave '84) | Admin Portal — Light Mode |
| :---: | :---: |
| ![Lemmings Admin Portal — Dark](docs/images/dashboard-dark.jpg) | ![Lemmings Admin Portal — Light](docs/images/dashboard-light.jpg) |

| Self-Contained HTML Report with Embedded Screenshots & Triage Notes |
| :---: |
| ![Lemmings HTML Report](docs/images/report.jpg) |

---

## 60-Second Quickstart

Try Lemmings locally right now against the bundled **Neon Arcade** demo target (HTTP pages, flaky `503`s, `200 OK` soft errors, JSON `500` API, JS crash page, waiting room, PLUS `/mcp`, `/mcp/sse`, `/rpc`, `/ws`, `/events`, `-mcp-slots`, and `-lb-skew`):

```bash
# Terminal 1 — launch the loopback-only Neon Arcade demo target
make demo

# Terminal 2 — run any bundled workflow:
make run-forensics   # HTTP forensics swarm + browser Scout + -review hold
make run-plan        # Authenticated HTTP YAML plan with CI gates
make run-mcp         # Auto-discovered safe read-only MCP benchmark (/mcp)
make run-capacity    # Automated host capacity search against /mcp
make run-rpc         # JSON-RPC 2.0 + load-balancer diagnostics (/rpc)
make run-ws          # Stateful WebSocket frame-exchange plan (/ws)
```

Open the one-click `http://localhost:4000/#token=...` link printed in your terminal to watch lemmings, live capacity curves, backend distribution bars, protocol operations, and incoming error screenshots in real time.

### Install Globally

```bash
go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest
lemmings -version
```

---

## Common Workflows

### Automated Host Capacity Benchmarking (MCP / HTTP / RPC / WS)
Discover the exact sustainable concurrency ceiling before p95 latency or errors breach your SLO — using mode-`0600` bearer auth files (zero secrets in `argv` or YAML):

```bash
chmod 600 ~/.config/lemmings/graphicle.token

# Zero-config MCP auto-discovery + Graphicle list_projects seeding + capacity search
lemmings capacity \
  -hit https://mcp.graphicle.dev/mcp \
  -protocol mcp \
  -auth-bearer-file ~/.config/lemmings/graphicle.token \
  -capacity-start 1 -capacity-max 64 -capacity-level 20s \
  -p95-budget 2s -max-failure-rate 0.01 \
  -capture=false -unique-report -save-to ./reports

# Or run with the explicit Graphicle YAML workflow plan
lemmings capacity \
  -hit https://mcp.graphicle.dev/mcp \
  -plan examples/plans/graphicle-mcp.yaml \
  -auth-bearer-file ~/.config/lemmings/graphicle.token \
  -capacity-start 1 -capacity-max 64 -capacity-level 20s \
  -p95-budget 2s -max-failure-rate 0.01 -min-plan-pass-rate 0.99 \
  -capture=false -save-to ./reports
```

### Load-Balancer Diagnostics & Multi-Target Pools
Detect HTTP/2 connection pinning, skewed replicas, or poison pods with `-conn-mode fresh`, `-lb-header`, and multi-target `-hit` pools:

```bash
lemmings \
  -hit http://127.0.0.1:8080/rpc \
  -plan examples/plans/rpc-loadbalancer.yaml \
  -conn-mode fresh \
  -lb-header X-Served-By \
  -terrain 2 -pack 8 -until 20s -ramp 2s \
  -capture=false -save-to ./reports
```

### WebSockets, SSE & `stdio` MCP Servers
```bash
# WebSocket frame exchange plan
lemmings -hit ws://127.0.0.1:8080/ws -plan examples/plans/websocket-arcade.yaml -terrain 2 -pack 6 -until 20s

# SSE telemetry stream (tracks TTFE + Last-Event-ID resumption)
lemmings -hit http://127.0.0.1:8080/events -plan examples/plans/sse-telemetry.yaml -terrain 2 -pack 5 -until 20s

# Local stdio MCP server (shell-free argv + scrubbed env forwarding only PATH + MY_MODE)
MY_MODE=readonly lemmings -protocol mcp -mcp-transport stdio \
  -mcp-cmd "./bin/my-mcp-server --stdio" -mcp-env MY_MODE -terrain 1 -pack 4 -until 15s
```

### Pre-Flight Validation (`-dry-run`) & CI Regression Gate (`lemmings compare`)
```bash
# Pre-flight validation (YAML schema, ${ENV_VAR}, origin pool or MCP read-only discovery)
lemmings -hit https://staging.example.com/ -plan examples/plans/neon-arcade-personas.yaml -dry-run

# CI diff gate across latency, failure rate, rescued %, AND confirmed capacity
lemmings compare \
  -max-failure-delta 0.01 \
  -max-p95-delta 100ms \
  -max-rescued-drop 2.0 \
  -max-capacity-drop 2 \
  reports/baseline.json reports/candidate.json
```

### Remote Chromium Sidecar & Concert Waiting Rooms
```bash
# Loopback Chromium sidecar (non-loopback fails closed unless -allow-remote-cdp)
lemmings -hit https://staging.example.com/ -cdp-url http://127.0.0.1:9222 -scouts 2

# Concert waiting room + same-origin static asset tier (-assets)
lemmings -hit http://127.0.0.1:8081/ -terrain 4 -pack 5 -limit 15 -until 30s -ramp 3s \
  -assets -assets-per-page 8 -observe -save-to ./reports
```

---

## What's Inside v2.1.0

| Capability | Highlights |
| --- | --- |
| **Multi-Protocol Engine** | Native **HTTP/HTTPS**, **MCP (`2025-06-18`)** over Streamable HTTP, Legacy HTTP+SSE (same-origin endpoint guard), and `stdio` (shell-free `SplitCommand` + scrubbed env + bounded stderr ring) with safe read-only auto-discovery & Graphicle `list_projects` seeding; **JSON-RPC 2.0** (HTTP & WS); **WebSockets** (`101` upgrade sniffing); **SSE** (W3C framing, TTFE, `Last-Event-ID`). |
| **Automated Capacity Benchmarking** | `lemmings capacity ...` & `-capacity` (`-cap`): exponential doubling → binary-search narrowing → confirmation re-run + peak throughput knee detection; `"Your host can handle N concurrent lemmings..."` verdict; inline SVG Capacity Curve; live Admin Portal chart; CI gating via `lemmings compare -max-capacity-drop`. |
| **Load-Balancer Diagnostics** | Multi-target comma-separated `-hit` pools (`-target-strategy round-robin\|random\|sticky-lemming`), `-conn-mode reuse\|http1\|fresh`, `-lb-header` tracking (plus automatic common LB headers & TCP `PeerAddr` fallback), Jain's Fairness Index, Max Skew %, and `balanced`/`skewed`/`pinned`/`single` verdicts. |
| **YAML Plans v2.1 & `VarStore`** | Strict `KnownFields(true)` plans & multi-persona suites (up to 100 personas), `protocol:`, runtime `extract:` (`header`/`json`/`regex`) → single-pass `{{var}}` interpolation with runtime same-origin enforcement, `want-json:` dotted path assertions, `mcp-*`/`rpc-*`/`ws-*`/`sse-*` steps, fail-closed `${ENV_VAR}` expansion, and `-min-plan-pass-rate` CI gate. |
| **Pure-Go CDP Forensics & Admin Portal** | Auto-detects Chrome/Chromium or connects to `-cdp-url`; ephemeral incognito context per capture; 4-part error artifacts + browser Scouts (`-scouts N`); loopback-only Admin Portal (`127.0.0.1`) with hash-based CSP, HMAC cookies, CSRF protection, live Capacity/LB/Protocol panels, Error Forensics Gallery, and `-review` hold mode. |
| **Hardened Security & Observability** | Secret-safe `0600` auth loaders (`-auth-bearer-file`, `-auth-bearer-stdin`, `-header-file`, `-smtp-pass-file`), `SafeDialContext` SSRF/IMDS guard + TLS 1.2+ across all protocols, `schema_version: "2.1"` reports, isolated Prometheus `/metrics` with **32 metrics** and strict cardinality caps (`999` URLs / `256` ops / `128` backends), `make vulncheck`, `make sbom`, and `make checksums`. |

---

## Documentation

Full end-user guides live in [`docs/`](docs/), alongside a root-level agent skill for automated plan authoring:

- **[Automated Host Capacity Benchmarking](docs/capacity-benchmarking.md)** — doubling → binary-search → confirmation re-run, SLO tuning, Graphicle MCP recipe, SVG Capacity Curve, and `-max-capacity-drop` CI gating.
- **[Multi-Protocol Guide: MCP, JSON-RPC, WebSockets & SSE](docs/protocols-mcp-rpc-ws-sse.md)** — MCP transports, safe read-only auto-discovery, Graphicle `list_projects` seeding, JSON-RPC 2.0, WebSockets, SSE, and `0600` auth files.
- **[Load-Balancer Diagnostics & Multi-Target Testing](docs/load-balancer-testing.md)** — `-conn-mode fresh|http1|reuse`, `-lb-header`, multi-target `-hit`, `-target-strategy`, Jain's Fairness Index, Max Skew %, and verdicts.
- **[Plans, Personas, Navigation & Page Checks](docs/plans.md)** — full YAML `-plan` v2.1 specification (`extract:`/`{{var}}`, `want-json`, `mcp-*`/`rpc-*`/`ws-*`/`sse-*`), 10 user-type blueprints, static asset tier (`-assets`), and Concert waiting rooms.
- **[AI Agent Skill (`SKILL.md`)](SKILL.md)** — actionable runbook enabling any coding agent to author SEC-10-safe multi-protocol & multi-persona YAML plans and capacity benchmarks.
- **[Getting Started](docs/getting-started.md)** — installation, 60-second Neon Arcade walkthrough, mental model, and exit codes.
- **[Error Forensics & Screenshots](docs/error-forensics-and-screenshots.md)** — all 4 error artifacts, pure-Go CDP engine, non-GET/non-HTTP safety, real-browser Scouts, redaction, and hybrid report packaging.
- **[Admin Portal & Triage Guide](docs/dashboard-guide.md)** — live Capacity/LB/Protocol panels, Error Forensics Gallery, 4-panel inspector modal, triage tags, `-review` hold mode, and API reference.
- **[Reports, Delivery & CI Gates](docs/reports-and-ci-gates.md)** — HTML/Markdown/JSON (`schema_version: "2.1"`) formats, Capacity/Protocol/LB report sections, atomic local/S3/SMTP delivery, `lemmings compare`, and CI templates.
- **[CLI Reference](docs/cli-reference.md)** — every flag, alias, default, validation range, subcommand, and environment variable.
- **[Prometheus Observability](docs/prometheus-observability.md)** — all **32** metrics, cardinality protection, and PromQL queries.
- **[Architecture](docs/architecture.md)** — DDD bounded contexts (`cmd/lemmings` + **14** `internal/*` packages), package DAG, exact bounds, and backpressure pipeline.
- **[Security Posture & Audit Report](docs/security.md)** — threat model, `S4` auth files, MCP/stdio/SSE/`{{var}}` controls, and `SEC-01`–`SEC-10` audit remediations.
- **[AI Agent Index (`llms.txt`)](llms.txt)** — machine-readable summary and sitemap of Lemmings capabilities and guides for LLMs and coding agents.

### Comparisons & Migration Guides

Evaluating Lemmings or migrating from another load tester? See the **[Master 8-Tool Comparison Hub](docs/comparisons/README.md)** or jump straight to a side-by-side breakdown:

- [Lemmings vs Apache Benchmark (`ab`)](docs/comparisons/lemmings-vs-ab.md)
- [Lemmings vs Bombardier](docs/comparisons/lemmings-vs-bombardier.md)
- [Lemmings vs NBomber](docs/comparisons/lemmings-vs-nbomber.md)
- [Lemmings vs Grafana k6](docs/comparisons/lemmings-vs-k6.md)
- [Lemmings vs Gatling](docs/comparisons/lemmings-vs-gatling.md)
- [Lemmings vs Locust](docs/comparisons/lemmings-vs-locust.md)
- [Lemmings vs Apache JMeter](docs/comparisons/lemmings-vs-jmeter.md)

---

## Development

```bash
make test         # race-enabled unit, integration, CDP, and E2E tests
make test-fuzz    # fuzz all 17 security & parser targets (incl. FuzzLookupJSONPath, FuzzParseSSEFrame, FuzzSynthesizeMCPArgs, FuzzSplitCommand)
make build-check  # go vet + gofmt check + go build ./...
make vulncheck    # run govulncheck ./... across module dependencies
make build-local sbom checksums  # build bin/lemmings, bin/sbom.cdx.json, bin/SHA256SUMS
```

See [CHANGELOG.md](CHANGELOG.md) for the full v2.1.0 release notes.
