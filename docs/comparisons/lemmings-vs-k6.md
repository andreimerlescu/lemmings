# Lemmings vs Grafana k6 (`v2.1.0`): 6 Native Protocols, Automated Capacity Search, CO Dual Latency & Visual Forensics vs. AGPL JS Scripting

[![GitHub Repo stars](https://img.shields.io/github/stars/andreimerlescu/lemmings?style=social)](https://github.com/andreimerlescu/lemmings)
[![Release: v2.1.0](https://img.shields.io/badge/version-v2.1.0-ff7edb)](../../CHANGELOG.md)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-36f9f6)](../../LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)

> **TL;DR Verdict:** **Lemmings v2.1.0 is the stronger all-in-one single-binary load tester than Grafana k6 for modern HTTP, gRPC, MCP, JSON-RPC 2.0, WebSocket, and SSE systems.** Earlier v1.x summaries described Lemmings as GET-only HTTP browsing—that is completely obsolete. Today **Lemmings v2.1.0** matches k6 on **open-model arrival-rate pacing** (`-rate`, `-rate-ramp`), **`-vus`/`-duration`** ergonomics, **native gRPC + Server Reflection** (zero `.proto`/`protoc`), **native WebSockets**, and **full stateful workflows** (`GET`–`OPTIONS`, CSV/TSV/JSONL feeders, 46 `{{gen}}` generators, `extract → {{var}}`, `setup`/`teardown`, `if`, `retry`, `poll-until`, `multipart`)—and then goes decisively further with **automated 3-phase capacity discovery (`lemmings capacity`)**, **coordinated-omission-corrected dual latency**, **load-balancer replica skew & Jain's Fairness diagnostics**, **native MCP (`2025-06-18`) & SSE (`TTFE` + `Last-Event-ID`)**, **credential-scrubbed `lemmings import` (cURL/HAR/OpenAPI)**, **non-blocking pure-Go Chrome CDP error screenshots & `-scouts`**, a **free live Admin Triage Portal**, **free CLI regression diffing (`lemmings compare`)**, and **36 cardinality-capped Prometheus `/metrics`**—all under permissive **Apache-2.0** (not AGPL-3.0) with zero `xk6` rebuilds or Grafana Cloud paywalls.
>
> ⭐ **Want pure-Go speed, 6 native protocols, automated capacity discovery, and visual receipts under Apache-2.0?** [Star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings).

| Quick Decision Summary | **Lemmings (`v2.1.0`)** | **Grafana k6** |
| --- | --- | --- |
| **License & Paywalls** | **Apache-2.0** — live Admin Portal, HTML/MD/JSON reports, S3/SMTP, 36 `/metrics`, `lemmings capacity`, and `lemmings compare` are 100% free | **AGPL-3.0** — team UI, historical comparison, and cloud reporting push you toward paid Grafana Cloud k6 |
| **Protocols Built-In** | **6 native:** HTTP/HTTPS, **gRPC + Reflection** (auto-discover), **MCP** (`HTTP`/`SSE`/`stdio`), **JSON-RPC 2.0**, **WebSockets**, **SSE (`TTFE`)** | HTTP/HTTPS, **gRPC + Reflection**, WebSockets (SSE requires `xk6-sse` rebuild; no MCP) |
| **Load & Diagnostics** | Closed-loop (`-vus`/`-duration`), open-model (`-rate`/`-rate-ramp` + **Raw & CO dual latency**), **3-phase `lemmings capacity`**, **LB Jain's Fairness**, **strict AEAD/PFS TLS/mTLS + cert-expiry** | Closed-loop VUs & open-model arrival-rate executors (`dropped_iterations`; no CO-corrected dual latency, no binary-search capacity command, no LB Jain's Fairness) |
| **When Something Breaks** | Non-blocking O(1) pure-Go Chrome CDP screenshot + JS console + cookie jar + scrubbed error body + 4-panel Admin Triage Modal (`-review`) | Terminal check count (`checks... 91%`); browser screenshots require hand-coding `k6/browser` Playwright-style JS |
| **Install in 10 Seconds** | `brew tap andreimerlescu/tap && brew install lemmings` or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest` | `brew install k6` / OS package / Docker |

---

## Side-by-Side Feature Comparison (`Lemmings v2.1.0` vs `k6`)

**Legend:** ✅ **Native / Built-In** · 🟡 **Partial / Plugin / Manual** · ❌ **Not Supported**

| Advanced Capability | Lemmings (`v2.1.0`) | Grafana k6 |
| --- | :---: | :---: |
| Automated capacity discovery (`exp → binary → confirm`) | ✅ (`lemmings capacity`, multi-terrain) | ❌ (manual scripts / repeated runs) |
| Open-model arrival rate + CO-corrected dual latency | ✅ (`-rate`/`-rate-ramp`, Raw + CO latency) | 🟡 (open-model executors + `dropped_iterations`; no CO dual latency) |
| Load-balancer attribution, replica skew & Jain's Fairness | ✅ (`-conn-mode`, `-lb-header`, Jain + skew) | ❌ |
| Native gRPC + Server Reflection (zero `.proto` / `protoc`) | ✅ (`dynamicpb` + read-only auto-discovery) | ✅ (`k6/net/grpc` with `reflect: true`) |
| Native MCP (`2025-06-18`) testing (`HTTP`, `SSE` & `stdio`) | ✅ (3 transports + JSON Schema arg synthesis) | ❌ |
| Native WebSockets & SSE (`TTFE` + `Last-Event-ID`) | ✅ (both native + `TTFE` p50/p95) | 🟡 (WS native; SSE requires `xk6-sse` rebuild) |
| Non-blocking pure-Go Chrome CDP error screenshots & console | ✅ (O(1) `TryReserve` dedup, zero Node.js) | 🟡 (must manually script `k6/browser` + `page.screenshot()`) |
| Hybrid real-browser Scouts alongside HTTP swarm | ✅ (`-scouts 1..8`, zero browser code) | 🟡 (manual `k6/browser` scenario alongside `k6/http`) |
| Strict AEAD/PFS TLS 1.2/1.3 + mTLS + `<30d` cert-expiry alerts | ✅ (zero `-tls-insecure` bypass, ALPN/cipher telemetry) | 🟡 (mTLS client certs; no cipher/ALPN/cert-expiry telemetry) |
| Credential-scrubbed importer (`cURL`, `HAR 1.2`, `OpenAPI 3`) | ✅ (`lemmings import`, strips 20+ secrets, synthesizes `{{gen}}`) | 🟡 (external `har-to-k6` npm / OpenAPI generators) |
| Stateful workflows (feeders, generators, `extract`, `retry`, `poll`) | ✅ (CSV/TSV/JSONL + 46 `{{gen}}`, `setup`/`teardown`, `if`, `retry`, `poll-until`, `multipart`) | ✅ (imperative JavaScript in Goja VM) |
| Live authenticated triage portal (Capacity, LB, TLS & `-review`) | ✅ (HMAC + CSP + CSRF, 4-panel triage modal) | 🟡 (basic `K6_WEB_DASHBOARD` metrics; no triage or screenshots) |
| Built-in CLI baseline regression diff (`p95`, errors & capacity) | ✅ (`lemmings compare -max-capacity-drop`, exit `2`) | ❌ (requires paid Grafana Cloud k6 or custom scripts) |
| Deterministic CI SLO gates (`p95`, failure, plan & capacity) | ✅ (native CLI flags, exit `2`) | ✅ (`options.thresholds` in JS, exit `99`) |
| Self-contained HTML/MD/JSON reports + S3/SMTP delivery | ✅ (HTML + inline SVG + MD + JSON + S3/SMTP) | 🟡 (custom `handleSummary()` JS boilerplate) |
| Native Prometheus `/metrics` scrape (cardinality-capped) | ✅ (`-observe`, 36 metrics, 999-URL cap) | 🟡 (`experimental-prometheus-rw` remote-write push or `xk6`) |
| Dial-time SSRF/IMDS guard, `0600` secrets & 23 fuzz targets | ✅ (`SEC-01`–`SEC-10`, CycloneDX SBOM) | ❌ |
| Permissive license (zero AGPL copyleft / zero cloud lock-in) | ✅ (Apache-2.0; pair with [Sovereign](https://github.com/andreimerlescu/sovereign) for multi-region) | ❌ (AGPL-3.0; managed cloud upsell) |

---

## Performance & Real-World Output Side by Side

Both Lemmings and k6 are compiled in Go—giving both strong single-node concurrency. The critical engineering difference is **per-VU memory overhead** (Lemmings runs lightweight pure-Go goroutines with zero JavaScript VM, whereas k6 embeds a Goja ES5/ES6 JavaScript VM per Virtual User) and **what diagnostics you get automatically when a system degrades under load**.

### Real Verified Lemmings Run Data (`396` Stateful Visitors · `3m0s`)

| Metric | Lemmings on `counthis.app` *(Standard Web App)* | Lemmings on `toktail.app` *(Concert Queue + 503 Chaos)* | What k6 Requires / Captures on These Targets |
| --- | --- | --- | --- |
| **Authoring & Setup** | **0 lines of code** (`-crawl -navigation links`); or `lemmings import -from openapi` | **0 lines of code** (`-crawl -navigation links`) | Must write JavaScript `default function()`, parse links manually with `k6/html`, and author custom `handleSummary()` for HTML/MD output |
| **Visitors & Rescued Score** | `396/396` completed · **`100.0%` rescued** (`384` peak alive) | `396/396` completed · **`89.1%` rescued** (`353/396` flawless, `384` peak alive) | Reports raw `iterations` and `http_reqs`; no built-in per-visitor rescued journey score without custom `Rate` tracking |
| **Visits & Throughput** | **`10,831` page visits** across `10` crawled paths · `60.2` visits/s avg (**`144` visits/s peak**) · `76.15 MB` | **`3,110` page visits** across `4` paths · `17.3` visits/s avg (`77` visits/s peak) · `36.87 MB` | Strong Go HTTP engine, but each VU allocates a Goja JS runtime (typically ~1–5 MB/VU vs. kilobytes per pure-Go lemming) |
| **Origin Page Latency** | **p50 `35.8ms`** · p90 `123.8ms` · **p95 `185.4ms`** · p99 `607.8ms` · **TTFB p95 `144.5ms`** (`<= 0.5%` 4096-bin histogram) | **p50 `43.0ms`** · p90 `69.3ms` · **p95 `186.2ms`** · p99 `206.0ms` · **TTFB p95 `156.5ms`** *(isolated from queue wait)* | Mixes waiting-room holds into `http_req_duration` unless manually split into custom `Trend` metrics; no side-by-side raw vs. CO-corrected latency |
| **Waiting Room & Queueing** | `0` held | **`1,093` held** (`729` admitted, `364` died in line, **`11,685` `/queue/status` polls**, max pos `359`, mean wait `24s`, `3,026` passes) | **Must be hand-coded in JS** (DOM/JSON detection, `room_ticket` polling loop, backoff, admission reload) |
| **Error Forensics & Visual Receipts** | `0` errors · `0` dropped lifelogs | `313` HTTP `503`s (`11.4%`) → **`12` deduplicated 4-part artifacts** + **`12` Chrome CDP screenshots** (`301` deduped, `0` dropped) + JS console `404` on `/favicon.ico` | Prints `http_req_failed: 11.4%`. **Zero screenshots, zero extracted HTML bodies, zero cookie jar snapshot, zero JS console errors** unless you rewrite your test in `k6/browser` |

### Runtime & Architecture Footprint Comparison

| Dimension | Lemmings (`v2.1.0`) | Grafana k6 |
| --- | --- | --- |
| **Binary & Per-VU Engine** | Single `24–27 MB` static Go binary (`CGO_ENABLED=0`); pure-Go goroutines with zero JS interpreter and bounded per-lemming state | Go binary + embedded Goja JS VM initialized per VU (noticeable RAM climb at 500–2,000+ VUs) |
| **Arrival-Rate & Capacity** | Open-model `-rate`/`-rate-ramp` with side-by-side raw & CO-corrected latency (`QueueDelay`) + 3-phase `lemmings capacity` binary search | Open-model arrival-rate executors (`dropped_iterations`); no CO-corrected latency metric and no binary-search capacity mode |
| **Browser Diagnostics** | Hybrid: pure-Go HTTP swarm triggers O(1)-deduped async Chrome CDP replays only on failures + optional `-scouts 1..8` | Either protocol-only (`k6/http`, zero visuals) OR heavy full-browser (`k6/browser`, manual Playwright API scripting) |
| **Release Diffing** | Native `lemmings compare` (diffs p95, failure rate, rescued %, **confirmed capacity**, and error fingerprints with exit `2`) | Not built into OSS CLI; requires Grafana Cloud k6 or custom external diff scripts |

| Live Admin Triage Portal (`http://localhost:4000`) | Self-Contained HTML Report with Embedded Screenshots |
| :---: | :---: |
| ![Lemmings Admin Portal — Dark Mode](../images/dashboard-dark.jpg) | ![Lemmings HTML Report](../images/report.jpg) |

---

## Conventions Translation: How k6 Concepts Map to Lemmings (`v2.1.0`)

Every core k6 concept—including `vus`, `duration`, `ramping-arrival-rate`, `SharedArray` CSV feeders, `setup`/`teardown`, gRPC reflection, and thresholds—maps 1:1 to Lemmings `v2.1.0` with zero JS runtime boilerplate:

| Grafana k6 Convention (JavaScript) | Lemmings (`v2.1.0`) Equivalent | Why Lemmings Is Better |
| --- | --- | --- |
| `k6 run --vus 50 --duration 60s` | `lemmings -vus 50 -duration 60s` *(or `-terrain`/`-pack`/`-limit`/`-until`)* | Familiar ergonomic flags with pure-Go goroutines and zero Goja VM RAM tax |
| `ramping-arrival-rate` executor | `-rate 200/s` or `-rate-ramp 50/s:500/s -rate-max-workers 512` | Citardauq drift-free quadratic schedule + **side-by-side raw & CO-corrected dual latency** |
| `options.scenarios` (multi-workload) | Multi-persona YAML `plans:` with `weight` + `5%` `-rogue-rate` | Exact deterministic weighting (`slot = planCohortIndex % TotalWeight`) + organic crawl coverage |
| `SharedArray` + `papaparse` CSV loader | Built-in `feeders:` (CSV, TSV, JSONL; `circular`/`random`/`unique`/`per-lemming`) | Zero external JS libs; `os.OpenInRoot` confined + `[Feeder redacted]` in reports |
| `export function setup()` / `teardown()` | Top-level `setup:` and cancel-safe 30s `teardown:` blocks | Immutable `setupVars` broadcast cleanly to every lemming; teardown runs even on Ctrl-C |
| `k6/net/grpc` (`reflect: true`) | `-protocol grpc` + `grpc-method:` + `want-grpc-code:` | Zero `.proto` files **plus** zero-config read-only auto-discovery & LB metadata (`x-served-by`) |
| `k6/ws` + `xk6-sse` rebuild | Native `-protocol ws` & `-protocol sse` | Built-in `TTFE` p50/p95 and `Last-Event-ID` resumption with zero `xk6` rebuild |
| `check(res, ...)` + `options.thresholds` | `want-status`, `want-json`, `want-body`, `want-headers`, `want-cookies`, `want-selectors` + `-p95-budget`, `-max-failure-rate`, `-min-plan-pass-rate` | Failed assertions immediately count as failures, trigger 4-part CDP forensics, and gate CI (`exit 2`) |
| `npx har-to-k6` / external OpenAPI tools | Built-in `lemmings import -from curl\|har\|openapi` | Automatically strips 20+ sensitive headers/cookies/query params and synthesizes `{{gen}}` data |
| `__ENV.API_TOKEN` | `-auth-bearer-file` (`0600`) or `${ENV_VAR}` in YAML | Fail-closed startup, zero secrets in `argv`, `json:"-"` exclusion (`SEC-10`) |
| `k6/browser` manual script | Built-in `-capture=true` (auto CDP replay on failures) + `-scouts 2` | Zero Playwright-style browser code to write or maintain |
| `handleSummary(data)` custom JS | Built-in `-save-to ./reports,s3://...,mailto:...` | Emits self-contained HTML (inline SVG + screenshots), GitHub Markdown & JSON (`schema 2.1`) |

### Side-by-Side Example: Stateful Multi-Step Workflow with Dynamic Token Extraction & Arrival-Rate Pacing

**Grafana k6 (`workflow.js` — Goja JS boilerplate, `check()` doesn't fail without thresholds, no CO dual latency, no HTML report or screenshots):**
```javascript
import http from 'k6/http';
import { check } from 'k6';

export const options = {
  scenarios: {
    api: {
      executor: 'ramping-arrival-rate',
      startRate: 20, timeUnit: '1s', preAllocatedVUs: 50, maxVUs: 200,
      stages: [{ target: 100, duration: '60s' }],
    },
  },
  thresholds: { http_req_failed: ['rate<0.01'], http_req_duration: ['p(95)<500'], checks: ['rate>0.99'] },
};

export default function () {
  const login = http.post('https://staging.example.com/api/login', JSON.stringify({
    username: __ENV.DEMO_USER, password: __ENV.DEMO_PASS,
  }), { headers: { 'Content-Type': 'application/json' } });
  check(login, { 'login 200': (r) => r.status === 200 });
  const token = login.json('token');

  const create = http.post('https://staging.example.com/api/jobs', JSON.stringify({
    email: `user-${__VU}-${__ITER}@example.test`,
  }), { headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' } });
  check(create, { 'job 202': (r) => r.status === 202 });
}
```

**Lemmings `v2.1.0` (Strict YAML + `extract → {{var}}` + Built-In `{{email}}`/`{{uuid}}` Generators + `poll-until:` + Open-Model CO Dual Latency + LB Skew + Automatic CDP Screenshots):**

Save as `jobs-workflow.yaml`:
```yaml
name: api-jobs-workflow
weight: 10
stop-on-fail: true
loop: true
plan:
  - name: authenticate
    path: /api/login
    method: POST
    with-headers:
      - key: Content-Type
        value: application/json
    with-body:
      - key: username
        value: "${DEMO_USER}"
      - key: password
        value: "${DEMO_PASS}"
    want-status: 200
    want-json:
      - path: token
        exists: true
    extract:
      - name: auth_token
        json: token

  - name: create-job
    path: /api/jobs
    method: POST
    with-headers:
      - key: Authorization
        value: "Bearer {{auth_token}}"
      - key: Content-Type
        value: application/json
      - key: X-Request-Id
        value: "{{uuid}}"
    body: '{"email":"{{email}}","trace":"{{ulid}}","sent_at":"{{now_rfc3339}}"}'
    want-status: 202
    want-json:
      - path: status
        is: pending
    extract:
      - name: job_id
        json: job_id

  - name: wait-job-ready
    path: "/api/jobs/{{job_id}}"
    method: GET
    with-headers:
      - key: Authorization
        value: "Bearer {{auth_token}}"
    poll-until:
      timeout: 5s
      interval: 50ms
      want-status: 200
      want-json:
        - path: status
          is: ready
    want-status: 200
```

Validate with `-dry-run`, then run an open-model arrival-rate ramp with dual latency, LB skew attribution, and CI gates:
```bash
export DEMO_USER="player1"
export DEMO_PASS="staging-pass"
lemmings -hit https://staging.example.com/ -plan jobs-workflow.yaml -dry-run

lemmings \
  -hit https://staging.example.com/ \
  -plan jobs-workflow.yaml \
  -rate-ramp 20/s:100/s -duration 60s -rate-max-workers 200 \
  -lb-header X-Served-By \
  -min-plan-pass-rate 0.99 -max-failure-rate 0.01 -p95-budget 500ms \
  -observe -tty=false -unique-report -save-to ./reports
```

---

## Grafana k6 Gotchas & Pitfalls — Solved Out of the Box by Lemmings (`v2.1.0`)

1. **The "`check()` Failed, Yet k6 Exited `0`!" Trap**
   - **k6 pitfall:** Failing `check()` assertions in k6 do **not** fail the test or return a non-zero exit code unless duplicated into `options.thresholds` (`checks: ['rate>0.99']`).
   - **How Lemmings solves it:** Every failed `want-*` assertion (`want-status`, `want-json`, `want-grpc-code`, `want-body`, `want-headers`, `want-cookies`, `want-selectors`) immediately marks the visit failed, feeds `-max-failure-rate` / `-min-plan-pass-rate` (`exit 2`), and triggers 4-part Error Forensics.
2. **Coordinated Omission Hidden When Workers Saturate**
   - **k6 pitfall:** k6's arrival-rate executors track `dropped_iterations`, but do not print a side-by-side **raw service latency vs. coordinated-omission-corrected latency** breakdown out of the box.
   - **How Lemmings solves it:** `-rate` / `-rate-ramp` records both raw service `p50`/`p95`/`p99` and `corrected_p50`/`corrected_p95`/`corrected_p99` + `max_queue_delay` + `RateDropped` in CLI, Admin Portal, HTML/MD/JSON, and Prometheus.
3. **No Automated Capacity Discovery or Load-Balancer Skew Diagnostics**
   - **k6 pitfall:** Finding your host's true SLO-bounded concurrency ceiling means manually guessing VUs across repeated runs; detecting HTTP/2 pod pinning requires writing custom response-header counters.
   - **How Lemmings solves it:** `lemmings capacity` automates 3-phase **exponential doubling → binary search → confirmation re-run** with `-max-capacity-drop` CI gating, while `-conn-mode fresh|http1|reuse` + `-lb-header` computes **Jain's Fairness Index** and **Max Skew %** automatically across HTTP, WS, and gRPC.
4. **Goja Is NOT Node.js & `xk6` Recompile Tax**
   - **k6 pitfall:** k6's Goja JS VM breaks standard Node/npm packages, burns RAM per VU, and requires compiling custom Go `xk6` binaries just to get SSE (`xk6-sse`) or extra sinks.
   - **How Lemmings solves it:** Ships **6 native protocols** (including SSE with `TTFE`, MCP 3 transports, gRPC Reflection, JSON-RPC 2.0, WebSockets), **46 built-in `{{gen}}` generators**, **36 native Prometheus `/metrics`**, and **S3/SMTP delivery** inside one prebuilt `24–27 MB` Go binary.
5. **AGPL-3.0 Copyleft & Grafana Cloud Paywalls for Visuals / Diffs**
   - **k6 pitfall:** Core k6 is **AGPL-3.0**, and team dashboards, rich HTML reports, and run-to-run diffs require custom `handleSummary()` hooks or paid Grafana Cloud k6.
   - **How Lemmings solves it:** **Apache-2.0** forever, with a free authenticated Synthwave Admin Triage Portal, self-contained HTML/Markdown/JSON reports, and `lemmings compare` included in the CLI.
6. **No Automatic Failure Screenshots (`k6/browser` Is Heavy Manual Scripting)**
   - **k6 pitfall:** `k6/http` gives zero screenshots or JS console diagnostics; switching to `k6/browser` means writing Playwright-style browser scripts and paying browser CPU for every VU.
   - **How Lemmings solves it:** High-scale pure-Go HTTP VUs trigger O(1)-deduped async Chrome CDP replays *only* on failures (zero Node.js), plus optional `-scouts 1..8` real-browser visitors running alongside the swarm to catch client-side JS errors on `200 OK` pages.

---

## Common Load-Testing Problems & How Lemmings Resolves Them

| Real-World Load Testing Problem | Why It Hurts in k6 | How Lemmings (`v2.1.0`) Solves It Out of the Box |
| --- | --- | --- |
| **"How many concurrent users can this server actually sustain?"** | You manually guess VU counts across 6–8 trial-and-error runs. | `lemmings capacity -capacity-start 2 -capacity-max 256 -p95-budget 500ms` runs exponential doubling → binary search → confirmation re-run and prints an exact confirmed capacity verdict + SVG Capacity Curve. |
| **"One Kubernetes pod is at 100% CPU while 3 replicas sit idle"** | HTTP/2 connection reuse pins VUs to one upstream pod invisibly. | `-conn-mode fresh` vs `reuse` + `-lb-header X-Served-By` measures **Jain's Fairness Index**, **Max Skew %**, and flags `pinned`/`skewed` verdicts across HTTP, WS, and gRPC. |
| **"Benchmarking our new MCP server or SSE LLM stream"** | No native MCP client; SSE requires compiling `xk6-sse`. | Native `-protocol mcp` (Streamable HTTP, Legacy SSE, `stdio` with safe read-only `tools/list` auto-discovery) and native `-protocol sse` (`TTFE` p50/p95 + `Last-Event-ID`). |
| **"Debugging `5xx` or broken UI renders in CI"** | CI logs show `http_req_failed: 4.2%` with zero screenshot or cookie state. | Self-contained HTML & GitHub Markdown reports embed deduplicated Chrome CDP screenshots, JS console errors, cookie jar health, and scrubbed error bodies automatically. |
| **"Preventing secret leaks, TLS regressions & SSRF in CI"** | Raw logs can leak tokens; `-k` / `insecureSkipTLSVerify` silently hides broken certs. | Strict AEAD/PFS TLS 1.2/1.3 & mTLS with **zero `-tls-insecure` flag**, `<30d` cert-expiry alerts, mode-`0600` `-auth-bearer-file`, dial-time `SafeDialContext` IMDS guard, and 23 fuzz targets (`SEC-01`–`SEC-10`). |

---

## Getting Started with Load Testing: Frequently Asked Questions

### How do I start load testing with Lemmings if I've never used a load tester before?
1. Install in one command: `brew tap andreimerlescu/tap && brew install lemmings` (or `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest`).
2. Try the bundled local demo (`make demo-grpc` + `make run-forensics` or `make run-capacity`) and open `http://localhost:4000/#token=...`.
3. Import an existing API spec or recording with zero leaked secrets: `lemmings import -from openapi -in ./openapi.yaml -out ./plans/api.yaml` (or `-from curl` / `-from har`), validate with `-dry-run`, then run `lemmings capacity` or `-vus`/`-duration` / `-rate-ramp`.

### How do I migrate my existing k6 JavaScript tests to Lemmings `v2.1.0`?
Map `--vus`/`--duration` directly to `-vus`/`-duration`, convert `ramping-arrival-rate` to `-rate-ramp`, move `SharedArray` CSVs to `feeders:`, map `setup()`/`teardown()` to YAML `setup:`/`teardown:`, move dynamic variables to `extract:` → `{{var}}`, convert `check()` calls into `want-status`/`want-json`/`want-body`/`want-headers`/`want-cookies`, and pass `options.thresholds` as CLI flags (`-p95-budget`, `-max-failure-rate`, `-min-plan-pass-rate`). Validate every line in milliseconds with `-dry-run`.

### Does Lemmings support multi-region distributed scale like k6 Cloud?
Yes—a single Lemmings binary easily saturates modern multi-core hosts using lightweight Go goroutines, and when you need synchronized multi-region fleets across cloud VPCs using your exact same Lemmings YAML plans, pair Lemmings cleanly with **[Sovereign](https://github.com/andreimerlescu/sovereign)**.

### Why is Lemmings `v2.1.0` a better default choice than k6 for modern systems?
Because Lemmings gives you pure-Go speed under **Apache-2.0** (zero AGPL, zero Goja JS VM tax, zero `xk6` rebuilds), covers **6 native protocols** (HTTP, gRPC Reflection, MCP, JSON-RPC 2.0, WebSockets, SSE), and adds **automated 3-phase capacity discovery**, **CO-corrected dual latency**, **LB Jain's Fairness skew**, **strict AEAD/PFS TLS & cert-expiry telemetry**, **non-blocking Chrome CDP error screenshots**, a **free live Admin Triage Portal**, and **free `lemmings compare` CLI diffing**.

> **When k6 still fits:** If you rely on custom third-party **`xk6` extensions** for non-HTTP/non-RPC protocols (such as Kafka, Redis, or SQL drivers driven from JavaScript) or your org is already standardized on paid **Grafana Cloud k6** managed SaaS runners, k6 has a deep JS/Grafana ecosystem. For self-hosted HTTP, gRPC, MCP, JSON-RPC, WebSocket, and SSE load testing, automated capacity discovery, and visual error forensics, Lemmings `v2.1.0` wins decisively.

---

## Try Lemmings `v2.1.0` in 60 Seconds

```bash
# Install via Homebrew (macOS & Linux) or Go 1.27+
brew tap andreimerlescu/tap && brew install lemmings
# Or: go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest

# Auto-import an OpenAPI spec with automatic credential scrubbing
lemmings import -from openapi -in ./openapi.yaml -out ./plans/api.yaml

# Discover your host's exact concurrency ceiling automatically (3-phase search)
lemmings capacity -hit https://staging.example.com/ \
  -capacity-start 2 -capacity-max 128 -p95-budget 500ms -max-failure-rate 0.01 \
  -save-to ./reports
```

**Using an AI coding agent?** Point it at [`SKILL.md`](../../SKILL.md) to auto-author multi-protocol, feeder-backed, SEC-10-safe YAML suites from your codebase.

---

⭐ **Skip AGPL lock-in, `xk6` rebuilds, and blind failure tables — [star `andreimerlescu/lemmings` on GitHub](https://github.com/andreimerlescu/lemmings)!**

**More Comparisons:** [All Tools Hub](./README.md) · [vs Apache Benchmark (`ab`)](./lemmings-vs-ab.md) · [vs Bombardier](./lemmings-vs-bombardier.md) · [vs NBomber](./lemmings-vs-nbomber.md) · [vs Gatling](./lemmings-vs-gatling.md) · [vs Locust](./lemmings-vs-locust.md) · [vs JMeter](./lemmings-vs-jmeter.md)
