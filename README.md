# PROJECT ARCHIVED

 L E M M I N G S has not been discontinued, but I have taken it off from GitHub and away from being Apache 2.0. This is due to a need in the binary itself, in the capacity of what I need it to do, for me to be able to issue licenses, free licenses, to it, but I need to retain the source code for that moving forward. In the age of AI, you could just fork my repo and clone the work that I spent thousands of dollars and decades learning how to do. I have given you a preview of what Concert can do, and it's in a state right now that is fine, but it's your typical Claude project that wasn't even made with Claude Code but rather the web chat interface with me copy/pasting everything in piece by piece as I built it out from the ground up.

Happy New Years Eve 🎉 🙌

[Get Licensed Lemmings for $0.00 Forever Free](https://keyserver.yah.software/products/lemmings) 

Yes, seriously, it's forever free. The technical term is a perpetual license issued as a `.lic` that has anti-abuse rules built into the binary that you can immediately download and begin using.

# L E M M I N G S

**Stateful multi-protocol load simulation (HTTP, gRPC, MCP, JSON-RPC 2.0, WebSockets, SSE), open-model arrival-rate pacing, automated host capacity benchmarking, strict TLS/mTLS compliance, load-balancer diagnostics, live error screenshots, and CI regression gates — in one zero-Node Go binary.**

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Release](https://img.shields.io/badge/version-v2.1.0-ff7edb)](CHANGELOG.md)
[![License](https://img.shields.io/badge/license-Apache--2.0-36f9f6)](LICENSE)

---

## How Lemmings Works

Most load testers blast stateless HTTP requests and hand you a table of status codes. **Lemmings acts like a real crowd of stateful clients** — and hands you the receipts, the exact concurrency ceiling, the TLS posture, and the replica skew from one static binary.

![Lemmings v2.1 End-to-End Architecture Overview: YAML plans, load models, and 0600 TLS/auth configs flow into a stateful 6-protocol swarm engine with load-balancer diagnostics and non-blocking Chrome CDP forensics, outputting a live Admin Portal, self-contained reports, CI gates, and 36 Prometheus metrics](docs/images/lemmings-overview.svg)

- **6 Native Protocols:** HTTP/HTTPS, **gRPC** (`dynamicpb` + Server Reflection v1/v1alpha, zero `protoc`), **MCP (`2025-06-18`)** (Streamable HTTP, Legacy HTTP+SSE, `stdio`), **JSON-RPC 2.0**, **WebSockets**, and **SSE**.
- **Strict TLS 1.2/1.3 & mTLS:** Modern AEAD/PFS-only ciphers, `-tls-min-version 1.3`, mutual TLS, mode-`0600` secret files, `<30d` cert-expiry alerts, and **zero `-tls-insecure` bypass flag**.
- **YAML Plans v2.1 & Importer:** Up to 100 weighted personas, CSV/TSV/JSONL `feeders:`, **46** `{{gen}}` functions, `extract:` → `{{var}}`, `if:`, `retry:`, `poll-until:`, `multipart:`, and one-shot `lemmings import -from curl|har|openapi` with credential scrubbing.
- **Reports & CI Gates:** Self-contained Synthwave HTML (inline SVG curves + screenshots), GitHub Markdown, `schema_version: "2.1"` JSON, `lemmings compare`, and **36** Prometheus metrics (`-observe`).

---

## Automated Host Capacity Benchmarking

Stop guessing concurrency limits. `lemmings capacity` runs **exponential doubling → binary-search narrowing → confirmation re-run** with throughput peak knee detection and multi-terrain scaling (`-terrain T`), delivering an exact verdict and `lemmings compare -max-capacity-drop` CI gating.

![Automated Host Capacity Benchmarking: three-phase search (exponential doubling, binary-search narrowing, and confirmation re-run) plotted over an illustrative RPS and p95 latency curve against an SLO budget](docs/images/capacity-search-flow.svg)

```bash
chmod 600 ~/.config/lemmings/api.token

# Zero-config MCP auto-discovery + Graphicle list_projects seeding + capacity search
lemmings capacity \
  -hit https://mcp.graphicle.dev/mcp -protocol mcp \
  -auth-bearer-file ~/.config/lemmings/api.token \
  -capacity-start 1 -capacity-max 64 -capacity-level 20s \
  -p95-budget 2s -max-failure-rate 0.01 \
  -capture=false -unique-report -save-to ./reports

# Multi-terrain capacity search (per_terrain × 4 terrains = total concurrent lemmings)
lemmings capacity \
  -hit https://api.example.test/v1/search -terrain 4 \
  -capacity-start 1 -capacity-max 64 -capacity-level 15s \
  -p95-budget 250ms -max-failure-rate 0.01 \
  -capture=false -save-to ./reports
```

> Need synchronized multi-region fleets across cloud VPCs using your exact same Lemmings YAML plans? Graduate cleanly to **[Sovereign](https://github.com/andreimerlescu/sovereign)**.

---

## Traffic Models & Load-Balancer Diagnostics

Pick **closed-loop virtual users** (`-vus`/`-duration`) for stateful user journeys or **open-model arrival rates** (`-rate`/`-rate-ramp`) for coordinated-omission-free tail latency — and pair either with `-conn-mode` + `-lb-header` to measure **Jain's Fairness Index** and **Max Skew %** across upstream replicas.

![Closed-Loop Virtual Users vs Open-Model Arrival Rate with Coordinated-Omission-Free Dual Latency, plus Load-Balancer Diagnostics measuring replica skew and Jain's Fairness Index](docs/images/traffic-models.svg)

---

## Live Error Forensics & Admin Triage Portal

When a lemming hits a `500`, soft error, or failed assertion, Lemmings reserves a slot in O(1) without blocking load generation and dispatches an ephemeral incognito pure-Go Chrome CDP worker (plus optional `-scouts N`) to capture 4-part forensics streamed live into the **Admin Triage Portal** (`-review` hold mode).

![Non-Blocking 4-Part Error Forensics Pipeline: O(1) TryReserve dedup and capping dispatches pure-Go Chrome CDP workers and Browser Scouts to capture session state, JS console errors, incognito screenshots, and secret-scrubbed bodies](docs/images/error-forensics-pipeline.svg)

| Admin Portal — Dark Mode (Synthwave '84) | Admin Portal — Light Mode |
| :---: | :---: |
| ![Lemmings Admin Portal — Dark](docs/images/dashboard-dark.jpg) | ![Lemmings Admin Portal — Light](docs/images/dashboard-light.jpg) |

| Self-Contained HTML Report with Embedded Screenshots & Triage Notes |
| :---: |
| ![Lemmings HTML Report](docs/images/report.jpg) |

---

## 60-Second Quickstart

Try Lemmings locally against the bundled **Neon Arcade** demo target (HTTP pages, flaky `503`s, `200 OK` soft errors, JSON `500` API, JS crash page, waiting room, `/mcp`, `/mcp/sse`, `/rpc`, `/ws`, `/events`, and gRPC `arcade.v1.ArcadeService` + Server Reflection):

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

Open the `http://localhost:4000/#token=...` link printed in your terminal to watch lemmings, live capacity curves, TLS compliance, arrival-rate dual latency, backend distribution bars, protocol operations, and incoming error screenshots in real time.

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
igo -i 1.27.3 && igo -a 1.27.3
go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest
```

Static `CGO_ENABLED=0` binaries for macOS, Linux, and Windows (`amd64`/`arm64`) with `SHA256SUMS` and a CycloneDX 1.5 SBOM (`sbom.cdx.json`) are published on GitHub Releases. An offline Synthwave '84 project site and interactive CLI Command Builder also live in [`www/`](www/index.html).

---

## Common Workflows

### Native gRPC with Server Reflection & Strict mTLS
```bash
chmod 600 ~/.config/lemmings/client.key ~/.config/lemmings/api.token
lemmings \
  -hit grpcs://grpc.example.test:443 -protocol grpc \
  -plan examples/plans/grpc-arcade.yaml \
  -tls-cert ~/.config/lemmings/client.crt \
  -tls-key ~/.config/lemmings/client.key \
  -tls-ca-file ~/.config/lemmings/internal-ca.pem \
  -tls-min-version 1.3 \
  -auth-bearer-file ~/.config/lemmings/api.token \
  -lb-header x-served-by \
  -vus 16 -duration 30s -capture=false -save-to ./reports
```

### Open-Model Arrival Rate (`-rate` / `-rate-ramp`) & Plan Import
```bash
# Linear arrival-rate ramp from 50 req/s to 300 req/s with dual latency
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
  -max-failure-delta 0.01 -max-p95-delta 100ms \
  -max-rescued-drop 2.0 -max-capacity-drop 2 \
  reports/baseline.json reports/candidate.json
```

---

## Documentation

Full end-user guides live in [`docs/`](docs/), alongside a root-level agent skill for automated plan authoring:

- **[Getting Started](docs/getting-started.md)** — installation, 60-second Neon Arcade walkthrough, mental model, and exit codes.
- **[Automated Host Capacity Benchmarking](docs/capacity-benchmarking.md)** — doubling → binary-search → confirmation re-run, SLO tuning, Graphicle MCP recipe, SVG Capacity Curve, and `-max-capacity-drop` CI gating.
- **[Arrival-Rate Pacing, `-vus`/`-duration`, Multi-Terrain Capacity & Sovereign Scale](docs/arrival-rate-and-capacity.md)** — closed-loop vs. open-model `-rate`/`-rate-ramp`, dual latency, `-vus`/`-duration`, multi-terrain capacity, and Sovereign scaling.
- **[Native gRPC Testing & Server Reflection](docs/grpc-testing.md)** — Server Reflection v1/v1alpha, `grpcs://` vs. `-grpc-plaintext`, read-only auto-discovery, YAML `grpc-*`/`want-grpc-code`, and `x-served-by` LB metadata.
- **[Multi-Protocol Guide: MCP, JSON-RPC, WebSockets & SSE](docs/protocols-mcp-rpc-ws-sse.md)** — MCP transports, safe read-only auto-discovery, Graphicle `list_projects` seeding, JSON-RPC 2.0, WebSockets, SSE, and `0600` auth files.
- **[Plan Authoring, Feeders, 46 Generators & Plan Importer](docs/plan-authoring-and-import.md)** — CSV/TSV/JSONL `feeders:` (4 modes), all **46** built-in `{{gen}}` functions, `setup:`/`teardown:`, `if:`, `retry:`, `poll-until:`, `multipart:`, and `lemmings import`.
- **[Plans, Personas, Navigation & Page Checks](docs/plans.md)** — full YAML `-plan` v2.1 specification (`extract:`/`{{var}}`, `want-json`, `mcp-*`/`rpc-*`/`ws-*`/`sse-*`), 10 user-type blueprints, static asset tier (`-assets`), and waiting rooms.
- **[Load-Balancer Diagnostics & Multi-Target Testing](docs/load-balancer-testing.md)** — `-conn-mode fresh|http1|reuse`, `-lb-header`, multi-target `-hit`, `-target-strategy`, Jain's Fairness Index, Max Skew %, and verdicts.
- **[TLS & mTLS Compliance Guide](docs/tls-mtls-compliance.md)** — AEAD/PFS TLS 1.2 & TLS 1.3 policy, zero `-tls-insecure` guarantee, mTLS (`-tls-cert`, `0600` `-tls-key`, `-tls-ca-file`), and cert-expiry/cipher telemetry.
- **[Error Forensics & Screenshots](docs/error-forensics-and-screenshots.md)** — all 4 error artifacts, pure-Go CDP engine, non-GET/non-HTTP safety, real-browser Scouts, redaction, and hybrid report packaging.
- **[Admin Portal & Triage Guide](docs/dashboard-guide.md)** — live Capacity/TLS/Rate/LB/Protocol panels, Error Forensics Gallery, 4-panel inspector modal, triage tags, `-review` hold mode, and API reference.
- **[Reports, Delivery & CI Gates](docs/reports-and-ci-gates.md)** — HTML/Markdown/JSON (`schema_version: "2.1"`) formats, atomic local/S3/SMTP delivery, `lemmings compare`, and CI templates.
- **[CLI Reference](docs/cli-reference.md)** — every flag, alias, default, validation range, subcommand, and environment variable.
- **[Prometheus Observability](docs/prometheus-observability.md)** — all **36** metrics, cardinality protection, and PromQL queries.
- **[Architecture](docs/architecture.md)** — DDD bounded contexts (`cmd/lemmings` + **15** `internal/*` packages), package DAG, exact bounds, and backpressure pipeline.
- **[Security Posture & Audit Report](docs/security.md)** — threat model, `S4` auth & private key files, TLS/mTLS, MCP/stdio/SSE/gRPC/`{{var}}` controls, and `SEC-01`–`SEC-10` audit remediations.
- **[AI Agent Skill (`SKILL.md`)](SKILL.md)** & **[AI Agent Index (`llms.txt`)](llms.txt)** — runbook and machine-readable sitemap for coding agents.

### Comparisons & Migration Guides

Evaluating Lemmings or migrating from another load tester? See the **[Master 8-Tool Comparison Hub](docs/comparisons/README.md)** or jump straight to a side-by-side breakdown:

- [Lemmings vs Apache Benchmark (`ab`)](docs/comparisons/lemmings-vs-ab.md) · [Bombardier](docs/comparisons/lemmings-vs-bombardier.md) · [NBomber](docs/comparisons/lemmings-vs-nbomber.md) · [Grafana k6](docs/comparisons/lemmings-vs-k6.md) · [Gatling](docs/comparisons/lemmings-vs-gatling.md) · [Locust](docs/comparisons/lemmings-vs-locust.md) · [Apache JMeter](docs/comparisons/lemmings-vs-jmeter.md)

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
