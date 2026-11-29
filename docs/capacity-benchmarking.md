# Automated Host Capacity Benchmarking

Traditional load tests answer *"Did my service survive 50 users?"* **Lemmings Capacity Mode** (`lemmings capacity ...` or `-capacity` / `-cap`) answers the question operators actually care about:

> **"How many concurrent lemmings can my host sustain before p95 latency or errors break my SLO?"**

Capacity Mode works identically across **every protocol Lemmings supports** — HTTP/HTTPS websites & REST APIs, MCP servers (Streamable HTTP, Legacy HTTP+SSE, and `stdio`), JSON-RPC 2.0 (HTTP & WebSocket), WebSockets, and Server-Sent Events (SSE) — with zero code changes to your target.

---

## How Capacity Discovery Works

Lemmings executes a deterministic, three-phase search backed by `internal/capacity`:

```mermaid
flowchart LR
    PRE["Pre-flight Once<br/>(URLPool or MCP Auto-Discovery)"] --> P1["Phase 1: Doubling<br/>start, 2×, 4×, 8× ... ≤ max"]
    P1 -->|"First SLO miss at hi"| P2["Phase 2: Binary Narrowing<br/>mid = lo + (hi - lo)/2<br/>until hi - lo ≤ precision"]
    P1 -->|"Passed at max (AtMax)"| P3
    P2 --> P3["Phase 3: Confirmation Re-Run<br/>Re-probe winning lo"]
    P3 -->|"Confirmed"| DONE["Verdict + SVG Curve + Reports"]
    P3 -->|"Failed (FellBack)"| DONE
```

### Phase 1 — Exponential Doubling (`doubling`)
Starting at `-capacity-start` (default `1`), Lemmings runs a fixed-concurrency probe level (`Terrain = 1`, `Pack = n`, `Limit = n`, `Ramp = 0`, `Until = -capacity-level`) and doubles concurrency (`1 → 2 → 4 → 8 → 16 → ...`, clamped to `-capacity-max`, default `1024`) until either:
- A level misses your SLO thresholds (setting the upper failing bound `hi = n`), or
- Concurrency reaches `-capacity-max` and still passes (`AtMax = true`).

### Phase 2 — Binary-Search Narrowing (`narrowing`)
Whenever the starting level passed (`lo > 0`) and a higher level failed (`hi > 0`), Lemmings narrows `[lo, hi]` via midpoint probes `mid = lo + (hi - lo) / 2` until `hi - lo <= -capacity-precision` (default `1`). Passing midpoints raise `lo`; failing midpoints lower `hi`.

### Phase 3 — Confirmation Re-Run (`confirm`)
When `-capacity-confirm` is `true` (default) and `lo > -capacity-start`, Lemmings re-runs the winning concurrency level `lo` once after a cooldown pause to catch noisy single-window spikes:
- **Confirmed:** `RecommendedMax = lo` and `Best` reflects the confirmed probe level.
- **Unconfirmed (`FellBack = true`):** `lo` is recorded in `unconfirmed`, removed from passing levels, `AtMax` is cleared, and Lemmings falls back to the highest previously passing level.

### Cooldown, Pre-Flight Reuse & Saturation Pacing
- **Cooldown (`-capacity-cooldown`, default `2s`):** Pauses between consecutive probe levels so server thread pools, connection queues, and GC cycles settle before the next concurrency step.
- **One-shot pre-flight:** Origin URL indexing (HTTP) or MCP tool auto-discovery (`initialize` + `tools/list` + `list_projects` seeding + probe) runs **once** before Phase 1 and is reused cleanly across every level.
- **Saturation pacing for non-HTTP protocols:** When targeting `mcp`, `jsonrpc`, `ws`, or `sse` without explicitly setting `-think-min` or `-think-max`, capacity levels automatically set `ThinkMin = 0` and `ThinkMax = 0` so each concurrent lemming drives continuous back-to-back requests. Pass `-think-min` / `-think-max` explicitly if you want paced agents.
- **Peak Throughput Knee (`Peak`):** Across all completed levels, Lemmings tracks the level with the highest observed `RPS`. If `Peak.Concurrency < Best.Concurrency`, the verdict calls out that throughput already peaked earlier — a classic signal of server-side queueing where latency has not yet breached your p95 budget even though throughput stopped scaling.

---

## CLI Usage & Flags

Run capacity discovery via either the `lemmings capacity` subcommand or the `-capacity` (`-cap`) flag. Both are equivalent (`lemmings capacity ...` prepends `-capacity=true` before parsing flags, so every standard flag — `-protocol`, `-plan`, `-auth-bearer-file`, `-lb-header`, `-conn-mode`, `-observe`, `-review`, `-save-to` — works identically):

```bash
lemmings capacity -hit http://127.0.0.1:8080/mcp [flags]
# equivalent to:
lemmings -capacity -hit http://127.0.0.1:8080/mcp [flags]
```

| Flag | Alias | Default | Range / Values | Description |
| --- | --- | --- | --- | --- |
| `-capacity` | `-cap` | `false` | `bool` | Enable automated capacity search (automatically `true` via `lemmings capacity`). |
| `-capacity-start` | — | `1` | `1..100000` | Starting concurrent lemmings for Phase 1 doubling. |
| `-capacity-max` | — | `1024` | `start..100000` | Maximum concurrency ceiling. |
| `-capacity-precision` | — | `1` | `1..1000` | Binary-search stopping granularity (`hi - lo <= precision`). Raise to `2` or `4` for faster coarse bounds at high concurrency. |
| `-capacity-level` | — | `20s` | `> 0` | Probe window duration per concurrency level. |
| `-capacity-cooldown` | — | `2s` | `>= 0` | Pause between consecutive probe levels (`0s` disables). |
| `-capacity-confirm` | — | `true` | `bool` | Re-run winning concurrency level once to confirm stability (`-capacity-confirm=false` skips Phase 3). |

### SLO Threshold Flags

Every probe level passes if and only if **at least 1 visit completed** AND every active SLO gate passes:

| Flag | Alias | Capacity Default | Behavior |
| --- | --- | --- | --- |
| `-p95-budget` | `-p95` | `2s` *(when unset)* | Maximum allowed p95 latency for each probe level. |
| `-max-failure-rate` | `-mfr` | `0.01` *(1%, when unset)* | Maximum allowed failure fraction (`errors / completed_visits`) in `[0, 1]`. |
| `-min-plan-pass-rate` | `-mppr` | *(disabled unless set)* | Minimum plan cohort pass share in `[0, 1]` (requires `-plan`). |

> **Zero-Capacity Exit Code:** If even `-capacity-start` misses the SLO (and the run was not interrupted by `Ctrl-C`), `RecommendedMax` is `0`, a `"capacity benchmark"` CI gate fails, and Lemmings exits with **code `2`**.

---

## Recipes

### 1. Local Neon Arcade MCP Capacity Benchmark (`make run-capacity`)

Neon Arcade (`examples/demo`) exposes `/mcp` with a configurable concurrency semaphore (`-mcp-slots`, default `8`, 15 ms simulated work per tool call):

```bash
# Terminal 1 — start Neon Arcade with 8 concurrent MCP execution slots
go run ./examples/demo -addr 127.0.0.1:8080 -mcp-slots 8

# Terminal 2 — discover exact sustainable concurrency
make run-capacity
```

Or invoke directly with custom SLO bounds:

```bash
lemmings capacity \
  -hit http://127.0.0.1:8080/mcp \
  -protocol mcp \
  -capacity-start 1 \
  -capacity-max 64 \
  -capacity-level 5s \
  -capacity-cooldown 1s \
  -p95-budget 150ms \
  -max-failure-rate 0.01 \
  -lb-header X-Served-By \
  -capture=false \
  -save-to ./reports
```

### 2. Graphicle (`graphicle.dev`) MCP Capacity Benchmark

Store your Graphicle API key in a mode-`0600` file (never pass tokens as CLI flags or commit them to YAML plans):

```bash
# One-time setup (replace with your own token; never commit this file)
mkdir -p ~/.config/lemmings
umask 077 && printf '%s\n' "<your-graphicle-token>" > ~/.config/lemmings/graphicle.token
chmod 600 ~/.config/lemmings/graphicle.token

# Option A — Zero-config safe read-only auto-discovery + list_projects seeding
lemmings capacity \
  -hit https://mcp.graphicle.dev/mcp \
  -protocol mcp \
  -auth-bearer-file ~/.config/lemmings/graphicle.token \
  -capacity-start 1 \
  -capacity-max 64 \
  -capacity-level 20s \
  -capacity-cooldown 2s \
  -p95-budget 2s \
  -max-failure-rate 0.01 \
  -capture=false \
  -unique-report \
  -save-to ./reports

# Option B — Explicit multi-step Graphicle YAML plan with {{project_id}} chaining
lemmings capacity \
  -hit https://mcp.graphicle.dev/mcp \
  -protocol mcp \
  -plan examples/plans/graphicle-mcp.yaml \
  -auth-bearer-file ~/.config/lemmings/graphicle.token \
  -capacity-start 1 \
  -capacity-max 64 \
  -capacity-level 20s \
  -p95-budget 2s \
  -max-failure-rate 0.01 \
  -min-plan-pass-rate 0.99 \
  -capture=false \
  -unique-report \
  -save-to ./reports
```

### 3. HTTP / Multi-Persona Website Capacity Benchmark

```bash
lemmings capacity \
  -hit https://staging.example.com/ \
  -plan ./plans/ \
  -capacity-start 4 \
  -capacity-max 256 \
  -capacity-precision 4 \
  -capacity-level 30s \
  -capacity-cooldown 5s \
  -p95-budget 500ms \
  -max-failure-rate 0.01 \
  -min-plan-pass-rate 0.98 \
  -tty=false \
  -save-to ./reports
```

---

## Reading the Verdict & SVG Capacity Curve

### Terminal & Report Verdict

At completion, Lemmings prints and embeds a single headline verdict:

```text
Your host can handle 24 concurrent lemmings (p95 142.3ms, 0.00% errors, 168.4 req/s).
```

Additional contextual callouts are appended automatically when relevant:
- **`Fell back from unconfirmed N.`** — Phase 3 confirmation failed at `N`, so `RecommendedMax` stepped back to the highest stable level.
- **`Reached configured ceiling (M); true capacity may be higher.`** — Every level up to `-capacity-max` passed; re-run with a higher `-capacity-max` (and higher `-capacity-start`).
- **`Throughput peaked earlier at K concurrent (X.X req/s).`** — Throughput plateaued or declined above `K` even though p95 stayed within your SLO up to `Best`.
- **`Search was interrupted; result reflects the highest level completed.`** — Stopped early via `Ctrl-C` / `SIGTERM`; partial report and SVG curve are still saved.

### Inline SVG Capacity Curve (HTML Report)

Every HTML report from a capacity run includes a self-contained Synthwave '84 SVG curve (`CapacitySVG`) plotting sorted unique concurrency levels (keeping the latest/confirmed result for each concurrency):

- **Left Y-axis (`p95 ms`):** Solid pink p95 latency polyline with **green dots** (passed SLO) and **red dots** (failed SLO), plus a dashed horizontal **`SLO <budget>`** threshold line.
- **Right Y-axis (`req/s`):** Cyan area + line showing throughput across concurrency levels.
- **Confirmed Max Marker:** Vertical dashed line + highlight ring labeled `Confirmed Max: N`.
- **Peak Knee Marker:** Vertical dashed line + highlight ring labeled `Peak Knee: K (X.X/s)` so you can immediately see whether optimal efficiency occurs before your SLO limit.

During a live run, the **Admin Portal** (`#capacity-section`) plots the same curve in real time on a Synthwave canvas (`#chart-capacity`) alongside the live level table, and `-observe` exports live Prometheus gauges (`lemmings_capacity_current_concurrency`, `lemmings_capacity_confirmed_max`, `lemmings_capacity_level_p95_seconds`, `lemmings_capacity_level_rps`).

---

## CI Regression Gating (`lemmings compare -max-capacity-drop`)

Save your baseline JSON report (`schema_version: "2.1"` includes `capacity.recommended_max`, `capacity.best`, `capacity.peak`, and `capacity.levels`), then gate future pull requests or nightly releases against capacity regressions:

```bash
# Fail (exit 2) if confirmed capacity drops by more than 2 concurrent lemmings
lemmings compare \
  -max-capacity-drop 2 \
  -max-p95-delta 100ms \
  -max-failure-delta 0.01 \
  reports/baseline.json reports/candidate.json

# Strict zero-regression gate: fail (exit 2) on ANY capacity drop
lemmings compare -max-capacity-drop 0 reports/baseline.json reports/candidate.json
```

| `-max-capacity-drop` Value | Behavior |
| --- | --- |
| `-1` *(default)* | Capacity drop gate disabled (delta is still printed when capacity summaries exist). |
| `0` | Exit `2` if `candidate.capacity.recommended_max < baseline.capacity.recommended_max`. |
| `N > 0` | Exit `2` if `baseline.capacity.recommended_max - candidate.capacity.recommended_max > N`. |

> **Backward Compatibility:** If `baseline.json` has no `capacity` section (`old_capacity == 0`), the capacity drop gate is skipped cleanly so shared CI scripts work across both standard and capacity runs.
