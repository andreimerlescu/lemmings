# Arrival-Rate Pacing, `-vus`/`-duration`, Multi-Terrain Capacity & Sovereign Scale

Lemmings v2.1.0 supports both **closed-loop virtual user simulation** and **open-model arrival-rate load generation** with coordinated-omission-free dual latency telemetry, adds ergonomic **`-vus` / `-duration`** aliases, scales automated **Capacity Mode across multiple terrains (`-terrain T`)**, and documents the clean horizontal graduation path to **Sovereign** for multi-region distributed tests.

---

## Closed-Loop vs. Open-Model Arrival Rate

Understanding which load model matches your question prevents the most common benchmarking mistake: **coordinated omission**.

| Dimension | Closed-Loop Model (`-vus` / `-terrain` × `-pack`) | Open-Model Arrival Rate (`-rate` / `-rate-ramp`) |
| --- | --- | --- |
| **How work is generated** | Fixed pool of `N` stateful visitors; each waits for the previous response (plus think time) before sending the next request. | Drift-free clock dispatches requests at an exact target RPS (`R` req/s), independent of server response time. |
| **When the server slows down** | Throughput naturally drops because workers wait for slow responses (hides queue buildup in raw latency). | Arrivals keep coming on schedule; queue wait accumulates and is measured explicitly in **corrected latency**. |
| **Best suited for** | Realistic stateful user journeys, session/cookie/waiting-room behavior, and `lemmings capacity` concurrency ceilings. | SLA/SLO validation under fixed traffic rates (e.g. *"prove p95 < 150ms at 500 req/s"*), spike/ramp testing, and tail-latency audits. |

> **Mutual exclusion:** `-rate` / `-rate-ramp` cannot be combined with `-capacity` (`lemmings capacity` searches closed-loop concurrency ceilings). `Config.Validate()` rejects combining both fail-closed.

---

## Open-Model Arrival Rate (`-rate`, `-rate-ramp`, `-rate-max-workers`)

### Flags & Rate Syntax

| Flag | Default | Examples / Bounds | Description |
| --- | --- | --- | --- |
| `-rate` | `0` *(disabled)* | `50`, `200/s`, `120/m`, `3600/h` (`> 0` up to `100000/s`) | Constant arrival rate over `-until` / `-duration`. Bare numbers default to `/s`. |
| `-rate-ramp` | `""` | `50/s:500/s`, `200/s:20/s`, `600/m:6000/m` | Linear arrival-rate ramp `<start>:<end>` across `-until` / `-duration` (supports both ramp-up and ramp-down). |
| `-rate-max-workers` | `0` *(auto)* | `1..32768`; auto = `clamp(ceil(max(Rate, RateEnd) * 4), 64, 4096)` | Hard cap on persistent worker goroutines serving the arrival queue. |

### Drift-Free Scheduling & Bounded Backpressure

- **Constant rate:** Arrival `k` is scheduled at exact wall-clock offset `t_k = k / R` from window start — zero cumulative ticker drift.
- **Linear ramp (`-rate-ramp R0:R1` over `T`):** Uses the exact integral `N(t) = R0·t + (R1 - R0)/(2T)·t²` solved via the numerically stable Citardauq quadratic formula `t_k = 2k / (R0 + sqrt(R0² + 2(R1 - R0)k/T))` so ramp-ups and ramp-downs hit exact arrival counts without floating-point cancellation.
- **Bounded worker pool & shedding:** Exactly `maxWorkers` persistent workers pull from a bounded channel (`cap = max(maxWorkers * 2, 128)`). Each worker owns its own isolated `*http.Client`, cookie jar, and protocol clients. If the target stalls and saturates both all workers and the queue, late arrivals are **shed immediately** without spawning unbounded goroutines and counted in `rate.dropped` (`lemmings_rate_dropped_total`).

### Coordinated-Omission-Free Dual Latency

Every arrival records its ideal clock timestamp `ScheduledAt`. When a worker begins and finishes the request, Lemmings computes two complementary metrics:

- **Raw Service Latency (`p50` / `p95` / `p99`):** Actual server round-trip time (`finishedAt - workerStart`).
- **Coordinated-Omission-Corrected Latency (`corrected_p50` / `corrected_p95` / `corrected_p99`):** `max(finishedAt - ScheduledAt, serviceLatency)` — capturing both `QueueDelay` (waiting for a free worker because earlier requests stalled) and service execution time.

Both latency distributions, achieved vs. target RPS, scheduled/completed/dropped dispatches, peak active workers, and `max_queue_delay` are surfaced side-by-side in:
- **Reports (`data.rate` / `RateReport`):** JSON (`schema_version: "2.1"`), HTML, and Markdown **Open-Model Arrival Rate & Coordinated Omission** sections.
- **Admin Portal:** Live Synthwave '84 **Arrival Rate & Coordinated Omission** panel.
- **Prometheus (`-observe`):**
  - `lemmings_rate_target_rps` (`Gauge`)
  - `lemmings_rate_dropped_total` (`Counter`)
  - `lemmings_latency_corrected_seconds` (`Histogram`)

### Open-Model Examples

```bash
# Constant 150 req/s for 60s against an HTTP API
lemmings \
  -hit https://api.example.test/v1/items \
  -rate 150/s -duration 60s \
  -p95-budget 200ms -max-failure-rate 0.005 \
  -lb-header X-Served-By \
  -capture=false -save-to ./reports

# Linear ramp from 50 req/s to 500 req/s over 2 minutes with explicit worker ceiling
lemmings \
  -hit https://api.example.test/v1/items \
  -rate-ramp 50/s:500/s -duration 2m \
  -rate-max-workers 1024 \
  -observe -capture=false -save-to ./reports

# Local Neon Arcade open-model rate showcase
make demo      # Terminal 1
make run-rate  # Terminal 2 (50/s for 20s against http://127.0.0.1:8080/)
```

---

## Ergonomic `-vus` and `-duration` Aliases

Coming from k6 or Locust and just want virtual users + run duration without thinking about terrain math? Lemmings v2.1.0 adds familiar top-level shorthand flags alongside its native `-terrain` / `-pack` / `-limit` / `-until` model:

| Alias | Maps To | Example |
| --- | --- | --- |
| `-vus <N>` | Single-terrain closed-loop concurrency (`-terrain 1 -pack N -limit N -ramp 0s`). Mutually exclusive with `-terrain`, `-pack`, `-limit`, `-rate`, `-rate-ramp`, and `-capacity` (in open-model rate mode, cap concurrency with `-rate-max-workers`). | `lemmings -hit https://api.example.test/ -vus 50 -duration 60s` |
| `-duration <dur>` | Alias for `-until <dur>` (lifespan / arrival window duration). | `-duration 2m` ≡ `-until 2m` |

When you want explicit multi-wave ramp topologies or multi-terrain grouping (e.g., 8 terrains × 25 lemmings ramped over 30s with `-ramp-shape fibonacci`), continue using native `-terrain`, `-pack`, `-limit`, `-ramp`, and `-until`.

---

## Multi-Terrain Capacity Scaling (`lemmings capacity -terrain T`)

By default, `lemmings capacity` searches single-terrain concurrency (`-terrain 1`) using its three-phase algorithm (**exponential doubling → binary-search narrowing → confirmation re-run** + throughput peak knee detection). See [`docs/capacity-benchmarking.md`](capacity-benchmarking.md) for the complete single-terrain algorithm and SLO guide.

In v2.1.0, passing **`-terrain T`** (`1..1000`) to `lemmings capacity` scales the search cleanly across `T` concurrent terrains:

- **`-capacity-start`, `-capacity-max`, and `-capacity-precision` operate per terrain.**
- Each probe level launches **`per_terrain × T = total`** concurrent lemmings (enforcing `Max × T <= 100,000` to prevent overflow or runaway concurrency).
- Each `LevelResult` records `per_terrain`, `terrains`, and `concurrency` (total), and `Summary` reports both `recommended_per_terrain` and `recommended_max` (total).
- When `T > 1`, the verdict prints the full multiplication clearly:

```text
Your host can handle 24 lemmings/terrain × 4 terrains = 96 total concurrent lemmings (p95 142.3ms, 0.00% errors, 612.4 req/s).
```

### Multi-Terrain Capacity Example

```bash
# Search 1..64 lemmings per terrain across 4 concurrent terrains (up to 256 total concurrent)
lemmings capacity \
  -hit https://api.example.test/v1/search \
  -terrain 4 \
  -capacity-start 1 -capacity-max 64 -capacity-precision 2 \
  -capacity-level 15s -capacity-cooldown 2s \
  -p95-budget 250ms -max-failure-rate 0.01 \
  -lb-header X-Served-By \
  -capture=false -save-to ./reports
```

Use multi-terrain capacity mode when you want independent terrain groups partitioning work across high-core-count generator hosts or modeling multi-cohort concurrency steps cleanly.

---

## Scaling Horizontally Across Regions with Sovereign

Lemmings is deliberately engineered as a **single, zero-cluster, zero-Node binary** so single-host load simulation and automated capacity discovery require zero control-plane setup.

When your benchmark outgrows a single generator host — or must originate simultaneously from multiple cloud regions, VPCs, or edge geographies — pair Lemmings with **[Sovereign](https://github.com/andreimerlescu/sovereign)**:

```mermaid
flowchart LR
    PLAN["Same Lemmings YAML -plan<br/>+ 0600 Auth Files"] --> SINGLE["Single-Host Truth<br/>Lemmings (1 binary)<br/>Exact host capacity & forensics"]
    SINGLE -->|"Need multi-region /<br/>horizontal fleet scale"| SOV["Sovereign Orchestrator<br/>github.com/andreimerlescu/sovereign"]
    SOV --> R1["Region: us-east<br/>Lemmings Workers"]
    SOV --> R2["Region: eu-central<br/>Lemmings Workers"]
    SOV --> R3["Region: ap-northeast<br/>Lemmings Workers"]
```

| Stage | Tool | What It Answers |
| --- | --- | --- |
| **1. Single-Host Baseline & CI Gate** | **Lemmings** (standalone binary) | Exact single-host sustainable concurrency (`lemmings capacity`), open-model arrival-rate SLOs (`-rate`), L4/L7 LB skew, TLS/mTLS compliance, pure-Go CDP error screenshots, and `lemmings compare` regression gates. |
| **2. Multi-Region Distributed Fleet** | **Lemmings + [Sovereign](https://github.com/andreimerlescu/sovereign)** | Synchronized multi-region waves across distributed compute fleets using your exact same Lemmings YAML `-plan` suites — validating global CDN edge routing, regional failover, and aggregate fleet capacity with zero vendor lock-in. |

Start with Lemmings locally or in CI to lock down your single-host capacity curve and plan pass rate, then graduate cleanly to [github.com/andreimerlescu/sovereign](https://github.com/andreimerlescu/sovereign) whenever you need horizontally distributed execution across regions.
