# Changelog

All notable changes to lemmings are recorded here. Versions follow
[Semantic Versioning](https://semver.org).

## 2.1.0 — 2026-11-28

A major multi-protocol, capacity-benchmarking, and load-balancer diagnostics release: Lemmings expands from HTTP(S) web load simulation to **MCP**, **JSON-RPC 2.0**, **WebSockets**, and **SSE**, adds **automated host capacity discovery** (`lemmings capacity`), introduces **L4/L7 load-balancer fairness & skew analytics**, extends YAML plans with runtime **`extract:` → `{{var}}`** chaining and **`want-json:`**, and advances the JSON report schema to **`schema_version: "2.1"`** with **32 Prometheus metrics**.

### Native Multi-Protocol Support (`internal/protocol`)

- **Model Context Protocol (`MCP`, version `2025-06-18`) across 3 transports:**
  - **Streamable HTTP (`-mcp-transport streamable-http`):** JSON-RPC 2.0 `POST` with `Accept: application/json, text/event-stream`, `MCP-Protocol-Version`, automatic `Mcp-Session-Id` capture/forwarding, inline JSON and streaming SSE envelope decoding, and best-effort `DELETE` session teardown on close.
  - **Legacy HTTP+SSE (`-mcp-transport legacy-sse`):** Long-lived `GET` SSE stream with strict same-origin validation (`ErrOffsiteEndpoint`) on server-advertised `event: endpoint` URLs to prevent SSRF, correlated async JSON-RPC replies, and inline HTTP `200` fallback.
  - **`stdio` (`-mcp-transport stdio`, `-mcp-cmd`, `-mcp-env`):** Shell-free argv parsing (`protocol.SplitCommand`, zero `sh -c`), minimal scrubbed child environment (`PATH` + explicitly allowlisted `-mcp-env` variable names only), bounded `8 KiB` secret-scrubbed stderr ring buffer, and clean stdin-EOF → grace-period → kill → `cmd.Wait` process reaping.
- **Safe read-only MCP auto-discovery & Graphicle `list_projects` seeding:**
  - Automatically runs `initialize` → `notifications/initialized` → `tools/list`, skips destructive/mutating tools (`destructiveHint: true`, `readOnlyHint: false`, or conservative mutating name tokens/prefixes) unless `-mcp-allow-writes` or explicit `-mcp-tools` allowlist is set, harvests up to 64 project IDs from `list_projects` when no project hint is supplied, synthesizes valid arguments from JSON Schema (`-mcp-arg` hints → harvested projects → `const`/`default`/`enum`/`examples`/`anyOf`/`oneOf` → safe format/name defaults), probes each candidate once, and optionally discovers up to 32 `resources/read` URIs (`-mcp-include-resources`).
- **JSON-RPC 2.0 (`-protocol jsonrpc`, `-rpc-method`, `-rpc-params`):** Native HTTP POST and persistent WebSocket JSON-RPC 2.0 execution with ID correlation, unrelated WS notification skipping (up to 64 frames), and `jsonrpc-error` classification.
- **WebSockets (`-protocol ws`, `-ws-message`, `-ws-expect`):** Dialed strictly through `SafeDialContext` and `MinTLSConfig()` (TLS 1.2+), forwarding matching cookies from `InspectingJar`, sniffing HTTP `101` upgrade headers for load-balancer attribution, and counting sent/received frames.
- **Server-Sent Events (`-protocol sse`, `-sse-max-events`, `-sse-duration`):** W3C SSE parser (`LF`/`CRLF`/`CR`, BOM strip, multi-line `data:`, persistent `id:`, `retry:`), dedicated Time To First Event (`TTFE` p50/p95), and automatic `Last-Event-ID` resumption across consecutive steps.

### Automated Host Capacity Benchmarking (`internal/capacity`, `lemmings capacity`)

- **Three-phase capacity discovery (`lemmings capacity ...` and `-capacity` / `-cap`):** Runs Phase 1 exponential doubling (`-capacity-start` up to `-capacity-max`), Phase 2 binary-search narrowing (to `-capacity-precision`), and Phase 3 confirmation re-run (`-capacity-confirm`) with configurable probe windows (`-capacity-level`, default `20s`) and pauses (`-capacity-cooldown`, default `2s`).
- **SLO gates & peak knee detection:** Evaluates each probe level against `-p95-budget` (default `2s` in capacity mode), `-max-failure-rate` (default `0.01`), and optional `-min-plan-pass-rate`, tracks the highest-throughput level (`Peak`) to call out early queueing knees, and produces an actionable headline verdict (`"Your host can handle N concurrent lemmings..."`). Zero-capacity outcomes fail the `"capacity benchmark"` CI gate with exit code `2`.
- **Non-HTTP saturation pacing & one-shot pre-flight:** Reuses pre-flight URL/MCP discovery across all levels and automatically zeroes think time for non-HTTP protocols when `-think-min`/`-think-max` are not explicitly passed.
- **Regression gating (`lemmings compare -max-capacity-drop <N>`):** Fails CI with exit code `2` when confirmed capacity drops by more than `N` concurrent lemmings (`0` forbids any drop; `-1` disables).

### Load-Balancer Diagnostics & Multi-Target Pools

- **Multi-target `-hit` pools & `-target-strategy` (`-ts`):** Accepts comma-separated homogeneous endpoint pools (`http`/`https` together, `ws`/`wss` together; `stdio` single target) with `round-robin`, `random`, and `sticky-lemming` selection strategies (`<first-host>-pool` report slugs).
- **Connection modes (`-conn-mode` / `-cm`):** Choose `reuse` (HTTP/2 + keep-alive), `http1` (HTTP/1.1 + keep-alive), or `fresh` (new TCP/TLS handshake per request, disabling HTTP/2 and keep-alives) to expose L4 vs. L7 connection pinning.
- **Backend attribution & fairness math (`-lb-header` / `-lbh`):** Resolves backends from explicit `-lb-header` names, common LB headers (`X-Served-By`, `X-Backend`, `X-Backend-Server`, `X-Upstream`, `Fly-Machine-ID`, `X-Served-From`, `Server-Id`), or TCP `PeerAddr`, computing **Jain's Fairness Index**, **Max Skew %**, per-backend hit share/failure/reuse/latency percentiles, and `balanced`/`skewed`/`pinned`/`single` verdicts.

### YAML Plan v2.1 Extensions & Secret-Safe Auth (`S4`)

- **Runtime `extract:` → `{{var}}` chaining (`internal/plan/vars.go`):** Per-lemming single-owner `VarStore` (`64` vars × `16 KiB`, unconditional redaction, CR/LF/NUL rejection, single-pass `{{var}}` & `\{{` escape) extracting from `header`, dotted `json` paths (`LookupJSONPath`), or pre-compiled `regex`, with runtime `discovery.SameOrigin` path validation (`S9`).
- **JSON assertions (`want-json:`) & protocol step keys:** Added `want-json:` (`path`, `exists`, `is`, `contains`, `not-contains`, `begins-with`, `ends-with`, `is-one`, sensitive JSON path redaction), plan/step `protocol:`, `mcp-method`/`mcp-tool`/`mcp-args`, `rpc-method`/`rpc-params`, `ws-send`/`ws-expect`/`ws-wait`/`ws-close`, and `sse-events`/`sse-duration`/`want-event`.
- **Secret-safe auth loaders (`internal/secrets`):** Added `-auth-bearer-file` (`-abf`, `0600` TOCTOU-safe check), `-auth-bearer-stdin`, `LEMMINGS_AUTH_BEARER_FILE`, `LEMMINGS_AUTH_BEARER`, `-header-file` (`-hf`, `0600`), `LEMMINGS_HEADER_FILE`, and redacting `secrets.Header` (`json:"-"`). Zero raw secret CLI flags (`S4`).

### Reporting (`schema_version: "2.1"`), Admin Portal, Prometheus & Demo

- **Reports (`schema_version: "2.1"`):** Added additive `capacity` (with inline Synthwave SVG Capacity Curve `CapacitySVG` in HTML reports), `protocol` (server/tool discovery + skipped tools + bounded 256-op table + WS/SSE/TTFE stats), and `load_balancer` (bounded 128-backend table + Jain fairness/skew/verdict) sections across JSON, HTML, and Markdown.
- **Live Admin Portal (`internal/dashboard`):** Added protocol & capacity header pills plus live `#capacity-section` (Synthwave canvas `#chart-capacity` + level table capped at 256 levels), `#lb-section` (fairness/skew/per-backend bars), and `#proto-section` (per-operation table + WS/SSE counters) — strictly DOM-built with zero `innerHTML` and full CSP/CSRF/HMAC guarantees.
- **32 Prometheus Metrics (`internal/metrics`):** Added 8 bounded v2.1 metrics (`lemmings_capacity_current_concurrency`, `lemmings_capacity_confirmed_max`, `lemmings_capacity_level_p95_seconds`, `lemmings_capacity_level_rps`, `lemmings_protocol_operations_total`, `lemmings_ws_frames_total`, `lemmings_sse_events_total`, `lemmings_lb_backend_requests_total`) with `256`-op and `128`-backend cardinality caps.
- **Extended Neon Arcade Demo, Examples, Docs & Fuzzing:** Extended `examples/demo` with `/mcp`, `/mcp/sse`, `/mcp/messages`, `/rpc`, `/ws`, `/events`, `-mcp-slots`, and `-lb-skew`; added 4 new example plans (`graphicle-mcp.yaml`, `rpc-loadbalancer.yaml`, `websocket-arcade.yaml`, `sse-telemetry.yaml`), 3 new guides (`capacity-benchmarking.md`, `protocols-mcp-rpc-ws-sse.md`, `load-balancer-testing.md`), 4 new fuzz targets (`FuzzLookupJSONPath`, `FuzzParseSSEFrame`, `FuzzSynthesizeMCPArgs`, `FuzzSplitCommand` — 17 total), and `make run-mcp`, `make run-capacity`, `make run-rpc`, and `make run-ws`.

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
