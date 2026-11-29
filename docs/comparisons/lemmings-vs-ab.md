# Lemmings vs Apache Benchmark (`ab`): The Modern `v2.1.0` Multi-Protocol Replacement for Single-URL HTTP/1.0 Pings

[![GitHub Repo stars](https://img.shields.io/github/stars/andreimerlescu/lemmings?style=social)](https://github.com/andreimerlescu/lemmings)
[![Release: v2.1.0](https://img.shields.io/badge/version-v2.1.0-ff7edb)](../../CHANGELOG.md)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-36f9f6)](../../LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)

> **TL;DR Verdict:** **Lemmings v2.1.0 is the decisively better load testing tool than Apache Benchmark (`ab`) for modern websites, APIs, and distributed services.** While `ab` is a single-threaded, HTTP/1.0-era static-URL blaster with zero cookies, zero redirects, zero assertions, zero arrival-rate scheduling, and zero failure visibility, **Lemmings v2.1.0** ships as a single `24–27 MB` Apache-2.0 Go binary (via Homebrew or Go) supporting **6 native protocols** (HTTP/HTTPS, gRPC + Server Reflection, MCP, JSON-RPC 2.0, WebSockets, SSE), **automated 3-phase capacity discovery (`lemmings capacity`)**, **open-model arrival-rate pacing with CO-corrected dual latency**, **load-balancer Jain's Fairness & replica skew**, **strict AEAD/PFS TLS 1.2/1.3 & mTLS**, **non-blocking Chrome CDP error screenshots & JS console forensics**, a **live Admin Triage Portal**, and **`lemmings compare` CI regression gates**.
>
> ⭐ **Ready to upgrade from 1990s `ab` counters to real visual receipts and automated capacity discovery?** [Star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings).

| Quick Decision Summary | **Lemmings (`v2.1.0`)** | **Apache Benchmark (`ab`)** |
| --- | --- | --- |
| **Best For** | Modern HTTP/2 web apps, gRPC/MCP/WS/SSE services, automated capacity discovery, LB skew diagnostics, CI gates, visual forensics | One-off single-URL raw HTTP/1.0 smoke pings on a local socket |
| **Traffic & Protocols** | **6 native protocols**, closed-loop (`-vus`/`-duration`), open-model (`-rate`/`-rate-ramp` + CO dual latency), 3-phase `lemmings capacity`, stateful YAML + feeders | Stateless single-URL HTTP/1.0 loop on 1 CPU thread |
| **When Something Breaks** | Non-blocking pure-Go Chrome CDP screenshot + JS console + cookie jar + scrubbed error body + 4-panel Admin Triage Portal | A `Non-2xx responses` counter and nothing else |
| **Install in 10 Seconds** | `brew tap andreimerlescu/tap && brew install lemmings` or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest` | `apt install apache2-utils` / bundled macOS binary |

---

## Side-by-Side Feature Comparison (`Lemmings v2.1.0` vs `ab`)

**Legend:** ✅ **Native / Built-In** · 🟡 **Partial / Plugin / Manual** · ❌ **Not Supported**

| Advanced Capability | Lemmings (`v2.1.0`) | Apache Benchmark (`ab`) |
| --- | :---: | :---: |
| Automated capacity discovery (`exp → binary → confirm`) | ✅ (`lemmings capacity`, multi-terrain) | ❌ |
| Open-model arrival rate + CO-corrected dual latency | ✅ (`-rate`/`-rate-ramp`, Raw + CO latency) | ❌ (closed-loop single thread) |
| Load-balancer attribution, replica skew & Jain's Fairness | ✅ (`-conn-mode`, `-lb-header`, Jain + skew) | ❌ |
| Native gRPC + Server Reflection (zero `.proto` / `protoc`) | ✅ (`dynamicpb` + auto-discovery) | ❌ |
| Native MCP (`2025-06-18`) testing (`HTTP`, `SSE` & `stdio`) | ✅ (3 transports + auto-discovery) | ❌ |
| Native WebSockets & SSE (`TTFE` + `Last-Event-ID`) | ✅ (both native + `TTFE` p50/p95) | ❌ |
| Non-blocking pure-Go Chrome CDP error screenshots & console | ✅ (O(1) `TryReserve` dedup, zero Node.js) | ❌ |
| Hybrid real-browser Scouts alongside HTTP swarm | ✅ (`-scouts 1..8`) | ❌ |
| Strict AEAD/PFS TLS 1.2/1.3 + mTLS + `<30d` cert-expiry alerts | ✅ (zero `-tls-insecure` bypass) | ❌ |
| Credential-scrubbed importer (`cURL`, `HAR 1.2`, `OpenAPI 3`) | ✅ (`lemmings import`, strips 20+ secrets) | ❌ |
| Stateful workflows (feeders, generators, `extract`, `retry`, `poll`) | ✅ (CSV/TSV/JSONL + 46 `{{gen}}`, `GET`–`OPTIONS`) | ❌ (single static URL) |
| Live authenticated triage portal (Capacity, LB, TLS & `-review`) | ✅ (HMAC + CSP + CSRF, 4-panel triage modal) | ❌ |
| Built-in CLI baseline regression diff (`p95`, errors & capacity) | ✅ (`lemmings compare`, exit `2`) | ❌ |
| Deterministic CI SLO gates (`p95`, failure, plan & capacity) | ✅ (native CLI flags, exit `2`) | ❌ (exits `0` even on 100% `500`s) |
| Self-contained HTML/MD/JSON reports + S3/SMTP delivery | ✅ (HTML + inline SVG + MD + JSON + S3/SMTP) | ❌ (plain text / gnuplot TSV) |
| Native Prometheus `/metrics` scrape (cardinality-capped) | ✅ (`-observe`, 36 metrics, 999-URL cap) | ❌ |
| Dial-time SSRF/IMDS guard, `0600` secrets & 23 fuzz targets | ✅ (`SEC-01`–`SEC-10`, CycloneDX SBOM) | ❌ |

---

## Performance & Real-World Output Side by Side

Numbers without context lie. Below are **real verified production-grade runs from Lemmings (`counthis.app` and `toktail.app`)** contrasted against Apache Benchmark's documented single-threaded runtime and what `ab` misses on the exact same targets.

### Real Verified Lemmings Run Data (`396` Stateful Visitors · `3m0s`)

| Metric | Lemmings on `counthis.app` *(Standard Web App)* | Lemmings on `toktail.app` *(Concert Queue + 503 Chaos)* | What `ab` Would Show on These Targets |
| --- | --- | --- | --- |
| **Load Configuration** | `33` terrains × `12` pack (`396` visitors), `-limit 434`, `90s` ramp, `90s` lifespan, `600ms–6s` think, `-crawl` | Identical: `33×12` (`396` visitors), `90s` ramp, `90s` lifespan, `600ms–6s` think, `-crawl` | Can only hit **1 single URL** (`/`), cannot crawl 10 paths, cannot ramp over 90s, cannot hold per-visitor sessions |
| **Visitors & Rescued Score** | `396/396` completed · **`100.0%` rescued** (`384` peak alive) | `396/396` completed · **`89.1%` rescued** (`353/396` flawless, `384` peak alive) | No concept of visitor sessions or rescued users |
| **Page Visits & Throughput** | **`10,831` visits** across `10` paths · `60.2` visits/s avg (**`144` visits/s peak**) · `76.15 MB` | **`3,110` visits** across `4` paths · `17.3` visits/s avg (`77` visits/s peak) · `36.87 MB` | Single-threaded C loop hits 1 cached URL repeatedly; stalls on 1 CPU core under TLS |
| **Origin Page Latency** | **p50 `35.8ms`** · p90 `123.8ms` · **p95 `185.4ms`** · p99 `607.8ms` · **TTFB p95 `144.5ms`** (`<= 0.5%` 4096-bin histogram) | **p50 `43.0ms`** · p90 `69.3ms` · **p95 `186.2ms`** · p99 `206.0ms` · **TTFB p95 `156.5ms`** *(isolated from queue wait)* | Blends waiting-room responses, redirects, and errors into one coarse table; HTTP/1.0 keep-alive quirks skew tail latency |
| **Waiting Room & Queueing** | `0` held | **`1,093` held** (`729` admitted, `364` died in line, **`11,685` `/queue/status` polls**, max pos `359`, mean wait `24s`, `3,026` passes) | **Completely blind** — never polls `/queue/status` or carries `room_ticket`/`concert_admit` cookies |
| **Error Forensics & Visual Receipts** | `0` errors · `0` dropped lifelogs | `313` HTTP `503`s → **`12` deduplicated 4-part artifacts** + **`12` Chrome CDP screenshots** (`301` deduped, `0` dropped) + live JS console `404` on `/favicon.ico` | Prints `Non-2xx responses: 313`. **Zero screenshots, zero HTML body, zero cookie state, zero JS console output** |

### Runtime & Architecture Footprint Comparison

| Dimension | Lemmings (`v2.1.0`) | Apache Benchmark (`ab`) |
| --- | --- | --- |
| **Binary & Footprint** | `24–27 MB` static Go binary (`CGO_ENABLED=0`), zero runtime dependencies, Homebrew & GitHub Releases | Tiny C binary (~100 KB), dynamically linked to APR / OpenSSL libs |
| **Concurrency Scaling** | Multi-core Go goroutines; open-model `-rate` up to `100,000/s` with CO-corrected dual latency; `32 KiB` 4096-bin histogram (`<= 0.5%` error) | Single-threaded event loop; cannot utilize multi-core CPUs for TLS handshakes |
| **Saturation & Capacity** | Pass `-think-min 0s -think-max 0s` for raw multi-core HTTP/2 saturation, OR run `lemmings capacity` to auto-discover your exact ceiling | Raw single-core HTTP/1.0 burst only |

| Live Admin Triage Portal (`http://localhost:4000`) | Self-Contained HTML Report with Embedded Screenshots |
| :---: | :---: |
| ![Lemmings Admin Portal — Dark Mode](../images/dashboard-dark.jpg) | ![Lemmings HTML Report](../images/report.jpg) |

---

## Conventions Translation: How `ab` Flags Map to Lemmings (`v2.1.0`)

Every `ab` flag maps cleanly to a safer, more expressive Lemmings `v2.1.0` flag or YAML `-plan` directive:

| Apache Benchmark (`ab`) Convention | Lemmings (`v2.1.0`) Equivalent | Why Lemmings Is Better |
| --- | --- | --- |
| `ab -c 50` *(50 concurrent sockets)* | `-vus 50` *(or `-terrain 5 -pack 10 -limit 50`)* | Scales across all CPU cores with optional ramp pacing (`-ramp`) |
| `ab -t 30` *(time limit in seconds)* | `-duration 30s` *(or `-until 30s -ramp 5s`)* | Cleanly separates ramp-up duration from individual visitor lifespan |
| `ab -n 1000` *(fixed request count)* | `-rate 200/s -duration 5s` or `-max-pages 20` | Supports exact open-model arrival rates with CO-corrected dual latency |
| `ab -k` *(HTTP Keep-Alive)* | `-conn-mode reuse` *(default)* / `http1` / `fresh` | Explicitly switch between HTTP/2 reuse, HTTP/1.1, and fresh TCP/TLS to detect LB pinning |
| `ab -H "Authorization: Bearer ..."` | `-auth-bearer-file ~/.config/lemmings/api.token` (`0600`) | Zero secrets in `ps aux`, shell history, reports, or traces (`SEC-10`) |
| `ab -C "session=abc"` | Automatic `InspectingJar` + YAML `with-cookies` | Dynamic per-user RFC 6265 cookies across login, redirects, and logout |
| `ab -p body.json -T application/json` | YAML `method: POST` + `with-body` / `body:` / `multipart:` | Supports `GET`–`OPTIONS`, CSV/JSONL feeders, 46 `{{gen}}` functions, and `lemmings import -from curl` |
| `ab -g out.tsv` *(gnuplot TSV)* | `-save-to ./reports` + `-trace-file visits.jsonl` | Automatic HTML (inline SVG + screenshots), GitHub Markdown, JSON (`schema 2.1`), and `0600` JSONL traces |
| *(None — manual bash `awk` parsing)* | `-max-failure-rate 0.01 -p95-budget 500ms` + `lemmings compare` | Native CI gates returning deterministic exit code `2` on breach or regression |

### Side-by-Side Example: Saturation Smoke Test & Automated Capacity Discovery

**Apache Benchmark (`ab` — single-threaded, HTTP/1.0, static URL only, no redirects, no assertions):**
```bash
ab -n 5000 -c 50 -k -H "Accept: text/html" https://staging.example.com/
```

**Lemmings `v2.1.0` (Multi-Core HTTP/2 + Crawling + LB Skew + CI Gates, OR 3-Phase Capacity Search):**
```bash
# Multi-core saturation with LB fairness attribution and CI gates
lemmings \
  -hit https://staging.example.com/ \
  -vus 50 -duration 30s -ramp 0s \
  -think-min 0s -think-max 0s \
  -crawl -navigation random -lb-header X-Served-By \
  -max-failure-rate 0.01 -p95-budget 500ms \
  -save-to ./reports

# Or let Lemmings auto-discover the host's exact concurrency ceiling
lemmings capacity \
  -hit https://staging.example.com/ \
  -capacity-start 2 -capacity-max 128 -p95-budget 500ms -max-failure-rate 0.01 \
  -save-to ./reports
```

### Side-by-Side Example: Authenticated `POST` API Endpoint

**Apache Benchmark (`ab` — leaks token into `ps aux`, cannot verify JSON body or extract dynamic IDs):**
```bash
ab -n 500 -c 20 -k \
  -p payload.json -T "application/json" \
  -H "Authorization: Bearer super-secret-token" \
  https://staging.example.com/api/v1/items
```

**Lemmings `v2.1.0` (Mode-`0600` Token File + Synthetic `{{uuid}}` + Strict JSON Assertions):**

Save as `api-items.yaml`:
```yaml
name: api-items-write
weight: 10
stop-on-fail: true
loop: true
plan:
  - name: create-item
    path: /api/v1/items
    method: POST
    chill: 0s
    with-headers:
      - key: Authorization
        value: "Bearer ${API_TOKEN}"
      - key: Content-Type
        value: application/json
      - key: Accept
        value: application/json
      - key: X-Request-Id
        value: "{{uuid}}"
    with-body:
      - key: sku
        value: NEON-01
      - key: quantity
        value: 1
    want-status: [200, 201]
    want-content-type: application/json
    want-body:
      - contains: NEON-01
        not-contains: '"error"'
```

Validate safely with `-dry-run`, then execute with open-model arrival pacing:
```bash
export API_TOKEN="tok_staging_example"
lemmings -hit https://staging.example.com/ -plan api-items.yaml -dry-run
lemmings -hit https://staging.example.com/ -plan api-items.yaml \
  -rate 100/s -duration 30s -rogue-rate 0 \
  -min-plan-pass-rate 0.99 -p95-budget 300ms \
  -save-to ./reports
```

---

## Apache Benchmark (`ab`) Gotchas & Pitfalls — Solved Out of the Box by Lemmings

1. **The macOS `apr_socket_recv: Connection reset by peer (54)` Crash**
   - **`ab` pitfall:** Running `ab` with moderate concurrency (`-c 100+`) on macOS routinely aborts mid-run with `apr_socket_recv: Connection reset by peer (54)` or hits low `ulimit -n` caps.
   - **How Lemmings solves it:** Hardened Go `net/http` transport with per-lemming pools, explicit dial/TLS/header timeouts (`-request-timeout`), and categorized transport errors recorded cleanly without aborting your run.
2. **Single-URL Cache Illusion**
   - **`ab` pitfall:** Hammering `/` 10,000 times measures only your CDN edge cache while leaving `/search`, `/checkout`, `/api/*`, and gRPC/MCP/WS endpoints completely untested.
   - **How Lemmings solves it:** Crawls sitemaps/links automatically (`-crawl`), imports cURL/HAR/OpenAPI specs (`lemmings import`), runs up to 100 weighted multi-persona YAML plans across 6 protocols, and pairs them with a `5%` rogue wanderer cohort.
3. **HTTP/1.0 Default, Zero HTTP/2 & Blind TLS Posture**
   - **`ab` pitfall:** Speaks HTTP/1.0 by default with zero HTTP/2 support and no cipher, ALPN, or certificate-expiry reporting.
   - **How Lemmings solves it:** Speaks HTTP/1.1 & HTTP/2 over strict AEAD/PFS TLS 1.2/1.3 & mTLS (zero `-tls-insecure` footgun) with automatic cipher/ALPN telemetry and `<30d` leaf cert-expiry warnings.
4. **Silent Redirect & `200 OK` Soft-Error Blindness**
   - **`ab` pitfall:** Never follows `301`/`302` redirects and treats any HTTP `200`—even a blank screen or `"Database unavailable"` banner—as 100% healthy.
   - **How Lemmings solves it:** Follows same-origin redirects by default, enforces built-in `not-blank` HTML validation, checks `want-json`/`want-body`/`want-selectors`/`want-cookies`, and runs real-browser `-scouts` to catch JS crashes on `200 OK` pages.
5. **Coordinated Omission & Instant Thundering Herd**
   - **`ab` pitfall:** Launches all `-c` sockets at `t = 0ms` in a closed loop that stalls when the server slows down, hiding worst-case tail latency.
   - **How Lemmings solves it:** Offers smooth ramps (`linear`, `fibonacci`, `step`), open-model `-rate`/`-rate-ramp` with side-by-side raw vs. CO-corrected dual latency, and 3-phase `lemmings capacity` ceiling discovery.
6. **Secrets Exposed in `ps aux` & Zero CI Regression Tooling**
   - **`ab` pitfall:** Passing `-H "Authorization: ..."` exposes tokens in `ps aux`, and `ab` exits `0` even when 100% of responses return HTTP `500`.
   - **How Lemmings solves it:** Reads secrets from mode-`0600` files (`-auth-bearer-file`, `-header-file`) or fail-closed `${ENV_VAR}` (`SEC-10`), enforces CI gates (`exit 2`), and diffs candidate vs. baseline releases via `lemmings compare -max-capacity-drop`.

---

## Common Load-Testing Problems & How Lemmings Resolves Them

| Real-World Load Testing Problem | Why It Happens | How Lemmings (`v2.1.0`) Solves It Out of the Box |
| --- | --- | --- |
| **"Everything returned `200 OK`, yet users saw a broken page"** | SSR frameworks and SPAs render error banners or crash in client JS while returning HTTP `200`. | Built-in `not-blank` check, `want-body` `not-contains`, and `-scouts N` real headless Chromium visitors catching JS `console.error` & uncaught exceptions on `200 OK` pages. |
| **"We got 300 HTTP `503`s at minute 2, but can't reproduce what users saw"** | Load tools discard error HTML, cookie state, and browser visuals at scale. | Non-blocking O(1)-deduped 4-part Error Forensics captures Chrome CDP screenshots, JS console logs, cookie jar health, and scrubbed error bodies automatically. |
| **"How many users can this host handle before p95 breaches 500ms?"** | Manual trial-and-error guessing wastes hours. | `lemmings capacity` runs exponential doubling → binary search → confirmation re-run and prints an exact confirmed capacity verdict + inline SVG Capacity Curve. |
| **"HTTP/2 pinned all traffic to 1 pod behind our L4 load balancer"** | Connection reuse hides replica skew until production melts down. | `-conn-mode fresh` vs `reuse` + `-lb-header X-Served-By` reports **Jain's Fairness Index**, **Max Skew %**, and `pinned`/`skewed` verdicts automatically. |
| **"Virtual waiting rooms or rate limiters wrecked our p95 numbers"** | Queue polls and waits mix into origin response times. | Native Concert waiting-room protocol separates origin page latency (`186.2ms` p95 on `toktail.app`) from queue wait (`24s` mean), classifies starved waits as `queue-timeout`, and adds `-min-queue-held` / `-max-queue-wait` CI gates. |
| **"Cold TLS handshakes on `/` skew steady-state averages"** | Initial TCP/TLS setup inflates p50 on the entry route. | Per-path reports separate `cold_hits`, `setup_p50_ns` (`DNS + Connect + TLS`), `warm_p50_ns`, and `ttfb_p50_ns`. |

---

## Getting Started with Load Testing: Frequently Asked Questions

### How do I start load testing a web application or API from scratch?
1. Install in one command: `brew tap andreimerlescu/tap && brew install lemmings` (or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest`).
2. Pre-flight validate with zero traffic (`-dry-run`): `lemmings -hit https://staging.example.com/ -crawl -dry-run` (or import an OpenAPI/cURL/HAR file via `lemmings import`).
3. Run a small smoke test with `-review`: `lemmings -hit https://staging.example.com/ -vus 5 -duration 30s -crawl -review` and inspect `http://localhost:4000/#token=...`.
4. Run `lemmings capacity` to find your exact concurrency ceiling, or `-rate-ramp` + CI gates (`-max-failure-rate`, `-p95-budget`) + `lemmings compare` in CI.

### How many concurrent users (`-vus` or `-terrain`/`-pack`/`-limit`) should I start with?
You no longer have to guess—run `lemmings capacity -hit https://staging.example.com/ -capacity-start 2 -capacity-max 128 -p95-budget 500ms -max-failure-rate 0.01` and let Lemmings' 3-phase binary search discover and confirm your exact sustainable ceiling automatically.

### Can I still run a raw saturation benchmark like `ab` in Lemmings?
Yes. Pass `-think-min 0s -think-max 0s -ramp 0s -navigation random` (or `-rate 1000/s -duration 30s` for open-model arrival pacing) to saturate your target across all CPU cores over HTTP/2 while retaining `<= 0.5%` 4096-bin histograms, response assertions, and CI gates.

### Why is Lemmings `v2.1.0` a better default choice than Apache Benchmark (`ab`)?
Because `ab` only measures how fast one cached HTTP/1.0 URL answers a single CPU thread. Lemmings `v2.1.0` covers 6 native protocols (HTTP, gRPC, MCP, JSON-RPC 2.0, WebSockets, SSE), discovers your exact concurrency ceiling via `lemmings capacity`, eliminates coordinated omission with dual latency, diagnoses LB replica skew, and hands you visual Chrome CDP screenshots and `lemmings compare` diffs when anything breaks.

> **When `ab` still fits:** If you are SSH'd into an air-gapped Linux box where `apache2-utils` is already preinstalled and you only need a 3-second raw HTTP/1.0 ping against a single `localhost` health check, `ab` is already on `PATH`. For any real staging benchmark, multi-route test, authenticated workflow, or CI pipeline, switch to Lemmings.

---

## Try Lemmings `v2.1.0` in 60 Seconds

```bash
# Install via Homebrew (macOS & Linux) or Go 1.27+
brew tap andreimerlescu/tap && brew install lemmings
# Or: go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest

# Validate your target safely before sending load
lemmings -hit https://staging.example.com/ -crawl -dry-run

# Run a stateful swarm with live Error Forensics & Admin Review Mode
lemmings -hit https://staging.example.com/ \
  -vus 40 -duration 60s -ramp 15s \
  -crawl -scouts 1 -review -save-to ./reports
```

**Using an AI coding agent?** Point your agent at [`SKILL.md`](../../SKILL.md) to automatically inspect your codebase and author a SEC-10-safe multi-persona YAML suite.

---

⭐ **If switching from `ab` to Lemmings gave you real error receipts and automated capacity discovery, [star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings)!**

**More Comparisons:** [All Tools Hub](./README.md) · [vs Bombardier](./lemmings-vs-bombardier.md) · [vs NBomber](./lemmings-vs-nbomber.md) · [vs k6](./lemmings-vs-k6.md) · [vs Gatling](./lemmings-vs-gatling.md) · [vs Locust](./lemmings-vs-locust.md) · [vs JMeter](./lemmings-vs-jmeter.md)
