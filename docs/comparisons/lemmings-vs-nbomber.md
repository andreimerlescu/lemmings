# Lemmings vs NBomber (`v2.1.0`): Free Apache-2.0 Multi-Protocol Binary with Capacity Search & Visual Forensics vs. Commercial .NET Code-First Load Testing

[![GitHub Repo stars](https://img.shields.io/github/stars/andreimerlescu/lemmings?style=social)](https://github.com/andreimerlescu/lemmings)
[![Release: v2.1.0](https://img.shields.io/badge/version-v2.1.0-ff7edb)](../../CHANGELOG.md)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-36f9f6)](../../LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)

> **TL;DR Verdict:** **Lemmings v2.1.0 is the better choice than NBomber for HTTP web apps, REST/JSON-RPC APIs, gRPC services, MCP servers, WebSockets, and SSE streams.** NBomber requires a `.NET` SDK, C#/F# compilation boilerplate, and a **paid commercial license (~$1,500–$2,500/yr) for organizational use**—yet still lacks automated binary-search capacity discovery, coordinated-omission-corrected dual latency, load-balancer Jain's Fairness attribution, browser error screenshots, and a free live triage UI. **Lemmings v2.1.0** is **100% free under Apache-2.0 for commercial and enterprise teams**, ships as one `24–27 MB` Go binary (Homebrew or Go), natively speaks **6 protocols** (including zero-`protoc` gRPC Reflection and 3-transport MCP), includes CSV/TSV/JSONL feeders + 46 generators + `lemmings import` (cURL/HAR/OpenAPI), captures automatic Chrome CDP error screenshots, and includes a free live Admin Triage Portal plus `lemmings compare` CI regression diffing.
>
> ⭐ **Prefer free Apache-2.0 multi-protocol tooling with automated capacity discovery and visual receipts?** [Star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings).

| Quick Decision Summary | **Lemmings (`v2.1.0`)** | **NBomber** |
| --- | --- | --- |
| **Commercial License** | **100% Free — Apache-2.0** (unlimited teams, CI, commercial use) | **Paid commercial subscription** required for companies (~$1,500–$2,500/yr; free for personal/academic only) |
| **Runtime & Protocols** | Single `24–27 MB` Go binary + strict YAML (`feeders:`, 46 `{{gen}}`, `import`); **6 native protocols** (HTTP, gRPC Reflection, MCP, JSON-RPC 2.0, WS, SSE) | Requires `.NET` SDK + C#/F# project + NuGet packages; protocol-agnostic SDK (gRPC/WS/SQL require writing C# clients & stubs) |
| **Load & Diagnostics** | Closed-loop (`-vus`), open-model (`-rate`/`-rate-ramp` + **Raw & CO dual latency**), **3-phase `lemmings capacity`**, **LB Jain's Fairness**, **Chrome CDP screenshots** | Closed/open load simulations in C#; no CO dual latency, no binary-search capacity mode, no LB Jain's Fairness, no browser screenshots |
| **Install in 10 Seconds** | `brew tap andreimerlescu/tap && brew install lemmings` or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest` | `dotnet new console` + `dotnet add package NBomber` + `NBomber.Http` |

---

## Side-by-Side Feature Comparison (`Lemmings v2.1.0` vs `NBomber`)

**Legend:** ✅ **Native / Built-In** · 🟡 **Partial / Plugin / Manual** · ❌ **Not Supported**

| Advanced Capability | Lemmings (`v2.1.0`) | NBomber |
| --- | :---: | :---: |
| Automated capacity discovery (`exp → binary → confirm`) | ✅ (`lemmings capacity`, multi-terrain) | ❌ |
| Open-model arrival rate + CO-corrected dual latency | ✅ (`-rate`/`-rate-ramp`, Raw + CO latency) | 🟡 (`Simulation.Inject` open model; no CO dual latency) |
| Load-balancer attribution, replica skew & Jain's Fairness | ✅ (`-conn-mode`, `-lb-header`, Jain + skew) | ❌ |
| Native gRPC + Server Reflection (zero `.proto` / `protoc`) | ✅ (`dynamicpb` + auto-discovery) | 🟡 (must compile `.proto` C# stubs & write client) |
| Native MCP (`2025-06-18`) testing (`HTTP`, `SSE` & `stdio`) | ✅ (3 transports + auto-discovery) | ❌ |
| Native WebSockets & SSE (`TTFE` + `Last-Event-ID`) | ✅ (both native + `TTFE` p50/p95) | 🟡 (via C# client libraries / plugin packages) |
| Non-blocking pure-Go Chrome CDP error screenshots & console | ✅ (O(1) `TryReserve` dedup, zero Node.js) | ❌ |
| Hybrid real-browser Scouts alongside HTTP swarm | ✅ (`-scouts 1..8`) | ❌ |
| Strict AEAD/PFS TLS 1.2/1.3 + mTLS + `<30d` cert-expiry alerts | ✅ (zero `-tls-insecure` bypass) | 🟡 (manual `HttpClientHandler` mTLS; no cert-expiry telemetry) |
| Credential-scrubbed importer (`cURL`, `HAR 1.2`, `OpenAPI 3`) | ✅ (`lemmings import`, strips 20+ secrets) | ❌ |
| Stateful workflows (feeders, generators, `extract`, `retry`, `poll`) | ✅ (CSV/TSV/JSONL + 46 `{{gen}}`, `setup`/`teardown`, `if`, `retry`, `poll-until`) | ✅ (imperative C# / F# code + `Feed`) |
| Live authenticated triage portal (Capacity, LB, TLS & `-review`) | ✅ (free loopback HMAC UI + 4-panel modal) | ❌ (NBomber Studio is paid Enterprise add-on; no screenshot triage) |
| Built-in CLI baseline regression diff (`p95`, errors & capacity) | ✅ (`lemmings compare -max-capacity-drop`, exit `2`) | ❌ |
| Deterministic CI SLO gates (`p95`, failure, plan & capacity) | ✅ (native CLI flags, exit `2`) | ✅ (`.WithThresholds()` in C#) |
| Self-contained HTML/MD/JSON reports + S3/SMTP delivery | ✅ (HTML + inline SVG + MD + JSON + S3/SMTP) | 🟡 (HTML/MD/CSV/TXT metrics; no screenshots or S3/SMTP) |
| Native Prometheus `/metrics` scrape (cardinality-capped) | ✅ (`-observe`, 36 metrics, 999-URL cap) | 🟡 (requires separate `NBomber.Sinks.*` / OTel setup) |
| Dial-time SSRF/IMDS guard, `0600` secrets & 23 fuzz targets | ✅ (`SEC-01`–`SEC-10`, CycloneDX SBOM) | ❌ |
| Free for commercial & enterprise organizations | ✅ (Apache-2.0) | ❌ (paid Business/Enterprise license required) |

---

## Performance & Real-World Output Side by Side

Below are **verified real-world Lemmings runs (`counthis.app` and `toktail.app`)** contrasted against NBomber's documented `.NET` CLR runtime profile and what NBomber requires—or misses—on the same scenarios.

### Real Verified Lemmings Run Data (`396` Stateful Visitors · `3m0s`)

| Metric | Lemmings on `counthis.app` *(Standard Web App)* | Lemmings on `toktail.app` *(Concert Queue + 503 Chaos)* | What NBomber Requires / Captures on These Targets |
| --- | --- | --- | --- |
| **Setup Overhead** | **1 CLI command**, 0 lines of code (`-crawl -navigation links`) | **1 CLI command**, 0 lines of code | Create `.csproj`, install `NBomber` + `NBomber.Http`, manage `HttpClient` pool & per-user `CookieContainer`, compile C#, buy commercial license |
| **Visitors & Rescued Score** | `396/396` completed · **`100.0%` rescued** (`384` peak alive) | `396/396` completed · **`89.1%` rescued** (`353/396` flawless, `384` peak alive) | Tracks scenario OK/Fail counts; no built-in per-visitor rescued journey metric |
| **Visits & Throughput** | **`10,831` visits** across `10` auto-crawled routes · `60.2` visits/s avg (**`144` visits/s peak**) · `76.15 MB` | **`3,110` visits** across `4` routes · `17.3` visits/s avg (`77` visits/s peak) · `36.87 MB` | High `.NET` async throughput, but hits only routes explicitly coded in C# |
| **Origin Page Latency** | **p50 `35.8ms`** · p90 `123.8ms` · **p95 `185.4ms`** · p99 `607.8ms` · **TTFB p95 `144.5ms`** (`<= 0.5%` 4096-bin histogram) | **p50 `43.0ms`** · p90 `69.3ms` · **p95 `186.2ms`** · p99 `206.0ms` · **TTFB p95 `156.5ms`** *(isolated from queue wait)* | HdrHistogram percentiles; no side-by-side raw vs. CO-corrected latency or waiting-room isolation without custom C# state machines |
| **Waiting Room & Queueing** | `0` held | **`1,093` held** (`729` admitted, `364` died in line, **`11,685` `/queue/status` polls**, max pos `359`, mean wait `24s`, `3,026` passes) | **Must be hand-coded in C#** from scratch |
| **Error Forensics & Visual Receipts** | `0` errors · `0` dropped lifelogs | `313` HTTP `503`s (`11.4%`) → **`12` deduplicated 4-part artifacts** + **`12` Chrome CDP screenshots** (`301` deduped, `0` dropped) + JS console `404` on `/favicon.ico` | Logs HTTP status & optional error strings. **Zero screenshots, zero JS console traces, zero live Admin Triage UI** |

### Runtime & Architecture Footprint Comparison

| Dimension | Lemmings (`v2.1.0`) | NBomber |
| --- | --- | --- |
| **Binary & Runtime** | `24–27 MB` single compiled Go binary (Homebrew / Go / Release); zero runtime install | Requires `.NET 8+` SDK/runtime (~200+ MB in CI images) + NuGet restore + MSBuild compile |
| **Cost at Scale** | **$0 / year** (Apache-2.0) across unlimited developers, repos, and CI runners | **~$1,500–$2,500 / year** for organizational Business/Enterprise licenses |
| **CI Cold Start** | Instant binary execution + `-dry-run` pre-flight check | `dotnet restore` + `dotnet build` + JIT warmup |
| **Forensics & Capacity** | Built-in non-blocking pure-Go Chrome CDP forensics + 3-phase `lemmings capacity` + LB Jain's Fairness | No built-in browser forensics, binary-search capacity mode, or LB fairness engine |

| Live Admin Triage Portal (`http://localhost:4000`) | Self-Contained HTML Report with Embedded Screenshots |
| :---: | :---: |
| ![Lemmings Admin Portal — Dark Mode](../images/dashboard-dark.jpg) | ![Lemmings HTML Report](../images/report.jpg) |

---

## Conventions Translation: How NBomber Concepts Map to Lemmings (`v2.1.0`)

Moving HTTP, gRPC, WebSocket, and API tests out of compiled C# NBomber projects into Lemmings `v2.1.0` slashes hundreds of lines of boilerplate down to clean, Git-reviewable YAML:

| NBomber Convention (C#) | Lemmings (`v2.1.0`) Equivalent | Why Lemmings Is Better |
| --- | --- | --- |
| `Scenario.Create("checkout", ...)` | YAML `plans:` entry (`name: checkout`) | Readable by backend, frontend, QA, SRE, and AI agents without knowing C# |
| `Step.Run("login", ctx, ...)` | Ordered `plan:` item (`name: login`) | Built-in `stop-on-fail`, `if:`, `retry:`, `poll-until:`, `chill`, and `PlanStepReport` tables |
| `Feed.CreateCircular("users", csv)` | YAML `feeders:` (`circular`/`random`/`unique`/`per-lemming`) + 46 `{{gen}}` | Zero C# boilerplate; `os.OpenInRoot` confined and auto-redacted in reports |
| `Simulation.KeepConstant(copies: 50, ...)` | `-vus 50 -duration 60s` | Per-visitor isolated cookie jar & connection pool automatically |
| `Simulation.Inject(rate: 100, ...)` / `RampingInject` | `-rate 100/s` or `-rate-ramp 50/s:300/s -duration 60s` | Adds **side-by-side raw vs. CO-corrected dual latency** and `RateDropped` shedding |
| `GrpcChannel` + compiled `.proto` stubs | `-protocol grpc` + `grpc-method:` + `want-grpc-code:` | Zero `.proto` files via Server Reflection + safe read-only auto-discovery |
| `Response.Ok()` / `Response.Fail()` manual checks | `want-status`, `want-json`, `want-grpc-code`, `want-headers`, `want-cookies`, `want-body`, `want-selectors` | Declarative assertions + automatic `not-blank` + automatic 4-part CDP forensics on failure |
| `.WithThresholds(...)` | `-max-failure-rate`, `-p95-budget`, `-min-plan-pass-rate`, `lemmings capacity`, `lemmings compare` | Deterministic exit code `2` + built-in baseline vs. candidate regression diffing |

### Side-by-Side Example: Multi-Step Authenticated User Journey

**NBomber (C# — requires `.csproj`, NuGet packages, commercial license for work, and beware shared `HttpClient`/`CookieContainer` bugs!):**
```csharp
using NBomber.CSharp;
using NBomber.Http.CSharp;

using var httpClient = new HttpClient(new HttpClientHandler { UseCookies = true });

var scenario = Scenario.Create("returning_customer", async context =>
{
    var loginForm = new FormUrlEncodedContent(new[]
    {
        new KeyValuePair<string, string>("username", Environment.GetEnvironmentVariable("DEMO_USER")!),
        new KeyValuePair<string, string>("password", Environment.GetEnvironmentVariable("DEMO_PASS")!)
    });

    var step1 = await Step.Run("authenticate", context, async () =>
    {
        var req = Http.CreateRequest("POST", "https://staging.example.com/login").WithBody(loginForm);
        return await Http.Send(httpClient, req);
    });
    if (step1.IsError) return Response.Fail();

    var step2 = await Step.Run("view_profile", context, async () =>
    {
        var req = Http.CreateRequest("GET", "https://staging.example.com/account/profile");
        var res = await Http.Send(httpClient, req);
        var body = await res.Payload.Value.Content.ReadAsStringAsync();
        return body.Contains("Account Settings") ? res : Response.Fail();
    });

    return step2.IsError ? Response.Fail() : Response.Ok();
})
.WithLoadSimulations(Simulation.KeepConstant(copies: 40, during: TimeSpan.FromSeconds(60)));

NBomberRunner.RegisterScenarios(scenario).Run();
```
*(Sharing one `HttpClient` across 40 concurrent copies shares ONE `CookieContainer` across all 40 virtual users!)*

**Lemmings `v2.1.0` (Zero SDK, Zero Shared-Cookie Bugs, Automatic CDP Forensics, Free Apache-2.0):**

Save as `returning-customer.yaml`:
```yaml
name: returning-customer
weight: 10
stop-on-fail: true
loop: false
plan:
  - name: authenticate
    path: /login
    method: POST
    chill: 500ms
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
  - name: view-profile
    path: /account/profile
    method: GET
    want-status: 200
    want-content-type: text/html
    want-selectors: ["main", "#profile-details"]
    want-cookies:
      - name: session_id
    want-body:
      - contains: Account Settings
        not-contains: Something went wrong
```

Validate with `-dry-run`, then run with CI gates and a Browser Scout:
```bash
export DEMO_USER="player1"
export DEMO_PASS="staging-pass"
lemmings -hit https://staging.example.com/ -plan returning-customer.yaml -dry-run
lemmings \
  -hit https://staging.example.com/ \
  -plan returning-customer.yaml \
  -vus 40 -duration 60s -ramp 10s \
  -scouts 1 -min-plan-pass-rate 0.99 -max-failure-rate 0.01 -p95-budget 750ms \
  -tty=false -unique-report -save-to ./reports
```

---

## NBomber Gotchas & Pitfalls — Solved Out of the Box by Lemmings

1. **Commercial Licensing Friction for Companies**
   - **NBomber pitfall:** Free for personal/academic projects, but commercial organizations require a paid Business (~$1,500/yr) or Enterprise (~$2,500/yr) license—creating procurement friction for every team that adopts it.
   - **How Lemmings solves it:** Permissive **Apache-2.0** license with zero paywalls, plus CycloneDX 1.5 SBOM, SHA-256 checksums, and 23 fuzz targets ready for enterprise security review.
2. **Shared `HttpClient` / `CookieContainer` Cross-Session Contamination**
   - **NBomber pitfall:** Sharing one `HttpClient` across VUs silently mixes cookies between users; creating one per iteration risks `TIME_WAIT` socket exhaustion.
   - **How Lemmings solves it:** Every lemming owns an isolated RFC 6265 `InspectingJar` (bounded at 256 cookies) and clean connection pool automatically, with `-conn-mode reuse|http1|fresh` for intentional L4/L7 testing.
3. **Heavy `.NET` Toolchain & Compiled Stubs Tax**
   - **NBomber pitfall:** Non-.NET teams have to install the `.NET` SDK, restore NuGet packages, compile `.proto` stubs for gRPC, and maintain C# projects just to load-test web or RPC services.
   - **How Lemmings solves it:** One `24–27 MB` static binary (`brew install lemmings` or `go install`) with zero-`protoc` gRPC Server Reflection, 3-transport MCP, WebSockets, SSE, and `lemmings import -from curl|har|openapi`.
4. **Zero Visual Error Forensics or JS Console Capture**
   - **NBomber pitfall:** Logs status codes or C# exceptions only—zero browser screenshots and zero client-side JS crash detection.
   - **How Lemmings solves it:** Non-blocking pure-Go Chrome CDP capture automatically screenshots failing `GET` sessions in isolated incognito contexts, while `-scouts` catches client-side crashes on `200 OK` pages.
5. **No Automated Capacity Binary Search or LB Fairness Attribution**
   - **NBomber pitfall:** Leaves you manually guessing load ceilings and writing custom header parsers to inspect upstream replica skew.
   - **How Lemmings solves it:** `lemmings capacity` automates 3-phase ceiling discovery with `-max-capacity-drop` CI gating, while `-lb-header` computes **Jain's Fairness Index** and **Max Skew %** across HTTP, WS, and gRPC.
6. **No Free Live Interactive Triage UI or CLI Regression Diff**
   - **NBomber pitfall:** NBomber Studio is a paid Enterprise add-on and lacks screenshot triage or a built-in CLI baseline diff tool.
   - **How Lemmings solves it:** Every run includes a free authenticated local Admin Portal (`-review`) with live capacity/LB/TLS charts and 4-panel screenshot triage, plus `lemmings compare` in the CLI.

---

## Common Load-Testing Problems & How Lemmings Resolves Them

| Real-World Load Testing Problem | Why It Happens | How Lemmings (`v2.1.0`) Solves It Out of the Box |
| --- | --- | --- |
| **Test suites drift out of sync with APIs** | Maintaining compiled C# test projects slows down teams. | One-shot `lemmings import -from openapi\|har\|curl` (with auto secret scrubbing) + [`SKILL.md`](../../SKILL.md) for coding agents. |
| **Coordinated omission hides p99 collapse** | Closed loops pause when the server slows down. | Open-model `-rate`/`-rate-ramp` reports side-by-side **raw service latency vs. CO-corrected latency** + `RateDropped`. |
| **Hidden `200 OK` error banners & broken frontend bundles** | Protocol clients see HTTP `200` and mark green. | Automatic `not-blank`, `want-body` `not-contains`, `want-selectors`, and real-browser `-scouts N` catching JS console errors on `200 OK` responses. |
| **No repeatable way to catch capacity & p95 regressions in PRs** | Manual report eyeballing misses gradual drift. | `lemmings compare -max-p95-delta 100ms -max-failure-delta 0.01 -max-capacity-drop 2 baseline.json candidate.json` exits `2` on regressions. |
| **Accidental secret leakage or TLS misconfiguration** | Custom scripts log headers or bypass TLS checks. | Strict AEAD/PFS TLS 1.2/1.3 & mTLS (zero `-tls-insecure`), `<30d` cert-expiry warnings, mode-`0600` secret files, dial-time IMDS SSRF guard (`SEC-01`–`SEC-10`). |

---

## Getting Started with Load Testing: Frequently Asked Questions

### How do I start load testing without setting up a C#/.NET project?
Install Lemmings in one command (`brew tap andreimerlescu/tap && brew install lemmings` or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest`), import your API with `lemmings import -from openapi -in ./openapi.yaml -out ./plans/api.yaml` (or validate a live site with `-crawl -dry-run`), and run `lemmings capacity` or `-vus`/`-duration` with `-review`.

### Can Lemmings test gRPC, WebSockets, SSE, and MCP without writing C# code?
Yes—`v2.1.0` speaks **6 protocols natively**: HTTP/HTTPS, **gRPC** (dynamic protobuf via Server Reflection—zero `.proto` compilation!), **MCP (`2025-06-18`)** over Streamable HTTP, Legacy SSE & `stdio`, **JSON-RPC 2.0**, **WebSockets**, and **SSE** (`TTFE` + `Last-Event-ID`).

### Why is Lemmings `v2.1.0` the better choice over NBomber for web, API & RPC load testing?
You pay **$0** (Apache-2.0 vs. ~$1,500–$2,500/yr), install **zero runtimes**, get **6 native protocols** including zero-`protoc` gRPC Reflection and MCP, and gain **3-phase `lemmings capacity`**, **CO-corrected dual latency**, **LB Jain's Fairness**, **non-blocking Chrome CDP screenshots**, and a **free live Admin Triage Portal**.

> **When NBomber still fits:** If you are a `.NET` shop load-testing in-process non-HTTP/non-RPC resources—such as raw SQL/PostgreSQL connection pools, RabbitMQ/Kafka brokers, MQTT streams, or custom C# domain assemblies directly inside xUnit/NUnit—NBomber's `.NET` SDK is built for that workflow. For HTTP, gRPC, MCP, JSON-RPC, WebSocket, and SSE load testing, Lemmings is free commercially, faster to adopt, and far richer in diagnostics.

---

## Try Lemmings `v2.1.0` in 60 Seconds

```bash
# 100% free Apache-2.0 single binary — zero .NET SDK or license keys
brew tap andreimerlescu/tap && brew install lemmings
# Or: go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest

# Auto-discover your host's exact concurrency ceiling
lemmings capacity -hit https://staging.example.com/ \
  -capacity-start 2 -capacity-max 128 -p95-budget 500ms -max-failure-rate 0.01 \
  -save-to ./reports

# Or run the bundled Neon Arcade demo (HTTP + gRPC + MCP + WS + SSE)
git clone https://github.com/andreimerlescu/lemmings.git && cd lemmings
make demo-grpc       # Terminal 1
make run-capacity    # Terminal 2 — open http://localhost:4000/#token=...
```

---

⭐ **Zero commercial paywalls, zero SDK tax, 6 native protocols, full visual receipts. [Star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings)!**

**More Comparisons:** [All Tools Hub](./README.md) · [vs Apache Benchmark (`ab`)](./lemmings-vs-ab.md) · [vs Bombardier](./lemmings-vs-bombardier.md) · [vs k6](./lemmings-vs-k6.md) · [vs Gatling](./lemmings-vs-gatling.md) · [vs Locust](./lemmings-vs-locust.md) · [vs JMeter](./lemmings-vs-jmeter.md)
