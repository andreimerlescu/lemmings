# Lemmings Load-Testing Comparisons: Choosing the Best Multi-Protocol Load Tester (`v2.1.0`)

[![GitHub Repo stars](https://img.shields.io/github/stars/andreimerlescu/lemmings?style=social)](https://github.com/andreimerlescu/lemmings)
[![Release: v2.1.0](https://img.shields.io/badge/version-v2.1.0-ff7edb)](../../CHANGELOG.md)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-36f9f6)](../../LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)

> **TL;DR:** **Lemmings v2.1.0** (`github.com/andreimerlescu/lemmings`) is a single `24–27 MB` Apache-2.0 Go binary for **6 native protocols** (HTTP/HTTPS, **gRPC + Server Reflection**, **MCP `2025-06-18`** over Streamable HTTP/SSE/`stdio`, **JSON-RPC 2.0**, **WebSockets**, and **SSE**). Beyond standard HTTP load generation, it ships capabilities that usually require stitching together five tools or paying for cloud tiers: **automated 3-phase host capacity discovery (`lemmings capacity`)**, **open-model arrival-rate pacing with coordinated-omission-free dual latency**, **load-balancer replica skew & Jain's Fairness diagnostics**, **non-blocking pure-Go Chrome CDP error screenshots & JS console forensics**, **strict AEAD/PFS TLS 1.2/1.3 & mTLS with `<30d` cert-expiry alerts**, **credential-scrubbed cURL/HAR/OpenAPI import**, and **`lemmings compare` CI regression diffing**.
>
> ⭐ **Evaluating load testers right now?** [Star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings) to bookmark the project and help other engineers discover it.

![Lemmings v2.1.0 8-Tool Load-Testing Engineering Matrix](../images/comparison-matrix.svg)

---

## Deep-Dive Tool Comparisons

Pick the tool you are currently using or evaluating to see full side-by-side matrices, verified real-run data, exact CLI/YAML translations, pitfalls solved out of the box, and migration FAQs:

| Alternative Tool | Deep-Dive Comparison Guide | Core Reason Engineers Switch to Lemmings (`v2.1.0`) |
| --- | --- | --- |
| **Apache Benchmark (`ab`)** | [**Lemmings vs Apache Benchmark (`ab`)**](./lemmings-vs-ab.md) | Upgrade from single-threaded HTTP/1.0 pings to 6 protocols, automated capacity search, open-model CO-corrected latency, LB skew diagnostics, CDP screenshots, and CI gates. |
| **Bombardier** | [**Lemmings vs Bombardier**](./lemmings-vs-bombardier.md) | Keep single-binary Go ergonomics while adding gRPC/MCP/WS/SSE, stateful workflows + feeders, automated capacity search, Jain's Fairness LB attribution, visual forensics, and `lemmings compare`. |
| **NBomber** | [**Lemmings vs NBomber**](./lemmings-vs-nbomber.md) | Replace commercial-licensed (~$1.5k–$2.5k/yr) `.NET` projects with a **free Apache-2.0** Go binary featuring 3-phase capacity discovery, CO-corrected dual latency, gRPC reflection, MCP, and CDP screenshots. |
| **Grafana k6** | [**Lemmings vs Grafana k6**](./lemmings-vs-k6.md) | Ditch AGPL-3.0 copyleft, `xk6` rebuilds, and Grafana Cloud paywalls while adding automated capacity discovery, CO dual latency, Jain's Fairness LB diagnostics, MCP, SSE TTFE, free live triage UI, and CLI `compare`. |
| **Gatling** | [**Lemmings vs Gatling**](./lemmings-vs-gatling.md) | Eliminate JDK/Maven/Gradle overhead and Gatling Enterprise paywalls with instant single-binary runs, free live capacity/LB/triage portal, zero-protoc gRPC reflection, MCP, CDP screenshots, and CLI `compare`. |
| **Locust** | [**Lemmings vs Locust**](./lemmings-vs-locust.md) | Upgrade from Python's single-core GIL / `fork()` multi-process workarounds to native multi-core Go with open-model CO dual latency, capacity binary search, 6 native protocols, CDP screenshots, and hardened loopback UI. |
| **Apache JMeter** | [**Lemmings vs Apache JMeter**](./lemmings-vs-jmeter.md) | Leave XML `.jmx` merge conflicts and heavy JVM thread-per-VU RAM bloat behind for Git-native YAML + feeders + `lemmings import`, automated capacity discovery, live visual triage, and native exit-code `2` CI gates. |

---

## Master 8-Tool Engineering Capability Matrix (`v2.1.0`)

Every row below focuses strictly on substantive performance-engineering capabilities (runtime/license metadata lives in the column headers).

**Legend:** ✅ **Native / Built-In** (counts toward Native Score `/ 17`) · 🟡 **Partial / Plugin / Manual** (requires plugins, wrappers, external converters, manual scripting, or subset of the capability — counted separately so `/ 17` stays strictly native) · ❌ **Not Supported**

| Advanced Capability | **Lemmings** *(Go · Apache-2.0)* | `ab` *(C · Apache-2.0)* | Bombardier *(Go · MIT)* | NBomber *(.NET · Paid Org)* | k6 *(Go+JS · AGPL-3)* | Gatling *(JVM · OSS/Ent)* | Locust *(Python · MIT)* | JMeter *(JVM · Apache-2.0)* |
| --- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| **Automated Capacity Discovery (`exp → binary → confirm`)** | ✅ *(3-phase)* | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Open-Model Arrival Rate + CO-Corrected Dual Latency** | ✅ *(Raw + CO)* | ❌ | 🟡 *(`-r` cap only)* | 🟡 *(open model)* | 🟡 *(open model)* | 🟡 *(open model)* | ❌ *(closed loop)* | 🟡 *(timer approx)* |
| **LB Attribution, Replica Skew & Jain's Fairness Index** | ✅ *(Jain + skew)* | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Native gRPC + Server Reflection (Zero `.proto` / `protoc`)** | ✅ *(Auto-discover)* | ❌ | ❌ | 🟡 *(C# stubs)* | ✅ *(`reflect: true`)* | 🟡 *(Plugin / Ent)* | 🟡 *(`grpcio` stub)* | 🟡 *(Plugin JAR)* |
| **Native MCP (`2025-06-18`) Testing (HTTP, SSE & `stdio`)** | ✅ *(3 transports)* | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Native WebSockets & SSE (`TTFE` + `Last-Event-ID`)** | ✅ *(WS + SSE)* | ❌ | ❌ | 🟡 *(C# libs)* | 🟡 *(WS; `xk6-sse`)* | ✅ *(WS + SSE)* | 🟡 *(custom/plug)* | 🟡 *(Plugin JAR)* |
| **Non-Blocking Pure-Go Chrome CDP Error Screenshots** | ✅ *(O(1) CDP)* | ❌ | ❌ | ❌ | 🟡 *(manual JS)* | ❌ | ❌ | ❌ |
| **Hybrid Real-Browser Scouts Alongside HTTP Swarm** | ✅ *(`-scouts 1–8`)* | ❌ | ❌ | ❌ | 🟡 *(`k6/browser`)* | ❌ | ❌ | ❌ |
| **Strict AEAD/PFS TLS 1.2/1.3 + mTLS + Cert-Expiry Alerts** | ✅ *(no insecure)* | ❌ | 🟡 *(mTLS only)* | 🟡 *(mTLS only)* | 🟡 *(mTLS only)* | 🟡 *(mTLS only)* | 🟡 *(mTLS only)* | 🟡 *(mTLS only)* |
| **Credential-Scrubbed Importer (`cURL`, `HAR 1.2`, `OpenAPI`)** | ✅ *(3 fmts+scrub)* | ❌ | ❌ | ❌ | 🟡 *(external npm)* | 🟡 *(HAR proxy)* | 🟡 *(external)* | 🟡 *(proxy rec)* |
| **Stateful Workflows (Feeders, Extract, Retry & Poll)** | ✅ *(YAML+46 gen)* | ❌ | ❌ | ✅ *(in C#)* | ✅ *(in JS)* | ✅ *(DSL+Feeder)* | ✅ *(in Python)* | ✅ *(GUI / XML)* |
| **Live Authenticated Triage Portal (Capacity, LB & `-review`)** | ✅ *(4-Panel UI)* | ❌ | ❌ | ❌ | 🟡 *(basic UI)* | ❌ *(Enterprise)* | 🟡 *(metrics UI)* | ❌ *(GUI unsafe)* |
| **Built-In CLI Regression Diff (`p95`, Errors & Capacity)** | ✅ *(CLI exit 2)* | ❌ | ❌ | ❌ | ❌ *(Cloud paid)* | ❌ *(Enterprise)* | ❌ | ❌ |
| **Deterministic CI SLO Gates (`p95`, Failure & Capacity)** | ✅ *(native exit 2)* | ❌ | ❌ | ✅ *(in C#)* | ✅ *(exit 99)* | ✅ *(in DSL)* | 🟡 *(custom hook)* | 🟡 *(CI plugin)* |
| **Self-Contained HTML/MD/JSON Reports + S3/SMTP** | ✅ *(3 fmts + S3)* | ❌ | 🟡 *(JSON only)* | 🟡 *(no shots)* | 🟡 *(custom JS)* | 🟡 *(HTML only)* | 🟡 *(HTML / CSV)* | 🟡 *(HTML / JTL)* |
| **Native Prometheus `/metrics` Scrape (Cardinality-Capped)** | ✅ *(36m · 999 cap)* | ❌ | ❌ | 🟡 *(sink pkg)* | 🟡 *(remote-write)* | 🟡 *(Graphite/Ent)* | 🟡 *(plugin)* | 🟡 *(Plugin JAR)* |
| **Dial-Time SSRF/IMDS Guard, `0600` Secrets & 23 Fuzzers** | ✅ *(`SEC-01..10`)* | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Native Score *(+ partial shown separately)*** | **17 / 17** *(0 partial)* | **0 / 17** *(0 partial)* | **0 / 17** *(+3 partial)* | **2 / 17** *(+6 partial)* | **3 / 17** *(+9 partial)* | **3 / 17** *(+6 partial)* | **1 / 17** *(+8 partial)* | **1 / 17** *(+8 partial)* |

<sub>Competitor strengths outside this 17-row scope (such as JMeter's JDBC/LDAP/FTP samplers, NBomber's in-process `.NET` SQL/MQTT embedding, Locust's multi-machine Python clustering, or paid multi-region SaaS clouds) are explicitly noted in each individual comparison guide.</sub>

---

## Verified Real-World Performance Highlights (`counthis.app` & `toktail.app`)

Every comparison guide in this directory is grounded in two real production-grade Lemmings runs (`33` terrains × `12` pack = `396` stateful visitors, `90s` ramp, `90s` lifespan, `3m0s` total duration, `600ms–6s` human think time, zero dropped lifelogs):

| Verified Run Metric | `counthis.app` *(Standard Web App)* | `toktail.app` *(Concert Waiting Room + 503 Chaos)* |
| --- | --- | --- |
| **Visitors & Rescued Score** | `396/396` completed · **`100.0%` rescued** (`384` peak alive) | `396/396` completed · **`89.1%` rescued** (`353/396` flawless, `384` peak alive) |
| **Page Visits & Throughput** | **`10,831` visits** across `10` paths · `60.2` visits/s avg (**`144` visits/s peak**) · `76.15 MB` | **`3,110` visits** across `4` paths · `17.3` visits/s avg (`77` visits/s peak) · `36.87 MB` |
| **Origin Page Latency** | **p50 `35.8ms`** · **p95 `185.4ms`** · p99 `607.8ms` · **TTFB p95 `144.5ms`** (`<= 0.5%` 4096-bin histogram) | **p50 `43.0ms`** · **p95 `186.2ms`** · p99 `206.0ms` · **TTFB p95 `156.5ms`** *(isolated from queue wait)* |
| **Waiting Room Telemetry** | `0` held | **`1,093` held** (`729` admitted, `364` died in line, `11,685` `/queue/status` polls, mean wait `24s`, `3,026` admit passes) |
| **Automatic 4-Part Error Forensics** | `0` errors · `0` dropped lifelogs | `313` HTTP `503`s → **`12` deduplicated Chrome CDP screenshots** + JS console traces (`favicon.ico` `404`) + cookie jars (`3 active, 0 expired`) + parsed HTML bodies (`0` dropped) |

| Live Admin Triage Portal (`http://localhost:4000`) | Self-Contained HTML Report with Embedded Screenshots |
| :---: | :---: |
| ![Lemmings Admin Portal — Dark Mode](../images/dashboard-dark.jpg) | ![Lemmings HTML Report](../images/report.jpg) |

---

## Get Started in 60 Seconds

```bash
# Install via Homebrew (macOS & Linux) — zero Go toolchain required
brew tap andreimerlescu/tap && brew install lemmings

# Or install with Go 1.27+
go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest

# Find your host's exact concurrency ceiling automatically (3-phase search)
lemmings capacity -hit https://staging.example.com/ \
  -capacity-start 2 -capacity-max 128 -p95-budget 500ms -max-failure-rate 0.01 \
  -save-to ./reports

# Or run an open-model arrival-rate test with dual latency + LB skew attribution
lemmings -hit https://staging.example.com/ \
  -rate-ramp 50/s:300/s -duration 60s -conn-mode fresh -lb-header X-Served-By \
  -p95-budget 250ms -observe -save-to ./reports
```

- **Automated Capacity & Arrival Rate:** [Arrival Rate & Capacity Guide](../arrival-rate-and-capacity.md) · [Capacity Benchmarking](../capacity-benchmarking.md)
- **Multi-Protocol Guides:** [gRPC Testing](../grpc-testing.md) · [MCP, JSON-RPC, WebSockets & SSE](../protocols-mcp-rpc-ws-sse.md) · [Load-Balancer Testing](../load-balancer-testing.md)
- **Plans, Feeders & Importer:** [Plan Authoring & Import](../plan-authoring-and-import.md) · [Strict TLS/mTLS Compliance](../tls-mtls-compliance.md)
- **CI Gates & Regression Diffing:** [Reports, Delivery & CI Gates](../reports-and-ci-gates.md) · [`SKILL.md`](../../SKILL.md)

---

⭐ **Found these comparisons helpful? [Star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings) to help more engineers discover multi-protocol load testing with visual receipts!**
