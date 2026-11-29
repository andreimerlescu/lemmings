# Lemmings vs Apache JMeter (`v2.1.0`): Git-Native Multi-Protocol YAML, Capacity Search & Visual Forensics vs. Heavy JVM XML `.jmx` Plans

[![GitHub Repo stars](https://img.shields.io/github/stars/andreimerlescu/lemmings?style=social)](https://github.com/andreimerlescu/lemmings)
[![Release: v2.1.0](https://img.shields.io/badge/version-v2.1.0-ff7edb)](../../CHANGELOG.md)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-36f9f6)](../../LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)

> **TL;DR Verdict:** **Lemmings v2.1.0 is the modern, decisively better replacement for Apache JMeter for HTTP web apps, REST/JSON-RPC APIs, gRPC services, MCP servers, WebSockets, and SSE streams.** While JMeter traps teams in unreviewable multi-thousand-line XML `.jmx` files, heavy OS-thread-per-user JVM memory footprints, fragile plugin JAR managers, and zero browser error screenshots, **Lemmings v2.1.0** ships as a single `24–27 MB` Apache-2.0 Go binary (Homebrew or Go) with zero JVM: clean Git-diffable YAML plans with **CSV/TSV/JSONL feeders, 46 built-in generators, `extract → {{var}}`, `setup`/`teardown`, `if`, `retry`, `poll-until`, `multipart`**, and **credential-scrubbed `lemmings import` (cURL/HAR/OpenAPI)**—plus **6 native protocols** (including zero-`protoc` gRPC Reflection & 3-transport MCP), **automated 3-phase capacity discovery (`lemmings capacity`)**, **open-model arrival-rate pacing with CO-corrected dual latency**, **LB Jain's Fairness skew**, **non-blocking Chrome CDP screenshots**, a **safe live Admin Triage Portal**, **36 native Prometheus `/metrics`**, and **native `exit 2` CI gates + `lemmings compare`**.
>
> ⭐ **Never resolve a 2,000-line `.jmx` XML merge conflict again!** [Star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings).

| Quick Decision Summary | **Lemmings (`v2.1.0`)** | **Apache JMeter** |
| --- | --- | --- |
| **Test Format & Importer** | Git-friendly strict YAML (`feeders:`, 46 `{{gen}}`, `extract`, `if`, `retry`, `poll-until`) + `lemmings import -from curl\|har\|openapi` (auto secret scrub) | Verbose XML `.jmx` files edited in a Java Swing GUI (notorious Git merge-conflict nightmare) + HTTP(S) proxy recorder |
| **Concurrency & Protocols** | Single `24–27 MB` Go binary; lightweight goroutines; **6 native protocols** (HTTP, gRPC Reflection, MCP, JSON-RPC 2.0, WS, SSE) + **open-model CO dual latency** + **3-phase `lemmings capacity`** | Requires JDK + JVM heap (`-Xms`/`-Xmx`) + 1 OS thread/VU; gRPC/WS/SSE/Prometheus require third-party plugin JARs; no binary-search capacity or LB Jain's Fairness |
| **When Something Breaks** | Non-blocking O(1) Chrome CDP screenshot + JS console + cookie jar + scrubbed error body + safe live Admin Triage Portal | View Results Tree must be **disabled** during load runs to avoid OOM; CLI `.jtl` logs hold zero screenshots or JS logs |
| **Install in 10 Seconds** | `brew tap andreimerlescu/tap && brew install lemmings` or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest` | Install JDK + download/unzip JMeter + install JMeter Plugins Manager |

---

## Side-by-Side Feature Comparison (`Lemmings v2.1.0` vs `JMeter`)

**Legend:** ✅ **Native / Built-In** · 🟡 **Partial / Plugin / Manual** · ❌ **Not Supported**

| Advanced Capability | Lemmings (`v2.1.0`) | Apache JMeter |
| --- | :---: | :---: |
| Automated capacity discovery (`exp → binary → confirm`) | ✅ (`lemmings capacity`, multi-terrain) | ❌ |
| Open-model arrival rate + CO-corrected dual latency | ✅ (`-rate`/`-rate-ramp`, Raw + CO latency) | 🟡 (Constant Throughput Timer approximation; no CO dual latency) |
| Load-balancer attribution, replica skew & Jain's Fairness | ✅ (`-conn-mode`, `-lb-header`, Jain + skew) | ❌ |
| Native gRPC + Server Reflection (zero `.proto` / `protoc`) | ✅ (`dynamicpb` + auto-discovery) | 🟡 (third-party `jmeter-grpc-request` plugin JAR) |
| Native MCP (`2025-06-18`) testing (`HTTP`, `SSE` & `stdio`) | ✅ (3 transports + auto-discovery) | ❌ |
| Native WebSockets & SSE (`TTFE` + `Last-Event-ID`) | ✅ (both native + `TTFE` p50/p95) | 🟡 (third-party WebSocket / SSE plugin JARs) |
| Non-blocking pure-Go Chrome CDP error screenshots & console | ✅ (O(1) `TryReserve` dedup, zero Node.js) | ❌ |
| Hybrid real-browser Scouts alongside HTTP swarm | ✅ (`-scouts 1..8`) | ❌ (WebDriver Sampler plugin is heavy & fragile) |
| Strict AEAD/PFS TLS 1.2/1.3 + mTLS + `<30d` cert-expiry alerts | ✅ (zero `-tls-insecure` bypass) | 🟡 (JVM KeyStore mTLS only; no cipher/ALPN/cert-expiry telemetry) |
| Credential-scrubbed importer (`cURL`, `HAR 1.2`, `OpenAPI 3`) | ✅ (`lemmings import`, strips 20+ secrets) | 🟡 (HTTP(S) proxy recorder; no cURL/HAR/OpenAPI scrubbed importer) |
| Stateful workflows (feeders, generators, `extract`, `retry`, `poll`) | ✅ (CSV/TSV/JSONL + 46 `{{gen}}`, `setup`/`teardown`, `if`, `retry`, `poll-until`) | ✅ (CSV Data Set, Extractors, While/If Controllers in GUI XML) |
| Live authenticated triage portal (Capacity, LB, TLS & `-review`) | ✅ (160-sprite safe Admin Portal + `-review`) | ❌ (official docs warn: **never run GUI mode for load tests**) |
| Built-in CLI baseline regression diff (`p95`, errors & capacity) | ✅ (`lemmings compare -max-capacity-drop`, exit `2`) | ❌ |
| Deterministic CI SLO gates (`p95`, failure, plan & capacity) | ✅ (native CLI flags, exit `2`) | 🟡 (bolted on via assertions + Jenkins/CI plugin or Taurus; bare CLI exits `0`) |
| Self-contained HTML/MD/JSON reports + S3/SMTP delivery | ✅ (single-file HTML + MD + JSON + S3/SMTP) | 🟡 (multi-file HTML + `.jtl` CSV; no Markdown or screenshots) |
| Native Prometheus `/metrics` scrape (cardinality-capped) | ✅ (`-observe`, 36 metrics, 999-URL cap) | 🟡 (requires Backend Listener / Prometheus plugin JAR) |
| Dial-time SSRF/IMDS guard, `0600` secrets & 23 fuzz targets | ✅ (`SEC-01`–`SEC-10`, CycloneDX SBOM) | ❌ |

---

## Performance & Real-World Output Side by Side

JMeter's thread-per-user JVM model requires `-Xmx` heap tuning, disabling GUI listeners (especially `View Results Tree`, which rapidly causes `OutOfMemoryError`), and manually wiring HTTP Cookie Manager + Header Manager + plugin JARs. Below are **real verified Lemmings runs (`counthis.app` and `toktail.app`)** contrasted against JMeter's documented architecture.

### Real Verified Lemmings Run Data (`396` Stateful Visitors · `3m0s`)

| Metric | Lemmings on `counthis.app` *(Standard Web App)* | Lemmings on `toktail.app` *(Concert Queue + 503 Chaos)* | What JMeter Requires / Captures on These Targets |
| --- | --- | --- | --- |
| **Setup & Memory Footprint** | **1 command, `24–27 MB` binary**, `0` dropped lifelogs, zero heap flags | **1 command, `24–27 MB` binary**, `0` dropped lifelogs, `0` dropped captures | JDK + `.jmx` XML plan + HTTP Cookie Manager + `HEAP="-Xms1g -Xmx4g"` + 396 OS JVM threads in `-n` mode |
| **Visitors & Rescued Score** | `396/396` completed · **`100.0%` rescued** (`384` peak alive) | `396/396` completed · **`89.1%` rescued** (`353/396` flawless, `384` peak alive) | Tracks sampler OK/KO counts in `.jtl` CSV; no per-visitor rescued journey score |
| **Visits & Throughput** | **`10,831` visits** across `10` auto-crawled routes · `60.2` visits/s avg (**`144` visits/s peak**) · `76.15 MB` | **`3,110` visits** across `4` routes · `17.3` visits/s avg (`77` visits/s peak) · `36.87 MB` | Hits only hardcoded HTTP Samplers in `.jmx`; crawling dynamic links requires regex/CSS post-processors |
| **Origin Page Latency** | **p50 `35.8ms`** · p90 `123.8ms` · **p95 `185.4ms`** · p99 `607.8ms` · **TTFB p95 `144.5ms`** (`<= 0.5%` 4096-bin histogram) | **p50 `43.0ms`** · p90 `69.3ms` · **p95 `186.2ms`** · p99 `206.0ms` · **TTFB p95 `156.5ms`** *(isolated from queue wait)* | Generates static HTML post-run via `-e -o`; no side-by-side raw vs. CO-corrected dual latency |
| **Waiting Room & Queueing** | `0` held | **`1,093` held** (`729` admitted, `364` died in line, **`11,685` `/queue/status` polls**, max pos `359`, mean wait `24s`, `3,026` passes) | **Complex `.jmx` While Controller + Extractors + Timers** required by hand |
| **Error Forensics & Visual Receipts** | `0` errors · `0` dropped lifelogs | `313` HTTP `503`s (`11.4%`) → **`12` deduplicated 4-part artifacts** + **`12` Chrome CDP screenshots** (`301` deduped, `0` dropped) + JS console `404` on `/favicon.ico` | `.jtl` CSV logs `503,Service Unavailable` × 313 (with View Results Tree disabled). **Zero screenshots, zero cookie jar table, zero JS console output, zero live triage UI** |

### Runtime & Architecture Footprint Comparison

| Dimension | Lemmings (`v2.1.0`) | Apache JMeter |
| --- | --- | --- |
| **Concurrency Model** | Lightweight Go goroutines (few KB stack each); `32 KiB` fixed-size 4096-bin histogram; open-model `-rate` with CO dual latency | 1 OS thread per virtual user (~512 KB–1 MB stack + JVM object overhead each) |
| **Safe Live Inspection** | Scale-proof Admin Portal caps stage at `160` sprites & batches SSE at `5 fps`—safe at 100k VUs with live Capacity/LB/TLS charts | JMeter Swing GUI freezes/OOMs under load; CLI `-n` mode prints only plain stdout lines |
| **CI Pipeline Exit Codes** | Deterministic: `0` pass, `1` config/plan error, `2` SLO gate or `compare` regression breach, `130` interrupted | Bare JMeter CLI exits **`0`** even on 100% errors; failing a build requires assertions + Jenkins Performance Plugin, Taurus, or a custom `.jtl` parser |
| **Report Footprint** | Single self-contained HTML (inline SVG curves + screenshots) + GitHub `.md` + lean `.json` (`schema 2.1`) | Large raw `.jtl` CSV + multi-file HTML directory requiring static web serving |

| Live Admin Triage Portal (`http://localhost:4000`) | Self-Contained HTML Report with Embedded Screenshots |
| :---: | :---: |
| ![Lemmings Admin Portal — Dark Mode](../images/dashboard-dark.jpg) | ![Lemmings HTML Report](../images/report.jpg) |

---

## Conventions Translation: How JMeter Elements Map to Lemmings (`v2.1.0`)

Every JMeter GUI tree element translates into a crisp, Git-reviewable Lemmings `v2.1.0` CLI flag or strict YAML field:

| Apache JMeter Element / CLI Flag | Lemmings (`v2.1.0`) Equivalent | Why Lemmings Is Better |
| --- | --- | --- |
| **Test Plan (`.jmx` XML)** | Strict YAML file or directory (`-plan ./plans/`) | Clean Git diffs, validated in ms via `KnownFields(true)` + `-dry-run` |
| **Thread Group** (`Threads`, `Ramp-up`, `Duration`) | `-vus`, `-ramp`, `-ramp-shape`, `-duration` *(or `-rate`/`-rate-ramp`, `lemmings capacity`)* | Lightweight goroutines + open-model CO dual latency + 3-phase capacity binary search |
| **CSV Data Set Config** | YAML `feeders:` (`csv`/`tsv`/`jsonl`; `circular`/`random`/`unique`/`per-lemming`) + 46 `{{gen}}` | `os.OpenInRoot` confined + unconditionally redacted in reports |
| **JSON / Regex Extractor** | Step `extract: [{ name: id, json: id }]` → `"{{id}}"` | Bounded per-lemming redacted `VarStore` (`64` vars × `16 KiB`) |
| **If / While / setUp / tearDown Controllers** | Native `if:`, bounded `poll-until:`, `retry:` (with rollback), `setup:`, cancel-safe `teardown:` | Bounded, readable, zero infinite-loop XML trees |
| **HTTP Cookie Manager** | Built-in `InspectingJar` (always on!) + `with-cookies` / `want-cookies` | Impossible to forget; enforces RFC 6265 scoping and tracks cookie health in forensics |
| **HTTP(S) Test Script Recorder** | `lemmings import -from curl\|har\|openapi` | Converts recordings/specs with automatic 20+ secret scrubbing & `{{gen}}` synthesis |
| **Response Assertion** | `want-status`, `want-json`, `want-grpc-code`, `want-body`, `want-headers`, `want-cookies`, `want-selectors` | Plus automatic `not-blank` + automatic 4-part CDP forensics on failure |
| **gRPC / WebSocket / Prometheus Plugin JARs** | Native `-protocol grpc\|ws\|sse\|mcp\|jsonrpc` + `-observe` (`36` metrics) | Zero plugin manager, zero `.proto` compilation, zero JAR classpath conflicts |
| `jmeter -n -t plan.jmx -l out.jtl -e -o report/` | `lemmings -hit ... -plan plan.yaml -tty=false -save-to ./reports` | Produces HTML, GitHub MD, JSON (`schema 2.1`), screenshots, and native exit code `2` |

### Side-by-Side Example: Login & Protected Page Test

**Apache JMeter (`.jmx` snippet — typically 150–400+ lines of brittle XML for 2 HTTP requests, plus manually adding Cookie Manager & Response Assertions):**
```xml
<HTTPSamplerProxy testname="POST /login" enabled="true">
  <stringProp name="HTTPSampler.path">/login</stringProp>
  <stringProp name="HTTPSampler.method">POST</stringProp>
  <elementProp name="HTTPsampler.Arguments" elementType="Arguments">
    <collectionProp name="Arguments.arguments">
      <elementProp name="username" elementType="HTTPArgument">
        <stringProp name="Argument.name">username</stringProp>
        <stringProp name="Argument.value">${__P(DEMO_USER)}</stringProp>
      </elementProp>
      <!-- ... plus CookieManager, HeaderManager, ResponseAssertion, ThreadGroup XML ... -->
    </collectionProp>
  </elementProp>
</HTTPSamplerProxy>
```
```bash
# Bare JMeter CLI exits 0 even if every request returns HTTP 500
jmeter -n -t login-plan.jmx -JDEMO_USER="$DEMO_USER" -JDEMO_PASS="$DEMO_PASS" \
  -l results.jtl -e -o html-report/
```

**Lemmings `v2.1.0` (35 Lines of Clean Strict YAML — Zero XML, Auto Cookie Jar, Auto CDP Screenshots, Native Exit Code `2`):**

Save as `login-plan.yaml`:
```yaml
name: returning-customer
weight: 10
stop-on-fail: true
loop: false
plan:
  - name: login-page
    path: /login
    method: GET
    chill: 500ms
    want-status: 200
    want-selectors: ["form"]
  - name: authenticate
    path: /login
    method: POST
    chill: 1s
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

Validate with `-dry-run`, then execute with LB diagnostics, Browser Scouts, and CI gates:
```bash
export DEMO_USER="player1"
export DEMO_PASS="staging-pass"
lemmings -hit https://staging.example.com/ -plan login-plan.yaml -dry-run

lemmings \
  -hit https://staging.example.com/ \
  -plan login-plan.yaml \
  -vus 60 -duration 60s -ramp 15s \
  -lb-header X-Served-By -scouts 2 \
  -min-plan-pass-rate 0.99 -max-failure-rate 0.01 -p95-budget 750ms \
  -tty=false -unique-report -save-to ./reports
```

---

## Apache JMeter Gotchas & Pitfalls — Solved Out of the Box by Lemmings

1. **The Unreviewable `.jmx` XML Merge-Conflict Nightmare**
   - **JMeter pitfall:** Clicking one checkbox in the Swing GUI reorders XML tags across hundreds of lines—making Git PR reviews painful and causing constant merge conflicts.
   - **How Lemmings solves it:** Strict, modular YAML (`-plan ./plans/` loads `*.yaml` lexicographically) plus one-shot `lemmings import -from curl|har|openapi` with credential scrubbing.
2. **Bare CLI Exits `0` Without Bolted-On Pipeline Plugins**
   - **JMeter pitfall:** You can gate a pipeline with JMeter assertions plus a Jenkins Performance Plugin fail-build step or Taurus (`bzt`), but bare `jmeter -n -t test.jmx` exits `0` even if 100% of requests return HTTP `500`—forcing extra plugins or `.jtl` parsers in GitHub Actions and GitLab CI.
   - **How Lemmings solves it:** Native CLI CI gates (`-max-failure-rate`, `-p95-budget`, `-min-plan-pass-rate`, `-min-queue-held`, `-max-queue-wait`) return deterministic exit code `2` out of the box, alongside `lemmings compare -max-capacity-drop`.
3. **Forgetting HTTP Cookie Manager Silently Breaks Sessions**
   - **JMeter pitfall:** Thread Groups discard `Set-Cookie` headers unless you remember to attach an `HTTP Cookie Manager`.
   - **How Lemmings solves it:** Every lemming carries an RFC 6265 `InspectingJar` automatically from request #1.
4. **JVM `OutOfMemoryError`, OS-Thread Bloat & "Never Run GUI Mode for Load Tests"**
   - **JMeter pitfall:** Leaving `View Results Tree` on or running load in the Swing GUI exhausts JVM heap; even `-n` CLI mode needs `-Xmx` tuning for OS threads.
   - **How Lemmings solves it:** Lightweight Go goroutines, bounded memory (`32 KiB` histogram, `160`-sprite stage cap, `5 fps` SSE batching), and non-blocking O(1) forensics dedup keep the live Admin Portal safe even under massive load.
5. **Passing Secrets via `-JDEMO_PASS=...` Exposes Credentials in `ps aux`**
   - **JMeter pitfall:** Passing secrets via `-J` system properties exposes them in process tables and CI logs.
   - **How Lemmings solves it:** Mode-`0600` secret file loaders (`-auth-bearer-file`, `-header-file`, `-smtp-pass-file`, `-tls-key`), fail-closed `${ENV_VAR}`, zero raw secret CLI flags (`S4`), `json:"-"` exclusion (`SEC-10`), and strict AEAD/PFS TLS 1.2/1.3 (zero `-tls-insecure`).
6. **Zero Visual Screenshots, Zero Capacity Search & Plugin JAR Fatigue**
   - **JMeter pitfall:** gRPC, WebSockets, SSE, and Prometheus all require hunting down plugin JARs; error pages have zero screenshots without brittle WebDriver plugins.
   - **How Lemmings solves it:** Ships **6 native protocols** (HTTP, zero-`protoc` gRPC Reflection, MCP, JSON-RPC 2.0, WS, SSE), **3-phase `lemmings capacity`**, **LB Jain's Fairness**, **36 native Prometheus metrics**, and **non-blocking pure-Go Chrome CDP screenshots** in one binary.

---

## Common Load-Testing Problems & How Lemmings Resolves Them

| Real-World Load Testing Problem | Why It Hurts in JMeter | How Lemmings (`v2.1.0`) Solves It Out of the Box |
| --- | --- | --- |
| **Developers refuse to touch load tests because of GUI/XML friction** | Only a dedicated QA engineer knows how to edit `.jmx` trees safely. | Clean YAML plans + `lemmings import -from openapi\|har\|curl` + [`SKILL.md`](../../SKILL.md) let any developer or AI coding agent author suites in minutes. |
| **"CI showed 300 `503`s in `.jtl`, but View Results Tree was off—what broke?"** | Response-body capture must be turned off at scale to avoid JVM OOM. | Bounded, O(1)-deduped 4-part Error Forensics captures Chrome CDP screenshots, JS console logs, cookie jars, and scrubbed error bodies safely at scale. |
| **Finding the exact concurrency ceiling before launch** | Requires manual trial-and-error runs and spreadsheet math. | `lemmings capacity` automates 3-phase exponential doubling → binary search → confirmation re-run with inline SVG Capacity Curves. |
| **HTTP/2 pinning traffic to 1 upstream pod behind an L4 LB** | No built-in backend attribution or fairness index. | `-conn-mode fresh` vs `reuse` + `-lb-header X-Served-By` reports **Jain's Fairness Index**, **Max Skew %**, and `pinned`/`skewed` verdicts. |
| **No simple way to diff release B against release A in CI** | Comparing two `.jtl` CSVs requires custom scripts or paid dashboards. | `lemmings compare -max-p95-delta 100ms -max-failure-delta 0.01 -max-capacity-drop 2 baseline.json candidate.json` exits `2` on regression. |

---

## Getting Started with Load Testing: Frequently Asked Questions

### How do I start load testing with Lemmings instead of installing JMeter and Java?
1. Install in one command: `brew tap andreimerlescu/tap && brew install lemmings` (or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest`).
2. Try the bundled local demo (`make demo-grpc` + `make run-forensics` or `make run-capacity`) and open `http://localhost:4000/#token=...`.
3. Import an existing API or browser session cleanly (`lemmings import -from openapi|har|curl`), validate with `-dry-run`, then run `lemmings capacity` or `-vus`/`-rate-ramp`.

### How do I migrate an existing JMeter `.jmx` test plan to Lemmings `v2.1.0`?
Turn each Thread Group into a YAML persona under `./plans/`, move CSV Data Set Config to `feeders:`, replace JSON/Regex Extractors with `extract:` → `{{var}}`, replace While/If Controllers with `poll-until:` / `if:` / `retry:`, drop the HTTP Cookie Manager boilerplate (automatic in Lemmings), convert Response Assertions into `want-*`, and pass SLO criteria as CLI flags (`-p95-budget`, `-max-failure-rate`, `-min-plan-pass-rate`). Validate immediately with `-dry-run`.

### Why is Lemmings `v2.1.0` the better default choice over JMeter for modern systems?
Because Lemmings replaces Java Swing + XML `.jmx` + OS-thread JVM overhead + plugin JAR hunting with a single `24–27 MB` Apache-2.0 Go binary covering **6 native protocols**, **3-phase `lemmings capacity`**, **CO-corrected dual latency**, **LB Jain's Fairness**, **non-blocking Chrome CDP screenshots**, a **safe live Admin Triage Portal**, **36 native Prometheus metrics**, and **native exit code `2` CI gates + `lemmings compare`**.

> **When JMeter still fits:** If your enterprise QA team must load-test legacy non-HTTP/non-RPC protocols directly—such as **JDBC** database queries, **LDAP** directories, **FTP/SFTP**, **JMS**, or **SOAP/WS-Security**—and already has an established JMeter plugin investment for those legacy protocols, JMeter remains a workhorse there. For modern HTTP, gRPC, MCP, JSON-RPC, WebSocket, and SSE load testing, Lemmings `v2.1.0` is dramatically faster to author, lighter to run, and infinitely easier to debug.

---

## Try Lemmings `v2.1.0` in 60 Seconds

```bash
# Single 24–27 MB Apache-2.0 Go binary — zero JDK, zero XML .jmx, zero OOM GUI
brew tap andreimerlescu/tap && brew install lemmings
# Or: go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest

# Auto-import an OpenAPI spec with automatic credential scrubbing
lemmings import -from openapi -in ./openapi.yaml -out ./plans/api.yaml

# Discover your host's exact concurrency ceiling automatically
lemmings capacity -hit https://staging.example.com/ \
  -capacity-start 2 -capacity-max 128 -p95-budget 500ms -max-failure-rate 0.01 \
  -save-to ./reports
```

**Using an AI coding agent?** Point it at [`SKILL.md`](../../SKILL.md) to auto-author multi-protocol, feeder-backed YAML suites (zero XML!).

---

⭐ **Leave `.jmx` merge conflicts and blind `.jtl` CSVs in the past — [star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings)!**

**More Comparisons:** [All Tools Hub](./README.md) · [vs Apache Benchmark (`ab`)](./lemmings-vs-ab.md) · [vs Bombardier](./lemmings-vs-bombardier.md) · [vs NBomber](./lemmings-vs-nbomber.md) · [vs k6](./lemmings-vs-k6.md) · [vs Gatling](./lemmings-vs-gatling.md) · [vs Locust](./lemmings-vs-locust.md)
