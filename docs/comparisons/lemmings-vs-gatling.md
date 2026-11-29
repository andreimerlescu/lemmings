# Lemmings vs Gatling (`v2.1.0`): Zero-JVM Multi-Protocol Binary, Automated Capacity Search & Free Live Triage vs. Heavy JVM Toolchains & Enterprise Paywalls

[![GitHub Repo stars](https://img.shields.io/github/stars/andreimerlescu/lemmings?style=social)](https://github.com/andreimerlescu/lemmings)
[![Release: v2.1.0](https://img.shields.io/badge/version-v2.1.0-ff7edb)](../../CHANGELOG.md)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-36f9f6)](../../LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)

> **TL;DR Verdict:** **Lemmings v2.1.0 is the faster, cleaner, and more complete open-source load tester than Gatling for HTTP, gRPC, MCP, JSON-RPC 2.0, WebSockets, and SSE.** Gatling requires a full JDK/JVM + Maven/Gradle/sbt (or Node.js) project, gates live real-time dashboards, run-to-run diffs, and gRPC extensions behind paid **Gatling Enterprise** or extra plugins, and provides zero browser error screenshots or JS console forensics. **Lemmings v2.1.0** matches Gatling's open-model arrival-rate pacing (`-rate`/`-rate-ramp`), native WebSockets & SSE, and stateful feeders/checks—while eliminating the JVM completely in one `24–27 MB` Apache-2.0 Go binary and adding **automated 3-phase capacity discovery (`lemmings capacity`)**, **CO-corrected dual latency**, **load-balancer Jain's Fairness & replica skew**, **zero-`protoc` gRPC Server Reflection**, **native 3-transport MCP**, **credential-scrubbed `lemmings import` (cURL/HAR/OpenAPI)**, **non-blocking Chrome CDP error screenshots**, a **free live Admin Triage Portal**, and **free `lemmings compare` CLI diffing**.
>
> ⭐ **Done waiting on Maven/Gradle builds and Enterprise paywalls just to load-test a service?** [Star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings).

| Quick Decision Summary | **Lemmings (`v2.1.0`)** | **Gatling (OSS)** |
| --- | --- | --- |
| **Runtime & Build Tax** | Single `24–27 MB` Go binary (Homebrew or Go) — zero JDK, zero Maven/Gradle/sbt, zero compilation | Requires JDK 17+ / JVM + Maven, Gradle, sbt, or Node.js SDK project + compilation |
| **Protocols & Load Modes** | **6 native:** HTTP, **gRPC + Reflection** (auto-discover), **MCP**, JSON-RPC 2.0, WS, SSE (`TTFE`) + **3-phase `lemmings capacity`** + **Raw & CO dual latency** + **LB Jain's Fairness** | HTTP, native WS & SSE, open-model injection (`constantUsersPerSec`); gRPC requires plugin/Enterprise; no MCP, no CO dual latency, no binary-search capacity, no LB Jain's Fairness |
| **Live UI & Run Diffing** | **100% Free** — authenticated live Admin Portal (`-review` triage + capacity/LB/TLS charts) + `lemmings compare` CLI | Live real-time dashboards, team views & trend comparison require paid **Gatling Enterprise** |
| **Install in 10 Seconds** | `brew tap andreimerlescu/tap && brew install lemmings` or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest` | Clone Maven/Gradle/JS starter repo + install JDK + resolve dependencies |

---

## Side-by-Side Feature Comparison (`Lemmings v2.1.0` vs `Gatling`)

**Legend:** ✅ **Native / Built-In** · 🟡 **Partial / Plugin / Manual** · ❌ **Not Supported**

| Advanced Capability | Lemmings (`v2.1.0`) | Gatling (OSS) |
| --- | :---: | :---: |
| Automated capacity discovery (`exp → binary → confirm`) | ✅ (`lemmings capacity`, multi-terrain) | ❌ |
| Open-model arrival rate + CO-corrected dual latency | ✅ (`-rate`/`-rate-ramp`, Raw + CO latency) | 🟡 (`constantUsersPerSec` open model; no side-by-side CO dual latency) |
| Load-balancer attribution, replica skew & Jain's Fairness | ✅ (`-conn-mode`, `-lb-header`, Jain + skew) | ❌ |
| Native gRPC + Server Reflection (zero `.proto` / `protoc`) | ✅ (`dynamicpb` + auto-discovery) | 🟡 (paid Enterprise / community plugin with `.proto` codegen) |
| Native MCP (`2025-06-18`) testing (`HTTP`, `SSE` & `stdio`) | ✅ (3 transports + auto-discovery) | ❌ |
| Native WebSockets & SSE (`TTFE` + `Last-Event-ID`) | ✅ (both native + `TTFE` p50/p95) | ✅ (both `ws()` and `sse()` native in OSS) |
| Non-blocking pure-Go Chrome CDP error screenshots & console | ✅ (O(1) `TryReserve` dedup, zero Node.js) | ❌ |
| Hybrid real-browser Scouts alongside HTTP swarm | ✅ (`-scouts 1..8`) | ❌ |
| Strict AEAD/PFS TLS 1.2/1.3 + mTLS + `<30d` cert-expiry alerts | ✅ (zero `-tls-insecure` bypass) | 🟡 (JVM KeyStore mTLS; no cert-expiry/ALPN telemetry) |
| Credential-scrubbed importer (`cURL`, `HAR 1.2`, `OpenAPI 3`) | ✅ (`lemmings import`, strips 20+ secrets) | 🟡 (Gatling Recorder HAR proxy; OpenAPI via external generator) |
| Stateful workflows (feeders, generators, `extract`, `retry`, `poll`) | ✅ (CSV/TSV/JSONL + 46 `{{gen}}`, `setup`/`teardown`, `if`, `retry`, `poll-until`) | ✅ (Java/Scala/Kotlin/JS DSL + built-in feeders) |
| Live authenticated triage portal (Capacity, LB, TLS & `-review`) | ✅ (free loopback HMAC UI + 4-panel modal) | ❌ (paid Gatling Enterprise only; no screenshot triage) |
| Built-in CLI baseline regression diff (`p95`, errors & capacity) | ✅ (`lemmings compare -max-capacity-drop`, exit `2`) | ❌ (paid Gatling Enterprise only) |
| Deterministic CI SLO gates (`p95`, failure, plan & capacity) | ✅ (native CLI flags, exit `2`) | ✅ (`assertions()` compiled into simulation DSL) |
| Self-contained HTML/MD/JSON reports + S3/SMTP delivery | ✅ (single-file HTML + MD + JSON + S3/SMTP) | 🟡 (multi-file HTML report only; no Markdown or screenshots) |
| Native Prometheus `/metrics` scrape (cardinality-capped) | ✅ (`-observe`, 36 metrics, 999-URL cap) | 🟡 (Graphite sink / Enterprise; no native `/metrics` scrape) |
| Dial-time SSRF/IMDS guard, `0600` secrets & 23 fuzz targets | ✅ (`SEC-01`–`SEC-10`, CycloneDX SBOM) | ❌ |

---

## Performance & Real-World Output Side by Side

Gatling's Netty/JVM engine delivers solid throughput once warmed up, but pays a steep operational tax: heavy JDK CI images, Maven/Gradle compile cycles, JVM heap tuning (`-Xmx`), GC pause risk, and post-run-only static HTML charts with zero browser forensics. Below is **verified real Lemmings run data (`counthis.app` and `toktail.app`)** contrasted against Gatling OSS's documented architecture.

### Real Verified Lemmings Run Data (`396` Stateful Visitors · `3m0s`)

| Metric | Lemmings on `counthis.app` *(Standard Web App)* | Lemmings on `toktail.app` *(Concert Queue + 503 Chaos)* | What Gatling OSS Requires / Captures on These Targets |
| --- | --- | --- | --- |
| **Time to First Run** | **10 seconds** (`brew install lemmings` + 1 CLI command; zero code via `-crawl`) | **10 seconds** (1 CLI command) | Install JDK 17+, scaffold Maven/Gradle project, author `Simulation` class, compile, run `mvn gatling:test` |
| **Visitors & Rescued Score** | `396/396` completed · **`100.0%` rescued** (`384` peak alive) | `396/396` completed · **`89.1%` rescued** (`353/396` flawless, `384` peak alive) | Tracks OK/KO request counts; no per-visitor rescued journey score or notable-user trails |
| **Visits & Throughput** | **`10,831` visits** across `10` auto-crawled routes · `60.2` visits/s avg (**`144` visits/s peak**) · `76.15 MB` | **`3,110` visits** across `4` routes · `17.3` visits/s avg (`77` visits/s peak) · `36.87 MB` | High Netty throughput once JVM warms up, but hits only explicitly coded endpoints |
| **Origin Page Latency** | **p50 `35.8ms`** · p90 `123.8ms` · **p95 `185.4ms`** · p99 `607.8ms` · **TTFB p95 `144.5ms`** (`<= 0.5%` 4096-bin histogram) | **p50 `43.0ms`** · p90 `69.3ms` · **p95 `186.2ms`** · p99 `206.0ms` · **TTFB p95 `156.5ms`** *(isolated from queue wait)* | HdrHistogram percentiles in static post-run HTML; no side-by-side raw vs. CO-corrected dual latency |
| **Waiting Room & Queueing** | `0` held | **`1,093` held** (`729` admitted, `364` died in line, **`11,685` `/queue/status` polls**, max pos `359`, mean wait `24s`, `3,026` passes) | **Must be coded manually** with `asLongAs` polling loops, extractors, and custom backoff logic |
| **Error Forensics & Visual Receipts** | `0` errors · `0` dropped lifelogs | `313` HTTP `503`s (`11.4%`) → **`12` deduplicated 4-part artifacts** + **`12` Chrome CDP screenshots** (`301` deduped, `0` dropped) + JS console `404` on `/favicon.ico` | Lists `status.find.in(200..210), but actually found 503 (313)` in static HTML. **Zero screenshots, zero extracted error bodies, zero JS console output, zero live triage UI** |

### Runtime & Architecture Footprint Comparison

| Dimension | Lemmings (`v2.1.0`) | Gatling (OSS) |
| --- | --- | --- |
| **Binary & CI Container Size** | `24–27 MB` single static Go binary (`CGO_ENABLED=0`), Homebrew or GitHub Release | `300–500+ MB` (JDK + Maven/Gradle + `.m2` dependency cache) |
| **Startup & Cold Start** | Instant (<50ms) + `-dry-run` pre-flight validation | Seconds to minutes for dependency resolution, compilation, and JVM startup |
| **Memory & GC Predictability** | Bounded Go channels, `32 KiB` 4096-bin histogram, zero JVM `-Xmx` tuning | Requires JVM heap sizing (`JAVA_OPTS="-Xmx..."`); heavy GC pauses can skew client latency |
| **Live Visibility & Diffing** | Free live Admin Portal (`http://localhost:4000`) + free `lemmings compare` CLI + 36 Prometheus metrics | Static HTML generated *only after* run ends; live monitoring & diffs require paid Gatling Enterprise |

| Live Admin Triage Portal (`http://localhost:4000`) | Self-Contained HTML Report with Embedded Screenshots |
| :---: | :---: |
| ![Lemmings Admin Portal — Dark Mode](../images/dashboard-dark.jpg) | ![Lemmings HTML Report](../images/report.jpg) |

---

## Conventions Translation: How Gatling Concepts Map to Lemmings (`v2.1.0`)

Moving from Gatling's Scala/Java DSL to Lemmings `v2.1.0` eliminates build projects and translates every primitive into clean CLI flags and strict YAML:

| Gatling Convention (Java / Scala DSL) | Lemmings (`v2.1.0`) Equivalent | Why Lemmings Is Better |
| --- | --- | --- |
| `http.baseUrl("https://...")` | `-hit https://staging.example.com/` | Supports multi-target pools (`-target-strategy`), `SameOrigin` & `SafeDialContext` SSRF guard |
| `csv("users.csv").circular()` | YAML `feeders:` (`csv`/`tsv`/`jsonl`; `circular`/`random`/`unique`/`per-lemming`) + 46 `{{gen}}` | Confined via `os.OpenInRoot` + unconditionally redacted in reports |
| `scenario("Buyer").exec(...)` | YAML `plans:` entry (`name: buyer`, `plan: [...]`) | Strict `KnownFields(true)` YAML — zero compilation, clean Git diffs |
| `check(jsonPath("$.id").saveAs("id"))` | `extract: [{ name: id, json: id }]` → `"{{id}}"` + `want-json:` | Bounded redacted per-lemming `VarStore` (`64` vars × `16 KiB`) |
| `asLongAs(...).on(...)` / `tryMax()` | Built-in `poll-until:` (bounded timeout/interval) & `retry:` (exponential backoff + rollback) | Zero infinite-loop footguns |
| `constantUsersPerSec(50)` / `rampUsersPerSec(20).to(100)` | `-rate 50/s` or `-rate-ramp 20/s:100/s -duration 60s` | Adds **side-by-side raw vs. CO-corrected dual latency** + `RateDropped` |
| `ws()` / `sse()` | Native `-protocol ws` & `-protocol sse` | Built-in `TTFE` p50/p95 & `Last-Event-ID` resumption, plus native zero-`protoc` gRPC Reflection & MCP |
| `Gatling Recorder` (HAR proxy) | Built-in `lemmings import -from curl\|har\|openapi` | Automatically strips 20+ auth headers/cookies/query params and synthesizes `{{gen}}` payloads |
| `assertions(...)` | `-p95-budget`, `-max-failure-rate`, `-min-plan-pass-rate`, `lemmings capacity`, `lemmings compare` | Native CLI flags + free `compare -max-capacity-drop` baseline diffing (`exit 2`) |
| `inferHtmlResources()` | `-assets -assets-per-page 8` | Strictly isolates `AssetReport` from page `-p95-budget` SLOs with 2,048-entry cache |

### Side-by-Side Example: Feeder-Backed Authenticated Workflow with Arrival-Rate Pacing

**Gatling (Java DSL — requires `pom.xml`/`build.gradle`, JDK, Maven compile, no live OSS UI, no screenshots):**
```java
public class CheckoutSimulation extends Simulation {
  FeederBuilder<String> users = csv("users.csv").circular();
  HttpProtocolBuilder httpProtocol = http.baseUrl("https://staging.example.com");

  ScenarioBuilder scn = scenario("CheckoutFlow")
    .feed(users)
    .exec(http("Login")
      .post("/login")
      .formParam("username", "#{username}")
      .formParam("password", System.getenv("DEMO_PASS"))
      .check(status().is(200))
      .check(substring("Dashboard")))
    .pause(1)
    .exec(http("Checkout")
      .get("/checkout")
      .check(status().is(200))
      .check(css("#order-summary").exists())
      .check(substring("Order Summary")));

  {
    setUp(scn.injectOpen(rampUsersPerSec(10).to(50).during(60)))
      .protocols(httpProtocol)
      .assertions(
        global().failedRequests().percent().lt(1.0),
        global().responseTime().percentile(95.0).lt(750)
      );
  }
}
```

**Lemmings `v2.1.0` (Zero JDK, Zero Build Tool, Built-In `{{uuid}}`, CO Dual Latency, Automatic CDP Screenshots & Free Live Portal):**

Save as `checkout.yaml`:
```yaml
name: checkout-flow
weight: 10
stop-on-fail: true
loop: false
plan:
  - name: login
    path: /login
    method: POST
    chill: 1s
    with-headers:
      - key: X-Request-Id
        value: "{{uuid}}"
    with-body:
      - key: username
        value: "${DEMO_USER}"
      - key: password
        value: "${DEMO_PASS}"
    want-status: 200
    want-cookies:
      - name: session_id
    want-body:
      - contains: Dashboard
        not-contains: Invalid credentials
  - name: checkout
    path: /checkout
    method: GET
    want-status: 200
    want-content-type: text/html
    want-selectors: ["#order-summary"]
    want-cookies:
      - name: session_id
    want-body:
      - contains: Order Summary
        not-contains: Something went wrong
```

Validate with `-dry-run`, then execute with open-model arrival pacing, LB skew diagnostics, and CI gates:
```bash
export DEMO_USER="player1"
export DEMO_PASS="staging-pass"
lemmings -hit https://staging.example.com/ -plan checkout.yaml -dry-run

lemmings \
  -hit https://staging.example.com/ \
  -plan checkout.yaml \
  -rate-ramp 10/s:50/s -duration 60s \
  -lb-header X-Served-By -scouts 2 \
  -min-plan-pass-rate 0.99 -max-failure-rate 0.01 -p95-budget 750ms \
  -tty=false -unique-report -save-to ./reports
```

---

## Gatling Gotchas & Pitfalls — Solved Out of the Box by Lemmings

1. **The Gatling Enterprise Paywall for Live Dashboards, gRPC & Run Comparisons**
   - **Gatling pitfall:** Gatling OSS provides no real-time web dashboard during runs and no built-in baseline diffing—both (plus enterprise gRPC/observability integrations) push teams toward paid **Gatling Enterprise**.
   - **How Lemmings solves it:** Authenticated live Admin Portal (`http://localhost:4000/#token=...`), live Capacity/LB/TLS charts, 4-panel screenshot triage (`-review`), zero-`protoc` gRPC Reflection, 36 Prometheus metrics, and `lemmings compare -max-capacity-drop` are **100% free under Apache-2.0**.
2. **Heavy JVM + Maven/Gradle/sbt Boilerplate in CI/CD**
   - **Gatling pitfall:** Every CI pipeline needs a JDK image, Maven/Gradle caching, and compilation time before a single request fires.
   - **How Lemmings solves it:** One `24–27 MB` static binary (`brew install lemmings` or `go install`) with strict YAML validated in milliseconds via `-dry-run`.
3. **Zero Visual Screenshots or Client-Side JavaScript Diagnostics**
   - **Gatling pitfall:** Protocol-only—cannot screenshot broken `500` pages or catch uncaught React/Vue hydration errors on `200 OK` pages.
   - **How Lemmings solves it:** Non-blocking pure-Go Chrome CDP capture automatically screenshots failing `GET` visits in isolated incognito contexts, while `-scouts` catches JS crashes on `200 OK` pages.
4. **No Automated Capacity Binary Search or LB Fairness Diagnostics**
   - **Gatling pitfall:** Discovering your exact concurrency ceiling requires hand-tuning injection curves across multiple runs; spotting HTTP/2 replica pinning requires custom reporting.
   - **How Lemmings solves it:** `lemmings capacity` automates 3-phase binary-search ceiling discovery, while `-conn-mode fresh` vs `reuse` + `-lb-header` computes **Jain's Fairness Index** and **Max Skew %**.
5. **Slow Feedback Loops Debugging Assertion Failures**
   - **Gatling pitfall:** Inspecting failed response bodies often requires cranking up verbose `logback.xml` logging and rerunning.
   - **How Lemmings solves it:** Captures bounded, deduplicated (`-capture-max`, `-capture-per-error`) 4-part error artifacts automatically on the very first run with secret scrubbing (`SEC-10`).
6. **Static Asset Distortion (`inferHtmlResources`)**
   - **Gatling pitfall:** Fetching subresources can distort aggregate request counts and percentiles unless manually grouped.
   - **How Lemmings solves it:** `-assets -assets-per-page 8` caches up to 2,048 assets per lemming and reports `AssetReport` strictly isolated from page `-p95-budget` SLOs.

---

## Common Load-Testing Problems & How Lemmings Resolves Them

| Real-World Load Testing Problem | Why It Hurts in Gatling OSS | How Lemmings (`v2.1.0`) Solves It Out of the Box |
| --- | --- | --- |
| **Teams can't inspect failures or capacity live** | OSS Gatling emits static HTML only *after* the run ends. | Live SSE Admin Portal streams capacity curves, dual arrival-rate latency, LB skew bars, and incoming Chrome CDP screenshots in real time. |
| **Non-JVM engineers avoid updating load tests** | Java/Scala DSL + Maven/Gradle creates a specialist bottleneck. | Strict YAML + `feeders:` + 46 `{{gen}}` + `lemmings import -from curl\|har\|openapi` + [`SKILL.md`](../../SKILL.md) make load testing accessible to every engineer and coding agent. |
| **Benchmarking gRPC or MCP services without Enterprise plugins** | Gatling gRPC requires plugins/Enterprise and compiled `.proto` stubs; no MCP support. | Native zero-`protoc` gRPC Reflection + safe read-only auto-discovery, plus native 3-transport MCP (`HTTP`, `SSE`, `stdio`). |
| **Release capacity & p95 regressions go unnoticed across PRs** | Comparing two static Gatling HTML folders is manual without Gatling Enterprise. | `lemmings compare -max-p95-delta 100ms -max-failure-delta 0.01 -max-capacity-drop 2 baseline.json candidate.json` exits `2` on regression. |
| **Security teams audit load generators for TLS, SSRF & secrets** | Custom JVM code lacks dial-time IMDS guards and structured report redaction. | Strict AEAD/PFS TLS 1.2/1.3 & mTLS (zero `-tls-insecure`), `<30d` cert-expiry alerts, mode-`0600` secret files, `SafeDialContext` IMDS guard, 23 fuzzers, and CycloneDX SBOM. |

---

## Getting Started with Load Testing: Frequently Asked Questions

### How do I begin load testing without installing Java, Maven, or Gradle?
Install Lemmings in one command (`brew tap andreimerlescu/tap && brew install lemmings` or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest`), import an existing API with `lemmings import -from openapi -in ./openapi.yaml -out ./plans/api.yaml` (or `-crawl -dry-run`), and run `lemmings capacity` or `-rate-ramp` with `-review`.

### How do I share load test reports cleanly in GitHub PRs?
Every Lemmings run outputs **three formats simultaneously**: a **single self-contained HTML file** (inline SVG capacity/traffic charts + screenshots), a **GitHub-ready Markdown report** (`.md` + `.artifacts/*.jpg`), and lean **`schema_version: "2.1"` JSON** for `lemmings compare`—plus built-in S3 and TLS 1.2+ SMTP delivery (`-save-to`).

### Why is Lemmings `v2.1.0` the better choice over Gatling for modern web, API & RPC stacks?
You eliminate the JVM/Maven/Gradle toolchain, unlock free live visual triage and `lemmings compare` diffs without paying for Gatling Enterprise, keep native WebSockets & SSE + open-model pacing while upgrading to **CO-corrected dual latency**, **3-phase `lemmings capacity`**, **LB Jain's Fairness**, **zero-`protoc` gRPC Reflection**, **3-transport MCP**, and **non-blocking Chrome CDP error screenshots**. For multi-region cloud fleets using your exact same YAML plans, pair Lemmings with **[Sovereign](https://github.com/andreimerlescu/sovereign)**.

> **When Gatling still fits:** If your organization is an enterprise Java/JVM shop already paying for **Gatling Enterprise** (multi-region managed cloud generators, enterprise RBAC, and JVM-specific JMS/MQTT protocol modules) and your team prefers authoring simulations in Java/Scala/Kotlin, Gatling Enterprise is a mature commercial platform. For free, fast, self-hosted HTTP, gRPC, MCP, JSON-RPC, WebSocket, and SSE load testing, Lemmings `v2.1.0` wins hands down.

---

## Try Lemmings `v2.1.0` in 60 Seconds

```bash
# Single 24–27 MB Apache-2.0 Go binary — zero JDK, zero Maven, zero Enterprise paywall
brew tap andreimerlescu/tap && brew install lemmings
# Or: go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest

# Auto-discover your host's exact concurrency ceiling with LB skew attribution
lemmings capacity -hit https://staging.example.com/ \
  -capacity-start 2 -capacity-max 128 -lb-header X-Served-By \
  -p95-budget 500ms -max-failure-rate 0.01 \
  -unique-report -save-to ./reports
```

---

⭐ **Ditch the JVM build tax and Enterprise paywalls — [star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings)!**

**More Comparisons:** [All Tools Hub](./README.md) · [vs Apache Benchmark (`ab`)](./lemmings-vs-ab.md) · [vs Bombardier](./lemmings-vs-bombardier.md) · [vs NBomber](./lemmings-vs-nbomber.md) · [vs k6](./lemmings-vs-k6.md) · [vs Locust](./lemmings-vs-locust.md) · [vs JMeter](./lemmings-vs-jmeter.md)
