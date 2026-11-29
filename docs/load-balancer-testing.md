# Load-Balancer Diagnostics & Multi-Target Testing

Many production outages happen *behind* the load balancer: one pod silently absorbs 85% of requests because HTTP/2 connection reuse pinned clients to a single upstream, an unhealthy node stays in rotation with elevated p95 latency, or a sticky cookie fails to spread traffic evenly across replicas.

Lemmings v2.1.0 ships built-in **Load-Balancer Diagnostics** (`-conn-mode`, `-lb-header`, comma-separated multi-target `-hit`, and `-target-strategy`) that work across **HTTP(S), MCP, JSON-RPC 2.0, WebSockets, and SSE** and compute **Jain's Fairness Index**, **Max Skew %**, per-backend latency/failure/reuse tables, and an automated balance verdict.

---

## Controlling Connection Behavior (`-conn-mode` / `-cm`)

Load balancers route traffic differently at Layer 4 (per TCP connection) vs. Layer 7 (per HTTP request). Choose the right `-conn-mode` for the layer you are verifying:

| Mode | Alias Value | Transport Behavior | When to Use |
| --- | --- | --- | --- |
| **Keep-Alive + HTTP/2** *(default)* | `-conn-mode reuse` | `ForceAttemptHTTP2: true`, persistent keep-alive pool (`MaxConnsPerHost: 6`). | Realistic steady-state browsers, gRPC/HTTP2 SDKs, and detecting HTTP/2 connection pinning behind L4 load balancers. |
| **HTTP/1.1 Keep-Alive** | `-conn-mode http1` | `ForceAttemptHTTP2: false`, ALPN `h2` disabled, HTTP/1.1 keep-alive pool (`MaxIdleConnsPerHost: 6`). | Testing L7 HTTP/1.1 request routing (nginx, Envoy, ALB) without HTTP/2 stream multiplexing. |
| **Fresh Connection Per Request** | `-conn-mode fresh` | `DisableKeepAlives: true`, HTTP/2 disabled (`MaxIdleConns: -1`). New TCP (+ TLS) handshake on every request. | Testing **L4 load balancers** (AWS NLB, IPVS, HAProxy TCP, Kubernetes `kube-proxy`), cold TLS handshake overhead, and verifying true backend pool health without keep-alive stickiness. |

> **Diagnosing Pinning in 30 Seconds:** Run the exact same test once with `-conn-mode reuse` and once with `-conn-mode fresh`. If `reuse` reports `pinned` or `skewed` while `fresh` reports `balanced`, your L4/HTTP2 layer is pinning long-lived connections onto a subset of replicas.

---

## Backend Attribution (`-lb-header` / `-lbh`)

Lemmings identifies which backend served every HTTP, MCP, JSON-RPC, SSE, and WebSocket (`101` upgrade) response via `protocol.ResolveLBBackend`:

1. **Explicit `-lb-header` (comma-separated):** Checked in the order specified; the first non-empty response header wins (e.g., `-lb-header X-Served-By,Fly-Machine-ID,X-Pod-Name`).
2. **Automatic common headers (when `-lb-header` is omitted):** Lemmings automatically checks these headers in order:
   - `X-Served-By`
   - `X-Backend`
   - `X-Backend-Server`
   - `X-Upstream`
   - `Fly-Machine-ID`
   - `X-Served-From`
   - `Server-Id`
3. **TCP Peer Fallback:** If no candidate header is present, Lemmings falls back to the remote TCP socket address (`ip:port`), which distinguishes targets in a multi-target `-hit` pool even when upstream servers emit no custom headers.

Every extracted backend string is stripped of CR/LF/NUL, scrubbed through `secrets.ScrubText`, clipped to `128` bytes, and cardinality-bounded at **128 unique backends** (`[other backends]` in reports, `[other]` in Prometheus `lemmings_lb_backend_requests_total{backend}`).

> **When `LoadBalancer` appears in reports:** Lemmings generates the `load_balancer` report section (CLI, Admin Portal `#lb-section`, HTML, Markdown, and JSON) whenever any of these is true: `-lb-header` is set, `-hit` has multiple targets, `-conn-mode fresh` is enabled, or more than 1 distinct backend is observed.

---

## Multi-Target Client Pools (`-hit` & `-target-strategy` / `-ts`)

You can target multiple backend instances directly by passing a comma-separated list to `-hit`:

```bash
lemmings \
  -hit http://10.0.1.11:8080/rpc,http://10.0.1.12:8080/rpc,http://10.0.1.13:8080/rpc \
  -protocol jsonrpc \
  -rpc-method health.ping \
  -target-strategy round-robin \
  -conn-mode reuse \
  -lb-header X-Served-By \
  -terrain 3 -pack 10 -until 30s \
  -save-to ./reports
```

### Multi-Target Validation Rules
- **Homogeneous scheme family:** `http://` and `https://` may be mixed in a pool, and `ws://` and `wss://` may be mixed in a pool, but HTTP and WebSocket schemes cannot be combined in one pool. `stdio://` permits only a single target.
- **Deduplication:** Duplicate entries are deduplicated while preserving first-seen order.
- **Report directory naming:** Multi-target pools automatically save under `<save-to>/lemmings/<first-host>-pool/` so pool reports stay cleanly separated from single-host reports.

### Target Selection Strategies (`-target-strategy` / `-ts`)

| Strategy | Behavior | Use Case |
| --- | --- | --- |
| `round-robin` *(default)* | Global atomic counter cycles strictly across targets (`0, 1, 2, 0, 1, 2...`). | Even client-side load spreading across replicas or canary pools. |
| `random` | Uniform random target selection per request using each lemming's PRNG. | Stochastic client-side load balancing (e.g., DNS A-record rotation). |
| `sticky-lemming` | Pins lemming `#N` deterministically to `targets[(N - 1) % len(targets)]` for its entire lifespan. | Testing stateful session stickiness, per-pod caches, or WebSocket/MCP session affinity. |

---

## Interpreting Jain's Fairness Index, Max Skew & Verdicts

Lemmings computes two complementary distribution statistics across all observed backends $x_1, x_2, \dots, x_n$ (where $x_i$ is hits served by backend $i$):

### 1. Jain's Fairness Index (`jain_fairness`)

$$J(x_1, \dots, x_n) = \frac{\left(\sum_{i=1}^{n} x_i\right)^2}{n \cdot \sum_{i=1}^{n} x_i^2}$$

- Range: **`1/n`** (all requests hit 1 backend) to **`1.000`** (every backend served the exact same count).
- Example with 3 backends:
  - `333 / 333 / 334` → `J = 1.000` (perfectly balanced)
  - `500 / 250 / 250` → `J = 0.889` (skewed)
  - `1000 / 0 / 0` → `J = 0.333` (pinned)

### 2. Max Skew % (`max_skew_percent`)

$$\text{MaxSkew} = \max_{i=1..n} \left| \frac{100 \cdot x_i}{\sum_j x_j} - \frac{100}{n} \right|$$

Measures the largest percentage-point deviation of any backend's observed traffic share from the ideal equal share (`100 / n %`).

### 3. Automated Balance Verdict (`balance_verdict`)

| Verdict | Exact Condition | Meaning & Recommended Action |
| --- | --- | --- |
| `balanced` | `backends_count >= 2` AND `max_skew_percent <= 15.0` AND `jain_fairness >= 0.90` | Traffic is distributed evenly across observed backends. |
| `skewed` | `backends_count >= 2` AND (`max_skew_percent > 15.0` OR `jain_fairness < 0.90`) | One or more backends are taking disproportionate traffic. Check weights, slow-start ramp, least-connections backlog, or uneven client keep-alives. |
| `pinned` | `backends_count == 1` when `len(targets) > 1` OR `-lb-header` was explicitly configured | All traffic landed on a single backend despite expecting multiple nodes. Re-test with `-conn-mode fresh` to separate HTTP/2 connection pinning from unhealthy upstream targets or misconfigured session stickiness. |
| `single` | `backends_count <= 1` without multi-target pool or explicit `-lb-header` | Single-node target (expected when no LB pool is in front). |

### Per-Backend Breakdown Table

For every observed backend, reports include:
- `hits` and `share_percent`
- `failed` and `fail_rate` (immediately catches a single "poison pod" returning 500s while other pods are healthy)
- `reused_percent` (connection reuse share — `0%` under `-conn-mode fresh`, high under `reuse`/`http1`)
- `p50`, `p95`, and `p99` latency per backend (spots noisy-neighbor or cold-cache replicas)

---

## Hands-On Recipes (Neon Arcade)

Neon Arcade (`examples/demo`) stamps `X-Served-By: arcade-node-{1,2,3}` on `/mcp`, `/mcp/sse`, `/rpc`, `/ws`, and `/events` and provides `-lb-skew` (`0.0` = perfectly round-robin, `0.65` = heavy skew toward `arcade-node-1`, `1.0` = completely pinned to `arcade-node-1`):

```bash
# 1. Verify balanced distribution (default -lb-skew 0)
go run ./examples/demo -addr 127.0.0.1:8080 -lb-skew 0
# In terminal 2:
make run-rpc
# Expect: backends_count=3, jain_fairness≈1.000, max_skew_percent≈0%, balance_verdict="balanced"

# 2. Simulate a skewed backend pool
go run ./examples/demo -addr 127.0.0.1:8080 -lb-skew 0.65
# In terminal 2:
lemmings -hit http://127.0.0.1:8080/rpc \
  -plan examples/plans/rpc-loadbalancer.yaml \
  -conn-mode fresh -lb-header X-Served-By \
  -terrain 2 -pack 6 -until 15s -save-to ./reports
# Expect: balance_verdict="skewed", arcade-node-1 taking ~76% share

# 3. Simulate a pinned backend (all traffic to arcade-node-1)
go run ./examples/demo -addr 127.0.0.1:8080 -lb-skew 1.0
# Expect: backends_count=1, balance_verdict="pinned"
```

### Live Observability

- **Admin Portal (`#lb-section`):** Displays live Jain's Fairness Index, Max Skew %, and per-backend share bars, hits, failures, and p95 latency updated every second.
- **Prometheus (`-observe`):** Scrape `lemmings_lb_backend_requests_total{backend}` to chart live per-backend traffic share:

```promql
# Live per-backend request share (%)
100 * sum by (backend) (rate(lemmings_lb_backend_requests_total[30s]))
  / ignoring(backend) group_left sum(rate(lemmings_lb_backend_requests_total[30s]))
```
