# Lemmings vs Bombardier (`v2.1.0`): Multi-Protocol Go Load Engineering, Capacity Search & Visual Forensics vs. Single-URL Microbenchmarking

[![GitHub Repo stars](https://img.shields.io/github/stars/andreimerlescu/lemmings?style=social)](https://github.com/andreimerlescu/lemmings)
[![Release: v2.1.0](https://img.shields.io/badge/version-v2.1.0-ff7edb)](../../CHANGELOG.md)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-36f9f6)](../../LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)

> **TL;DR Verdict:** **Lemmings v2.1.0 is the far more capable Go load-testing binary than Bombardier (`github.com/codesenberg/bombardier`) for real web applications, APIs, and distributed services.** Both ship as single static Go binaries—but Bombardier stops at stateless single-URL `fasthttp` blasting with zero cookies, zero response assertions, zero crawling, zero capacity search, zero CI gates, and zero failure visibility. **Lemmings v2.1.0** keeps single-binary Go ergonomics (Homebrew or `go install`) while adding **6 native protocols** (HTTP/HTTPS, gRPC + Server Reflection, MCP, JSON-RPC 2.0, WebSockets, SSE), **automated 3-phase host capacity discovery (`lemmings capacity`)**, **open-model arrival-rate pacing with CO-corrected dual latency**, **load-balancer Jain's Fairness & replica skew**, **strict AEAD/PFS TLS 1.2/1.3 & mTLS**, **stateful workflows with feeders & 46 generators**, **credential-scrubbed `lemmings import` (cURL/HAR/OpenAPI)**, **non-blocking Chrome CDP error screenshots**, a **live Admin Triage Portal**, and **`lemmings compare` CI regression diffing**.
>
> ⭐ **Want Go single-binary speed with real production diagnostics?** [Star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings).

| Quick Decision Summary | **Lemmings (`v2.1.0`)** | **Bombardier (`codesenberg/bombardier`)** |
| --- | --- | --- |
| **Best For** | Full HTTP/2 apps, gRPC/MCP/WS/SSE services, automated capacity discovery, LB skew attribution, CI gates, visual error forensics | Raw maximum-RPS microbenchmarking of a single static HTTP endpoint |
| **Protocols & Engine** | **6 native protocols** over hardened Go `net/http`, `grpc`/`dynamicpb` & WS/SSE with strict AEAD/PFS TLS 1.2/1.3 & RFC 6265 cookie jars | `fasthttp` HTTP/1.1 by default (no HTTP/2; requires `--http2` to fall back to Go `net/http`) |
| **When Something Breaks** | Non-blocking O(1) Chrome CDP screenshot + JS console + cookie jar + scrubbed error body + live Admin Triage Portal | Status code bucket (`2xx`/`4xx`/`5xx`) and error counter only |
| **Install in 10 Seconds** | `brew tap andreimerlescu/tap && brew install lemmings` or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest` | `go install github.com/codesenberg/bombardier@latest` |

---

## Side-by-Side Feature Comparison (`Lemmings v2.1.0` vs `Bombardier`)

**Legend:** ✅ **Native / Built-In** · 🟡 **Partial / Plugin / Manual** · ❌ **Not Supported**

| Advanced Capability | Lemmings (`v2.1.0`) | Bombardier |
| --- | :---: | :---: |
| Automated capacity discovery (`exp → binary → confirm`) | ✅ (`lemmings capacity`, multi-terrain) | ❌ |
| Open-model arrival rate + CO-corrected dual latency | ✅ (`-rate`/`-rate-ramp`, Raw + CO latency) | 🟡 (`-r` rate cap only; no CO dual latency) |
| Load-balancer attribution, replica skew & Jain's Fairness | ✅ (`-conn-mode`, `-lb-header`, Jain + skew) | ❌ |
| Native gRPC + Server Reflection (zero `.proto` / `protoc`) | ✅ (`dynamicpb` + auto-discovery) | ❌ |
| Native MCP (`2025-06-18`) testing (`HTTP`, `SSE` & `stdio`) | ✅ (3 transports + auto-discovery) | ❌ |
| Native WebSockets & SSE (`TTFE` + `Last-Event-ID`) | ✅ (both native + `TTFE` p50/p95) | ❌ |
| Non-blocking pure-Go Chrome CDP error screenshots & console | ✅ (O(1) `TryReserve` dedup, zero Node.js) | ❌ |
| Hybrid real-browser Scouts alongside HTTP swarm | ✅ (`-scouts 1..8`) | ❌ |
| Strict AEAD/PFS TLS 1.2/1.3 + mTLS + `<30d` cert-expiry alerts | ✅ (zero `-tls-insecure` bypass) | 🟡 (mTLS `--cert`/`--key` only; offers `-k` insecure skip) |
| Credential-scrubbed importer (`cURL`, `HAR 1.2`, `OpenAPI 3`) | ✅ (`lemmings import`, strips 20+ secrets) | ❌ |
| Stateful workflows (feeders, generators, `extract`, `retry`, `poll`) | ✅ (CSV/TSV/JSONL + 46 `{{gen}}`, `GET`–`OPTIONS`) | ❌ (single static URL & body) |
| Live authenticated triage portal (Capacity, LB, TLS & `-review`) | ✅ (HMAC + CSP + CSRF, 4-panel triage modal) | ❌ |
| Built-in CLI baseline regression diff (`p95`, errors & capacity) | ✅ (`lemmings compare`, exit `2`) | ❌ |
| Deterministic CI SLO gates (`p95`, failure, plan & capacity) | ✅ (native CLI flags, exit `2`) | ❌ (exits `0` even on 100% `500`s) |
| Self-contained HTML/MD/JSON reports + S3/SMTP delivery | ✅ (HTML + inline SVG + MD + JSON + S3/SMTP) | 🟡 (`-o json` / raw stdout template only) |
| Native Prometheus `/metrics` scrape (cardinality-capped) | ✅ (`-observe`, 36 metrics, 999-URL cap) | ❌ |
| Dial-time SSRF/IMDS guard, `0600` secrets & 23 fuzz targets | ✅ (`SEC-01`–`SEC-10`, CycloneDX SBOM) | ❌ |

---

## Performance & Real-World Output Side by Side

Bombardier's `fasthttp` loop allocates almost nothing when blasting one URL in a tight loop—but **raw single-URL RPS hides multi-route bottlenecks, L4 pod pinning, TLS issues, and broken pages.** Below is verified real-world Lemmings output on `counthis.app` and `toktail.app`, contrasted against Bombardier's documented model.

### Real Verified Lemmings Run Data (`396` Stateful Visitors · `3m0s`)

| Metric | Lemmings on `counthis.app` *(Standard Web App)* | Lemmings on `toktail.app` *(Concert Queue + 503 Chaos)* | What Bombardier Would Show on These Targets |
| --- | --- | --- | --- |
| **Load Configuration** | `33` terrains × `12` pack (`396` visitors), `-limit 434`, `90s` linear ramp, `90s` lifespan, `600ms–6s` think, `-crawl` | Identical: `33×12` (`396` visitors), `90s` ramp, `90s` lifespan, `600ms–6s` think, `-crawl` | Fixed `-c` connections hitting **1 single URL** (`/` or `/terms.html`); no ramp curve, no crawl, no multi-route journey |
| **Visitors & Rescued Score** | `396/396` completed · **`100.0%` rescued** (`384` peak alive) | `396/396` completed · **`89.1%` rescued** (`353/396` flawless, `384` peak alive) | No visitor sessions or per-user rescued score |
| **Visits & Throughput** | **`10,831` page visits** across `10` crawled routes · `60.2` visits/s avg (**`144` visits/s peak**) · `76.15 MB` | **`3,110` page visits** across `4` routes · `17.3` visits/s avg (`77` visits/s peak) · `36.87 MB` | High RPS against 1 warm edge-cached route only; misses uncached deep routes and session churn |
| **Origin Page Latency** | **p50 `35.8ms`** · p90 `123.8ms` · **p95 `185.4ms`** · p99 `607.8ms` · **TTFB p95 `144.5ms`** (`<= 0.5%` 4096-bin histogram) | **p50 `43.0ms`** · p90 `69.3ms` · **p95 `186.2ms`** · p99 `206.0ms` · **TTFB p95 `156.5ms`** *(isolated from queue wait)* | Single global latency histogram (`-l`) over 1 URL; mixes redirects, soft errors, and queue pages |
| **Waiting Room & Queueing** | `0` held | **`1,093` held** (`729` admitted, `364` died in line, **`11,685` `/queue/status` polls**, max pos `359`, mean wait `24s`, `3,026` admit passes) | **Cannot traverse queues** — never stores `room_ticket` cookies, never polls `/queue/status`, never earns `concert_admit` passes |
| **Error Forensics & Visual Receipts** | `0` errors · `0` dropped lifelogs | `313` HTTP `503`s (`11.4%`) → **`12` deduplicated 4-part artifacts** + **`12` Chrome CDP screenshots** (`301` deduped, `0` dropped) + JS console `404` on `/favicon.ico` | Prints `5xx - 313`. **Zero screenshots, zero extracted error body, zero cookie jar state, zero JS console logs** |

### Runtime & Architecture Footprint Comparison

| Dimension | Lemmings (`v2.1.0`) | Bombardier |
| --- | --- | --- |
| **Language & Distribution** | Pure Go (`24–27 MB` single binary, Homebrew, CycloneDX 1.5 SBOM + `SHA256SUMS`) | Pure Go (~10 MB single binary) |
| **HTTP & Protocol Stack** | 6 native protocols (HTTP/2, gRPC Reflection, MCP, JSON-RPC 2.0, WS, SSE) with AEAD/PFS TLS 1.2/1.3 & `SafeDialContext` | `fasthttp` default (non-standard HTTP/1.1 quirks & no HTTP/2 unless switching to `--http2` Go `net/http`) |
| **Arrival-Rate & Capacity** | Open-model `-rate`/`-rate-ramp` with side-by-side raw + CO-corrected latency + 3-phase `lemmings capacity` | `-r` rate cap only; no CO-corrected latency and no capacity search |
| **Load-Balancer Visibility** | `-conn-mode reuse\|http1\|fresh` + `-lb-header` → **Jain's Fairness Index**, **Max Skew %**, and `pinned` verdicts | None |

| Live Admin Triage Portal (`http://localhost:4000`) | Self-Contained HTML Report with Embedded Screenshots |
| :---: | :---: |
| ![Lemmings Admin Portal — Dark Mode](../images/dashboard-dark.jpg) | ![Lemmings HTML Report](../images/report.jpg) |

---

## Conventions Translation: How Bombardier Flags Map to Lemmings (`v2.1.0`)

Because both tools are Go CLIs, moving your commands from Bombardier to Lemmings `v2.1.0` is seamless:

| Bombardier Convention | Lemmings (`v2.1.0`) Equivalent | Why Lemmings Is Better |
| --- | --- | --- |
| `bombardier -c 125 -d 30s` | `lemmings -vus 125 -duration 30s` | Supports progressive ramping (`-ramp`, `-ramp-shape`), stateful visitors, and 6 protocols |
| `bombardier -r 200 -d 60s` | `lemmings -rate 200/s -duration 60s` *(or `-rate-ramp 50/s:300/s`)* | Drift-free Citardauq ramp + side-by-side **raw vs. CO-corrected dual latency** |
| `bombardier --http2` / `--http1` | `-conn-mode reuse` *(HTTP/2 default)* / `http1` / `fresh` | Also exposes L4 vs. L7 load-balancer pinning via `-lb-header` + Jain's Fairness |
| `bombardier --cert c.pem --key k.pem` | `-tls-cert c.pem -tls-key k.pem -tls-min-version 1.3` | Enforces mode-`0600` keys, AEAD/PFS ciphers, and `<30d` cert-expiry telemetry |
| `bombardier -t 2s` | `-request-timeout 2s` | Covers full request, redirects, and bounded body read (`-max-body-bytes`) |
| `bombardier -m POST -b '...' -H '...'` | YAML `-plan` (`method: POST`, `with-body`/`body`/`multipart`, `feeders:`, 46 `{{gen}}`) | Full multi-step stateful workflows + `extract → {{var}}` + `lemmings import -from curl\|har\|openapi` |
| `bombardier -l -o json` | Always-on percentiles + `-save-to ./reports` (HTML, MD, JSON `schema 2.1`) | Includes per-path `cold_hits`/`warm_p50`, inline SVG charts, and embedded screenshots |
| *(None — manual jq/bash scripting)* | `-max-failure-rate`, `-p95-budget`, `-min-plan-pass-rate`, `lemmings capacity`, `lemmings compare` | Built-in deterministic exit code `2` CI gating and baseline release diffing |

### Side-by-Side Example: Benchmarking an HTTP/2 API with LB Diagnostics & CI Gates

**Bombardier (single URL only, no assertions, exits `0` even if 100% HTTP `500`):**
```bash
bombardier -c 100 -d 30s --http2 -l \
  -H "Accept: application/json" \
  https://staging.example.com/api/v1/catalog
```

**Lemmings `v2.1.0` (Same Go Single-Binary Ergonomics + JSON Assertions + Open-Model Dual Latency + LB Skew + CI Gate):**

Save as `catalog-api.yaml`:
```yaml
name: catalog-api-reader
weight: 10
loop: true
plan:
  - name: fetch-catalog
    path: /api/v1/catalog
    method: GET
    chill: 0s
    with-headers:
      - key: Accept
        value: application/json
    want-status: 200
    want-content-type: application/json
    want-json:
      - path: items
        exists: true
    want-body:
      - not-contains: '"error"'
```

Run with open-model arrival pacing, LB attribution, and deterministic CI gates (`exit 2`):
```bash
lemmings \
  -hit https://staging.example.com/ \
  -plan catalog-api.yaml \
  -rate-ramp 50/s:250/s -duration 30s -rogue-rate 0 \
  -conn-mode reuse -lb-header X-Served-By \
  -max-failure-rate 0.01 -p95-budget 250ms -min-plan-pass-rate 0.99 \
  -tty=false -unique-report -save-to ./reports
```

---

## Bombardier Gotchas & Pitfalls — Solved Out of the Box by Lemmings

1. **`fasthttp` Default Breaks HTTP/2 & Real-World Header/TLS Semantics**
   - **Bombardier pitfall:** Defaults to `fasthttp`, which lacks HTTP/2 and deviates from standard RFC HTTP behavior on certain `Host` headers, redirects, and TLS edge cases—forcing `--http2` (which puts you back on Go's `net/http` anyway).
   - **How Lemmings solves it:** Uses hardened Go stdlib `net/http` + `google.golang.org/grpc` with HTTP/2, AEAD/PFS TLS 1.2/1.3, RFC 6265 cookie jars, and dial-time SSRF protection (`SafeDialContext`) out of the box.
2. **Exit Code `0` on Catastrophic `500` Outages & Zero Baseline Diffing**
   - **Bombardier pitfall:** Exits `0` even if your staging deploy returns 100% HTTP `500`s, requiring fragile `jq` wrappers in CI.
   - **How Lemmings solves it:** Native CI gates (`-max-failure-rate`, `-p95-budget`, `-min-plan-pass-rate`, `-min-queue-held`, `-max-queue-wait`) exit `2` on breach, and `lemmings compare -max-capacity-drop` diffs candidate vs. baseline releases automatically.
3. **Zero Multi-Protocol Coverage (No gRPC, MCP, WebSockets, SSE, or JSON-RPC)**
   - **Bombardier pitfall:** HTTP-only single-endpoint tool.
   - **How Lemmings solves it:** Benchmarks **6 native protocols** from the same binary, including zero-`protoc` gRPC Reflection, 3-transport MCP, JSON-RPC 2.0, WebSockets, and SSE (`TTFE`).
4. **Zero State Between Requests, No Feeders & No Soft-Error Validation**
   - **Bombardier pitfall:** Cannot chain login → extract token → POST → poll async job, and counts a `200 OK` `"Redis timeout"` error page as healthy.
   - **How Lemmings solves it:** Per-lemming `InspectingJar`, CSV/TSV/JSONL `feeders:`, 46 `{{gen}}` functions, `extract → {{var}}`, `if:`/`retry:`/`poll-until:`, `want-json`/`want-body`/`not-blank`, and real-browser `-scouts`.
5. **No Automated Capacity Search or Load-Balancer Pinning Detection**
   - **Bombardier pitfall:** Leaves you guessing `-c` limits manually and never detects HTTP/2 connection pinning to a single upstream replica.
   - **How Lemmings solves it:** `lemmings capacity` automates 3-phase binary-search ceiling discovery, while `-conn-mode fresh` vs `reuse` + `-lb-header` computes **Jain's Fairness Index** and **Max Skew %**.
6. **Zero Visual Forensics or Shareable Team Reports**
   - **Bombardier pitfall:** Emits stdout text or raw JSON only.
   - **How Lemmings solves it:** Emits self-contained Synthwave HTML (inline SVG capacity/traffic curves + screenshots), GitHub Markdown, JSON (`schema 2.1`), S3/SMTP delivery, 36 Prometheus metrics, and an authenticated live Admin Triage Portal.

---

## Common Load-Testing Problems & How Lemmings Resolves Them

| Real-World Load Testing Problem | Why Single-URL Blasters Miss It | How Lemmings (`v2.1.0`) Solves It Out of the Box |
| --- | --- | --- |
| **HTTP/2 pinning traffic to 1 pod behind L4 LB** | Single-endpoint blasters never track `X-Served-By` distribution. | `-conn-mode fresh` vs `reuse` + `-lb-header` computes **Jain's Fairness Index**, **Max Skew %**, and `pinned`/`skewed` verdicts across HTTP, WS, and gRPC. |
| **Coordinated omission hiding tail latency spikes** | Closed-loop sockets slow down when the server stalls. | Open-model `-rate`/`-rate-ramp` reports side-by-side **raw service latency vs. CO-corrected latency** + `RateDropped`. |
| **Finding the exact concurrency knee before launch** | Requires manual trial-and-error across multiple runs. | `lemmings capacity` runs exponential doubling → binary search → confirmation re-run and plots an inline SVG Capacity Curve. |
| **Frontend JS errors or blank screens on `200 OK`** | HTTP clients never parse DOM or execute JavaScript. | Automatic `not-blank` + `want-selectors` + real headless Chromium `-scouts` catching `console.error` & uncaught exceptions on `200 OK` pages. |
| **Waiting rooms & rate limits skewing SLOs** | `429`/`503` queue screens pollute page histograms. | Native Concert protocol isolates origin page latency (`186.2ms` p95 on `toktail.app`) from queue wait (`24s` mean) and tracks `queue-timeout` cleanly. |

---

## Getting Started with Load Testing: Frequently Asked Questions

### How do I begin load testing if I've only used CLI benchmarkers like Bombardier?
Keep the same zero-dependency Go CLI experience (now also on Homebrew):
1. Install: `brew tap andreimerlescu/tap && brew install lemmings` (or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest`).
2. Run `lemmings -hit https://staging.example.com/ -crawl -dry-run` to preview discovered routes with zero load—or `lemmings import -from openapi` / `-from curl` to generate a strict plan automatically.
3. Run `lemmings capacity` to discover your host's exact concurrency ceiling, or run `-vus 32 -duration 45s -crawl -review` to visually triage errors in `http://localhost:4000/#token=...`.

### How do I translate Bombardier's `-c`, `-d`, and `-r` into Lemmings `v2.1.0`?
Use `-vus` for `-c` (concurrent users), `-duration` for `-d`, and `-rate <N>/s` (or `-rate-ramp 50/s:300/s`) for `-r`. For raw saturation without think pauses, add `-think-min 0s -think-max 0s -ramp 0s`.

### Why is Lemmings `v2.1.0` the better Go binary over Bombardier for most teams?
Because once your target involves HTTP/2, authentication, multi-route workflows, gRPC/MCP/WS/SSE, load-balanced replicas, or CI regression gating, single-URL `fasthttp` RPS is a vanity metric. Lemmings stays one static Apache-2.0 Go binary while giving you 6 native protocols, automated capacity binary search, CO-corrected dual latency, LB Jain's Fairness, automatic Chrome CDP screenshots, and `lemmings compare`.

> **When Bombardier still fits:** If you are microbenchmarking raw kernel/socket throughput of a single stateless HTTP/1.1 route (e.g., tuning a loopback reverse proxy at 50,000+ RPS of `GET /ping`), Bombardier's `fasthttp` loop is a great specialized microbenchmarker. For end-to-end web, API, multi-protocol, capacity, and CI load testing, Lemmings is the clear winner.

---

## Try Lemmings `v2.1.0` in 60 Seconds

```bash
brew tap andreimerlescu/tap && brew install lemmings
# Or: go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest

# Auto-discover your host's concurrency ceiling with LB skew attribution
lemmings capacity -hit https://staging.example.com/ \
  -capacity-start 2 -capacity-max 128 -lb-header X-Served-By \
  -p95-budget 500ms -max-failure-rate 0.01 \
  -unique-report -save-to ./reports
```

---

⭐ **Built in Go, 6 native protocols, 23 fuzzers, and Apache-2.0 forever. [Star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings)!**

**More Comparisons:** [All Tools Hub](./README.md) · [vs Apache Benchmark (`ab`)](./lemmings-vs-ab.md) · [vs NBomber](./lemmings-vs-nbomber.md) · [vs k6](./lemmings-vs-k6.md) · [vs Gatling](./lemmings-vs-gatling.md) · [vs Locust](./lemmings-vs-locust.md) · [vs JMeter](./lemmings-vs-jmeter.md)
