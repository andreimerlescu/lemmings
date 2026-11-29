---
title: "Lemmings v2.1.0: 6-Protocol Load Testing, Automated Capacity Binary Search, CO Dual Latency & Visual Chrome Forensics in One Apache-2.0 Go Binary"
published: false
description: "Why I built Lemmings v2.1.0—a single 25 MB Apache-2.0 Go binary covering HTTP, zero-protoc gRPC Reflection, MCP, JSON-RPC 2.0, WebSockets & SSE with 3-phase capacity discovery, coordinated-omission dual latency, Jain's Fairness LB skew, and non-blocking pure-Go Chrome CDP error screenshots."
tags: go, loadtesting, performance, devops
cover_image: https://raw.githubusercontent.com/andreimerlescu/lemmings/main/docs/images/comparison-matrix.png
canonical_url: https://github.com/andreimerlescu/lemmings
---

Most load testers treat load testing as a single math problem: *fire N requests, print a table of response codes and percentiles, exit.*

When something actually breaks at minute three of a staging run, you are immediately on your own:
- **How many concurrent users can this host *actually* sustain under my p95 SLO?** *(Time to guess VUs across 8 manual runs.)*
- **Is my tail latency real, or did closed-loop coordinated omission hide a 4-second queue stall?**
- **Did HTTP/2 keep-alive quietly pin 90% of traffic to 1 Kubernetes pod while 3 replicas sat idle?**
- **When 313 requests came back HTTP `503`—or returned `200 OK` with a broken React bundle—what did the user actually see on screen?**

I built **[Lemmings](https://github.com/andreimerlescu/lemmings)** to answer all of those questions from **one static Apache-2.0 Go binary (`24–27 MB`, zero Node.js, zero JVM, zero Python)**.

*(Quick clarification if you saw v1.0 months ago: v1.0 was GET-only HTTP browsing. **Lemmings `v2.1.0`**—just released—is a full multi-protocol, stateful, arrival-rate, capacity-benchmarking, and visual-forensics engine.)*

![Lemmings v2.1.0 Architecture Overview](https://raw.githubusercontent.com/andreimerlescu/lemmings/main/docs/images/lemmings-overview.jpg)

---

## 1. Stop Guessing Concurrency Ceilings: Automated 3-Phase `lemmings capacity`

Every performance engineer has done the tedious manual loop: run 20 VUs (passes), run 50 VUs (passes), run 100 VUs (fails), run 75 VUs (passes), run 88 VUs (fails)... and then repeat it next sprint.

`lemmings capacity` automates the entire search in a single command using **three deterministic phases**:

1. **Phase 1 — Exponential Doubling:** Doubles concurrency from `-capacity-start` up to `-capacity-max` until an SLO (`-p95-budget`, `-max-failure-rate`, or `-min-plan-pass-rate`) trips.
2. **Phase 2 — Binary-Search Narrowing:** Narrows cleanly between the last passing level and first failing level down to `-capacity-precision`.
3. **Phase 3 — Confirmation Re-Run:** Re-runs the discovered ceiling to confirm stability, detects the peak throughput knee, plots an **inline SVG Capacity Curve**, and gates future PRs with `lemmings compare -max-capacity-drop <N>` (`exit 2`).

![Automated 3-Phase Host Capacity Discovery](https://raw.githubusercontent.com/andreimerlescu/lemmings/main/docs/images/capacity-search-flow.jpg)

It also supports multi-terrain scaling (`-terrain T`, reporting `PerTerrain × Terrains = Total`) and works across HTTP, gRPC, MCP, JSON-RPC 2.0, WebSockets, and SSE:

```bash
chmod 600 ~/.config/lemmings/api.token

# Zero-config MCP auto-discovery + automated 3-phase capacity search
lemmings capacity \
  -hit https://mcp.example.test/mcp -protocol mcp \
  -auth-bearer-file ~/.config/lemmings/api.token \
  -capacity-start 1 -capacity-max 64 -capacity-level 20s \
  -p95-budget 2s -max-failure-rate 0.01 \
  -capture=false -unique-report -save-to ./reports
```

---

## 2. Open-Model Arrival Rate + Coordinated-Omission-Free Dual Latency + LB Skew

Closed-loop virtual users (`-vus` / `-duration`) are great for modeling stateful user journeys, but when a server stalls, closed-loop VUs wait before firing the next request—**hiding the exact worst-case tail latency (Gil Tene's Coordinated Omission)**.

In `v2.1.0`, pass `-rate 200/s` or a drift-free linear ramp `-rate-ramp 50/s:500/s` (scheduled with the exact Citardauq quadratic formula) and Lemmings reports **both latency distributions side by side**:
- **Raw Service Latency** (`p50`, `p95`, `p99`) — how long the server took once dispatched.
- **Coordinated-Omission-Corrected Latency** (`corrected_p50`, `corrected_p95`, `corrected_p99` + `max_queue_delay`) — the true wait experienced by an arriving request, plus explicit `RateDropped` shedding if worker caps saturate.

Pair that with `-conn-mode reuse|http1|fresh` and `-lb-header X-Served-By` (works on HTTP headers, WebSocket `101` upgrade headers, gRPC response headers/trailers, or TCP `PeerAddr`), and Lemmings computes **Jain's Fairness Index**, **Max Skew %**, per-backend `p95`/reuse/share, and an immediate `balanced` / `skewed` / `pinned` verdict:

![Closed-Loop vs Open-Model Dual Latency and Load-Balancer Diagnostics](https://raw.githubusercontent.com/andreimerlescu/lemmings/main/docs/images/traffic-models.jpg)

```bash
# Linear arrival-rate ramp from 50/s to 300/s + replica skew & Jain's Fairness check
lemmings \
  -hit https://api.example.test/v1/items \
  -rate-ramp 50/s:300/s -duration 60s -rate-max-workers 512 \
  -conn-mode fresh -lb-header X-Served-By \
  -p95-budget 200ms -max-failure-rate 0.005 \
  -observe -capture=false -save-to ./reports
```

---

## 3. Six Native Protocols—Zero `protoc` Codegen, Zero `xk6` Rebuilds

One static `24–27 MB` Go binary speaks **6 protocols natively**:

| Protocol | Highlights in Lemmings `v2.1.0` |
| --- | --- |
| **HTTP / HTTPS** | HTTP/1.1 & HTTP/2, `GET`/`POST`/`PUT`/`PATCH`/`DELETE`/`HEAD`/`OPTIONS`, RFC 6265 cookie jars (`InspectingJar`), link crawling, opt-in same-origin `-assets` tier, Concert waiting rooms |
| **gRPC + Server Reflection** | Pure-Go `dynamicpb` + `protojson` with **zero `.proto` files or `protoc` codegen**, safe read-only auto-discovery, unary & bounded server-streaming, `want-grpc-code`, LB metadata (`x-served-by`), strict `grpcs://` TLS by default |
| **MCP (`2025-06-18`)** | First-class Model Context Protocol testing across **Streamable HTTP**, **Legacy HTTP+SSE** (same-origin SSRF guard), and **isolated `stdio`** (shell-free argv + scrubbed env) with safe read-only `tools/list` auto-discovery & JSON Schema arg synthesis |
| **JSON-RPC 2.0** | Native HTTP `POST` and persistent WebSocket JSON-RPC 2.0 with ID correlation and `jsonrpc-error` classification |
| **WebSockets** | Dialed strictly through `SafeDialContext` + TLS 1.2+, forwarding `InspectingJar` cookies and sniffing `101` upgrade headers for LB attribution |
| **Server-Sent Events (SSE)** | W3C SSE parser with dedicated **Time-To-First-Event (`TTFE` p50/p95)** and automatic `Last-Event-ID` resumption—ideal for LLM streaming APIs |

### Strict AEAD/PFS TLS 1.2/1.3 & mTLS (Zero `-tls-insecure` Footgun)
Every single one of those 6 protocols enforces modern forward-secret AEAD ciphers, optional `-tls-min-version 1.3`, mTLS with mode-`0600` private keys (`-tls-cert`, `-tls-key`, `-tls-ca-file`), negotiated cipher/ALPN telemetry, and **`<30d` leaf certificate expiry warnings**. Lemmings structurally **refuses to offer a `-tls-insecure` bypass flag**, and protects every network dial with `SafeDialContext` (blocking cloud IMDS `169.254.169.254` and `fd00:ec2::254` at dial time).

---

## 4. Non-Blocking Pure-Go Chrome CDP Error Forensics (Zero Node.js)

High-scale HTTP load testing and real browser debugging usually force a painful tradeoff: run fast HTTP tests with zero screenshots, or pay full browser RAM/CPU for every virtual user.

Lemmings uses a **non-blocking hybrid pipeline**:
- Your pure-Go HTTP swarm runs at full speed.
- The moment a lemming hits a `4xx`/`5xx`, transport error, or failed assertion, `Coordinator.Submit` performs an **O(1) `TryReserve` dedup & cap check** (never stalling the HTTP hot path) and dispatches a bounded async worker that speaks Chrome DevTools Protocol **directly in pure Go** (zero Node.js, zero Playwright).
- Each capture opens an **ephemeral incognito Chromium context**, injects the failing lemming's exact RFC 6265 cookies, viewport, and `User-Agent`, and records a **4-part forensic dossier**:
  1. **Session state, lemming `#number`, breadcrumb trail & cookie jar health** (raw values redacted in reports)
  2. **JavaScript console errors, uncaught exceptions & failed subresources**
  3. **Visual screenshot** (compressed JPEG/PNG, disposed context after capture)
  4. **Parsed & secret-scrubbed error body** (HTML, RFC 7807 JSON, XML, or plain text)
- Want to catch client-side React/Vue hydration crashes on **`200 OK`** pages too? Add **`-scouts 2`** to run dedicated real-browser Scouts alongside the HTTP swarm across the entire ramp and peak.

![Non-Blocking 4-Part Error Forensics Pipeline](https://raw.githubusercontent.com/andreimerlescu/lemmings/main/docs/images/error-forensics-pipeline.jpg)

### Real Verified Output: `counthis.app` & `toktail.app` (`396` Stateful Visitors · `3m0s`)

In two real 3-minute runs (`33` terrains × `12` pack = `396` stateful visitors, `90s` ramp, `90s` lifespan, `600ms–6s` think time):
- **`counthis.app` (Standard Web App):** `10,831` visits across `10` crawled paths, `60.2` visits/s avg (`144` peak), **`100.0%` rescued**, `p50: 35.8ms` / `p95: 185.4ms` / `TTFB p95: 144.5ms`, `0` dropped lifelogs.
- **`toktail.app` (Concert Waiting Room + `503` Chaos):** `3,110` page visits, **`1,093` waiting-room holds** (`11,685` `/queue/status` polls, mean wait `24s`), cleanly isolated origin `p95: 186.2ms`, and `313` HTTP `503`s automatically distilled into **`12` deduplicated Chrome CDP screenshots** (`301` deduplicated, `0` queue-dropped, `0` cap-dropped)—even catching a live browser console `404` on `/favicon.ico` and exposing each failing lemming's cookie jar (`healthy: 3 active, 0 expired`).

Every capture streams live into the loopback-only, HMAC-authenticated **Synthwave '84 Admin Triage Portal** (`http://localhost:4000/#token=...`), where you can inspect all 4 panels, tag findings (`Bug`, `Flaky`, `Expected`, `Ignored`), and click **Finalize & Write Report** (`-review` hold mode) to bake your triage notes straight into self-contained HTML, GitHub Markdown, and JSON (`schema_version: "2.1"`):

![Lemmings Live Admin Triage Portal](https://raw.githubusercontent.com/andreimerlescu/lemmings/main/docs/images/dashboard-dark.jpg)

![Lemmings Self-Contained HTML Report](https://raw.githubusercontent.com/andreimerlescu/lemmings/main/docs/images/report.jpg)

---

## 5. Full Stateful Workflows & Credential-Scrubbed Importer (`cURL`, `HAR`, `OpenAPI`)

You don't need to compile a Java/C# project, juggle Python virtualenvs, or debug `.jmx` XML merge conflicts to model real multi-step user journeys. Lemmings `v2.1.0` uses strict `KnownFields(true)` YAML with:
- **CSV, TSV & JSONL `feeders:`** (`circular`, `random`, `unique`, `per-lemming` — `os.OpenInRoot` confined and auto-redacted)
- **46 built-in `{{gen}}` functions** (`{{uuid}}`, `{{ulid}}`, `{{email}}`, `{{first_name}}`, `{{price}}`, `{{now_rfc3339}}`, `{{sha256}}`, etc.)
- **Dynamic `extract:` → `{{var}}` chaining**, `setup:` & cancel-safe `teardown:` hooks, `if:` conditions, exponential-backoff `retry:` (with variable rollback), bounded async `poll-until:`, and synthetic `multipart:` uploads
- **One-shot `lemmings import`** converting **cURL**, **HAR 1.2**, and **OpenAPI 3.0/3.1** into round-trip-verified YAML plans while automatically stripping 20+ sensitive headers, cookies, and 27+ query parameters:

```bash
# Convert an OpenAPI spec, HAR recording, or cURL script into a validated, secret-free plan
lemmings import -from openapi -in ./openapi.yaml -out ./plans/api.yaml
lemmings import -from har     -in ./session.har  -out ./plans/recorded.yaml
lemmings import -from curl    -in ./requests.sh  -out ./plans/smoke.yaml

# Validate schema, feeders, ${ENV_VAR}, and target discovery with ZERO load sent
lemmings -hit https://staging.example.test/ -plan ./plans/api.yaml -dry-run
```

And in CI, pair native gates (`-p95-budget`, `-max-failure-rate`, `-min-plan-pass-rate`, exit code `2`) with **`lemmings compare`** (diffs p95, failure rate, rescued %, confirmed host capacity, and `+`/`-` forensic error fingerprints) plus **36 cardinality-capped Prometheus `/metrics`** (`-observe`).

---

## 6. How Lemmings `v2.1.0` Compares Against 7 Popular Load Testers

Instead of padding a comparison chart with table-stakes checkboxes, here is an **honest 3-state matrix across 17 advanced performance-engineering capabilities**—where **Partial / Plugin / Manual (`◐`)** support is tallied separately so it never inflates the native `/ 17` denominator:

![Lemmings v2.1.0 8-Tool Load-Testing Engineering Matrix](https://raw.githubusercontent.com/andreimerlescu/lemmings/main/docs/images/comparison-matrix.png)

Competitor strengths outside this 17-row scope still matter—if you need legacy JDBC/LDAP/FTP samplers (JMeter), in-process `.NET` SQL/MQTT embedding (NBomber), or custom `xk6` Kafka/Redis drivers (k6), those tools shine there. For modern **HTTP, gRPC, MCP, JSON-RPC 2.0, WebSocket, and SSE** load testing, capacity discovery, LB diagnostics, and visual error forensics, Lemmings `v2.1.0` gives you all 17 natively in one Apache-2.0 binary. *(Need multi-region synchronized fleets across cloud VPCs using your exact same YAML plans? Pair Lemmings with [Sovereign](https://github.com/andreimerlescu/sovereign).)*

Deep-dive tool-by-tool guides with flag & script translations live in the repo:
- [Master 8-Tool Hub](https://github.com/andreimerlescu/lemmings/tree/main/docs/comparisons)
- [Lemmings vs Grafana k6](https://github.com/andreimerlescu/lemmings/blob/main/docs/comparisons/lemmings-vs-k6.md)
- [Lemmings vs Gatling](https://github.com/andreimerlescu/lemmings/blob/main/docs/comparisons/lemmings-vs-gatling.md)
- [Lemmings vs Locust](https://github.com/andreimerlescu/lemmings/blob/main/docs/comparisons/lemmings-vs-locust.md)
- [Lemmings vs Apache JMeter](https://github.com/andreimerlescu/lemmings/blob/main/docs/comparisons/lemmings-vs-jmeter.md)
- [Lemmings vs NBomber](https://github.com/andreimerlescu/lemmings/blob/main/docs/comparisons/lemmings-vs-nbomber.md)
- [Lemmings vs Bombardier](https://github.com/andreimerlescu/lemmings/blob/main/docs/comparisons/lemmings-vs-bombardier.md)
- [Lemmings vs Apache Benchmark (`ab`)](https://github.com/andreimerlescu/lemmings/blob/main/docs/comparisons/lemmings-vs-ab.md)

---

## Try Lemmings `v2.1.0` Locally in 60 Seconds

```bash
# macOS & Linux (Homebrew — zero Go toolchain required)
brew tap andreimerlescu/tap && brew install lemmings

# Or Go 1.27+
go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest

# Or clone and test everything locally against the bundled Neon Arcade demo target:
git clone https://github.com/andreimerlescu/lemmings.git && cd lemmings
make demo-grpc       # Terminal 1: HTTP + gRPC Reflection + MCP + RPC + WS + SSE
make run-forensics   # Terminal 2: Visual forensics + Scout + -review portal
make run-capacity    # Or run an automated 3-phase capacity search
make run-grpc        # Or run zero-protoc gRPC Server Reflection + LB skew
```

If you're using an AI coding agent, point it at [`SKILL.md`](https://github.com/andreimerlescu/lemmings/blob/main/SKILL.md) (or [`llms.txt`](https://github.com/andreimerlescu/lemmings/blob/main/llms.txt)) and let it inspect your repo and author a validated, credential-free load-testing suite automatically.

**Source, releases, SBOM & docs:** [github.com/andreimerlescu/lemmings](https://github.com/andreimerlescu/lemmings) — if Lemmings saves you from another blind `503` hunt or 8-run manual capacity guess, a GitHub ⭐ goes a long way!
