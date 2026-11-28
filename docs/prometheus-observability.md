# Prometheus Observability

Pass `-observe` (alias `-obs`) to expose an isolated Prometheus `/metrics` endpoint on `127.0.0.1:9090` (configurable via `-metrics-port`).

```bash
lemmings -hit https://staging.example.com/ \
  -terrain 10 -pack 25 -until 2m -ramp 20s \
  -observe -metrics-port 9090 -metrics-url-label path
```

- **Isolated Registry:** Uses a dedicated `prometheus.NewRegistry()` without global Go/process collector pollution.
- **Loopback-Only Binding & DNS-Rebinding Protection (`SEC-04`):** Bound exclusively to `127.0.0.1` (there is no remote-bind flag) and guarded by a `Host` allowlist (`localhost`, `127.0.0.1`, `::1`); non-loopback `Host` headers return `403 Forbidden`. A Prometheus server on another machine cannot scrape `/metrics` directly:
  - **SSH tunnel (works as-is):** `ssh -L 9090:127.0.0.1:9090 <loadgen-host>` lets a remote Prometheus scrape `localhost:9090` directly because it sends `Host: localhost:9090`.
  - **Reverse proxy:** If you front `/metrics` with nginx, Caddy, or Envoy on the loadgen host, the proxy **must rewrite the `Host` header** to a loopback host (e.g., `proxy_set_header Host 127.0.0.1:9090;`) or Lemmings will return `403 Forbidden`.
- **Strict Cardinality & Label Hygiene:**
  - `url` label (`lemmings_visit_duration_seconds`, controlled by `-metrics-url-label path|full|none`): capped at **999** distinct values; overflow grouped under `url="other"`.
  - `protocol` label (`lemmings_protocol_operations_total`): strictly allowlisted to `http`, `mcp`, `jsonrpc`, `ws`, `sse`, or `other`.
  - `operation` label (`lemmings_protocol_operations_total`): sanitized to valid UTF-8 and max `256` bytes (empty → `"unknown"`), capped at **256** distinct values; overflow grouped under `operation="[other]"`.
  - `backend` label (`lemmings_lb_backend_requests_total`): sanitized to valid UTF-8 and max `256` bytes, capped at **128** distinct values; overflow grouped under `backend="[other]"`.
  - Capacity gauge inputs clamp negative, `NaN`, and `Inf` values to `0`.

---

## Metric Catalog (32 Metrics)

### Swarm & Lifecycle (6 Metrics)

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `lemmings_alive` | Gauge | — | Number of lemmings currently active. |
| `lemmings_completed_total` | Counter | — | Lemmings that completed their lifespan normally. |
| `lemmings_failed_total` | Counter | — | Lemmings that failed to start. |
| `lemmings_terrains_online` | Gauge | — | Terrain goroutine groups currently active. |
| `lemmings_overflow_logs_total` | Counter | — | Completed `LifeLog`s routed to the overflow channel. |
| `lemmings_dropped_logs_total` | Counter | — | Completed `LifeLog`s dropped because both primary and overflow channels were full. |

### Plans & Rogue Cohort (`-plan`, 2 Metrics)

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `lemmings_plan_lemmings_total` | Counter | `outcome` | Completed plan-following lemmings grouped by outcome (`passed`, `failed`). |
| `lemmings_rogue_lemmings_total` | Counter | — | Completed rogue lemmings assigned to wander via `-navigation` (`links`/`random`) instead of following a plan. |

### Traffic, Latency & Waiting Rooms (9 Metrics)

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `lemmings_visits_total` | Counter | `status_class` | Completed non-cancelled visits grouped by `2xx`, `3xx`, `4xx`, `5xx`, or `000` (cancelled mid-visit reads are excluded and counted exclusively in `lemmings_cancelled_visits_total`). |
| `lemmings_failed_visits_total` | Counter | — | Visits failing status, transport, truncation, blank-page, protocol, or plan checks. |
| `lemmings_cancelled_visits_total` | Counter | — | Visits interrupted because a lemming's lifespan or the run ended. |
| `lemmings_visit_duration_seconds` | Histogram | `url` *(omitted when `-metrics-url-label none`)* | End-to-end visit latency distribution in seconds (excludes waiting-room wait and asset fetches). |
| `lemmings_bytes_total` | Counter | — | Total decoded response bytes transferred. |
| `lemmings_waiting_room_total` | Counter | — | Total waiting room stays detected. |
| `lemmings_waiting_room_duration_seconds` | Histogram | — | Time spent waiting in virtual queues (tracked separately from HTTP page latency). |
| `lemmings_queue_polls_total` | Counter | — | Total waiting room `/queue/status` poll requests sent. |
| `lemmings_bans_total` | Counter | `status` | Non-queue ban or rate-limit responses observed by HTTP status (`429`, `403`). |

### Static Asset Tier (`-assets`, 2 Metrics)

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `lemmings_assets_total` | Counter | `class`, `status_class` | Same-origin static asset fetches by bounded class (`style`, `script`, `image`, `font`, `audio`, `video`, `data`, `other`) and status class (`2xx`, `3xx`, `4xx`, `5xx`, `000`). |
| `lemmings_asset_duration_seconds` | Histogram | — | Same-origin static asset fetch latency distribution in seconds. |

### Error Forensics & Browser Scouts (5 Metrics)

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `lemmings_artifacts_captured_total` | Counter | `mode` | Error forensic artifacts stored, by capture mode (`cdp-replay`, `cdp-scout`, `http-only`). |
| `lemmings_artifacts_dropped_total` | Counter | `reason` | Error captures skipped or dropped (`deduped`, `queue_full`, `cap_reached`). |
| `lemmings_js_console_errors_total` | Counter | — | Total JavaScript console errors and uncaught exceptions captured across Chromium replays and Scouts. |
| `lemmings_scouts_alive` | Gauge | — | Real-browser Scout lemmings currently running. |
| `lemmings_scout_visits_total` | Counter | `outcome` | Real-browser Scout page navigations by outcome (`ok`, `failed`). |

### Capacity Benchmarking (v2.1, 4 Metrics)

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `lemmings_capacity_current_concurrency` | Gauge | — | Concurrency level most recently tested in `lemmings capacity` / `-capacity` mode. |
| `lemmings_capacity_confirmed_max` | Gauge | — | Confirmed maximum concurrent lemmings (`RecommendedMax`) emitted on `events.CapacityDone`. |
| `lemmings_capacity_level_p95_seconds` | Gauge | — | P95 latency in seconds of the most recent completed capacity level. |
| `lemmings_capacity_level_rps` | Gauge | — | Requests or visits per second of the most recent completed capacity level. |

### Multi-Protocol, Streaming & Load-Balancer Diagnostics (v2.1, 4 Metrics)

| Metric | Type | Labels | Description |
| --- | --- | --- | --- |
| `lemmings_protocol_operations_total` | Counter | `protocol`, `operation`, `outcome` | Total protocol operations by allowlisted `protocol` (`http`, `mcp`, `jsonrpc`, `ws`, `sse`, `other`), bounded `operation` (max 256 → `[other]`, empty → `unknown`), and `outcome` (`ok`, `failed`, `cancelled`). |
| `lemmings_ws_frames_total` | Counter | `direction` | Total WebSocket frames transferred by `direction` (`sent`, `recv`). |
| `lemmings_sse_events_total` | Counter | — | Total Server-Sent Events received across SSE streams and streaming MCP responses. |
| `lemmings_lb_backend_requests_total` | Counter | `backend` | Total requests attributed to each observed load-balancer backend (max 128 → `[other]`). |

---

## Example Prometheus Scrape Config & Queries

```yaml
scrape_configs:
  - job_name: lemmings
    scrape_interval: 2s
    static_configs:
      - targets: ["127.0.0.1:9090"]
```

Useful PromQL expressions during a load test or capacity search:

```promql
# Live requests per second by status class
sum by (status_class) (rate(lemmings_visits_total[15s]))

# Live failure ratio
rate(lemmings_failed_visits_total[30s]) / clamp_min(sum(rate(lemmings_visits_total[30s])), 1)

# 95th percentile visit latency by path
histogram_quantile(0.95, sum by (le, url) (rate(lemmings_visit_duration_seconds_bucket[30s])))

# Protocol operation throughput & error rate (MCP / JSON-RPC / WS / SSE)
sum by (protocol, operation, outcome) (rate(lemmings_protocol_operations_total[15s]))

# Live WebSocket frames/sec by direction and SSE events/sec
sum by (direction) (rate(lemmings_ws_frames_total[15s]))
rate(lemmings_sse_events_total[15s])

# Load-balancer per-backend traffic share (%)
100 * sum by (backend) (rate(lemmings_lb_backend_requests_total[30s]))
  / ignoring(backend) group_left sum(rate(lemmings_lb_backend_requests_total[30s]))

# Live capacity benchmark progress (current concurrency, p95, RPS, confirmed max)
lemmings_capacity_current_concurrency
lemmings_capacity_level_p95_seconds
lemmings_capacity_level_rps
lemmings_capacity_confirmed_max

# Frontend JS error rate observed by Chromium captures & Scouts
rate(lemmings_js_console_errors_total[30s])

# Static asset throughput by class & status (when -assets is enabled)
sum by (class, status_class) (rate(lemmings_assets_total[15s]))

# Concert queue poll rate & ban rate
rate(lemmings_queue_polls_total[15s])
sum by (status) (rate(lemmings_bans_total[30s]))

# Plan cohort pass ratio & rogue lemming completions (when -plan is enabled)
lemmings_plan_lemmings_total{outcome="passed"} / clamp_min(sum(lemmings_plan_lemmings_total), 1)
lemmings_rogue_lemmings_total
```
