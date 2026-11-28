# Changelog

All notable changes to lemmings are recorded here. Versions follow
[Semantic Versioning](https://semver.org).

## 2.1.0 — 2026-11-28

A major multi-protocol, capacity-benchmarking, TLS/mTLS compliance, open-model arrival-rate, and plan-authoring release: Lemmings expands from HTTP(S) web load simulation to **gRPC (Server Reflection v1/v1alpha)**, **MCP**, **JSON-RPC 2.0**, **WebSockets**, and **SSE**; adds **strict AEAD/PFS TLS 1.2/1.3 & mTLS compliance** (zero `-tls-insecure`), **open-model arrival-rate pacing** (`-rate`, `-rate-ramp`, coordinated-omission-free dual latency), **ergonomic `-vus`/`-duration` aliases**, **multi-terrain automated host capacity discovery** (`lemmings capacity -terrain T`), **L4/L7 load-balancer fairness & skew analytics**, **CSV/TSV/JSONL feeders + 46 built-in generators + `setup:`/`teardown:`/`if:`/`retry:`/`poll-until:`/`multipart:` + `lemmings import <curl|har|openapi>`**, an offline **Synthwave '84 `www/` static site**, a **Homebrew formula renderer**, and **`schema_version: "2.1"`** reports with **36 Prometheus metrics** and **23 fuzz targets**.

### Native Multi-Protocol Support (`internal/protocol`)

- **Native gRPC & Server Reflection (`-protocol grpc`, `-grpc-method`, `-grpc-body`, `-grpc-plaintext`, `-grpc-allow-writes`):**
  - Pure-Go dynamic protobuf execution via `google.golang.org/grpc` + `dynamicpb` + `protojson` with zero `protoc` codegen.
  - Queries **`grpc.reflection.v1.ServerReflection`** with automatic `codes.Unimplemented` fallback to **`v1alpha`**, resolving transitive `FileDescriptorProto` dependencies under strict budgets (`128` files, `4 MiB`, `256` reflection RPCs, `512` services) with `protoregistry.GlobalFiles` well-known type fallback.
  - Security-first transport: `grpcs://` enforces strict TLS 1.2+ (AEAD/PFS + mTLS) via `passthrough:///` + `discovery.SafeDialContext`; plaintext `grpc://` fails closed (`ErrGRPCPlaintextDisallowed`) unless `-grpc-plaintext` is explicitly set.
  - Supports unary and bounded server-streaming RPCs (`64` messages / `-max-body-bytes`), safe read-only auto-discovery (18 read-only method prefixes; streaming and mutating RPCs skipped unless `-grpc-allow-writes` is set), canonical gRPC status mapping (`want-grpc-code` across all 17 codes), outgoing auth/custom metadata, response header/trailer attribution (`x-served-by`), and secret-scrubbed gRPC errors.
- **Model Context Protocol (`MCP`, version `2025-06-18`) across 3 transports:**
  - **Streamable HTTP (`-mcp-transport streamable-http`):** JSON-RPC 2.0 `POST` with `Accept: application/json, text/event-stream`, `MCP-Protocol-Version`, automatic `Mcp-Session-Id` capture/forwarding, inline JSON and streaming SSE envelope decoding, and best-effort `DELETE` session teardown on close.
  - **Legacy HTTP+SSE (`-mcp-transport legacy-sse`):** Long-lived `GET` SSE stream with strict same-origin validation (`ErrOffsiteEndpoint`) on server-advertised `event: endpoint` URLs to prevent SSRF, correlated async JSON-RPC replies, and inline HTTP `200` fallback.
  - **`stdio` (`-mcp-transport stdio`, `-mcp-cmd`, `-mcp-env`):** Shell-free argv parsing (`protocol.SplitCommand`, zero `sh -c`), minimal scrubbed child environment (`PATH` + explicitly allowlisted `-mcp-env` variable names only), bounded `8 KiB` secret-scrubbed stderr ring buffer, and clean stdin-EOF → grace-period → kill → `cmd.Wait` process reaping.
- **Safe read-only MCP auto-discovery & Graphicle `list_projects` seeding:**
  - Automatically runs `initialize` → `notifications/initialized` → `tools/list`, skips destructive/mutating tools (`destructiveHint: true`, `readOnlyHint: false`, or conservative mutating name tokens/prefixes) unless `-mcp-allow-writes` or explicit `-mcp-tools` allowlist is set, harvests up to 64 project IDs from `list_projects` when no project hint is supplied, synthesizes valid arguments from JSON Schema (`-mcp-arg` hints → harvested projects → `const`/`default`/`enum`/`examples`/`anyOf`/`oneOf` → safe format/name defaults), probes each candidate once, and optionally discovers up to 32 `resources/read` URIs (`-mcp-include-resources`).
- **JSON-RPC 2.0 (`-protocol jsonrpc`, `-rpc-method`, `-rpc-params`):** Native HTTP POST and persistent WebSocket JSON-RPC 2.0 execution with ID correlation, unrelated WS notification skipping (up to 64 frames), and `jsonrpc-error` classification.
- **WebSockets (`-protocol ws`, `-ws-message`, `-ws-expect`):** Dialed strictly through `SafeDialContext` and `BuildTLSConfig` / `MinTLSConfig()` (TLS 1.2+), forwarding matching cookies from `InspectingJar`, sniffing HTTP `101` upgrade headers for load-balancer attribution, and counting sent/received frames.
- **Server-Sent Events (`-protocol sse`, `-sse-max-events`, `-sse-duration`):** W3C SSE parser (`LF`/`CRLF`/`CR`, BOM strip, multi-line `data:`, persistent `id:`, `retry:`), dedicated Time To First Event (`TTFE` p50/p95), and automatic `Last-Event-ID` resumption across consecutive steps.

### Strict TLS 1.2/1.3 & mTLS Compliance (`internal/discovery/tls.go`, `internal/secrets`)

- **AEAD/PFS-only TLS 1.2 & optional strict TLS 1.3 (`-tls-min-version 1.2|1.3`):** Restricts TLS 1.2 across HTTP, WebSocket, MCP, JSON-RPC, SSE, and gRPC to 6 modern forward-secret AEAD suites (`ECDHE_{ECDSA,RSA}_WITH_{AES_128_GCM,AES_256_GCM,CHACHA20_POLY1305}`).
- **Mutual TLS & Custom CA Bundles (`-tls-cert`, `-tls-key`, `-tls-ca-file`, `-tls-server-name`):** Enforces paired cert/key files, TOCTOU-safe regular-file reads (`1 MiB` cert/CA cap, `256 KiB` key cap), mode-`0600` private key permissions on Unix (`secrets.ReadPrivateKeyFile`), custom CA appending onto a cloned system root pool, and scrubbed key-parse errors.
- **Zero `-tls-insecure` guarantee:** Never provides an insecure skip-verify flag and defensively clones/clamps `InsecureSkipVerify = false` and `MinVersion >= tls.VersionTLS12` at every transport boundary.
- **Scalar TLS & Cert-Expiry Telemetry (`discovery.ExtractTLSInfo`):** Captures negotiated TLS version, cipher suite, ALPN, SNI, mTLS status, leaf cert subject/issuer/not-after/days-left, and `< 30d` `expiry_warning` flags across HTTP, WS, MCP, JSON-RPC, SSE, and gRPC without ever serializing keys or paths (`json:"-"`).

### Open-Model Arrival Rate, `-vus`/`-duration` & Multi-Terrain Capacity (`internal/swarm/rate.go`, `internal/capacity`)

- **Open-model arrival-rate pacing (`-rate`, `-rate-ramp`, `-rate-max-workers`):** Supports constant rates (`200/s`, `120/m`, `3600/h`, up to `100000/s`) and drift-free linear ramps (`-rate-ramp 50/s:500/s` via the exact Citardauq quadratic schedule), backed by a bounded persistent worker pool (`clamp(ceil(max(Rate, RateEnd)*4), 64, 4096)`, hard ceiling `32768`), immediate backpressure shedding (`RateDropped`), and side-by-side raw service vs. coordinated-omission-corrected latency (`QueueDelay`, `CorrectedLatency`).
- **Ergonomic `-vus` and `-duration` aliases:** Familiar shorthand flags mapping cleanly onto Lemmings' native concurrency and lifespan model.
- **Three-phase multi-terrain capacity discovery (`lemmings capacity -terrain T` and `-capacity` / `-cap`):** Runs Phase 1 exponential doubling (`-capacity-start` up to `-capacity-max`), Phase 2 binary-search narrowing (to `-capacity-precision`), and Phase 3 confirmation re-run (`-capacity-confirm`) with configurable probe windows (`-capacity-level`, default `20s`), cooldown pauses (`-capacity-cooldown`, default `2s`), and multi-terrain per-terrain scaling (`-terrain 1..1000`, `Max * Terrains <= 100,000`, reporting `PerTerrain × Terrains = Total`).
- **SLO gates, peak knee detection & regression gating:** Evaluates each probe level against `-p95-budget` (default `2s` in capacity mode), `-max-failure-rate` (default `0.01`), and optional `-min-plan-pass-rate`, tracks highest-throughput `Peak`, fails CI (`exit 2`) on zero-capacity outcomes, and gates regressions via `lemmings compare -max-capacity-drop <N>`.

### Load-Balancer Diagnostics & Multi-Target Pools

- **Multi-target `-hit` pools & `-target-strategy` (`-ts`):** Accepts comma-separated homogeneous endpoint pools (`http`/`https`, `ws`/`wss`, `grpc`/`grpcs`; `stdio` single target) with `round-robin`, `random`, and `sticky-lemming` selection strategies (`<first-host>-pool` report slugs).
- **Connection modes (`-conn-mode` / `-cm`):** Choose `reuse` (HTTP/2 + keep-alive), `http1` (HTTP/1.1 + keep-alive), or `fresh` (new TCP/TLS handshake per request, disabling HTTP/2 and keep-alives) to expose L4 vs. L7 connection pinning.
- **Backend attribution & fairness math (`-lb-header` / `-lbh`):** Resolves backends from explicit `-lb-header` names (HTTP headers, WS `101` upgrade headers, gRPC response headers/trailers), common LB headers (`X-Served-By`, `X-Backend`, `X-Backend-Server`, `X-Upstream`, `Fly-Machine-ID`, `X-Served-From`, `Server-Id`), or TCP `PeerAddr`, computing **Jain's Fairness Index**, **Max Skew %**, per-backend hit share/failure/reuse/latency percentiles, and `balanced`/`skewed`/`pinned`/`single` verdicts.

### YAML Plan v2.1 Engine, Feeders, 46 Generators, Plan Importer & Secret-Safe Auth (`S4`)

- **Data feeders (`internal/plan/feeder.go`):** Load CSV, TSV, or JSONL/NDJSON datasets (`feeders:`) across 4 lock-free/private modes (`circular`, `random`, `unique` → `ExitFeederExhausted`, `per-lemming`), referencing columns via `{{feed.<name>.<col>}}`, with `os.OpenInRoot` path confinement, bounded memory (`16` feeders, `32 MiB`, `250,000` rows, `1024` columns), and unconditional `[Feeder redacted]` redaction.
- **46 built-in `{{gen}}` functions (`internal/plan/generators.go`):** Deterministic per-lemming synthetic generators across Identity & Counters (`uuid`, `ulid`, `nanoid`, `hex`, `base64`, `seq`, `lemming_num`, `lemming_id`, `step_num`, `iter_num`), Numbers & Selection (`rand_int`, `rand_float`, `rand_bool`, `pick`, `weighted`, `range_seq`), Timestamps (`now_unix`, `now_ms`, `now_rfc3339`, `now_iso_date`, `past_rfc3339`, `future_rfc3339`), Entities (`email`, `username`, `first_name`, `last_name`, `full_name`, `company`, `slug`, `word`, `sentence`, `ipv4`, `ipv6`, `user_agent`, `country`, `city`), and Commerce & Transforms (`locale`, `currency`, `price`, `phone`, `semver`, `sha256`, `url_encode`, `json_escape`, `lower`, `upper`).
- **Workflow primitives (`setup:`, `teardown:`, `if:`, `retry:`, `poll-until:`, `multipart:`):** Fail-fast `setup:` hooks broadcasting immutable `setupVars`, cancel-safe 30s `teardown:` cleanup, bounded safe `if:` boolean expressions (`||`, `&&`, `!`, `exists`, `==`, `!=`, `contains`, `starts-with`, `ends-with`), exponential-backoff `retry:` (`1..20` attempts + `VarStore` rollback), bounded async `poll-until:` (`timeout` <= `5m`, `interval` >= `10ms`), and bounded `multipart:` uploads (text, confined `file:`, or synthetic `bytes:` up to `8 MiB`/`32 MiB`).
- **Runtime `extract:` → `{{var}}` chaining & protocol step keys (`internal/plan/vars.go`):** Per-lemming single-owner `VarStore` (`64` vars × `16 KiB`, unconditional redaction, CR/LF/NUL rejection, single-pass `{{var}}` & `\{{` escape), `want-json:` dotted path assertions, `mcp-*`, `rpc-*`, `ws-*`, `sse-*`, and `grpc-method`/`grpc-body`/`grpc-metadata`/`want-grpc-code`.
- **Credential-free Plan Importer (`internal/importer`, `lemmings import`):** Converts POSIX **cURL** scripts, **HAR 1.2** recordings, and **OpenAPI 3.0/3.1** JSON/YAML specs into strictly validated Lemmings YAML plans (`plan.ParsePlanYAML` round-trip verified), automatically stripping 20+ sensitive headers, cookies, `-u` credentials, URL userinfo, and 27+ sensitive query parameters, enforcing `16 MiB` input and OpenAPI `$ref`/DAG budgets (`512` nodes / `64 KiB`), and synthesizing Lemmings `{{gen}}` templates for OpenAPI schemas.
- **Secret-safe auth loaders (`internal/secrets`):** Added `-auth-bearer-file` (`-abf`, `0600` TOCTOU-safe check), `-auth-bearer-stdin`, `LEMMINGS_AUTH_BEARER_FILE`, `LEMMINGS_AUTH_BEARER`, `-header-file` (`-hf`, `0600`), `LEMMINGS_HEADER_FILE`, `ReadPrivateKeyFile` (`0600`, `256 KiB`), and redacting `secrets.Header` (`json:"-"`). Zero raw secret CLI flags (`S4`).

### Reporting (`schema_version: "2.1"`), Admin Portal, 36 Prometheus Metrics, Packaging & Demo

- **Reports (`schema_version: "2.1"`):** Added additive `tls` (`TLSReport` with version/cipher/ALPN distributions, mTLS badge, and `<30d` cert expiry warning), `rate` (`RateReport` with achieved vs. target RPS, dropped dispatches, peak workers, and side-by-side raw vs. coordinated-omission-corrected p50/p95/p99 + max queue delay), `capacity` (multi-terrain `PerTerrain × Terrains = Total` + inline Synthwave SVG Capacity Curve), `protocol` (MCP + gRPC Server Reflection discovery + skipped ops + bounded 256-op table + WS/SSE/TTFE stats), and `load_balancer` (bounded 128-backend table + Jain fairness/skew/verdict) sections across JSON, HTML, and Markdown.
- **Live Admin Portal (`internal/dashboard`):** Added protocol, TLS, rate & capacity header pills plus live `#capacity-section` (Synthwave canvas `#chart-capacity`), **TLS Compliance**, **Arrival Rate & Coordinated Omission**, `#lb-section`, and `#proto-section` panels — strictly DOM-built with zero `innerHTML` and full CSP/CSRF/HMAC guarantees.
- **36 Prometheus Metrics (`internal/metrics`):** Added 12 bounded v2.1 metrics (`lemmings_capacity_current_concurrency`, `lemmings_capacity_confirmed_max`, `lemmings_capacity_level_p95_seconds`, `lemmings_capacity_level_rps`, `lemmings_protocol_operations_total`, `lemmings_ws_frames_total`, `lemmings_sse_events_total`, `lemmings_lb_backend_requests_total`, `lemmings_rate_target_rps`, `lemmings_rate_dropped_total`, `lemmings_latency_corrected_seconds`, `lemmings_tls_handshakes_total`) with strict cardinality caps.
- **Offline Website, Homebrew Packaging, Extended Demo, Docs & 23 Fuzz Targets:** Added zero-CDN Synthwave '84 static site (`www/`) with interactive CLI Command Builder and `igo`/Sovereign tabs; added Homebrew formula renderer (`scripts/render-homebrew-formula.py`, `packaging/homebrew/lemmings.rb`, `make homebrew-formula`); extended `examples/demo` with `-grpc-addr` (`arcade.v1.ArcadeService` + `grpc.health.v1.Health` + Reflection v1/v1alpha), `/api/seed`, `/api/jobs`, `/api/upload`, `/api/cleanup`, `/mcp`, `/mcp/sse`, `/rpc`, `/ws`, `/events`, `-mcp-slots`, and `-lb-skew`; added 6 new example plans + synthetic CSV (`grpc-arcade.yaml`, `feeders-generators-workflow.yaml`, `data/users.csv`, `graphicle-mcp.yaml`, `rpc-loadbalancer.yaml`, `websocket-arcade.yaml`, `sse-telemetry.yaml`); added 7 new docs guides (`tls-mtls-compliance.md`, `grpc-testing.md`, `plan-authoring-and-import.md`, `arrival-rate-and-capacity.md`, `capacity-benchmarking.md`, `protocols-mcp-rpc-ws-sse.md`, `load-balancer-testing.md`); expanded fuzzing to **23** targets (`FuzzParseFeeder`, `FuzzEvalTemplate`, `FuzzEvalExpr`, `FuzzImportCurl`, `FuzzImportHAR`, `FuzzImportOpenAPI`, `FuzzLookupJSONPath`, `FuzzParseSSEFrame`, `FuzzSynthesizeMCPArgs`, `FuzzSplitCommand`); and added `make www-check`, `make homebrew-formula`, `make demo-grpc`, `make run-grpc`, `make run-rate`, `make run-mcp`, `make run-capacity`, `make run-rpc`, and `make run-ws`.

## 2.0.1 ("boardy") — 2026-11-26

### Waiting-Room Accuracy, Scouts, Forensics & Path Diagnostics

- **Eliminated `DiedInLine` survivorship bias.** When a lemming's own `-until`
  lifespan expires while still waiting in a queue (`context.DeadlineExceeded`),
  Lemmings now classifies the visit as a failed **`queue-timeout`** rather than
  a cancelled visit (`Cancelled=false`, `Failed=true`), recording its full wait
  duration in global/path/timeline latency distributions as well as
  `RoomReport.P95Wait` and `RoomReport.DiedInLine`. Explicit run cancellation
  (`Ctrl-C` / `context.Canceled`) remains `Cancelled=true`, and sessions with
  zero completed visits are never counted as `Rescued` / flawless.
- **Waiting-room CI gates (`-min-queue-held` / `-mqh` and `-max-queue-wait` /
  `-mqw`).** Added `-min-queue-held <N>` (exit `2` if `waiting_room.held < N`)
  so fast-lane bypass tests (e.g., `want-cookies: room_ticket absent`) cannot
  pass vacuously on an empty room, and `-max-queue-wait <dur>` (exit `2` if
  `waiting_room.p95_wait > dur`) to gate queue wait latency alongside origin
  `-p95-budget`.
- **Browser Scouts span the entire swarm run.** When HTTP lemmings are active
  (`-pack > 0`), `-scouts` now stay alive across the full `-ramp` and peak load
  until all terrains finish (instead of exiting after one `-until` window at the
  start of the ramp). Scout-only runs (`-pack 0`) continue using `-until`.
- **Skip misleading CDP replay on `GET` steps with `with-headers`.** Failed
  plan steps carrying custom `with-headers` (such as `Authorization` or
  `Concert-Priority`) now capture HTTP-only forensics rather than replaying in
  Chromium without those headers.
- **Timeout vs. lifespan boot warning.** Prints a startup warning whenever
  `-request-timeout >= -until` so operators know hung origin requests may end
  as cancelled rather than timing out as failures.
- **Cleaner waiting-room & per-persona queue breakdowns.** Split
  `RoomReport.NotAdmitted` (`queue-not-admitted`) and `RoomReport.ReloadErrors`
  out of `DiedInLine`, and added per-persona `queue_held`, `queue_admitted`,
  `queue_died`, and `queue_p95_wait_ns` fields to `PersonaReport` so mixed-rank
  runs (`guest` / `customer` / `staff`) show queue impact per rank.
- **Per-path cold connection vs. warm latency visibility.** Added `cold_hits`,
  `setup_p50_ns` (`DNS + Connect + TLS`), `warm_p50_ns` (reused connections),
  and `ttfb_p50_ns` to `PathReport` (JSON, HTML, and Markdown) so cold TLS
  handshake cost on `-hit` (`/`) is visibly separated from steady-state path
  latency.

## 2.0.0 — 2026-11-26

A major architectural, scripting, security, and forensics upgrade: Lemmings is
now structured into clean Go bounded contexts (`cmd/lemmings` + `internal/*`),
introduces a unified multi-method YAML `-plan` & multi-persona suite engine
with deterministic rogue traffic, captures live error screenshots, JS console
logs, cookie jar state, and extracted error bodies, streams them into the Admin
Portal for triage review, and embeds everything cleanly into final reports.

### Unified YAML Plans & Multi-Persona Suites

- **Breaking Change:** Removed legacy `-journey` (`-j`), JSON journey files,
  `internal/journey/`, `examples/journeys/`, and `docs/journeys-and-checks.md`,
  replacing them with `-plan` (`-pl`), strict YAML plans, `internal/plan/`,
  `examples/plans/`, and `docs/plans.md`.
- **Single-plan & multi-persona YAML suites (`-plan` / `-pl`).** Accepts a
  single YAML file, a directory of `*.yaml`/`*.yml` files (loaded in
  lexicographic order), or a comma-separated list of files and directories.
  Decoded with strict `KnownFields(true)` and single-document enforcement,
  supporting both single-plan (`plan: [...]`) and multi-persona bundle
  (`plans: [...]`, up to 100 unique plans per suite) formats with
  `-max-plan-items` / `-mpi` (default `999`, range `1..1000000`, file read cap
  scaling up to `64 MiB`).
- **Multi-method stateful execution & request shaping.** Supports `GET`,
  `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD`, and `OPTIONS`, jar-seeded
  `with-cookies` (origin `/` persistence across redirects & steps), per-step
  `with-headers` (rejecting `Host` and CR/LF/NUL), `with-body` (auto
  `application/x-www-form-urlencoded`, or JSON object when `Content-Type` is
  `application/json` / `application/*+json`), raw `body` (default
  `text/plain; charset=utf-8`), fail-closed `${ENV_VAR}` expansion (`$$` literal
  escape), per-step `chill` pacing, smart `follow-redirects` (auto-`false` when
  `want-status` expects exclusively `3xx`), `stop-on-fail` (exit reason
  `plan-failed`), and `loop`.
- **Deep response assertions.** Supports `want-status` (int, string, ranges,
  `2xx`, or YAML list; defaults to `2xx`), case-insensitive multi-value
  `want-headers` (`is`, `contains`, `not-contains`, `begins-with`, `ends-with`,
  `is-one`, presence-only, sensitive header redaction), jar-backed
  `want-cookies` (`value`/`is`, `contains`, `not-contains`, `begins-with`,
  `ends-with`, `is-one`, `absent: true`, presence-only, zero raw cookie values
  in details), `want-body`, `want-content-type`, `want-title`, `want-selectors`,
  and automatic `not-blank` skip on `HEAD`, `204`/`304`, or exclusively
  non-`2xx` `want-status`.
- **Deterministic weighting, rogue cohort (`-rogue-rate` / `-rr`) & CI gate
  (`-min-plan-pass-rate` / `-mppr`).** Assigns non-rogue lemmings (default 95%)
  deterministically across personas in proportion to `weight`, while a
  deterministic rogue fraction (`floor(n*rate+1e-9) > floor((n-1)*rate+1e-9)`,
  auto `0.05` when `-plan` is set) wanders via `-navigation` (`links`/`random`).
  Adds `PlanReport` (cohort pass rate, rogue cohort, per-persona ordered
  `PlanStepReport` tables) across CLI, Dashboard, JSON, HTML, and Markdown, plus
  exit code `2` gating via `-min-plan-pass-rate`.
- **Bundled examples & AI Agent Skill.** Added `SKILL.md` at repository root
  (`name: lemmings-plans`), exhaustive `docs/plans.md` with 10 user-type persona
  blueprints, five Neon Arcade example plans under `examples/plans/`
  (`neon-arcade-auth.yaml`, `neon-arcade-personas.yaml`, `buy-tokens.yaml`,
  `forensics-demo.yaml`, `known-bad.yaml`), and `make run-plan`.

### Live Error Forensics & Screenshots

- **Zero-Node pure-Go Chrome DevTools Protocol (CDP) engine.** Auto-detects
  local Chrome/Chromium (or connects to `-cdp-url`), replays failing visits
  inside isolated ephemeral incognito contexts with the lemming's cookies, user
  agent, language, and viewport, and captures compressed screenshots, JS console
  logs/exceptions, and failed subresources — falling back cleanly to HTTP-only
  forensics when no browser is present.
- **Four-part error artifacts** for every captured failure:
  1. Session state, sequential lemming number (`#1..N`), breadcrumb trail, and
     cookie jar status (`InspectingJar` metadata + HMAC fingerprint; raw cookie
     values always redacted in reports).
  2. JavaScript console errors, warnings, uncaught exceptions, and failed
     subresources.
  3. Visual screenshot (JPEG/PNG) bounded and deduplicated (`-capture-max`,
     `-capture-per-error`, `-capture-workers`, `-capture-timeout`).
  4. Parsed & extracted error page body (HTML, JSON/RFC-7807 Problem Details,
     XML, or plain text with secret scrubbing and allowlisted diagnostic headers).
- **Real-browser Scouts (`-scouts N`).** Optional browser-backed lemmings run
  concurrently with the HTTP swarm to surface pure client-side JS and rendering
  errors on HTTP `200 OK` pages.

### Admin Portal Triage & Review Mode

- **Live Error Forensics Gallery** streaming into the portal via SSE as
  screenshots finish, with filter tabs (`All`, `Unreviewed`, `5xx`, `4xx`,
  `JS Errors`, `Check Failures`) and search.
- **4-Panel Artifact Inspector Modal** (Screenshot, Session & Cookie Jar,
  Extracted Error & Body, JS Console) with triage actions (`Bug`, `Flaky`,
  `Expected`, `Ignored`, `Unreviewed` + admin note) persisted directly into the
  final HTML, Markdown, and JSON reports.
- **Post-run Review Mode (`-review`).** Holds the portal open after the swarm
  completes so the admin can review and tag screenshots before clicking
  **Finalize & Write Report** (or pressing Ctrl-C).

### Concert Waiting Room Protocol & Opt-In Asset Tier

- **Native Concert protocol support.** Detects Concert `waiting.html`
  (`/_concert/waiting.js` + `#position` / `.queue-page`), legacy HTML
  (`/queue/status` + `#position`), and Concert `-api-json` HTTP `429` JSON
  queues (same-origin `status_url` + `retry_after_seconds`); polls
  `GET /queue/status` with `room_ticket` cookie and `Accept: application/json`,
  handles `ready`, `position`, `waiting: false` (expired), `cookies_required`,
  poll `429` backoff, `403` ban termination, and transient network backoff;
  reloads once upon admission to mint `concert_admit` and separates origin
  service latency from queue wait duration; never follows `/_concert/*` links
  as origin pages.
- **Opt-in static asset tier (`-assets`, `-assets-per-page 1..64`).** Pure-stdlib
  HTML and CSS same-origin asset extractor (`plan.ExtractAssets`,
  `plan.ExtractCSSAssets`, `FuzzExtractAssets`) honoring `<base href>`,
  per-lemming 2048-entry cache, and `concert_admit` pass enforcement — reported
  in `AssetReport` strictly separate from page visits and `-p95-budget`.
- **Neon Arcade static assets.** Added `/assets/arcade.css` and
  `/assets/logo.svg` static endpoints in `examples/demo/main.go` exempt from
  demo chaos and waiting rooms.

### Architecture, Precision, Reports & Supply Chain

- **Go v2 Module Path (`github.com/andreimerlescu/lemmings/v2`).** Aligned
  `go.mod`, internal imports, `Makefile`, and `go install` documentation with
  Go Semantic Import Versioning (`go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest`).
- **DDD Package Refactor.** Flat root `package main` refactored into
  `cmd/lemmings/main.go` and 12 cohesive `internal/*` packages (`version`,
  `secrets`, `events`, `discovery`, `plan`, `forensics`, `swarm`, `report`,
  `delivery`, `dashboard`, `metrics`, `cli`).
- **High-Precision Histograms & Report Schema `"2.0"`.** Tightened latency
  histograms to `<= 0.5%` relative error across 4096 `uint64` bins
  (`histogramGrowth = 1.005`), raised exact sample buffers to
  `exactGlobalSamples = 8192` and `exactPathSamples = 1024`, added
  `schema_version: "2.0"`, separated Page vs. Asset telemetry, enriched
  `PlanReport`, `RoomReport`, `ConcertReport`, `ScoutReport`, distinct
  Started/Completed/Unborn counts, prominent `DATA DROPPED` warnings across CLI,
  dashboard, HTML, and Markdown reports, truncated-body detection
  (`ErrTruncatedBody`), and excluded cancelled visits from HTTP status classes.
- **24 Prometheus Metrics (`-observe`).** Added `lemmings_plan_lemmings_total`
  (`outcome="passed|failed"`), `lemmings_rogue_lemmings_total`,
  `lemmings_assets_total`, `lemmings_asset_duration_seconds`,
  `lemmings_queue_polls_total`, `lemmings_bans_total`, and
  `lemmings_scout_visits_total` alongside existing metrics, excluding cancelled
  visits from `lemmings_visits_total{status_class}`.
- **Native Concert Waiting Room & Traffic Chart Queued Series.** Detects
  Concert waiting rooms served with HTTP `200`, `429`, or `503` (checking the
  explicit `X-Concert-Queue: 1` header first, with `Retry-After` and optional
  `X-Concert-Status-Url` / `X-Concert-Position`, and falling back to JSON/HTML
  markers) while keeping bare upstream `503`s and Concert capacity-breaker
  `{"queued":false}` `503`s classified as failures. Added a live `queued`
  lemmings series (`timeline[].queued`) to both the Admin Portal and HTML
  report traffic charts whenever waiting-room activity occurs.
- **JSON Field Rename (`Session.Source`).** Renamed the HTTP-swarm artifact
  source value in `forensics.artifacts[].session.source` from `"http-replay"`
  to `"http-swarm"` (distinguishing the originating engine `"http-swarm"` /
  `"browser-scout"` from the capture mode `"cdp-replay"` / `"cdp-scout"` /
  `"http-only"`).
- **Hybrid Forensics Reports & Naming.** Self-contained HTML embeds bounded
  base64 screenshots on local reports (`12 MiB` cap) and writes
  `.artifacts/<id>.<ext>` files for Markdown relative image links and lean JSON.
  Remote delivery targets (`mailto:` and `s3://`) omit unscrubbed screenshots
  by default unless `-include-remote-screenshots` is passed (`2 MiB` inline cap
  for email, `12 MiB` cap + `.artifacts/` for S3). Added `-unique-report`,
  `-report-name`, and Markdown table cell (`mdCell`) & adaptive code-fence
  (`mdFence`) escaping.
- **Regression Comparison (`lemmings compare`).** Compare baseline vs candidate
  JSON reports (including `AssetP95DeltaMS` and `QueueHeldDelta`) with
  `-max-failure-delta`, `-max-p95-delta`, `-max-rescued-drop`, new/resolved
  error fingerprints, and CI exit code `2` on regression.
- **Ramp Shapes & Dry Run.** Added `-ramp-shape` (`linear`, `fibonacci`, `step`)
  and `-dry-run` pre-flight validation.
- **Build Supply Chain.** Added zero-dependency deterministic CycloneDX 1.5 SBOM
  generator (`scripts/generate-sbom.py`), `make vulncheck`, `make sbom`, and
  `make checksums` (`bin/SHA256SUMS`), plus `go mod verify`, `govulncheck`, JS
  syntax checks, and SBOM validation in `.github/workflows/go.yml`.
- **Documentation Suite & Agent Skill.** Complete end-user and security
  documentation under `docs/` (including `docs/plans.md` with 10 user-type
  persona blueprints), root-level `SKILL.md` agent runbook, and refreshed
  `README.md`.

### Security Hardening (`SEC-01`..`SEC-10`)

- **Breaking Change:** Removed `-smtp-pass` / `-spw` CLI flag so SMTP
  credentials never appear in process `argv` (`ps aux`). Use
  `-smtp-pass-file` (requires `0600` permissions), `-smtp-pass-stdin`,
  `LEMMINGS_SMTP_PASS_FILE`, or `LEMMINGS_SMTP_PASS`.
- **Dial-Time SSRF Guard & TLS 1.2+ Everywhere.** Added `discovery.SafeDialContext`
  and `discovery.MinTLSConfig()` across discovery, swarm HTTP transport, and
  remote CDP (`http`/`https`/`ws`/`wss`), blocking `169.254.0.0/16`, `fe80::/10`
  (including zoned addresses), `fd00:ec2::254`, `0.0.0.0`/`::`, multicast, and
  IPv4-mapped IPv6 equivalents before dialing validated literal IPs.
- **Fail-Closed Loopback CDP (`-allow-remote-cdp`).** `-cdp-url` is restricted
  to loopback endpoints by default; non-loopback endpoints require explicitly
  passing `-allow-remote-cdp` (metadata/link-local IPs remain blocked).
- **RFC 6265 Bounded Cookie Jar & CDP Cookie/Origin Guards.** Enforced RFC 6265
  domain/public-suffix scoping and a `256`-entry cap on `InspectingJar`,
  deterministic `(domain, path, name)` replay, domain validation before CDP
  `Network.setCookies`, and Scout off-origin redirect capture blocking.
- **Ctrl-C Drain & CDP Grace Budget.** Detached coordinator `workCtx` via
  `context.WithoutCancel` so post-Ctrl-C drain completes queued captures, and
  reserved `min(2s, timeout/4)` screenshot/DOM grace budget for slow pages.
- **Behavior Change (`SEC-10`):** Screenshots are no longer included in reports
  sent by email (`mailto:`) or uploaded to S3 (`s3://`) by default because
  captured screenshots are not scrubbed. Local reports and the localhost Admin
  Portal still include screenshots by default; pass
  `-include-remote-screenshots` to opt in for email or S3 delivery.
- Introduced redacting `secrets.Secret` value type and best-effort regex
  scrubbing via `secrets.ScrubText` (including `glpat-`, `AIza`, `token`,
  `jwt`, `aws_secret_access_key`, and `*_pass` patterns) across extracted error
  excerpts and JS console logs.
- Hardened `MailTarget` against SMTP header CRLF injection (`SEC-02`) and
  fail-closed TLS (`MinVersion: tls.VersionTLS12`, `-smtp-require-tls`, `SEC-03`).
- Bound Prometheus `/metrics` strictly to `127.0.0.1` with a loopback
  `Host`-header guard (`SEC-04`; use an SSH tunnel or `Host`-rewriting reverse
  proxy for remote scraping).
- Replaced raw dashboard token cookies with HMAC-SHA256 signed random session
  cookies, added per-remote-IP (`15/min`, `1024`-IP bounded cap, ignoring
  `X-Forwarded-For`) plus global (`60/min`) auth rate limiting (`429`), and
  added `http.NewCrossOriginProtection()` CSRF checks on all state-changing
  routes (`SEC-05`).
- Confined `LocalTarget` writes via atomic temp-file + `Sync` + `Rename` inside
  Go's `os.OpenRoot`, enforced `validateSafeComponent` in both `LocalTarget` and
  `S3Target` (`SEC-06`), and restricted trace files to `0600`.
- Bounded sitemap indexing concurrency to a fixed worker pool
  (`indexConcurrency = 8`, `SEC-07`) and joined every dashboard/metrics/CDP
  goroutine cleanly on shutdown (`SEC-08`).
- Isolated spawned headless Chromium child processes (`SEC-09`): replaced
  `HOME`/`TMPDIR` with an ephemeral `0700` temp directory, passed a dedicated
  `--user-data-dir` deleted on exit, and forwarded only minimal host vars
  (`PATH` plus OS display/system vars) so neither host secrets nor your real
  browser profile reach Chrome.
- Hardened YAML plan inputs and forensics (`SEC-10`): marked `with-cookies`,
  `with-headers`, `with-body`, and `body` as `json:"-"` so secrets never appear
  in reports, traces, or the dashboard; redacted sensitive `want-headers` and
  all raw `want-cookies` values in check failure details; failed non-GET /
  request-body plan steps capture HTTP-only forensics (skipping bogus GET CDP
  replay); and `-scouts` falls back to `URLPool` if any plan contains non-GET
  steps.

## 1.0.0 — 2026-09-27

The first stable release. Lemmings now behaves like a crowd of real
visitors, shows you their lives while they happen, and tells CI whether the
run passed.

### Watch the swarm

- **An animated dashboard.** Lemmings drop from the entrance hatch onto a
  synthwave terrain, react to every page they read — a hop for 2xx, a bounce
  for redirects, a stumble for 4xx or a failed check, a knockback for 5xx, a
  glitch when nothing answered — queue at the waiting room with their live
  position overhead, and walk into the exit when their life ends.
- **Follow a lemming.** Click any lemming (or press `f`) to follow its life in
  the inspector: its name, browser, language, every page with status, latency,
  time to first byte, redirects, queue time and why it failed.
- **Live charts** for traffic, failures, lemmings alive and latency, a terrain
  map that lights up as the ramp brings terrains online, the busiest paths, a
  rate-limited feed of what is happening, and a "level complete" finale.
- **Synthwave '84, dark and light.** Follows the system theme; `t` toggles.
  Motion respects `prefers-reduced-motion`; `x` toggles effects.
- **One-click sign-in.** The terminal prints a link carrying the token in the
  URL fragment, which never reaches a server and is removed from history.
- **Scale-proof.** Events are batched into five frames a second over a fixed
  stage of 160 lemmings, so the browser's work is the same for 10 lemmings or
  100,000.

### Behave like people

- Each lemming keeps one user agent (desktop and mobile), one language and one
  cookie jar for its whole life, and its own connection pool, like a browser.
- **Link navigation** (default): land on `-hit`, then follow a link on the
  page just read, sending it as the Referer. `-navigation random` keeps the
  old behaviour. Log-out, delete and download links are never followed.
- **Think time** between pages: `-think-min` / `-think-max`, 300 ms–1.2 s by
  default. Set both to `0` for a saturation test.
- `Retry-After` on 429 and 503 is honoured; failures back off even with no
  think time.
- `-request-timeout`, `-max-body-bytes` and `-max-pages` bound each visit and
  each life.

### Check what they saw

- **Journeys** (`-journey file.json`): an ordered list of pages with checks
  for status, content type, required and forbidden text, title and
  `tag`/`#id`/`.class` selectors. A 200 with an error page now fails.
- Every HTML page is checked for being blank. Scripts and media count as
  content, so client-rendered apps are not flagged.
- `-strict-checksum` fails a visit whose body changed since indexing;
  otherwise checksum changes are reported as information.

### Report and gate

- **Rescued**: the share of lemmings whose whole life had no failed page, in
  the spirit of the game's end-of-level score.
- A new HTML report in Synthwave '84 light and dark with traffic and latency
  charts, notable lemmings (the Explorer, Patient Zero, the Unlucky One, the
  Patient One) and their lives page by page, exact status codes, failure
  causes, waiting room statistics and per-path p50/p95/p99.
- A JSON report beside the markdown and HTML, everywhere reports are saved.
- `-trace-file` streams every visit to JSONL without ever overwriting a file.
- **CI gates**: `-max-failure-rate` and `-p95-budget`. Exit codes are `0`
  passed, `1` error, `2` a gate failed, `130` interrupted (the partial report
  is still delivered).
- A colourful terminal: a live sparkline and p95 in the ticker, and the
  rescued score at the end. Colour follows `NO_COLOR` and `-color`.

### Fixed

- v0.0.2 could not start: `-crawl-depth` reused the `-crawl` alias.
- Flag names drifted from the documentation. The documented names now work:
  `-metrics-url-label`, `-s`, `-obs`, `-sh`, `-sp`, `-su`, `-spw`, `-sf`.
- The dashboard, ticker and Prometheus only counted a lemming's visits when it
  died. Visits are now counted the moment they complete.
- Every death was announced twice, so `lemmings_alive` went negative and
  `lemmings_completed_total` doubled.
- `lemmings_bytes_total` was always zero; it now counts visit bytes. The
  Prometheus duration histogram no longer starts with a fabricated sample.
- `EventTerrainDone` was never emitted, so terrains online only went up.
- Per-path percentiles were read from unsorted samples.
- Waiting-room time was counted as latency (one queue could put p99 at
  seconds). Queue time is now reported separately.
- A lemming whose life ended mid-request counted as a failure; it is now
  "cancelled" and excluded from failure rate and latency.
- The JSON report would have included the SMTP password; delivery settings
  are now excluded from every report.
- Report delivery used the already-cancelled context after Ctrl-C.
- A failed STARTTLS handshake silently resent the report in plaintext.
- Non-ASCII email subjects were sent unencoded.
- The dashboard rendered target URLs with `innerHTML`; a hostile sitemap
  could inject script. The page now has a strict hash-based CSP and no
  innerHTML, and rejects non-loopback Host headers.
- Off-origin checks compared string prefixes, so `example.com.evil.test`
  passed as `example.com`. Origins are now compared by scheme, host and port;
  redirects and robots.txt sitemaps off the origin are not followed.
- Sitemap recursion, crawl size and response bodies are bounded; XML entities
  in `<loc>` are decoded; relative links resolve against the page they are on.
- The overflow channel preallocated 500,000 life records (~100 MB) per run.
- `formatInt` rendered `-1000` as `-,1000`.
- The live ticker could overwrite the final summary.

### Changed

- Default `-max-pages` is `0` (a lemming browses until `-until`), and lemmings
  now pause between pages by default. Pass `-think-min 0 -think-max 0
  -navigation random` for the pre-1.0 saturation behaviour.
- `ReportTarget.Deliver` takes a `RenderedReport` (markdown, HTML and JSON).
- `EventBus.Emit` is lock-free and allocation-free; `EventLog` is a ring
  buffer. Events carry the full `Visit`, the newborn's `Identity` and the
  dead lemming's `LifeLog`.

### Removed

- The optional Node/Playwright browser cohort from the pre-release upgrade.
  Its script was loaded by a relative path, so it could not work after
  `go install`, and it made a Go tool depend on Node and Chromium. Lemmings
  stays a single self-contained binary.
- The Python smoke test, replaced by Go end-to-end tests that build and run
  the real binary.

### Try it

    make demo    # Neon Arcade, a local target with a waiting room and some chaos
    make run     # in another terminal; open the dashboard link it prints

## 0.0.2 and earlier

The first versions, before this changelog.
