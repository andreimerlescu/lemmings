# CLI Reference

```text
lemmings [flags]
lemmings capacity [flags]
lemmings compare [flags] <baseline.json> <candidate.json>
```

> **`lemmings capacity [flags]`** is a convenience subcommand equivalent to `lemmings -capacity=true [flags]` — every standard flag (`-protocol`, `-plan`, `-auth-bearer-file`, `-lb-header`, `-conn-mode`, `-observe`, `-review`, `-save-to`, etc.) works identically in both forms.

---

## Core Swarm & Target Flags

| Flag | Alias | Default | Range / Values | Description |
| --- | --- | --- | --- | --- |
| `-hit` | `-h` | `http://localhost:8080/` | `http://`, `https://`, `ws://`, `wss://`, `stdio://`, or comma-separated pool | Target endpoint URL (or comma-separated multi-target pool of homogeneous scheme family: `http`/`https` together, `ws`/`wss` together; `stdio://` single target only). Optional when `-mcp-cmd` is set (defaults to `stdio://local`). Loopback (`127.0.0.1`, `localhost`, `::1`) and RFC 1918 private IPs are allowed; unspecified (`0.0.0.0`, `::`), link-local/IMDS, and multicast IPs are rejected. |
| `-terrain` | `-t` | `50` | `1..10000` | Number of terrain goroutine scheduler groups. |
| `-pack` | `-p` | `50` | `0..100000` | Number of lemmings per terrain (`total = terrain × pack`). |
| `-limit` | `-l` | `100` | `-1` or `1..1000000` | Semaphore ceiling for concurrent lemmings (`-1` disables cap). |
| `-until` | `-u` | `30s` | `> 0` and `< 24h` | Lifespan of each individual lemming. |
| `-ramp` | `-r` | `5m` | `>= 0` and `< 24h` | Duration over which terrains come online. |
| `-ramp-shape` | `-rs` | `linear` | `linear`, `fibonacci`, `step` | Terrain launch curve across `-ramp`. |
| `-crawl` | `-c` | `false` | `bool` | Crawl origin HTML links when no sitemap is available (HTTP mode). |
| `-crawl-depth` | `-cd` | `3` | `1..100` | Maximum link depth when `-crawl` is enabled. |
| `-dry-run` | — | `false` | `bool` | Validate config (including YAML `-plan` schema and `${ENV_VAR}` expansion), probe browser (HTTP mode) or run MCP read-only auto-discovery (MCP mode), print execution summary, and exit `0` without sending load. |

---

## Multi-Protocol & Secret-Safe Authentication Flags (v2.1)

| Flag | Alias | Default | Range / Values | Description |
| --- | --- | --- | --- | --- |
| `-protocol` | `-proto` | `auto` | `auto`, `http`, `mcp`, `jsonrpc`, `ws`, `sse` | Protocol executor. `auto` infers from `-hit` scheme (`ws://`/`wss://`/`stdio://`), `-mcp-*`/`-rpc-method`/`-sse-*` flags, or plan-level `protocol:`. |
| `-auth-bearer-file` | `-abf` | `""` | `0600` file path | Path to a mode-`0600` file containing a Bearer token sent as `Authorization: Bearer <token>`. Also falls back to `LEMMINGS_AUTH_BEARER_FILE` and `LEMMINGS_AUTH_BEARER`. Never logged or serialized. |
| `-auth-bearer-stdin` | — | `false` | `bool` | Read Bearer token from stdin (mutually exclusive with `-smtp-pass-stdin`). |
| `-header-file` | `-hf` | `""` | `0600` file path | Path to a mode-`0600` file containing `Key: Value` headers (`#` comments allowed; rejects `Host`, CR/LF/NUL, and placeholder values; max `64 KiB`). Also falls back to `LEMMINGS_HEADER_FILE`. |
| `-mcp-transport` | — | `auto` | `auto`, `streamable-http`, `legacy-sse`, `stdio` | MCP transport. `auto` selects `stdio` when `-mcp-cmd`/`stdio://` is set, `legacy-sse` when URL path ends in `/sse`, else `streamable-http`. |
| `-mcp-cmd` | — | `""` | command string | Child command for `stdio` MCP servers (parsed shell-free via `SplitCommand`; never written to shared reports). |
| `-mcp-env` | — | `""` | comma-separated var names | Host environment variable **names** explicitly forwarded to the `stdio` MCP subprocess alongside `PATH` (all other host env vars are scrubbed). |
| `-mcp-tools` | — | `""` | comma-separated names | Allowlist of MCP tool names to benchmark during auto-discovery (explicitly allowlisted tools bypass the read-only heuristic). |
| `-mcp-arg` | — | `""` | comma-separated `key=value` | Argument hints for MCP auto-discovery JSON Schema synthesis (split on first `=`; excluded from shared reports). |
| `-mcp-allow-writes` | — | `false` | `bool` | Allow mutating/destructive MCP tools during auto-discovery (default `false` skips `destructiveHint`, `readOnlyHint: false`, and mutating tool names). |
| `-mcp-include-resources` | — | `false` | `bool` | Include `resources/list` + `resources/read` operations in MCP auto-discovery (up to 32 resources). |
| `-rpc-method` | — | `""` | string | JSON-RPC 2.0 method name for CLI quick mode (works over both `http(s)://` and `ws(s)://`). |
| `-rpc-params` | — | `""` | valid JSON | JSON-encoded params payload for CLI `-rpc-method` calls. |
| `-ws-message` | — | `""` | string | Text frame sent on each WebSocket exchange in CLI quick mode. |
| `-ws-expect` | — | `""` | string | Required substring in WebSocket reply frames (fails with `ws-expect` if absent). |
| `-sse-max-events` | — | `0` | `0..1000000` | Maximum SSE events to consume per stream visit (`0` uses `-sse-duration` / `-request-timeout`). |
| `-sse-duration` | — | `0` | `>= 0` | Maximum duration to read an SSE stream per visit (`0` uses `-request-timeout`). |

> **Security Policy (`S4`):** Lemmings intentionally provides **no** raw `-auth-bearer`, `-api-key`, or `-smtp-pass` value flags so secrets never appear in `ps aux` or shell history.

---

## Automated Host Capacity Benchmarking Flags (v2.1)

| Flag | Alias | Default | Range / Values | Description |
| --- | --- | --- | --- | --- |
| `-capacity` | `-cap` | `false` | `bool` | Run automated capacity discovery (exponential doubling → binary search → confirmation re-run + throughput peak knee). Automatically `true` when invoked as `lemmings capacity ...`. |
| `-capacity-start` | — | `1` | `1..100000` | Starting concurrency level for Phase 1 doubling. |
| `-capacity-max` | — | `1024` | `start..100000` | Maximum concurrency ceiling. |
| `-capacity-precision` | — | `1` | `1..1000` | Binary-search stopping precision (`hi - lo <= precision`). |
| `-capacity-level` | — | `20s` | `> 0` | Duration of each individual concurrency probe level. |
| `-capacity-cooldown` | — | `2s` | `>= 0` | Cooldown pause between consecutive probe levels (`0s` disables). |
| `-capacity-confirm` | — | `true` | `bool` | Re-run winning concurrency level once to confirm stability (`-capacity-confirm=false` skips confirmation). |

In capacity mode, `-p95-budget` defaults to `2s` (if unset) and `-max-failure-rate` defaults to `0.01` (1%, if unset). For non-HTTP protocols, `-think-min` and `-think-max` default to `0s` per level unless explicitly passed on the CLI.

---

## Load-Balancer Diagnostics & Connection Mode Flags (v2.1)

| Flag | Alias | Default | Range / Values | Description |
| --- | --- | --- | --- | --- |
| `-target-strategy` | `-ts` | `round-robin` | `round-robin`, `random`, `sticky-lemming` | Target selection policy across comma-separated `-hit` URLs (`sticky-lemming` pins lemming `#N` to `targets[(N-1)%len]`). |
| `-conn-mode` | `-cm` | `reuse` | `reuse`, `fresh`, `http1` | HTTP transport mode: `reuse` (HTTP/2 + keep-alives), `http1` (HTTP/1.1 + keep-alives), or `fresh` (new TCP/TLS connection per request, disables HTTP/2 and keep-alives for L4 LB testing). |
| `-lb-header` | `-lbh` | `""` | comma-separated header names | Response header names checked in order to attribute requests to backend nodes (falls back to common LB headers `X-Served-By`, `X-Backend`, `X-Backend-Server`, `X-Upstream`, `Fly-Machine-ID`, `X-Served-From`, `Server-Id`, then TCP `PeerAddr`). |

---

## Visitor Behaviour, Plans & Bounds

| Flag | Alias | Default | Range / Values | Description |
| --- | --- | --- | --- | --- |
| `-navigation` | `-nav` | `links` | `links`, `random` | Follow links on each visited page (`links`) or sample the indexed pool (`random`). Also controls how rogue lemmings roam when an HTTP `-plan` is active. |
| `-plan` | `-pl` | `""` | file, dir, or comma-separated list | YAML plan file, directory of `*.yaml`/`*.yml` files (loaded lexicographically), or comma-separated list of files/directories (up to 100 unique plans per suite). |
| `-max-plan-items` | `-mpi` | `999` | `1..1000000` | Maximum `PlanItem` steps per plan (exits `1` if exceeded). Loader file read cap scales up to `64 MiB`. |
| `-rogue-rate` | `-rr` | `-1` *(auto)* | `-1` or `0..1` | Fraction of lemmings assigned to wander sitemap/crawled links instead of following a plan. Auto (`-1`) resolves to `0.05` for HTTP `-plan` runs and `0` for non-HTTP protocols or when `-plan` is unset. Deterministic by global lemming number (`floor(n*rate+1e-9) > floor((n-1)*rate+1e-9)`). |
| `-think-min` | `-tmin` | `300ms` | `>= 0` | Minimum pause between steps (`0` with `-think-max 0` saturates; auto-`0s` in non-HTTP capacity mode unless explicitly set). |
| `-think-max` | `-tmax` | `1200ms` | `>= -think-min` | Maximum pause between steps. |
| `-max-pages` | `-mpg` | `0` | `0..1000000` | Maximum visits per lemming (`0` runs until `-until`). |
| `-request-timeout` | `-rt` | `10s` | `> 0` | Per-request timeout including redirects and body read. |
| `-max-body-bytes` | `-mbb` | `2097152` *(2 MiB)* | `1..67108864` *(64 MiB)* | Maximum decoded response body, WebSocket frame, or SSE payload read per visit. |
| `-strict-checksum` | `-sc` | `false` | `bool` | Fail HTTP visits whose body SHA-512 differs from the baseline recorded at index time. |
| `-assets` | — | `false` | `bool` | Fetch up to `-assets-per-page` uncached same-origin static assets (CSS, JS, images, fonts, media) per HTML page visit using the lemming's cookie jar. Tracked separately from page visits and `-p95-budget`. |
| `-assets-per-page` | — | `8` | `1..64` *(when `-assets` enabled)* | Maximum uncached same-origin static assets fetched per HTML page visit (including CSS sub-assets). |

---

## Error Forensics, Screenshots, Scouts & Admin Portal

| Flag | Alias | Default | Range / Values | Description |
| --- | --- | --- | --- | --- |
| `-capture` | — | `true` | `bool` | Enable automatic headless Chromium screenshot & console capture on HTTP GET failures (graceful HTTP-only fallback if no browser is installed; non-HTTP protocols default to HTTP-only unless explicitly passed `-capture=true`). |
| `-capture-max` | `-cmax` | `50` | `1..500` | Maximum error artifacts captured per run. |
| `-capture-per-error` | `-cpe` | `3` | `1..50` | Maximum artifacts per unique `(path, status, trigger_reason)` fingerprint. |
| `-capture-workers` | `-cw` | `2` | `1..8` | Concurrent headless Chromium capture workers. |
| `-capture-timeout` | `-ct` | `8s` | `> 0` | Per-capture deadline inside Chromium. |
| `-capture-format` | `-cf` | `jpeg` | `jpeg`, `png` | Screenshot image format. |
| `-chrome-bin` | — | `""` | executable path | Explicit path to Chrome/Chromium binary (overrides auto-detection; fails closed if unusable). |
| `-cdp-url` | — | `""` | `ws://`, `wss://`, `http://`, `https://` | Connect to a Chrome DevTools Protocol endpoint instead of launching local Chrome. Restricted to loopback hosts (`localhost`, `127.0.0.1`, `::1`) unless `-allow-remote-cdp` is set. |
| `-allow-remote-cdp` | — | `false` | `bool` | Allow non-loopback `-cdp-url` endpoints. Cloud-metadata, link-local, unspecified, and multicast IPs remain unconditionally blocked by `SafeDialContext`. |
| `-include-remote-screenshots` | — | `false` | `bool` | Include unscrubbed error screenshots in remote reports (`mailto:` and `s3://`). Local reports and the localhost Admin Portal always include screenshots. |
| `-scouts` | — | `0` | `0..8` | Real-browser Scout lemmings running alongside the HTTP swarm to detect pure JS/render errors on HTTP `200 OK` pages. Walks GET-only HTTP `-plan` suites; non-HTTP runs/plans (`HasNonHTTP()`) skip browser Scouts outright, while HTTP plans containing non-GET steps fall back to browsing the indexed `URLPool`. |
| `-dashboard-port` | `-dp` | `4000` | `1024..65535` | Loopback (`127.0.0.1`) port for the live Admin Portal. |
| `-review` | — | `false` | `bool` | Keep the Admin Portal open after the run finishes until **Finalize & Write Report** is clicked or Ctrl-C is pressed. |
| `-reveal-session-cookies` | — | `false` | `bool` | Allow the authenticated localhost portal to show raw session cookie values during live inspection (never written to any saved/exported report). |

---

## Reports, Delivery, SMTP & CI Gates

| Flag | Alias | Default | Range / Values | Description |
| --- | --- | --- | --- | --- |
| `-save-to` | `-s` | `.` | comma-separated list | Report targets: local paths, `file://`, `s3://bucket/prefix`, or `mailto:addr?cc=&subject=`. Merged with `LEMMINGS_SAVE_TO`. |
| `-unique-report` | `-ur` | `false` | `bool` | Include UTC timestamp in report filenames (`lemmings.YYYY.MM.DD.HHMMSSZ.<domain>`). |
| `-report-name` | `-rn` | `""` | `[a-zA-Z0-9._-]+` | Custom base filename slug (no `..` or slashes). |
| `-trace-file` | `-tf` | `""` | new file path | Stream every visit to a new `0600` JSONL file (refuses to overwrite existing files). |
| `-max-failure-rate` | `-mfr` | `-1` | `-1` or `0..1` | CI gate: exit `2` if failure share exceeds this value (negative disables; defaults to `0.01` in capacity mode). |
| `-p95-budget` | `-p95` | `0` | `>= 0` | CI gate: exit `2` if global p95 visit latency exceeds this duration (`0` disables in standard mode; defaults to `2s` in capacity mode). |
| `-min-plan-pass-rate` | `-mppr` | `-1` | `-1` or `0..1` | CI gate: exit `2` if plan cohort pass share (`PlanPassed / PlanLemmings`) falls below this value. Requires `-plan` (negative disables). |
| `-min-queue-held` | `-mqh` | `0` | `0..1000000000` | CI gate: exit `2` if waiting-room held visits (`waiting_room.held`) fall below this floor (`0` disables). |
| `-max-queue-wait` | `-mqw` | `0` | `>= 0` | CI gate: exit `2` if p95 waiting-room wait duration (`waiting_room.p95_wait`) exceeds this budget (`0` disables). |
| `-smtp-host` | `-sh` | `""` | hostname | SMTP server hostname (overrides `LEMMINGS_SMTP_HOST`). |
| `-smtp-port` | `-sp` | `0` | `0..65535` | SMTP server port (`465`=implicit TLS, otherwise STARTTLS; overrides `LEMMINGS_SMTP_PORT`). |
| `-smtp-user` | `-su` | `""` | string | SMTP username (overrides `LEMMINGS_SMTP_USER`). |
| `-smtp-pass-file` | `-spf` | `""` | `0600` file path | File containing SMTP password (strict `0600` permissions enforced on Unix). |
| `-smtp-pass-stdin` | — | `false` | `bool` | Read SMTP password from one line on stdin (mutually exclusive with `-auth-bearer-stdin`). |
| `-smtp-require-tls` | — | `false` | `bool` | Require TLS/STARTTLS for SMTP delivery (default `true` for non-loopback hosts). |
| `-smtp-from` | `-sf` | `""` | email address | SMTP `From:` header address (overrides `LEMMINGS_SMTP_FROM`). |

---

## `lemmings compare` Subcommand Flags

```text
lemmings compare [flags] <baseline.json> <candidate.json>
```

| Flag | Default | Description |
| --- | --- | --- |
| `-max-failure-delta` | `-1` *(disabled)* | Exit `2` if `candidate.failure_rate - baseline.failure_rate` exceeds this share (`0..1`). |
| `-max-p95-delta` | `0` *(disabled)* | Exit `2` if `candidate.p95 - baseline.p95` exceeds this duration (e.g. `100ms`). |
| `-max-rescued-drop` | `-1` *(disabled)* | Exit `2` if `baseline.rescued_percent - candidate.rescued_percent` exceeds this many percentage points (`0..100`). |
| `-max-capacity-drop` | `-1` *(disabled)* | Exit `2` if `baseline.capacity.recommended_max - candidate.capacity.recommended_max` exceeds this many concurrent lemmings (`0` forbids any drop; skipped when baseline has no capacity summary). |
| `-json` | `false` | Emit structured JSON diff (`CompareResult`) to stdout instead of a terminal table. |
| `-tty` / `-color` | `true` | Control terminal formatting and colors. |

---

## Observability & Terminal Output

| Flag | Alias | Default | Range / Values | Description |
| --- | --- | --- | --- | --- |
| `-observe` | `-obs` | `false` | `bool` | Enable Prometheus `/metrics` HTTP exporter (32 metrics) bound strictly to `127.0.0.1` with loopback `Host` header guard. |
| `-metrics-port` | `-mp` | `9090` | `1024..65535` | Loopback port for Prometheus `/metrics`. |
| `-metrics-url-label` | `-mul` | `path` | `full`, `path`, `none` | URL label granularity on `lemmings_visit_duration_seconds` (capped at 999 unique URLs). |
| `-tty` | — | `true` | `bool` | Use carriage-return live updates on stdout (`-tty=false` for CI logs). |
| `-color` | — | `true` | `bool` | Synthwave truecolor terminal output (automatically disabled if `NO_COLOR` is set or stdout is not a TTY). |
| `-version` | `-v` | `false` | `bool` | Print version string (`v2.1.0`) and exit `0`. |

---

## Environment Variables

| Variable | Purpose |
| --- | --- |
| `LEMMINGS_AUTH_BEARER_FILE` | Path to a `0600` file containing a Bearer token (checked after `-auth-bearer-file` and `-auth-bearer-stdin`, before `LEMMINGS_AUTH_BEARER`). |
| `LEMMINGS_AUTH_BEARER` | Bearer token fallback when neither `-auth-bearer-file`, `-auth-bearer-stdin`, nor `LEMMINGS_AUTH_BEARER_FILE` is set. |
| `LEMMINGS_HEADER_FILE` | Path to a `0600` file containing `Key: Value` custom headers (used when `-header-file` is omitted). |
| `LEMMINGS_SAVE_TO` | Comma-separated report delivery targets merged with `-save-to`. |
| `LEMMINGS_CHROME_BIN` | Default path to local Chrome/Chromium binary (overridden by `-chrome-bin`). |
| `LEMMINGS_SMTP_HOST` | Default SMTP server hostname (default `localhost`). |
| `LEMMINGS_SMTP_PORT` | Default SMTP server port (default `587`). |
| `LEMMINGS_SMTP_USER` | Default SMTP username. |
| `LEMMINGS_SMTP_PASS_FILE` | Path to `0600` file containing SMTP password (checked before `LEMMINGS_SMTP_PASS`). |
| `LEMMINGS_SMTP_PASS` | SMTP password fallback when neither `-smtp-pass-file` nor `LEMMINGS_SMTP_PASS_FILE` is set. |
| `LEMMINGS_SMTP_FROM` | Default SMTP `From:` address (default `lemmings@localhost`). |
| `AWS_REGION` / `AWS_DEFAULT_REGION` | Region used for `s3://` report delivery alongside standard AWS SDK v2 credential chain. |
| `NO_COLOR` | Disables ANSI color escapes in terminal output when set (any value). |
| `COLORTERM` | Enables 24-bit Synthwave truecolor when containing `truecolor` or `24bit`. |
| Plan `${ENV_VAR}` placeholders | User-defined environment variables (`${[A-Za-z_][A-Za-z0-9_]*}`) expanded at startup inside YAML plan `with-cookies`, `with-headers`, `with-body`, `body`, `mcp-args`, `rpc-params`, and `ws-send` (fails closed at startup if unset; escape literal `$` as `$$`). |
