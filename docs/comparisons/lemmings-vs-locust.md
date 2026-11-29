# Lemmings vs Locust (`v2.1.0`): Multi-Core Multi-Protocol Go, Capacity Search & Visual Forensics vs. Python GIL Load Scripts

[![GitHub Repo stars](https://img.shields.io/github/stars/andreimerlescu/lemmings?style=social)](https://github.com/andreimerlescu/lemmings)
[![Release: v2.1.0](https://img.shields.io/badge/version-v2.1.0-ff7edb)](../../CHANGELOG.md)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-36f9f6)](../../LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)

> **TL;DR Verdict:** **Lemmings v2.1.0 is the faster, deeper, and far easier-to-operate load tester than Locust for HTTP, gRPC, MCP, JSON-RPC 2.0, WebSockets, and SSE.** While Locust runs inside Python + `gevent` (1 CPU core per process due to the GIL, requiring `--processes -1` `fork()` multi-process orchestration on Linux/macOS—not supported on Windows—plus `FastHttpUser` rewrites) and provides an unauthenticated metrics-only Web UI with zero error screenshots, zero open-model CO dual latency, zero capacity binary search, and zero CLI baseline diffing, **Lemmings v2.1.0** saturates every CPU core natively from one `24–27 MB` Apache-2.0 Go binary across Linux, macOS, and Windows—adding **6 native protocols** (HTTP, zero-`protoc` gRPC Reflection, 3-transport MCP, JSON-RPC 2.0, WS, SSE `TTFE`), **3-phase `lemmings capacity`**, **open-model `-rate`/`-rate-ramp` with CO-corrected dual latency**, **LB Jain's Fairness skew**, **CSV/TSV/JSONL feeders + 46 generators + `lemmings import`**, **non-blocking Chrome CDP screenshots**, a **hardened HMAC Admin Triage Portal**, and **`lemmings compare` CI regression diffing**.
>
> ⭐ **Ready to upgrade from Python GIL workarounds and blind Failures tables to multi-core Go with visual receipts?** [Star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings).

| Quick Decision Summary | **Lemmings (`v2.1.0`)** | **Locust** |
| --- | --- | --- |
| **Concurrency & Runtime** | Compiled Go goroutines across all CPU cores in 1 process (Linux/macOS/Windows) — single `24–27 MB` binary | Python + `gevent` (1 core/process GIL; scales across cores on Linux/macOS via `--processes -1` `fork()`, unsupported on Windows) |
| **Protocols & Load Modes** | **6 native:** HTTP, **gRPC + Reflection**, **MCP**, JSON-RPC 2.0, WS, SSE (`TTFE`) + **open-model `-rate` (Raw + CO dual latency)** + **3-phase `lemmings capacity`** | HTTP closed-loop users by default; gRPC/WS/SSE require custom Python `User` classes & plugins; no CO dual latency or binary-search capacity |
| **When Something Breaks** | Non-blocking O(1) Chrome CDP screenshot + JS console + cookie jar + scrubbed error body + authenticated 4-panel Triage Modal (`-review`) | Exception/status string counted in Locust's unauthenticated Failures tab (zero screenshots, zero JS logs, zero triage) |
| **Install in 10 Seconds** | `brew tap andreimerlescu/tap && brew install lemmings` or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest` | `python3 -m venv .venv && pip install locust` |

---

## Side-by-Side Feature Comparison (`Lemmings v2.1.0` vs `Locust`)

**Legend:** ✅ **Native / Built-In** · 🟡 **Partial / Plugin / Manual** · ❌ **Not Supported**

| Advanced Capability | Lemmings (`v2.1.0`) | Locust |
| --- | :---: | :---: |
| Automated capacity discovery (`exp → binary → confirm`) | ✅ (`lemmings capacity`, multi-terrain) | ❌ |
| Open-model arrival rate + CO-corrected dual latency | ✅ (`-rate`/`-rate-ramp`, Raw + CO latency) | ❌ (closed-loop users; per-user pacing only) |
| Load-balancer attribution, replica skew & Jain's Fairness | ✅ (`-conn-mode`, `-lb-header`, Jain + skew) | ❌ |
| Native gRPC + Server Reflection (zero `.proto` / `protoc`) | ✅ (`dynamicpb` + auto-discovery) | 🟡 (custom `User` wrapping `grpcio` + compiled `_pb2.py` stubs) |
| Native MCP (`2025-06-18`) testing (`HTTP`, `SSE` & `stdio`) | ✅ (3 transports + auto-discovery) | ❌ |
| Native WebSockets & SSE (`TTFE` + `Last-Event-ID`) | ✅ (both native + `TTFE` p50/p95) | 🟡 (custom Python clients / `locust-plugins`) |
| Non-blocking pure-Go Chrome CDP error screenshots & console | ✅ (O(1) `TryReserve` dedup, zero Node.js) | ❌ |
| Hybrid real-browser Scouts alongside HTTP swarm | ✅ (`-scouts 1..8`) | ❌ |
| Strict AEAD/PFS TLS 1.2/1.3 + mTLS + `<30d` cert-expiry alerts | ✅ (zero `-tls-insecure` bypass) | 🟡 (`requests` cert tuple only; no cipher/ALPN/expiry telemetry) |
| Credential-scrubbed importer (`cURL`, `HAR 1.2`, `OpenAPI 3`) | ✅ (`lemmings import`, strips 20+ secrets) | 🟡 (third-party external converters only) |
| Stateful workflows (feeders, generators, `extract`, `retry`, `poll`) | ✅ (CSV/TSV/JSONL + 46 `{{gen}}`, `setup`/`teardown`, `if`, `retry`, `poll-until`) | ✅ (imperative Python `locustfile.py`) |
| Live authenticated triage portal (Capacity, LB, TLS & `-review`) | ✅ (loopback HMAC + CSP + CSRF, 4-panel triage) | 🟡 (metrics/charts UI `:8089`; unauthenticated by default, no screenshots/triage) |
| Built-in CLI baseline regression diff (`p95`, errors & capacity) | ✅ (`lemmings compare -max-capacity-drop`, exit `2`) | ❌ |
| Deterministic CI SLO gates (`p95`, failure, plan & capacity) | ✅ (native CLI flags, exit `2`) | 🟡 (requires custom `@events.quitting` Python hook) |
| Self-contained HTML/MD/JSON reports + S3/SMTP delivery | ✅ (HTML + inline SVG + MD + JSON + S3/SMTP) | 🟡 (HTML + CSV stats only; no Markdown or screenshots) |
| Native Prometheus `/metrics` scrape (cardinality-capped) | ✅ (`-observe`, 36 metrics, 999-URL cap) | 🟡 (requires `locust-plugins` / custom Flask endpoint) |
| Dial-time SSRF/IMDS guard, `0600` secrets & 23 fuzz targets | ✅ (`SEC-01`–`SEC-10`, CycloneDX SBOM) | ❌ |

---

## Performance & Real-World Output Side by Side

Locust's classic operational surprise is hitting **100% CPU on 1 core** with default `HttpUser` (`requests`), forcing rewrites to `FastHttpUser` (`geventhttpclient`) and `--processes -1` multi-process `fork()` orchestration (Linux/macOS only). Lemmings uses compiled Go goroutines across every core natively—and ships far deeper real-world telemetry.

### Real Verified Lemmings Run Data (`396` Stateful Visitors · `3m0s`)

| Metric | Lemmings on `counthis.app` *(Standard Web App)* | Lemmings on `toktail.app` *(Concert Queue + 503 Chaos)* | What Locust Requires / Captures on These Targets |
| --- | --- | --- | --- |
| **Execution Footprint** | **1 Go binary, 1 process**, all CPU cores utilized natively (`0` dropped lifelogs) | **1 Go binary, 1 process** (`0` dropped lifelogs, `0` dropped captures) | Python venv + `locustfile.py`; single-process `HttpUser` approaches Python GIL saturation under TLS & HTML parsing and requires `--processes` / `--worker` multi-process fanout |
| **Visitors & Rescued Score** | `396/396` completed · **`100.0%` rescued** (`384` peak alive) | `396/396` completed · **`89.1%` rescued** (`353/396` flawless, `384` peak alive) | Reports aggregate RPS & failure %; no per-visitor rescued journey score or notable-user trails |
| **Visits & Throughput** | **`10,831` visits** across `10` auto-crawled routes · `60.2` visits/s avg (**`144` visits/s peak**) · `76.15 MB` | **`3,110` visits** across `4` routes · `17.3` visits/s avg (`77` visits/s peak) · `36.87 MB` | Only visits hardcoded `@task` routes unless you add BeautifulSoup/lxml parsing (increasing Python CPU cost) |
| **Origin Page Latency** | **p50 `35.8ms`** · p90 `123.8ms` · **p95 `185.4ms`** · p99 `607.8ms` · **TTFB p95 `144.5ms`** (`<= 0.5%` 4096-bin histogram) | **p50 `43.0ms`** · p90 `69.3ms` · **p95 `186.2ms`** · p99 `206.0ms` · **TTFB p95 `156.5ms`** *(isolated from queue wait)* | Closed-loop users suffer coordinated omission under stalls; GIL scheduling jitter inflates client p99 when CPU nears 90% |
| **Waiting Room & Queueing** | `0` held | **`1,093` held** (`729` admitted, `364` died in line, **`11,685` `/queue/status` polls**, max pos `359`, mean wait `24s`, `3,026` passes) | **Must be hand-coded in Python** |
| **Error Forensics & Visual Receipts** | `0` errors · `0` dropped lifelogs | `313` HTTP `503`s (`11.4%`) → **`12` deduplicated 4-part artifacts** + **`12` Chrome CDP screenshots** (`301` deduped, `0` dropped) + JS console `404` on `/favicon.ico` | Failures tab shows `HTTPError('503 Server Error') × 313`. **Zero screenshots, zero extracted error body, zero cookie jar state, zero JS console output, zero triage tags** |

### Runtime & Architecture Footprint Comparison

| Dimension | Lemmings (`v2.1.0`) | Locust |
| --- | --- | --- |
| **Distribution & CI Speed** | Single `24–27 MB` static Go binary (Homebrew / Go / Release); zero `pip install` or `venv` setup | Python interpreter + `pip install locust` (plus C extensions `gevent`/`greenlet`/`msgpack`) |
| **Multi-Core Efficiency** | True OS-thread M:N goroutine scheduling across every core in one process (Linux, macOS, Windows) | Single-core Python GIL per process; `locust --processes -1` forks 1 master + N workers on Linux/macOS (unsupported on Windows) |
| **Web UI Security** | Loopback `127.0.0.1` only, 256-bit `#token`, HMAC-SHA256 cookie, strict hash CSP, CSRF guard, auth rate limiter (`SEC-05`) | `:8089` has no built-in auth by default |
| **Capacity, Arrival Rate & Forensics** | 3-phase `lemmings capacity`, open-model `-rate` with CO dual latency, LB Jain's Fairness, pure-Go Chrome CDP screenshots + `-scouts` | Closed-loop Python users; no binary-search capacity, no CO dual latency, no LB fairness, no browser forensics |

| Live Admin Triage Portal (`http://localhost:4000`) | Self-Contained HTML Report with Embedded Screenshots |
| :---: | :---: |
| ![Lemmings Admin Portal — Dark Mode](../images/dashboard-dark.jpg) | ![Lemmings HTML Report](../images/report.jpg) |

---

## Conventions Translation: How Locust Concepts Map to Lemmings (`v2.1.0`)

Every Locust idiom maps cleanly to strict Lemmings `v2.1.0` YAML and CLI flags—zero Python classes or `catch_response=True` boilerplate:

| Locust Convention (`locustfile.py`) | Lemmings (`v2.1.0`) Equivalent | Why Lemmings Is Better |
| --- | --- | --- |
| `locust --headless -u 100 -r 10 -t 60s` | `lemmings -vus 100 -ramp 10s -duration 60s -tty=false` | Supports `linear`/`fibonacci`/`step` ramps + open-model `-rate`/`-rate-ramp` |
| `class BuyerUser(HttpUser): weight = 3` | YAML `plans:` entry (`name: buyer`, `weight: 3`) | Exact deterministic weighting up to 100 personas + `5%` rogue crawler |
| `SequentialTaskSet` | Ordered YAML `plan: [...]` with `stop-on-fail: true` | Built-in `setup:`/`teardown:`, `if:`, `retry:`, `poll-until:`, and `PlanStepReport` |
| `csv.DictReader` + `faker` | Built-in `feeders:` (CSV/TSV/JSONL) + **46 `{{gen}}` functions** (`{{uuid}}`, `{{email}}`, etc.) | Zero Python dependencies; `os.OpenInRoot` confined and auto-redacted |
| `wait_time = between(0.6, 6)` | `-think-min 600ms -think-max 6s` or per-step `chill: 1s` | Global randomized think time + per-step overrides |
| `with self.client.get("/x", catch_response=True) as r:` | `want-status`, `want-json`, `want-body`, `want-headers`, `want-cookies`, `want-selectors` | Declarative assertions + automatic `not-blank` + automatic 4-part CDP forensics |
| `locust --html report.html --csv out` | `-save-to ./reports` (HTML, GitHub MD, JSON `schema 2.1`, `.artifacts/`) | Single-file HTML with inline SVG curves & screenshots + S3/SMTP delivery |
| Custom `@events.quitting` Python hook | `-max-failure-rate`, `-p95-budget`, `-min-plan-pass-rate`, `lemmings capacity`, `lemmings compare` | Built-in deterministic exit code `2` CI gating and baseline diffing |
| Web UI (`http://localhost:8089`) | Authenticated Admin Portal (`http://localhost:4000/#token=...`) + `-review` | Live Capacity/LB/TLS panels + Error Forensics Gallery + 4-panel triage modal |

### Side-by-Side Example: Weighted Multi-User Web App Test

**Locust (`locustfile.py` — requires Python/pip, `catch_response` boilerplate, closed-loop only, zero screenshots):**
```python
import os
from locust import HttpUser, SequentialTaskSet, task, between

class BrowseTasks(SequentialTaskSet):
    @task
    def home(self):
        with self.client.get("/", catch_response=True) as r:
            if r.status_code != 200 or "Something went wrong" in r.text:
                r.failure("Bad landing page")

    @task
    def catalog(self):
        self.client.get("/products")

class AnonymousBrowser(HttpUser):
    weight = 7
    wait_time = between(1, 2)
    tasks = [BrowseTasks]

class ReturningCustomer(HttpUser):
    weight = 3
    wait_time = between(1, 2)

    @task
    def login_and_profile(self):
        r = self.client.post("/login", data={
            "username": os.environ["DEMO_USER"],
            "password": os.environ["DEMO_PASS"],
        })
        if r.status_code == 200:
            with self.client.get("/account/profile", catch_response=True) as p:
                if "Account Settings" not in p.text:
                    p.failure("Missing profile content")
```

**Lemmings `v2.1.0` (Zero Python, All CPU Cores, Built-In `{{uuid}}`, Chrome CDP Forensics, LB Skew & Free CI Gates):**

Save as `personas.yaml`:
```yaml
plans:
  - name: anonymous-browser
    weight: 7
    loop: true
    plan:
      - name: home
        path: /
        method: GET
        chill: 1s
        want-status: 200
        want-content-type: text/html
        want-selectors: ["nav", "main"]
        want-body:
          - not-contains: Something went wrong
      - name: catalog
        path: /products
        method: GET
        chill: 1500ms
        want-status: 200

  - name: returning-customer
    weight: 3
    stop-on-fail: true
    loop: true
    plan:
      - name: authenticate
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
      - name: view-profile
        path: /account/profile
        method: GET
        chill: 1500ms
        want-status: 200
        want-cookies:
          - name: session_id
        want-body:
          - contains: Account Settings
            not-contains: Something went wrong
```

Validate with `-dry-run`, then run across every CPU core with live visual forensics:
```bash
export DEMO_USER="player1"
export DEMO_PASS="staging-pass"
lemmings -hit https://staging.example.com/ -plan personas.yaml -dry-run

lemmings \
  -hit https://staging.example.com/ \
  -plan personas.yaml \
  -vus 100 -duration 60s -ramp 15s \
  -lb-header X-Served-By -scouts 2 \
  -min-plan-pass-rate 0.99 -max-failure-rate 0.01 -p95-budget 750ms \
  -review -unique-report -save-to ./reports
```

---

## Locust Gotchas & Pitfalls — Solved Out of the Box by Lemmings

1. **The Python GIL & `HttpUser` CPU Bottleneck ("Why Is My Load Generator at 100% CPU?")**
   - **Locust pitfall:** Each Locust OS process is bound to 1 CPU core by Python's GIL, and default `HttpUser` (`requests`) saturates a core quickly—triggering Locust's `CPU usage above 90%` warning. Scaling across cores requires switching to `FastHttpUser` (which alters cookie/TLS/API semantics) and spawning multi-process workers via `--processes -1` (which relies on `fork()`, so it is **unsupported on Windows**, and splits execution into a non-user-running master + N worker processes).
   - **How Lemmings solves it:** Compiled Go goroutines saturate every CPU core natively from a single static binary across Linux, macOS, and Windows—with zero GIL, zero `fork()` overhead, and zero `FastHttpUser` rewrites.
2. **Closed-Loop Coordinated Omission & No Automated Capacity Discovery**
   - **Locust pitfall:** Locust runs closed-loop virtual users—when your server slows down, users wait longer before sending the next request, masking tail latency collapse.
   - **How Lemmings solves it:** Ships open-model `-rate`/`-rate-ramp` reporting side-by-side **raw service latency vs. CO-corrected latency** + `RateDropped`, plus 3-phase `lemmings capacity` binary-search ceiling discovery.
3. **Metrics-Only Web UI with Zero Visual Error Forensics**
   - **Locust pitfall:** Shows request rate charts and exception strings, with zero screenshots, zero JS console output, zero cookie jar table, and zero triage verdicts.
   - **How Lemmings solves it:** Streams live 4-part Chrome CDP Error Forensics cards, live Capacity curves, LB skew bars, and TLS telemetry into an authenticated Admin Portal where you tag `Bug`/`Flaky`/`Expected`/`Ignored` via `-review`.
4. **Unauthenticated Default Web UI & Security Gaps**
   - **Locust pitfall:** Port `8089` opens without built-in authentication or CSRF hardening; Python scripts lack dial-time SSRF/IMDS guards and strict TLS/mTLS enforcement.
   - **How Lemmings solves it:** Audited `SEC-01`–`SEC-10`: loopback HMAC-SHA256 + strict hash CSP + CSRF portal, strict AEAD/PFS TLS 1.2/1.3 & mTLS (zero `-tls-insecure`), mode-`0600` secret files, dial-time IMDS guard, and 23 fuzzers.
5. **No Native Multi-Protocol Stack (gRPC, MCP, WS, SSE) Without Custom Code**
   - **Locust pitfall:** Testing gRPC, WebSockets, or SSE requires writing custom Python `User` classes, compiling `_pb2.py` stubs, or adding third-party `locust-plugins`.
   - **How Lemmings solves it:** Speaks **6 protocols natively** out of one binary—including zero-`protoc` gRPC Reflection, 3-transport MCP, JSON-RPC 2.0, WebSockets, and SSE (`TTFE`).
6. **No Native CI Thresholds or Release Regression Diffing**
   - **Locust pitfall:** `--headless` exits `0` even when p95 triples unless you write custom `@events.quitting` Python listeners, and there is no built-in CLI diff tool.
   - **How Lemmings solves it:** First-class CLI CI gates (`exit 2`) plus `lemmings compare -max-capacity-drop` for automated regression detection.

---

## Common Load-Testing Problems & How Lemmings Resolves Them

| Real-World Load Testing Problem | Why It Hurts in Locust | How Lemmings (`v2.1.0`) Solves It Out of the Box |
| --- | --- | --- |
| **Client-side CPU saturation & closed-loop CO distorting p99** | Single-core Python GIL queues greenlets and closed-loop users hide stalls. | Multi-core Go goroutines + open-model `-rate` with side-by-side raw vs. CO-corrected dual latency + explicit `DATA DROPPED` banners. |
| **HTTP/2 pinning traffic to 1 pod behind L4 LB** | No built-in backend attribution or Jain's Fairness metrics. | `-conn-mode fresh` vs `reuse` + `-lb-header X-Served-By` reports **Jain's Fairness Index**, **Max Skew %**, and `pinned`/`skewed` verdicts. |
| **Broken SPA rendering on `200 OK` pages** | `requests`/`geventhttpclient` never executes JavaScript. | Automatic `not-blank` + `-scouts N` real headless Chromium visitors catching `console.error` and uncaught exceptions on `200 OK` pages. |
| **Finding the exact concurrency knee before launch** | Manual trial-and-error runs. | `lemmings capacity` runs exponential doubling → binary search → confirmation re-run with inline SVG Capacity Curves. |
| **Exporting metrics to Prometheus without plugins** | Requires `locust-plugins` or a custom Flask endpoint. | `-observe` exposes **36 cardinality-capped Prometheus metrics** (`999`-URL cap) with zero plugins. |

---

## Getting Started with Load Testing: Frequently Asked Questions

### How do I get started with Lemmings if my team uses Python?
You don't need Go installed—run `brew tap andreimerlescu/tap && brew install lemmings` (or grab a prebuilt binary from GitHub Releases), import an existing API with `lemmings import -from openapi -in ./openapi.yaml -out ./plans/api.yaml` (or `-crawl -dry-run`), and keep the live web UI experience Locust fans love while upgrading to multi-core Go, 6 protocols, automatic error screenshots, and zero Python venv maintenance in CI.

### How do I convert Locust's `-u`, `-r`, and `-t` to Lemmings `v2.1.0`?
Use `-vus` for `-u`, `-ramp` for spawn duration (`users / spawn_rate` seconds), and `-duration` for `-t`. For example, `locust -u 100 -r 10 -t 60s` becomes `lemmings -vus 100 -ramp 10s -duration 60s`—or switch to open-model arrival pacing with `-rate 200/s -duration 60s`.

### Why is Lemmings `v2.1.0` the better choice over Locust for modern web, API & RPC stacks?
Because Lemmings eliminates Python GIL / `fork()` limits and `FastHttpUser` rewrites, ships **6 native protocols** (HTTP, zero-`protoc` gRPC Reflection, 3-transport MCP, JSON-RPC 2.0, WS, SSE), adds **3-phase `lemmings capacity`**, **CO-corrected dual latency**, **LB Jain's Fairness**, **non-blocking Chrome CDP screenshots**, a **hardened live triage portal**, **36 native Prometheus metrics**, and **`lemmings compare`**—and scales across cloud regions cleanly via **[Sovereign](https://github.com/andreimerlescu/sovereign)**.

> **When Locust still fits:** If you specifically need built-in multi-machine `--master`/`--worker` orchestration executing arbitrary custom Python SDKs in-process (e.g., proprietary Python ML inference clients or custom stateful Python libraries), Locust's Python extensibility fits that niche. For HTTP, gRPC, MCP, JSON-RPC, WebSocket, and SSE load testing, automated capacity discovery, and visual error forensics, Lemmings `v2.1.0` is faster, safer, and far more informative.

---

## Try Lemmings `v2.1.0` in 60 Seconds

```bash
# Single multi-core Go binary — zero Python GIL, zero pip/venv drift
brew tap andreimerlescu/tap && brew install lemmings
# Or: go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest

# Auto-discover your host's exact concurrency ceiling
lemmings capacity -hit https://staging.example.com/ \
  -capacity-start 2 -capacity-max 128 -p95-budget 500ms -max-failure-rate 0.01 \
  -save-to ./reports

# Launch a stateful swarm with live Admin Portal, Chrome forensics & -review triage
lemmings -hit https://staging.example.com/ \
  -vus 60 -duration 60s -ramp 15s \
  -crawl -scouts 2 -review -unique-report -save-to ./reports
```

**Using an AI coding agent?** Point it at [`SKILL.md`](../../SKILL.md) to auto-author multi-protocol, feeder-backed YAML suites.

---

⭐ **Upgrade from Python GIL workarounds and blind Failures tables to multi-core Go with visual receipts — [star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings)!**

**More Comparisons:** [All Tools Hub](./README.md) · [vs Apache Benchmark (`ab`)](./lemmings-vs-ab.md) · [vs Bombardier](./lemmings-vs-bombardier.md) · [vs NBomber](./lemmings-vs-nbomber.md) · [vs k6](./lemmings-vs-k6.md) · [vs Gatling](./lemmings-vs-gatling.md) · [vs JMeter](./lemmings-vs-jmeter.md)
