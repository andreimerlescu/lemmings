# L E M M I N G S

**Stateful multi-protocol load simulation (HTTP, gRPC, MCP, JSON-RPC 2.0, WebSockets, SSE), open-model arrival-rate pacing, automated host capacity benchmarking, strict TLS/mTLS compliance, load-balancer diagnostics, live error screenshots, and CI regression gates — in one zero-Node Go binary.**

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Release](https://img.shields.io/badge/version-v2.1.0-ff7edb)](CHANGELOG.md)
[![License](https://img.shields.io/badge/license-Apache--2.0-36f9f6)](LICENSE)

---

## Why Lemmings?

Most load testers blast stateless HTTP requests and hand you a table of response codes. When something breaks under real traffic — or when you need to know how many concurrent agents your gRPC service, MCP server, WebSocket hub, JSON-RPC API, or load-balanced cluster can actually sustain — you are left stitching together ad-hoc scripts and guessing what broke.

**Lemmings acts like a real crowd of stateful clients — and hands you the receipts, the capacity curve, the TLS posture, and the backend skew:**

- **Native 6-Protocol Engine (v2.1).** Load-test **HTTP/HTTPS**, **gRPC** (native `dynamicpb` + Server Reflection v1/v1alpha with zero `protoc`, `grpcs://` strict TLS default vs. explicit `-grpc-plaintext`), **MCP (`2025-06-18`)** across Streamable HTTP, Legacy HTTP+SSE, and `stdio` (safe read-only auto-discovery & Graphicle `list_projects` seeding), **JSON-RPC 2.0** (HTTP & WebSocket), **WebSockets (`ws://`/`wss://`)**, and **Server-Sent Events (`text/event-stream`)** from one binary with secret-safe `0600` auth files (`-auth-bearer-file`, `-header-file`).
- **Strict TLS 1.2/1.3 & mTLS Compliance (Zero `-tls-insecure`).** Enforces modern AEAD/PFS-only TLS 1.2 cipher suites or strict `-tls-min-version 1.3` across every protocol, supports mutual TLS (`-tls-cert`, mode-`0600` `-tls-key`, `-tls-ca-file`, `-tls-server-name`), never offers a certificate-verification bypass flag, and tracks ciphers, ALPNs, mTLS status, and `< 30d` certificate expiry warnings in reports, the Admin Portal, and Prometheus.
- **Open-Model Arrival Rate (`-rate`, `-rate-ramp`) & Ergonomic `-vus`/`-duration`.** Choose closed-loop virtual users (`-vus`/`-duration` or `-terrain`/`-pack`/`-limit`) or drift-free open-model arrival-rate pacing (`-rate 200/s`, `-rate-ramp 50/s:500/s`, `-rate-max-workers`) with bounded worker pools, shedding metrics, and side-by-side raw service vs. coordinated-omission-corrected latency.
- **Automated Host Capacity Benchmarking (`lemmings capacity`).** Stop guessing concurrency limits: Lemmings runs **exponential doubling → binary-search narrowing → confirmation re-run** with throughput peak knee detection and multi-terrain scaling (`-terrain T` → `per_terrain × T = total`), delivering an exact verdict (`"Your host can handle N concurrent lemmings..."`), an inline SVG Capacity Curve, and `lemmings compare -max-capacity-drop` CI gating. Need multi-region distributed fleets? Pair Lemmings with **[Sovereign](https://github.com/andreimerlescu/sovereign)**.
- **Load-Balancer Diagnostics & Multi-Target Pools.** Pass comma-separated `-hit` pools (`-target-strategy round-robin|random|sticky-lemming`), toggle `-conn-mode reuse|http1|fresh` to test L4 vs. L7 routing, track upstream nodes via `-lb-header` (including gRPC `x-served-by` metadata), and get **Jain's Fairness Index**, **Max Skew %**, per-backend latency/reuse breakdowns, and automated `balanced`/`skewed`/`pinned`/`single` verdicts.
- **Advanced YAML Plans, 46 Built-In Generators & `lemmings import`.** Strict `KnownFields(true)` plans & multi-persona suites (up to 100 weighted personas) featuring CSV/TSV/JSONL **`feeders:`** (4 modes), **46 built-in `{{gen}}` functions**, **`setup:`/`teardown:`** hooks, **`if:`** expressions, bounded **`retry:`** & **`poll-until:`**, **`multipart:`** uploads (confined files or synthetic `bytes:`), runtime `extract:` → `{{var}}` chaining, `want-json:`, and one-shot **`lemmings import -from curl|har|openapi`** with automatic credential scrubbing.
- **Automatic 4-Part Error Forensics & Real-Browser Scouts (`-scouts N`).** On HTTP failures, captures (1) session state, cookie jar health & lemming `#number`, (2) JS console errors & exceptions, (3) isolated incognito pure-Go Chrome CDP screenshots, and (4) parsed & secret-scrubbed error bodies — streamed live into the **Admin Triage Portal** (`-review` hold mode) alongside live Capacity, TLS Compliance, Arrival Rate, LB, and Protocol Operations panels.
- **Reports Built for Humans & CI.** Generates self-contained Synthwave '84 HTML (inline SVG Capacity Curve + screenshots), GitHub-ready Markdown, `schema_version: "2.1"` JSON, `lemmings compare` regression diffs, and **36** isolated Prometheus metrics (`-observe`).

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

Try Lemmings locally right now against the bundled **Neon Arcade** demo target (HTTP pages, flaky `503`s, `200 OK` soft errors, JSON `500` API, JS crash page, waiting room, `/api/seed`, `/api/jobs`, `/api/upload`, `/api/cleanup`, PLUS `/mcp`, `/mcp/sse`, `/rpc`, `/ws`, `/events`, gRPC `arcade.v1.ArcadeService` + Server Reflection via `-grpc-addr`, `-mcp-slots`, and `-lb-skew`):

```bash
# Terminal 1 — launch the loopback-only Neon Arcade demo target (HTTP + gRPC)
make demo-grpc       # or `make demo` for HTTP/MCP/RPC/WS/SSE only

# Terminal 2 — run any bundled workflow:
make run-forensics   # HTTP forensics swarm + browser Scout + -review hold
make run-plan        # Authenticated HTTP YAML plan with CI gates
make run-rate        # Open-model arrival-rate test (50/s) with dual latency
make run-grpc        # Native gRPC + Server Reflection + x-served-by LB plan
make run-mcp         # Auto-discovered safe read-only MCP benchmark (/mcp)
make run-capacity    # Automated host capacity search against /mcp
make run-rpc         # JSON-RPC 2.0 + load-balancer diagnostics (/rpc)
make run-ws          # Stateful WebSocket frame-exchange plan (/ws)
```

Open the one-click `http://localhost:4000/#token=...` link printed in your terminal to watch lemmings, live capacity curves, TLS compliance, arrival-rate dual latency, backend distribution bars, protocol operations, and incoming error screenshots in real time.

### Install Globally

**Homebrew (macOS & Linux):**
```bash
brew tap andreimerlescu/tap && brew install lemmings
# Or build locally from the bundled formula:
brew install --build-from-source ./packaging/homebrew/lemmings.rb
```

**Go Install (Go 1.27+):**
```bash
go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest
lemmings -version
```

**From Source Without `sudo` (via [`igo`](https://github.com/andreimerlescu/igo)):**
```bash
# Install Go 1.27.3 into $HOME with zero sudo using igo v1.1.0, then install Lemmings:
igo -i 1.27.3 && igo -a 1.27.3
go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest
```

Static `CGO_ENABLED=0` binaries for macOS, Linux, and Windows (`amd64`/`arm64`) with `SHA256SUMS` and a CycloneDX 1.5 SBOM (`sbom.cdx.json`) are published on GitHub Releases. An offline Synthwave '84 project site and interactive CLI Command Builder also live in [`www/`](www/index.html).

---

## Common Workflows

### Automated Host Capacity Benchmarking (Multi-Terrain & MCP / HTTP / gRPC)
Discover the exact sustainable concurrency ceiling before p95 latency or errors breach your SLO — using mode-`0600` bearer auth files (zero secrets in `argv` or YAML):

```bash
chmod 600 ~/.config/lemmings/api.token

# Zero-config MCP auto-discovery + Graphicle list_projects seeding + capacity search
lemmings capacity \
  -hit https://mcp.graphicle.dev/mcp \
  -protocol mcp \
  -auth-bearer-file ~/.config/lemmings/api.token \
  -capacity-start 1 -capacity-max 64 -capacity-level 20s \
  -p95-budget 2s -max-failure-rate 0.01 \
  -capture=false -unique-report -save-to ./reports

# Multi-terrain capacity search (searches per-terrain concurrency across 4 terrains)
lemmings capacity \
  -hit https://api.example.test/v1/search \
  -terrain 4 -capacity-start 1 -capacity-max 64 -capacity-level 15s \
  -p95-budget 250ms -max-failure-rate 0.01 \
  -capture=false -save-to ./reports
```

### Native gRPC with Server Reflection & Strict mTLS
```bash
# Strict TLS 1.3 + mTLS gRPC plan (grpcs:// requires zero -grpc-plaintext)
chmod 600 ~/.config/lemmings/client.key ~/.config/lemmings/api.token
lemmings \
  -hit grpcs://grpc.example.test:443 \
  -protocol grpc \
  -plan examples/plans/grpc-arcade.yaml \
  -tls-cert ~/.config/lemmings/client.crt \
  -tls-key ~/.config/lemmings/client.key \
  -tls-ca-file ~/.config/lemmings/internal-ca.pem \
  -tls-min-version 1.3 \
  -auth-bearer-file ~/.config/lemmings/api.token \
  -lb-header x-served-by \
  -vus 16 -duration 30s -capture=false -save-to ./reports
```

### Open-Model Arrival Rate (`-rate` / `-rate-ramp`) & Plan Import (`lemmings import`)
```bash
# Linear arrival-rate ramp from 50 req/s to 300 req/s with coordinated-omission-free dual latency
lemmings \
  -hit https://api.example.test/v1/items \
  -rate-ramp 50/s:300/s -duration 60s -rate-max-workers 512 \
  -p95-budget 200ms -max-failure-rate 0.005 \
  -observe -capture=false -save-to ./reports

# Convert cURL, HAR 1.2, or OpenAPI 3.0/3.1 into a validated, credential-free YAML plan
lemmings import -from openapi -in ./openapi.yaml -out ./plans/api-readonly.yaml
lemmings import -from curl -in ./requests.sh -out ./plans/smoke.yaml
lemmings import -from har -in ./session.har -out ./plans/recorded.yaml
```

### Load-Balancer Diagnostics, WebSockets, SSE & `stdio` MCP
```bash
# Detect HTTP/2 pinning or replica skew with -conn-mode fresh + -lb-header
lemmings -hit http://127.0.0.1:8080/rpc -plan examples/plans/rpc-loadbalancer.yaml \
  -conn-mode fresh -lb-header X-Served-By -vus 16 -duration 20s -capture=false -save-to ./reports

# WebSocket frame exchange & SSE telemetry streams
lemmings -hit ws://127.0.0.1:8080/ws -plan examples/plans/websocket-arcade.yaml -vus 12 -duration 20s
lemmings -hit http://127.0.0.1:8080/events -plan examples/plans/sse-telemetry.yaml -vus 10 -duration 20s

# Local stdio MCP server (shell-free argv + scrubbed env forwarding only PATH + MY_MODE)
MY_MODE=readonly lemmings -protocol mcp -mcp-transport stdio \
  -mcp-cmd "./bin/my-mcp-server --stdio" -mcp-env MY_MODE -vus 4 -duration 15s
```

### Pre-Flight Validation (`-dry-run`) & CI Regression Gate (`lemmings compare`)
```bash
# Pre-flight validation (YAML schema, feeders, ${ENV_VAR}, origin pool or MCP/gRPC discovery)
lemmings -hit https://staging.example.test/ -plan examples/plans/feeders-generators-workflow.yaml -dry-run

# CI diff gate across latency, failure rate, rescued %, AND confirmed capacity
lemmings compare \
  -max-failure-delta 0.01 \
  -max-p95-delta 100ms \
  -max-rescued-drop 2.0 \
  -max-capacity-drop 2 \
  reports/baseline.json reports/candidate.json
```

### Multi-Region Distributed Scale with Sovereign
Lemmings keeps single-host capacity benchmarking and forensics zero-setup in one binary. When your test needs synchronized multi-region fleets across VPCs and cloud geographies using your exact same Lemmings YAML plans, graduate cleanly to **[Sovereign](https://github.com/andreimerlescu/sovereign)**.

---

## What's Inside v2.1.0

| Capability | Highlights |
| --- | --- |
| **Native 6-Protocol Engine** | **HTTP/HTTPS**, **gRPC** (`dynamicpb` + Server Reflection v1/v1alpha, unary & bounded server-streaming, `grpcs://` strict TLS vs. `-grpc-plaintext`, safe read-only discovery), **MCP (`2025-06-18`)** (Streamable HTTP, Legacy HTTP+SSE, `stdio`), **JSON-RPC 2.0** (HTTP & WS), **WebSockets**, and **SSE** (TTFE, `Last-Event-ID`). |
| **Strict TLS 1.2/1.3 & mTLS** | Modern AEAD/PFS-only TLS 1.2 cipher suites + optional `-tls-min-version 1.3`, mTLS (`-tls-cert`, mode-`0600` `-tls-key`, `-tls-ca-file`, `-tls-server-name`), **zero `-tls-insecure` flag**, and live cert-expiry (`<30d` warning) & cipher telemetry across reports, Portal, and Prometheus. |
| **Open-Model Arrival Rate & Capacity** | Drift-free `-rate` / `-rate-ramp` (Citardauq linear ramp) with bounded `-rate-max-workers`, shedding counter, and side-by-side raw vs. coordinated-omission-corrected latency; ergonomic `-vus`/`-duration` aliases; multi-terrain `lemmings capacity -terrain T` (`PerTerrain × Terrains = Total`); horizontal multi-region scaling with [Sovereign](https://github.com/andreimerlescu/sovereign). |
| **YAML Plans v2.1, Feeders & Importer** | Strict `KnownFields(true)` plans (up to 100 weighted personas), CSV/TSV/JSONL `feeders:` (4 modes, `os.OpenInRoot` confined), **46 built-in `{{gen}}` functions**, `setup:`/`teardown:`, `if:` expressions, `retry:`, `poll-until:`, `multipart:` (text/file/synthetic `bytes:`), `extract:` → `{{var}}`, `want-json:`, `grpc-*`/`want-grpc-code`, and `lemmings import -from curl|har|openapi` with automatic credential scrubbing. |
| **Load-Balancer Diagnostics** | Multi-target comma-separated `-hit` pools (`-target-strategy round-robin\|random\|sticky-lemming`), `-conn-mode reuse\|http1\|fresh`, `-lb-header` tracking (HTTP headers, WS `101` headers, gRPC response metadata + `PeerAddr` fallback), Jain's Fairness Index, Max Skew %, and `balanced`/`skewed`/`pinned`/`single` verdicts. |
| **Pure-Go CDP Forensics & Admin Portal** | Auto-detects Chrome/Chromium or connects to `-cdp-url`; isolated incognito context per capture; 4-part error artifacts + browser Scouts (`-scouts N`); loopback-only Admin Portal (`127.0.0.1`) with hash-based CSP, HMAC cookies, CSRF protection, live Capacity/TLS/Arrival Rate/LB/Protocol panels, Error Forensics Gallery, and `-review` hold mode. |
| **Hardened Security & Observability** | Secret-safe `0600` loaders (`-auth-bearer-file`, `-auth-bearer-stdin`, `-header-file`, `-smtp-pass-file`, `-tls-key`), `SafeDialContext` SSRF/IMDS guard across all 6 protocols, `schema_version: "2.1"` reports, **36** isolated Prometheus metrics (`-observe`), **23** fuzz targets, Homebrew formula, offline `www/` site, `make vulncheck`, `make sbom`, and `make checksums`. |

---

## Documentation

Full end-user guides live in [`docs/`](docs/), alongside a root-level agent skill for automated plan authoring:

- **[TLS & mTLS Compliance Guide](docs/tls-mtls-compliance.md)** — AEAD/PFS TLS 1.2 & TLS 1.3 policy, zero `-tls-insecure` guarantee, mTLS (`-tls-cert`, `0600` `-tls-key`, `-tls-ca-file`), and cert-expiry/cipher telemetry.
- **[Native gRPC Testing & Server Reflection](docs/grpc-testing.md)** — Server Reflection v1/v1alpha, `grpcs://` vs. `-grpc-plaintext`, read-only auto-discovery, YAML `grpc-*`/`want-grpc-code`, `x-served-by` LB metadata, and Neon Arcade `-grpc-addr` walkthrough.
- **[Plan Authoring, Feeders, 46 Generators & Plan Importer](docs/plan-authoring-and-import.md)** — CSV/TSV/JSONL `feeders:` (4 modes), all **46** built-in `{{gen}}` functions, `setup:`/`teardown:`, `if:`, `retry:`, `poll-until:`, `multipart:`, and `lemmings import` with credential scrubbing.
- **[Arrival-Rate Pacing, `-vus`/`-duration`, Multi-Terrain Capacity & Sovereign Scale](docs/arrival-rate-and-capacity.md)** — closed-loop vs. open-model `-rate`/`-rate-ramp`, coordinated-omission-free dual latency, `-vus`/`-duration`, multi-terrain `lemmings capacity -terrain T`, and horizontal multi-region scaling with Sovereign.
- **[Automated Host Capacity Benchmarking](docs/capacity-benchmarking.md)** — doubling → binary-search → confirmation re-run, SLO tuning, Graphicle MCP recipe, SVG Capacity Curve, and `-max-capacity-drop` CI gating.
- **[Multi-Protocol Guide: MCP, JSON-RPC, WebSockets & SSE](docs/protocols-mcp-rpc-ws-sse.md)** — MCP transports, safe read-only auto-discovery, Graphicle `list_projects` seeding, JSON-RPC 2.0, WebSockets, SSE, and `0600` auth files.
- **[Load-Balancer Diagnostics & Multi-Target Testing](docs/load-balancer-testing.md)** — `-conn-mode fresh|http1|reuse`, `-lb-header`, multi-target `-hit`, `-target-strategy`, Jain's Fairness Index, Max Skew %, and verdicts.
- **[Plans, Personas, Navigation & Page Checks](docs/plans.md)** — full YAML `-plan` v2.1 specification (`extract:`/`{{var}}`, `want-json`, `mcp-*`/`rpc-*`/`ws-*`/`sse-*`), 10 user-type blueprints, static asset tier (`-assets`), and Concert waiting rooms.
- **[AI Agent Skill (`SKILL.md`)](SKILL.md)** — actionable runbook enabling any coding agent to pick modes, import specs, and author SEC-10-safe multi-protocol YAML plans and capacity benchmarks.
- **[Getting Started](docs/getting-started.md)** — installation, 60-second Neon Arcade walkthrough, mental model, and exit codes.
- **[Error Forensics & Screenshots](docs/error-forensics-and-screenshots.md)** — all 4 error artifacts, pure-Go CDP engine, non-GET/non-HTTP safety, real-browser Scouts, redaction, and hybrid report packaging.
- **[Admin Portal & Triage Guide](docs/dashboard-guide.md)** — live Capacity/TLS/Rate/LB/Protocol panels, Error Forensics Gallery, 4-panel inspector modal, triage tags, `-review` hold mode, and API reference.
- **[Reports, Delivery & CI Gates](docs/reports-and-ci-gates.md)** — HTML/Markdown/JSON (`schema_version: "2.1"`) formats, Capacity/TLS/Rate/Protocol/LB report sections, atomic local/S3/SMTP delivery, `lemmings compare`, and CI templates.
- **[CLI Reference](docs/cli-reference.md)** — every flag, alias, default, validation range, subcommand, and environment variable.
- **[Prometheus Observability](docs/prometheus-observability.md)** — all **36** metrics, cardinality protection, and PromQL queries.
- **[Architecture](docs/architecture.md)** — DDD bounded contexts (`cmd/lemmings` + **15** `internal/*` packages), package DAG, exact bounds, and backpressure pipeline.
- **[Security Posture & Audit Report](docs/security.md)** — threat model, `S4` auth & private key files, TLS/mTLS, MCP/stdio/SSE/gRPC/`{{var}}` controls, and `SEC-01`–`SEC-10` audit remediations.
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
make test              # race-enabled unit, integration, CDP, and E2E tests
make test-fuzz         # fuzz all 23 security, plan, feeder, expression & importer targets
make www-check         # Node syntax validation for www/app.js and dashboard JS
make homebrew-formula  # render packaging/homebrew/lemmings.rb from VERSION (+ bin/SHA256SUMS if present)
make build-check       # go vet + gofmt check + go build ./...
make vulncheck         # run govulncheck ./... across module dependencies
make build-local sbom checksums  # build bin/lemmings, bin/sbom.cdx.json, bin/SHA256SUMS
```

See [CHANGELOG.md](CHANGELOG.md) for the full v2.1.0 release notes.
