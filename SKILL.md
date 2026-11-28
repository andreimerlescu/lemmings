---
name: lemmings-plans
description: Authors, validates, executes, and troubleshoots Lemmings v2.1.0 multi-protocol YAML plans (HTTP, MCP, JSON-RPC 2.0, WebSockets, SSE), automated host capacity benchmarks (`lemmings capacity`), and load-balancer diagnostics (`-conn-mode`, `-lb-header`, multi-target `-hit`). Use when asked to inspect a site/API/MCP server and design realistic user personas, write stateful plans with `extract:`/`{{var}}`, `want-json`, cookies, headers, and bodies, configure secret-safe `0600` auth files (`-auth-bearer-file`, `-header-file`), validate plans with `-dry-run`, run capacity discovery, or gate CI releases (`-min-plan-pass-rate`, `-max-failure-rate`, `-p95-budget`, `lemmings compare -max-capacity-drop`).
---

# Lemmings v2.1.0 Plan Authoring, Multi-Protocol & Capacity Runbook

Use this skill to turn any authorized website, HTTP/REST API, **MCP server**, **JSON-RPC 2.0 service**, **WebSocket hub**, or **SSE stream** into a realistic, stateful, SEC-10-safe **Lemmings v2.1.0** YAML plan suite or automated host capacity benchmark, validate it safely before sending load, run it with deterministic CI gates, and diagnose failures from `PlanReport`, `ProtocolReport`, `LBReport`, `Capacity`, and Error Forensics artifacts.

> **Authorization Guard:** Only inspect or send traffic to origins and services the user owns or has explicit written authorization to test. Prefer local or staging environments over production, especially for mutating (`POST`/`PUT`/`PATCH`/`DELETE`) HTTP steps or `-mcp-allow-writes` MCP runs.

---

## Workflow Overview

1. **Inspect the target** (codebase routes, OpenAPI/templates, MCP `tools/list` via `-dry-run`, or safe live probes) to map protocols, endpoints, auth mechanics, headers, redirects, and error surfaces.
2. **Choose execution mode:**
   - **Multi-persona HTTP suite:** 10+ weighted archetypes with automatic `5%` rogue wanderers (`-rogue-rate`).
   - **Multi-protocol workflow:** `protocol: mcp|jsonrpc|ws|sse` plans with `extract:` → `{{var}}` chaining and `want-json:` assertions (or zero-config safe read-only MCP auto-discovery).
   - **Host capacity discovery:** `lemmings capacity ...` (doubling → binary search → confirmation re-run + peak knee detection).
   - **Load-balancer diagnostics:** `-conn-mode fresh|http1|reuse`, `-lb-header`, comma-separated multi-target `-hit`, and `-target-strategy`.
3. **Author strict SEC-10-safe YAML** (`plan:` single files or `plans:` bundle / directory) using `-auth-bearer-file` (`0600`), `-header-file` (`0600`), or `${ENV_VAR}` — **never** embedding literal credentials or passing secrets in CLI flags (`S4`).
4. **Validate pre-flight** with `lemmings -hit <target> -plan <path> -dry-run` (or `-protocol mcp -dry-run` for MCP discovery), then run a deterministic smoke test (`-rogue-rate 0`).
5. **Execute load, capacity search & CI gates** (`-min-plan-pass-rate`, `-max-failure-rate`, `-p95-budget`, `lemmings compare -max-capacity-drop`).
6. **Diagnose failures** using `PlanReport`, `ProtocolReport`, `LBReport`, `Capacity`, and 4-part Error Forensics artifacts.

---

## Step 1: Inspect the Target Service or Codebase

Before writing YAML, collect ground-truth facts so every assertion matches real application behavior:

- **HTTP / Web / REST targets:** Map public routes, auth/session cookies, form vs. JSON payload shapes, `301`/`302` redirects, `401`/`403`/`404` surfaces, waiting rooms (Concert `/queue/status`), and `200 OK` soft-error text. Run `lemmings -hit <origin> -crawl -dry-run` when only a URL is available.
- **MCP servers:** Run `lemmings -hit <url> -protocol mcp -auth-bearer-file <0600-file> -dry-run` (or `-mcp-transport stdio -mcp-cmd "..." -dry-run`) to inspect server metadata, discovered tools, and which tools the read-only safety guard skips before sending load.
- **JSON-RPC / WebSocket / SSE targets:** Confirm method names, params schemas, upgrade/LB response headers (`X-Served-By`, `Fly-Machine-ID`, `X-Backend`), SSE event names (`event: score`), and expected JSON fields for `extract:` and `want-json:`.

---

## Step 2: Design a Multi-Persona Portfolio (HTTP) or Multi-Protocol Workflow

### HTTP 10-Persona Baseline (Total Weight = `100`)

Lemmings assigns the non-rogue HTTP cohort (default **95%** when `-rogue-rate` is auto) in exact proportion to each plan's `weight`, while **5%** roam as rogues (`-navigation links`/`random`). For non-HTTP protocols (`mcp`, `jsonrpc`, `ws`, `sse`), auto `-rogue-rate` resolves to `0`.

| # | Persona | Suggested Weight | Methods & Behavior | Key Assertions |
| --- | --- | :---: | --- | --- |
| 1 | `anonymous-browser` | `30` | `GET` landing → catalog → detail (`chill` pauses) | `want-status: 200`, `want-title`, `want-selectors`, `want-body` |
| 2 | `new-account-signup` | `5` | `stop-on-fail: true`, `GET` signup → `POST` form → welcome | `with-body`, `want-status`, `want-cookies` session minted |
| 3 | `returning-customer` | `15` | `stop-on-fail: true`, `POST` login (`${USER}`/`${PASS}`) → `GET` profile → `POST` logout | `want-cookies` present after login, `absent: true` after logout |
| 4 | `checkout-submitter` | `10` | `stop-on-fail: true`, `with-cookies` cart/flag → `GET` checkout → `POST` order | `want-body` confirmation + `not-contains` soft errors |
| 5 | `json-rest-api-client` | `15` | `-auth-bearer-file` or `with-headers`, `POST`/`PATCH`/`DELETE`, `extract:` → `{{id}}` | `want-json`, `want-headers`, `want-status` |
| 6 | `search-pagination` | `10` | `GET` query page 1 → page 2 → empty-result query | `want-selectors`, `want-body` matches & empty state |
| 7 | `auth-guard-prober` | `3` | Unauthenticated & bad-token `GET` on protected routes | `want-status: "401,403"`, `want-headers` `WWW-Authenticate` |
| 8 | `redirect-canonical` | `3` | `GET` legacy URLs (`want-status: 301` auto-disables redirect following) + final `200` | `want-headers` `Location`, explicit `follow-redirects: true` |
| 9 | `dead-link-404-probe` | `2` | `GET` nonexistent path (`404`) + `HEAD /healthz` (`200`) | Verifies custom 404 & `HEAD`; `not-blank` auto-skipped |
| 10 | `looping-reader` | `7` | `loop: true`, short `chill: 100ms` cycling feeds/articles until `-until` | Sustained read throughput & response stability |

Complete, copy-ready YAML blueprints for all 10 HTTP personas live in [`docs/plans.md`](docs/plans.md#10-user-type-persona-blueprints).

---

## Step 3: Author Strict SEC-10-Safe YAML Plans (v2.1 Schema)

Lemmings decodes YAML with **`KnownFields(true)`** and **single-document enforcement** (no `---` multi-doc streams). Every typo or disallowed combination fails fast with exit code `1`.

### Schema Cheat Sheet (HTTP + v2.1 Multi-Protocol & `extract:` / `want-json`)

```yaml
name: multi-protocol-workflow
weight: 10           # int >= 1 (default 1)
stop-on-fail: true   # default false
loop: false          # default false
protocol: http       # optional default: http | mcp | jsonrpc | ws | sse
plan:
  # ── HTTP step with request shaping, cookies, headers, want-json & extract ──
  - name: api-login
    path: /api/session               # required for HTTP; optional for mcp/jsonrpc/ws/sse
    method: POST                     # GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS (default GET)
    chill: 500ms                     # post-step pause (0s = immediate)
    follow-redirects: true           # auto-false when want-status is exclusively 3xx
    stop-on-fail: true               # overrides plan-level stop-on-fail
    with-cookies:
      - name: ab_bucket              # alias: key (never set both)
        value: control
    with-headers:                    # per-step only; rejects Host & CR/LF/NUL
      - key: Content-Type            # alias: name (never set both)
        value: application/json
    with-body:                       # JSON object if Content-Type is JSON; else form-urlencoded
      - key: username                # mutually exclusive with raw `body`
        value: "${LOAD_USER}"
      - key: password
        value: "${LOAD_PASS}"
    want-status: 200                 # int, "200,201", "2xx", "200-299", or [200, 201]
    want-content-type: application/json
    want-headers:
      - key: X-Served-By
        begins-with: api-node-
    want-cookies:
      - name: session_id
      - name: guest_banner
        absent: true                 # cannot combine with value matchers
    want-json:                       # dotted JSON paths (object keys + array indices)
      - path: data.user.role
        is-one: ["member", "admin"]
      - path: error
        exists: false                # cannot combine exists: false with positive matchers
    extract:                         # per-lemming VarStore (64 vars × 16 KiB, redacted)
      - name: user_id                # [A-Za-z_][A-Za-z0-9_]*; set exactly one of header/json/regex
        json: data.user.id
      - name: backend_node
        header: X-Served-By
        optional: true               # optional absence passes check without setting var

  # ── Chained HTTP step using {{user_id}} (re-validated same-origin at runtime) ──
  - name: fetch-user
    path: "/api/users/{{user_id}}"
    want-status: 200
    want-body:
      - contains: active
        not-contains: Something went wrong

  # ── MCP step (Streamable HTTP, Legacy SSE, or stdio) ──
  - name: mcp-query
    protocol: mcp
    mcp-tool: query_graph            # or mcp-method: tools/list | resources/list | ping
    mcp-args:
      project_id: "{{project_id}}"   # supports ${ENV_VAR} (startup) & {{var}} (runtime)
      query: "main"
    want-json:
      - path: result.isError
        exists: false

  # ── JSON-RPC 2.0 step (over HTTP POST or WebSocket) ──
  - name: rpc-call
    path: /rpc
    rpc-method: arcade.leaderboard
    rpc-params:
      game: "{{echoed_game}}"
    want-json:
      - path: result.scores.0.player
        exists: true

  # ── WebSocket step (ws:// or wss://) ──
  - name: ws-exchange
    path: /ws
    ws-send: '{"action":"ping","node":"{{backend_node}}"}'
    ws-expect: '"node":'
    ws-wait: 2s
    ws-close: true                   # close socket cleanly after step

  # ── SSE telemetry step (text/event-stream; auto Last-Event-ID resumption) ──
  - name: sse-stream
    path: /events
    sse-events: 3
    sse-duration: 5s
    want-event: score
    want-body:
      - contains: '"score":'
```

### Mandatory Validation & Security Rules (`S1`, `S4`, `S5`, `S9`, `SEC-10`)
1. **Never embed secrets or pass raw token CLI flags (`S1`, `S4`):** Supply target-wide Bearer tokens via `-auth-bearer-file <0600-file>` (`-abf`), `-auth-bearer-stdin`, or `LEMMINGS_AUTH_BEARER_FILE`/`LEMMINGS_AUTH_BEARER`, and custom headers via `-header-file <0600-file>` (`-hf`) or `LEMMINGS_HEADER_FILE`. Inside YAML steps, use `${ENV_VAR}` (`$$` literal escape) — unset vars fail closed at startup (exit `1`).
2. **Runtime `{{var}}` safety (`S9`):** Single-pass left-to-right expansion (`\{{` literal escape); CR/LF/NUL rejected; `path` templates forbid leading `{{`, `//`, `\`, or templated authority and are re-checked with `discovery.SameOrigin` at runtime. `VarStore` is redacted across all outputs (`[VarStore redacted]`).
3. **Strict schema hygiene:** Unique plan names (`1..100` plans per suite; `1..999` steps unless `-max-plan-items` raised); never combine `plan:` and `plans:`, `with-body:` and `body:`, `name` and `key`, `value` and `is`, `absent: true` with value matchers, `exists: false` with positive `want-json` matchers, or more than one of `header`/`json`/`regex` on an `extract:` item.
4. **MCP read-only safety:** Auto-discovery skips mutating/destructive tools by default (`destructiveHint`, `readOnlyHint: false`, mutating verb names). Never pass `-mcp-allow-writes` against production; pass only required env var names via `-mcp-env` for `stdio` servers.
5. **Forensics & Scouts:** Non-GET HTTP steps, body-bearing steps, and non-HTTP protocol steps capture HTTP-only forensics (skipping CDP replay); non-HTTP runs/plans (`HasNonHTTP()`) skip browser Scouts outright, while HTTP plans containing non-GET steps fall back to `URLPool`.

---

## Step 4: Validate Pre-Flight (`-dry-run`) & Smoke Test

```bash
# 1. Pre-flight HTTP/plan check (validates YAML, ${ENV_VAR}, paths, URL pool & Chrome)
lemmings -hit https://staging.example.com/ -plan ./plans/ -dry-run

# 2. Pre-flight MCP auto-discovery check (prints discovered, kept & skipped tools)
chmod 600 ~/.config/lemmings/mcp.token
lemmings -hit https://mcp.example.com/mcp -protocol mcp \
  -auth-bearer-file ~/.config/lemmings/mcp.token -dry-run

# 3. Deterministic smoke test (0% rogues, strict 100% plan pass gate)
lemmings -hit https://staging.example.com/ -plan ./plans/ \
  -terrain 1 -pack 10 -limit 10 -until 30s -ramp 0s \
  -rogue-rate 0 -min-plan-pass-rate 1.0 -max-failure-rate 0 \
  -tty=false -report-name smoke-check -save-to ./reports
```

---

## Step 5: Run Load, Capacity Discovery, LB Diagnostics & CI Gates

```bash
# Automated host capacity search (doubling -> binary search -> confirmation re-run)
lemmings capacity \
  -hit https://mcp.graphicle.dev/mcp \
  -protocol mcp \
  -plan examples/plans/graphicle-mcp.yaml \
  -auth-bearer-file ~/.config/lemmings/graphicle.token \
  -capacity-start 1 -capacity-max 64 -capacity-level 20s -capacity-cooldown 2s \
  -p95-budget 2s -max-failure-rate 0.01 -min-plan-pass-rate 0.99 \
  -capture=false -tty=false -unique-report -save-to ./reports

# Load-balancer diagnostics (fresh TCP/TLS per request + X-Served-By fairness/skew)
lemmings -hit http://127.0.0.1:8080/rpc \
  -plan examples/plans/rpc-loadbalancer.yaml \
  -conn-mode fresh -lb-header X-Served-By \
  -terrain 2 -pack 8 -until 20s -ramp 2s -capture=false -save-to ./reports

# CI regression gate including capacity drop check (exit 2 on breach)
lemmings compare \
  -max-failure-delta 0.01 \
  -max-p95-delta 100ms \
  -max-rescued-drop 2.0 \
  -max-capacity-drop 2 \
  reports/baseline.json reports/candidate.json
```

Add `-observe` to scrape all **32 Prometheus metrics** (including capacity gauges, `lemmings_protocol_operations_total`, `lemmings_ws_frames_total`, `lemmings_sse_events_total`, and `lemmings_lb_backend_requests_total`).

---

## Step 6: Diagnose Failures Quickly

| Symptom / Report Signal | Likely Cause | Fix |
| --- | --- | --- |
| Startup exit `1`: unknown field / multi-document error | Typo in YAML key (`KnownFields(true)`) or `---` second doc | Check exact hyphenated keys (`want-json`, `mcp-tool`, `rpc-method`, `ws-send`, `sse-events`); use `plans:` bundle or directory. |
| Startup exit `1`: `secret file permissions too open` | Auth/header/SMTP file is group- or world-readable | Run `chmod 600 <file>` (regular file required, max `64 KiB`). |
| Startup exit `1`: `0 of N tools passed probe` | All MCP tools skipped as mutating or missing required args | Inspect `-dry-run` skipped reasons; pass `-mcp-arg key=value` hints, explicit `-mcp-tools`, or a YAML `-plan`. |
| Step fails `extract:<name>` or `variable "..." is not set` | Dotted JSON path / header / regex missed or prior step skipped | Inspect response shape; fix dotted path (`result.structuredContent.projects.0.id`) or mark `optional: true`. |
| `load_balancer.balance_verdict == "pinned"` | Keep-alive / HTTP/2 pinning or unhealthy upstream pool | Re-run with `-conn-mode fresh` to distinguish L4 HTTP/2 pinning from broken backend routing. |
| `capacity.recommended_max == 0` (exit `2`) | Even `-capacity-start` missed `-p95-budget` or `-max-failure-rate` | Inspect level 1 `reason` and error kinds in the report; verify auth, target health, and realistic SLO budgets. |
| `DATA DROPPED` banner in report | High throughput overflowed trace/life-log/forensics queues | Reduce `-limit` or raise `-capture-max` / `-capture-workers`. |

---

## References in This Repository

- **Automated Host Capacity Benchmarking:** [`docs/capacity-benchmarking.md`](docs/capacity-benchmarking.md)
- **Multi-Protocol Guide (MCP, JSON-RPC, WebSockets & SSE):** [`docs/protocols-mcp-rpc-ws-sse.md`](docs/protocols-mcp-rpc-ws-sse.md)
- **Load-Balancer Diagnostics & Multi-Target Testing:** [`docs/load-balancer-testing.md`](docs/load-balancer-testing.md)
- **Full YAML Plan v2.1 Specification & 10 HTTP Persona Blueprints:** [`docs/plans.md`](docs/plans.md)
- **All CLI Flags, Aliases, Subcommands & Env Vars:** [`docs/cli-reference.md`](docs/cli-reference.md)
- **Reports (`schema_version: "2.1"`), CI Gates & `lemmings compare`:** [`docs/reports-and-ci-gates.md`](docs/reports-and-ci-gates.md)
- **Prometheus Observability (32 Metrics):** [`docs/prometheus-observability.md`](docs/prometheus-observability.md)
- **Security Posture (`S4`, MCP/stdio/SSE/`{{var}}`, `SEC-01`–`SEC-10`):** [`docs/security.md`](docs/security.md)
- **Bundled Working Examples:**
  - [`examples/plans/graphicle-mcp.yaml`](examples/plans/graphicle-mcp.yaml) — Graphicle MCP Streamable HTTP workflow (`extract:` + `{{project_id}}` + `want-json`)
  - [`examples/plans/rpc-loadbalancer.yaml`](examples/plans/rpc-loadbalancer.yaml) — JSON-RPC 2.0 + LB diagnostics (`make run-rpc`)
  - [`examples/plans/websocket-arcade.yaml`](examples/plans/websocket-arcade.yaml) — WebSocket frame exchange (`make run-ws`)
  - [`examples/plans/sse-telemetry.yaml`](examples/plans/sse-telemetry.yaml) — SSE score stream with `want-event` & `Last-Event-ID`
  - [`examples/plans/neon-arcade-auth.yaml`](examples/plans/neon-arcade-auth.yaml) — authenticated HTTP session flow (`make run-plan`)
  - [`examples/plans/neon-arcade-personas.yaml`](examples/plans/neon-arcade-personas.yaml) — multi-persona weighted suite (`plans:`)
  - [`examples/plans/buy-tokens.yaml`](examples/plans/buy-tokens.yaml), [`examples/plans/forensics-demo.yaml`](examples/plans/forensics-demo.yaml) (`make run-forensics`), [`examples/plans/known-bad.yaml`](examples/plans/known-bad.yaml)
