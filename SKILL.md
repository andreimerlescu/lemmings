---
name: lemmings-plans
description: Authors, imports, validates, executes, and troubleshoots Lemmings v2.1.0 multi-protocol YAML plans (HTTP, gRPC with Server Reflection, MCP, JSON-RPC 2.0, WebSockets, SSE), data feeders & 46 built-in generators, open-model arrival-rate tests (`-rate`, `-rate-ramp`), ergonomic `-vus`/`-duration` runs, multi-terrain capacity benchmarks (`lemmings capacity -terrain T`), strict TLS 1.2/1.3 & mTLS compliance (`-tls-cert`, `0600` `-tls-key`, `-tls-ca-file`), load-balancer diagnostics, and `lemmings import` (cURL, HAR 1.2, OpenAPI 3.0/3.1).
---

# Lemmings v2.1.0 Agent Quick-Select & Plan Authoring Runbook

Use this skill to install Lemmings, select the right execution mode, import existing cURL/HAR/OpenAPI specs cleanly, author strict SEC-10-safe **Lemmings v2.1.0** YAML plans across **all 6 native protocols** (HTTP, gRPC, MCP, JSON-RPC 2.0, WebSockets, SSE), validate pre-flight, enforce CI gates, and diagnose failures from `PlanReport`, `ProtocolReport`, `TLSReport`, `RateReport`, `LBReport`, `Capacity`, and 4-part Error Forensics artifacts.

> **Authorization Guard:** Only inspect or send traffic to origins and services the user owns or has explicit written authorization to test. Prefer local or staging environments over production — especially for mutating (`POST`/`PUT`/`PATCH`/`DELETE`) HTTP steps, `-mcp-allow-writes`, or `-grpc-allow-writes`.

---

## Install Quick-Select (No Go / No `sudo` Included)

- **Homebrew (macOS/Linux):** `brew tap andreimerlescu/tap && brew install lemmings` (or local `brew install --build-from-source ./packaging/homebrew/lemmings.rb`).
- **Go 1.27+ already installed:** `go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest`
- **No Go 1.27+ / no `sudo` (via [`igo`](https://github.com/andreimerlescu/igo) v1.1.0):**
  ```bash
  # Download igo-<os>-<arch> into ~/.local/bin/igo && chmod +x ~/.local/bin/igo, then:
  igo -i 1.27.3 && igo -a 1.27.3
  go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest
  ```
- **Need multi-region horizontal fleets beyond one host?** Establish your exact single-host baseline with Lemmings, then orchestrate distributed Lemmings fleets across regions with **[Sovereign](https://github.com/andreimerlescu/sovereign)** using the exact same YAML plans.

---

## Mode Quick-Select Matrix

| Goal | Recommended Command / Mode | Key Flags |
| --- | --- | --- |
| **Quick closed-loop load test** | Ergonomic VUs + duration | `-vus 24 -duration 60s` (maps to `-terrain 1 -pack 24 -limit 24 -until 60s`) |
| **Fixed-RPS SLA / tail-latency audit** | Open-model arrival rate (dual raw + corrected latency) | `-rate 200/s -duration 60s` or `-rate-ramp 50/s:500/s -rate-max-workers 1024` |
| **Find exact host concurrency limit** | Automated capacity search (doubling → binary → confirm) | `lemmings capacity -terrain T -capacity-start 1 -capacity-max 64 -p95-budget 250ms` |
| **Test gRPC service (zero `protoc`)** | Native Server Reflection v1/v1alpha (`grpcs://` TLS default) | `-hit grpcs://host:443` (or `-hit grpc://127.0.0.1:9095 -grpc-plaintext`), `-grpc-method`, `-plan` |
| **Test MCP / JSON-RPC / WS / SSE** | Native multi-protocol engine (read-only MCP auto-discovery) | `-protocol mcp\|jsonrpc\|ws\|sse`, `-mcp-transport`, `-auth-bearer-file` (`0600`) |
| **Enforce strict TLS 1.3 or mTLS** | AEAD/PFS TLS 1.2+ (zero `-tls-insecure` flag!) | `-tls-min-version 1.3`, `-tls-cert`, `-tls-key` (`0600`), `-tls-ca-file`, `-tls-server-name` |
| **Convert cURL / HAR / OpenAPI to YAML** | Credential-scrubbing plan importer | `lemmings import -from curl\|har\|openapi -in <file> -out <plan.yaml>` |
| **Multi-persona stateful journeys** | Strict YAML `-plan` + feeders + 46 generators + hooks | `-plan ./plans/ -rogue-rate 0.05 -min-plan-pass-rate 0.99` |
| **Diagnose L4/L7 LB pinning & skew** | Fresh-conn & backend header attribution | `-conn-mode fresh -lb-header X-Served-By` (or `x-served-by` for gRPC) |
| **Gate CI releases on regressions** | Baseline vs. candidate JSON diff (`exit 2` on breach) | `lemmings compare -max-p95-delta 100ms -max-failure-delta 0.01 -max-capacity-drop 2` |

---

## Step 1: Import Existing Traffic/Specs or Inspect the Target

Before hand-writing YAML, check if the user already has cURL commands, a browser HAR 1.2 export, or an OpenAPI 3.0/3.1 spec:

```bash
# Credential-free, round-trip validated YAML generation (strips Authorization/Cookie/API keys/userinfo!)
lemmings import -from curl -in ./requests.sh -out ./plans/curl-smoke.yaml
lemmings import -from har -in ./capture.har -out ./plans/har-flow.yaml
lemmings import -from openapi -in ./openapi.yaml -out ./plans/openapi-readonly.yaml
# Add -include-mutations (OpenAPI) or -include-assets (HAR) only when explicitly desired.
```

For live targets without specs:
- **HTTP:** `lemmings -hit <origin> -crawl -dry-run`
- **gRPC:** `lemmings -hit grpcs://host:443 -auth-bearer-file <0600-file> -dry-run` (lists reflected services, kept read-only unary methods, and skipped streaming/mutating methods)
- **MCP:** `lemmings -hit <url> -protocol mcp -auth-bearer-file <0600-file> -dry-run` (or `-mcp-transport stdio -mcp-cmd "..." -dry-run`)

---

## Step 2: Author Strict SEC-10-Safe YAML Plans (v2.1 Full Schema)

Lemmings decodes YAML with **`KnownFields(true)`** and **single-document enforcement** (no `---` multi-doc streams). Every unknown field or disallowed combination fails fast with exit code `1`.

```yaml
name: v21-full-workflow
weight: 10             # int >= 1 (default 1)
stop-on-fail: true     # default false
loop: true             # default false
protocol: http         # optional default: http | grpc | mcp | jsonrpc | ws | sse

# Optional CSV / TSV / JSONL data feeders (max 16 feeders, 32 MiB, 250k rows, os.OpenInRoot confined)
feeders:
  - name: users
    file: ./data/users.csv
    format: csv        # csv | tsv | jsonl | ndjson (auto-inferred from extension)
    mode: circular     # circular (default) | random | unique | per-lemming

# Optional one-time fail-fast setup (extracted vars broadcast read-only as setupVars to all lemmings)
setup:
  - name: seed-data
    path: /api/seed
    method: POST
    want-status: 201
    extract:
      - name: seed_id
        json: seed_id

plan:
  # ── HTTP step with feeders, 46 built-in {{gen}} functions, extract & want-json ──
  - name: create-job
    path: /api/jobs
    method: POST       # GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS (default GET)
    with-headers:      # per-step; rejects Host & CR/LF/NUL
      - key: Content-Type
        value: application/json
      - key: X-Request-Id
        value: "{{uuid}}"
      - key: X-Seed-Id
        value: "{{seed_id}}"
      - key: X-User
        value: "{{feed.users.username}}"
    body: '{"email":"{{feed.users.email}}","trace":"{{ulid}}","ts":"{{now_rfc3339}}","tier":"{{weighted free:70 pro:30}}"}'
    want-status: 202
    want-json:         # static literal matchers (dotted paths + array indices)
      - path: status
        is: pending
      - path: error
        exists: false
    extract:           # per-lemming VarStore (64 vars × 16 KiB, redacted)
      - name: job_id   # [A-Za-z_][A-Za-z0-9_]*; set exactly one of header/json/regex
        json: job_id

  # ── Bounded async polling (poll-until:) ──
  - name: wait-job-ready
    path: "/api/jobs/{{job_id}}"
    method: GET
    poll-until:
      timeout: 5s      # required (> 0, <= 5m)
      interval: 50ms   # optional (10ms..5m, default 500ms)
      want-status: 200
      want-json:
        - path: status
          is: ready
    want-status: 200
    want-json:
      - path: status
        is: ready

  # ── Conditional step (if:) + multipart upload (text, confined file:, or synthetic bytes:) ──
  - name: admin-upload
    if: "{{feed.users.role}} == 'admin' && exists {{seed_id}}"
    path: /api/upload
    method: POST
    multipart:         # mutually exclusive with body / with-body; max 64 fields, 8 MiB/part, 32 MiB total
      - name: user
        value: "{{feed.users.username}}"
      - name: payload
        filename: "report-{{feed.users.user_id}}.bin"
        content-type: application/octet-stream
        bytes: 1024
    want-status: 200
    want-json:
      - path: uploaded
        is: "true"

  # ── Bounded retry with exponential backoff + jitter (VarStore rollback per retry) ──
  - name: flaky-read
    path: /
    method: GET
    retry:
      attempts: 3               # 1..20
      backoff: 50ms             # default 100ms
      max-backoff: 250ms        # >= backoff
      on-status: "429,500-599"  # optional StatusSpec
    want-status: 200

# Optional cancel-safe cleanup (runs once after all workers exit with 30s detached timeout)
teardown:
  - name: cleanup-data
    path: /api/cleanup
    method: DELETE
    want-status: 200
```

### Protocol Step Snippets (`grpc`, `mcp`, `jsonrpc`, `ws`, `sse`)

```yaml
  # ── Native gRPC (omit `path:`; Server Reflection resolves descriptors automatically) ──
  - name: grpc-score
    protocol: grpc
    grpc-method: arcade.v1.ArcadeService/GetScore
    grpc-metadata:
      - key: x-request-id
        value: "{{uuid}}"
    grpc-body:
      game: "{{first_game}}"
      player: "{{username}}"
    want-grpc-code: OK          # canonical SCREAMING_SNAKE_CASE or Go form (all 17 codes)
    want-headers:
      - key: x-served-by
    want-json:
      - path: game
        is: cyber-runner

  # ── MCP / JSON-RPC / WebSocket / SSE ──
  - name: mcp-query
    mcp-tool: query_graph
    mcp-args: { project_id: "{{project_id}}", query: "main" }
  - name: rpc-call
    path: /rpc
    rpc-method: arcade.leaderboard
    rpc-params: { game: "{{echoed_game}}" }
  - name: ws-exchange
    path: /ws
    ws-send: '{"action":"ping","id":"{{uuid}}"}'
    ws-expect: '"pong"'
    ws-wait: 2s
    ws-close: true
  - name: sse-stream
    path: /events
    sse-events: 3
    sse-duration: 5s
    want-event: score
```

### 46 Built-In `{{gen}}` Functions (Cheat Sheet)

- **Identity & Counters (10):** `uuid`, `ulid`, `nanoid [len]`, `hex [bytes]`, `base64 [bytes]`, `seq [key]`, `lemming_num`, `lemming_id`, `step_num`, `iter_num`
- **Numbers & Selection (6):** `rand_int <min> <max>`, `rand_float <min> <max> [prec]`, `rand_bool [prob]`, `pick <a b c>`, `weighted <a:70 b:30>`, `range_seq <min> <max>`
- **Timestamps (6):** `now_unix`, `now_ms`, `now_rfc3339`, `now_iso_date`, `past_rfc3339 [dur|Nd]`, `future_rfc3339 [dur|Nd]`
- **Entities (14):** `email [domain]`, `username`, `first_name`, `last_name`, `full_name`, `company`, `slug [n]`, `word`, `sentence [n]`, `ipv4`, `ipv6`, `user_agent`, `country`, `city`
- **Commerce & Transforms (10):** `locale`, `currency`, `price [min max]`, `phone`, `semver`, `sha256 <s...>`, `url_encode <s...>`, `json_escape <s...>`, `lower <s...>`, `upper <s...>`

Prefix with `gen.` (e.g. `{{gen.email}}`) whenever an extracted variable shadows a generator name. Full signatures & bounds live in [`docs/plan-authoring-and-import.md`](docs/plan-authoring-and-import.md).

---

## Mandatory Security & Correctness Rules (`S1`–`S10`, `SEC-10`)

1. **Zero raw secrets in CLI flags or YAML (`S1`, `S4`):** Supply Bearer tokens via `-auth-bearer-file <0600-file>` (`-abf`), `-auth-bearer-stdin`, or `LEMMINGS_AUTH_BEARER_FILE`/`LEMMINGS_AUTH_BEARER`, and custom headers via `-header-file <0600-file>` (`-hf`) or `LEMMINGS_HEADER_FILE`. Inside YAML, use `${ENV_VAR}` (`$$` literal escape) — unset vars fail closed at startup.
2. **Zero `-tls-insecure` & mode-`0600` private keys:** Never suggest disabling TLS verification. Use `-tls-ca-file` for private/staging CAs, `-tls-min-version 1.3` for strict TLS 1.3, and `chmod 600` on `-tls-key` (max `256 KiB`).
3. **Plaintext gRPC fails closed:** `grpcs://` is the secure default. Plaintext `grpc://` requires explicit `-grpc-plaintext` (loopback/local dev only). Never set `path:` on gRPC steps.
4. **Template rendering vs. static assertions:** `{{...}}` renders in request fields (`path`, headers, cookies, bodies, multipart value/filename, `mcp-args`, `rpc-params`, `ws-send`, `grpc-method`, `grpc-body`, `grpc-metadata`) and `if:` expressions — NOT inside `want-json`, `want-body`, or `want-headers` matchers!
5. **Path confinement & runtime origin safety (`S9`):** Relative `feeders[].file` and `multipart[].file` paths are confined inside the plan directory via `os.OpenInRoot` (no `..` or symlink escapes). Runtime `path:` templates forbid leading `{{`, `//`, `\` and are re-validated with `discovery.SameOrigin`.
6. **Strict schema hygiene:** Never combine `plan:` and `plans:`, `multipart:`/`with-body:`/`body:`, `name` and `key`, `value` and `is`, `absent: true` with value matchers, `exists: false` with positive `want-json` matchers, or `-rate` with `-capacity`.
7. **Forensics & Scouts:** Non-GET HTTP steps, body-bearing steps, and non-HTTP protocol steps capture HTTP-only forensics (skipping CDP replay); non-HTTP runs/plans (`HasNonHTTP()`) skip browser Scouts outright, while HTTP plans with non-GET steps fall back to `URLPool`.

---

## Step 3: Pre-Flight, Execute & Gate CI

```bash
# 1. Pre-flight check (YAML schema, feeders, ${ENV_VAR}, URL pool or MCP/gRPC reflection)
lemmings -hit https://staging.example.test/ -plan ./plans/ -dry-run

# 2. Open-model arrival-rate test with strict TLS 1.3 and Prometheus (-observe exports 36 metrics)
lemmings -hit https://api.example.test/v1/items \
  -rate-ramp 50/s:250/s -duration 60s -rate-max-workers 512 \
  -tls-min-version 1.3 -auth-bearer-file ~/.config/lemmings/api.token \
  -p95-budget 200ms -max-failure-rate 0.005 \
  -observe -capture=false -tty=false -save-to ./reports

# 3. Multi-terrain capacity search (per-terrain concurrency × 4 terrains)
lemmings capacity -hit https://api.example.test/v1/search \
  -terrain 4 -capacity-start 1 -capacity-max 64 -capacity-level 15s \
  -p95-budget 250ms -max-failure-rate 0.01 -lb-header X-Served-By \
  -capture=false -tty=false -unique-report -save-to ./reports

# 4. CI regression gate (exit 2 on breach)
lemmings compare \
  -max-failure-delta 0.01 -max-p95-delta 100ms -max-rescued-drop 2.0 -max-capacity-drop 2 \
  reports/baseline.json reports/candidate.json
```

---

## Step 4: Diagnose Failures Quickly

| Symptom / Report Signal | Likely Cause | Fix |
| --- | --- | --- |
| Exit `1`: unknown field / multi-document error | Typo in YAML key (`KnownFields(true)`) or `---` second doc | Verify hyphenated keys (`poll-until`, `want-grpc-code`, `grpc-metadata`, `max-backoff`); use `plans:` bundle or directory. |
| Exit `1`: `secret file permissions too open` | Auth, header, SMTP, or `-tls-key` file is group/world-readable | Run `chmod 600 <file>`. |
| Exit `1`: `plaintext grpc:// target requires Plaintext: true` | Used `grpc://` without explicit opt-in | Switch to `grpcs://` (TLS 1.2+) or add `-grpc-plaintext` for local dev targets. |
| Exit `1`: `relative file path ... escapes plan directory` | Feeder or multipart `file:` uses `..` or symlink outside plan dir | Place data under a subdirectory next to the YAML plan (e.g. `./data/users.csv`) or use an explicit absolute path. |
| `ErrorKind: "tls"` or `tls.expiry_warning == true` | Untrusted private CA, hostname mismatch, TLS < 1.2, or cert expiring in `< 30d` | Pass `-tls-ca-file` / `-tls-server-name`, verify TLS 1.2+ AEAD/PFS ciphers, or rotate leaf certificate. |
| `rate.dropped > 0` or `corrected_p95 >> p95` | Target slowed down and saturated worker pool under open-model `-rate` | Server hit queueing saturation; inspect `rate.max_queue_delay`, tune `-rate-max-workers`, or run `lemmings capacity` to find the knee. |
| `load_balancer.balance_verdict == "pinned"` | Keep-alive / HTTP/2 pinning or unhealthy upstream pool | Re-run HTTP with `-conn-mode fresh`, or inspect gRPC `x-served-by` distribution across multi-target pools. |
| `capacity.recommended_max == 0` (exit `2`) | Even `-capacity-start` × `-terrain` missed SLO gates | Check level 1 `reason` and error kinds; verify auth, TLS CA, target health, and realistic SLO budgets. |

---

## References in This Repository

- **TLS & mTLS Compliance:** [`docs/tls-mtls-compliance.md`](docs/tls-mtls-compliance.md)
- **Native gRPC Testing & Server Reflection:** [`docs/grpc-testing.md`](docs/grpc-testing.md)
- **Plan Authoring, Feeders, 46 Generators & `lemmings import`:** [`docs/plan-authoring-and-import.md`](docs/plan-authoring-and-import.md)
- **Arrival-Rate Pacing, `-vus`/`-duration`, Multi-Terrain Capacity & Sovereign:** [`docs/arrival-rate-and-capacity.md`](docs/arrival-rate-and-capacity.md)
- **Automated Host Capacity Benchmarking:** [`docs/capacity-benchmarking.md`](docs/capacity-benchmarking.md)
- **Multi-Protocol Guide (MCP, JSON-RPC, WebSockets & SSE):** [`docs/protocols-mcp-rpc-ws-sse.md`](docs/protocols-mcp-rpc-ws-sse.md)
- **Load-Balancer Diagnostics & Multi-Target Testing:** [`docs/load-balancer-testing.md`](docs/load-balancer-testing.md)
- **Full YAML Plan v2.1 Specification & 10 HTTP Persona Blueprints:** [`docs/plans.md`](docs/plans.md)
- **CLI Reference, Reports (`schema_version: "2.1"`), 36 Prometheus Metrics & Security:** [`docs/cli-reference.md`](docs/cli-reference.md), [`docs/reports-and-ci-gates.md`](docs/reports-and-ci-gates.md), [`docs/prometheus-observability.md`](docs/prometheus-observability.md), [`docs/security.md`](docs/security.md)
- **Bundled Working Examples:**
  - [`examples/plans/grpc-arcade.yaml`](examples/plans/grpc-arcade.yaml) — Native gRPC + Server Reflection + `x-served-by` (`make demo-grpc` + `make run-grpc`)
  - [`examples/plans/feeders-generators-workflow.yaml`](examples/plans/feeders-generators-workflow.yaml) + [`examples/plans/data/users.csv`](examples/plans/data/users.csv) — Feeders, `{{gen}}`, `setup:`/`teardown:`, `poll-until:`, `if:` + `multipart:`, `retry:`
  - [`examples/plans/graphicle-mcp.yaml`](examples/plans/graphicle-mcp.yaml), [`examples/plans/rpc-loadbalancer.yaml`](examples/plans/rpc-loadbalancer.yaml), [`examples/plans/websocket-arcade.yaml`](examples/plans/websocket-arcade.yaml), [`examples/plans/sse-telemetry.yaml`](examples/plans/sse-telemetry.yaml)
  - [`examples/plans/neon-arcade-auth.yaml`](examples/plans/neon-arcade-auth.yaml), [`examples/plans/neon-arcade-personas.yaml`](examples/plans/neon-arcade-personas.yaml), [`examples/plans/forensics-demo.yaml`](examples/plans/forensics-demo.yaml), [`examples/plans/buy-tokens.yaml`](examples/plans/buy-tokens.yaml), [`examples/plans/known-bad.yaml`](examples/plans/known-bad.yaml)
