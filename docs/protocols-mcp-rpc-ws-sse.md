# Multi-Protocol Guide: MCP, JSON-RPC 2.0, WebSockets & SSE

Lemmings v2.1.0 extends stateful load simulation beyond HTTP(S) websites and REST APIs to **Model Context Protocol (MCP)** servers, **JSON-RPC 2.0** endpoints (HTTP and WebSocket), **WebSockets**, and **Server-Sent Events (SSE)** — all inside the same single zero-Node Go binary, with unified reporting, Admin Portal telemetry, Prometheus metrics, and Capacity Mode.

Every network client enforces Lemmings' full security boundary: `discovery.SafeDialContext` SSRF/IMDS protection, `discovery.MinTLSConfig()` (TLS 1.2+), same-origin redirect/endpoint validation, bounded payloads (`-max-body-bytes`), and secret-safe auth loaders (`S4`).

---

## Protocol Selection & Auto-Detection (`-protocol` / `-proto`)

By default, `-protocol auto` infers the protocol cleanly from `-hit`, protocol flags, or your YAML `-plan`:

| Priority | Trigger | Resolved Protocol |
| :---: | --- | --- |
| 1 | Explicit `-protocol http\|mcp\|jsonrpc\|ws\|sse` | Explicit value |
| 2 | `-hit stdio://...` or non-empty `-mcp-cmd` | `mcp` (with `-mcp-transport stdio`) |
| 3 | `-hit ws://...` or `wss://...` with `-rpc-method` set | `jsonrpc` (over WebSocket) |
| 4 | `-hit ws://...` or `wss://...` without `-rpc-method` | `ws` |
| 5 | Any `-mcp-*` flag set (`-mcp-transport`, `-mcp-tools`, `-mcp-arg`, `-mcp-allow-writes`, `-mcp-include-resources`, `-mcp-env`) | `mcp` |
| 6 | `-rpc-method` set | `jsonrpc` (over HTTP POST) |
| 7 | `-sse-max-events > 0` or `-sse-duration > 0` | `sse` |
| 8 | `-plan` top-level `protocol:` set on first plan | Plan's protocol |
| 9 | Fallback | `http` |

> **Non-HTTP defaults:** For non-HTTP protocols (`mcp`, `jsonrpc`, `ws`, `sse`), Lemmings skips HTTP sitemap/HTML crawling, sets auto `-rogue-rate` to `0`, and avoids requiring local Chrome/Chromium unless you explicitly pass `-capture=true` or `-scouts > 0`.

---

## Secret-Safe Authentication (`S4`)

Lemmings **never** accepts raw API keys or bearer tokens as CLI flags (which leak into `ps aux`, shell history, and CI logs). Supply authentication through one of these approved runtime channels:

### Bearer Tokens (`-auth-bearer-file` / `-abf`, stdin, or env)

Precedence order (highest to lowest):
1. `-auth-bearer-file <path>` (`-abf`) — regular file with mode **`0600`** (or stricter) enforced via TOCTOU-safe `open` + `f.Stat()` on Unix; max `64 KiB`; rejects empty or placeholder values (`changeme`, `placeholder`, `your-api-key`, etc.).
2. `-auth-bearer-stdin` — reads a single trimmed token from stdin (mutually exclusive with `-smtp-pass-stdin`).
3. `LEMMINGS_AUTH_BEARER_FILE` — path to a `0600` token file.
4. `LEMMINGS_AUTH_BEARER` — environment variable injected by CI or a secret manager.

```bash
chmod 600 ~/.config/lemmings/api.token
lemmings -hit https://api.example.com/mcp -protocol mcp \
  -auth-bearer-file ~/.config/lemmings/api.token \
  -terrain 2 -pack 5 -until 30s
```

Or pipe from a secret manager over stdin:

```bash
op read "op://Engineering/Graphicle/token" | \
  lemmings -hit https://mcp.graphicle.dev/mcp -protocol mcp -auth-bearer-stdin -until 20s
```

### Custom Secret Headers (`-header-file` / `-hf` or `LEMMINGS_HEADER_FILE`)

Load one or more `Key: Value` headers from a `0600` file (blank lines and `#` comments ignored; `Host` header, CR/LF/NUL, empty names/values, and placeholder values rejected; max `64 KiB`):

```text
# ~/.config/lemmings/headers.txt (chmod 600)
X-API-Key: <your-real-api-key>
X-Tenant-ID: staging-tenant-a
```

```bash
chmod 600 ~/.config/lemmings/headers.txt
lemmings -hit https://api.example.com/rpc -protocol jsonrpc \
  -rpc-method health.ping \
  -header-file ~/.config/lemmings/headers.txt
```

- Headers are held inside `secrets.Header` (`json:"-"`, redacted across `fmt`/`slog`/JSON) and injected strictly at the request boundary (`protocol.ApplyAuthHeaders`).
- If `-header-file` sets an `Authorization` header, it takes precedence over `-auth-bearer-file`.

---

## Model Context Protocol (MCP)

Lemmings implements **MCP protocol version `2025-06-18`** across all three official transports and includes a safe, read-only auto-discovery engine so you can benchmark any MCP server with a single command.

### Supported MCP Transports (`-mcp-transport`)

| Value | Auto-Detection Rule | Wire Mechanics |
| --- | --- | --- |
| `auto` *(default)* | Selects `stdio` if `-mcp-cmd` or `stdio://` is set, `legacy-sse` if URL path ends with `/sse`, else `streamable-http`. | Automatic |
| `streamable-http` | Default for `http://`/`https://` URLs not ending in `/sse`. | `POST` JSON-RPC 2.0 with `Accept: application/json, text/event-stream` and `MCP-Protocol-Version: 2025-06-18`. Captures & forwards `Mcp-Session-Id`, handles both `application/json` and `text/event-stream` responses, and sends best-effort `DELETE` with `Mcp-Session-Id` on close. |
| `legacy-sse` | URL path ends with `/sse` (e.g., `http://127.0.0.1:8080/mcp/sse`). | Opens `GET` SSE stream, validates the server's `event: endpoint` URL strictly with `discovery.SameOrigin` (preventing SSRF!), posts JSON-RPC requests to that endpoint, and correlates async SSE `message` replies by JSON-RPC `id` (or inline HTTP 200 replies). |
| `stdio` | `-mcp-cmd` set or `-hit stdio://...`. | Spawns a child process per lemming via shell-free `protocol.SplitCommand` (zero `sh -c`), scrubbed child environment (`PATH` + explicitly allowlisted `-mcp-env` vars only), newline-delimited JSON-RPC over stdin/stdout, bounded 8 KiB scrubbed stderr ring buffer, and clean stdin-close → grace period → kill → reap shutdown. |

### Safe Read-Only Auto-Discovery & Graphicle `list_projects` Seeding

When you run `-protocol mcp` **without** `-plan`, Lemmings automatically builds a verified runnable workload (`protocol.DiscoverMCPWorkload`) before launching the swarm:

1. **Handshake & Enumeration:** Sends `initialize` → `notifications/initialized` → `tools/list` and records server name, version, and protocol version.
2. **Read-Only Safety Guard (`IsMutatingTool`):** By default, Lemmings **skips every potentially mutating or destructive tool**, checking:
   - MCP annotations: `destructiveHint == true` OR `readOnlyHint == false`.
   - Conservative name patterns/tokens: `delete`, `remove`, `drop`, `destroy`, `write`, `create`, `update`, `patch`, `put`, `exec`, `execute`, `shell`, `bash`, `revoke`, `ban`, `kill`, `publish`, `reset`, `mutate`, `propose_`, `run_`, `send_`, `set_`.
   - Skipped tools and their exact reasons appear in CLI output, JSON (`protocol.skipped_tools`), HTML, and Markdown reports.
   - Override only when testing an authorized sandbox: pass `-mcp-allow-writes` to permit mutating tools globally, or name specific tools explicitly in `-mcp-tools toolA,toolB`.
3. **Graphicle Auto-Seeding (`list_projects`):** If the server exposes a safe `list_projects` tool and you have not passed a project/repo hint via `-mcp-arg`, Lemmings probes `list_projects` once, harvests up to 64 project identifiers (from `structuredContent`, `projects`/`repos`/`items` arrays, JSON `content[].text`, or plain-text lines), and automatically seeds parameters named `repo`, `repository`, `project`, `project_id`, `projectId`, `codebase`, or `workspace`.
4. **JSON Schema Argument Synthesis (`SynthesizeArgs`):** Populates required properties (and hinted/project properties) using strict priority:
   1. Explicit `-mcp-arg key=value` hints (coerced to `integer`, `number`, `boolean`, `array`, or `object` per schema)
   2. Harvested project IDs
   3. Schema `const` → `default` → `enum[0]` → `examples[0]` → first non-null `anyOf`/`oneOf`
   4. Format/name-aware safe defaults (`uuid`, `date`, `date-time`, `uri`, `email`, `query`/`search`/`symbol` → `"main"`, `path`/`file` → `"README.md"`, fallback `"test"`).
5. **Single Pre-Flight Probe:** Every candidate tool is probed once; tools returning RPC errors or `result.isError: true` are excluded into `skipped_tools` with scrubbed error details. If the server advertises 0 tools, Lemmings falls back to `tools/list` (and `ping` if supported).
6. **Optional Resource Discovery:** Pass `-mcp-include-resources` to also call `resources/list` and probe up to 32 `resources/read` URIs.

### MCP CLI Flags

| Flag | Default | Description |
| --- | --- | --- |
| `-mcp-transport` | `auto` | `auto`, `streamable-http`, `legacy-sse`, or `stdio`. |
| `-mcp-cmd` | `""` | Command line for `stdio` MCP server (parsed into argv without a shell via `SplitCommand`; excluded from shared reports). |
| `-mcp-env` | `""` | Comma-separated host environment variable **names** forwarded into the `stdio` child process alongside `PATH` (values are never logged; all other host secrets are scrubbed). |
| `-mcp-tools` | `""` | Comma-separated allowlist of MCP tool names to run (explicitly allowlisted tools bypass the read-only heuristic). |
| `-mcp-arg` | `""` | Comma-separated `key=value` argument hints for auto-synthesized tool calls (split on first `=`; excluded from shared reports). |
| `-mcp-allow-writes` | `false` | Permit mutating/destructive MCP tools during auto-discovery (use only on isolated sandboxes). |
| `-mcp-include-resources` | `false` | Also discover and benchmark `resources/read` operations from `resources/list`. |

### MCP Recipes

```bash
# 1. Dry-run MCP discovery against Neon Arcade (verifies read-only guard skips arcade_reset_scores)
lemmings -hit http://127.0.0.1:8080/mcp -protocol mcp -dry-run

# 2. Streamable HTTP auto-discovery benchmark against Neon Arcade (or `make run-mcp`)
lemmings -hit http://127.0.0.1:8080/mcp -protocol mcp \
  -terrain 2 -pack 6 -until 20s -ramp 2s -lb-header X-Served-By -save-to ./reports

# 3. Legacy HTTP+SSE transport (auto-detected from /sse suffix)
lemmings -hit http://127.0.0.1:8080/mcp/sse -protocol mcp \
  -terrain 2 -pack 4 -until 15s -save-to ./reports

# 4. Local stdio MCP server with isolated child env (only PATH + MY_SERVER_MODE forwarded)
MY_SERVER_MODE=readonly lemmings \
  -protocol mcp -mcp-transport stdio \
  -mcp-cmd "./bin/my-mcp-server --stdio" \
  -mcp-env MY_SERVER_MODE \
  -terrain 1 -pack 4 -until 15s -save-to ./reports

# 5. Graphicle MCP with explicit YAML plan & 0600 bearer token file
lemmings -hit https://mcp.graphicle.dev/mcp -protocol mcp \
  -plan examples/plans/graphicle-mcp.yaml \
  -auth-bearer-file ~/.config/lemmings/graphicle.token \
  -terrain 2 -pack 5 -until 30s -ramp 5s -save-to ./reports
```

---

## JSON-RPC 2.0 (HTTP & WebSocket)

Lemmings natively executes JSON-RPC 2.0 requests over either **HTTP POST** (`http://`/`https://`) or persistent **WebSockets** (`ws://`/`wss://`), correlating request IDs, skipping up to 64 unrelated server-initiated WS notifications, and classifying RPC `error` payloads cleanly as `jsonrpc-error`.

### CLI Quick Mode

```bash
# JSON-RPC over HTTP POST against Neon Arcade
lemmings -hit http://127.0.0.1:8080/rpc \
  -rpc-method arcade.leaderboard \
  -rpc-params '{"game":"outrun"}' \
  -conn-mode fresh -lb-header X-Served-By \
  -terrain 2 -pack 8 -until 20s -save-to ./reports

# JSON-RPC over WebSocket against Neon Arcade
lemmings -hit ws://127.0.0.1:8080/ws \
  -rpc-method arcade.ping \
  -terrain 2 -pack 6 -until 20s -save-to ./reports
```

### Multi-Step YAML Plan (`examples/plans/rpc-loadbalancer.yaml`)

Use `-plan examples/plans/rpc-loadbalancer.yaml` (or `make run-rpc`) to chain multiple JSON-RPC calls with `extract:` (`header`/`json`) → `{{var}}` interpolation and `want-json:` assertions. See [Plans Reference](plans.md#v21-multi-protocol--runtime-variable-extensions).

---

## WebSockets (`ws://` / `wss://`)

Each lemming maintains a dedicated WebSocket connection (`protocol.WSClient`) dialed through `SafeDialContext` and `MinTLSConfig()`, forwards matching cookies from its `InspectingJar`, and captures HTTP `101 Switching Protocols` upgrade headers (such as `X-Served-By`) for load-balancer diagnostics.

### CLI Quick Mode

```bash
lemmings -hit ws://127.0.0.1:8080/ws \
  -ws-message '{"action":"ping"}' \
  -ws-expect '"node":"arcade-node-' \
  -lb-header X-Served-By \
  -terrain 2 -pack 6 -until 20s -save-to ./reports
```

### Stateful Multi-Frame YAML Plan (`examples/plans/websocket-arcade.yaml`)

Use `ws-send`, `ws-expect`, `ws-wait`, and `ws-close: true` inside a YAML plan (or run `make run-ws`) to exchange multiple frames over a persistent socket, extract fields into `{{var}}`, assert JSON payloads via `want-json`, and close cleanly. Frame totals are tracked in `protocol.ws_frames_sent` / `protocol.ws_frames_recv` and Prometheus `lemmings_ws_frames_total{direction="sent|recv"}`.

---

## Server-Sent Events (`text/event-stream`)

`protocol.SSEClient` parses W3C Server-Sent Event streams (`LF`/`CRLF`/`CR`, UTF-8 BOM stripping, `:` comments, multi-line `data:`, persistent `id:`, `retry:`, default `event: message`) under strict `-max-body-bytes` caps.

Key telemetry & stateful features:
- **Time To First Event (TTFE):** Recorded separately from full stream duration in `protocol.ttfe_p50_ns` and `protocol.ttfe_p95_ns`.
- **Automatic `Last-Event-ID` Resumption:** When a lemming executes consecutive SSE steps, it remembers the last observed event `id:` and sends `Last-Event-ID` automatically on the next stream open.
- **Event & Payload Assertions:** Combine `sse-events`, `sse-duration`, `want-event`, `want-body`, and `want-json` (evaluated against the final received event's `data` payload).

### CLI Quick Mode & YAML Plan

```bash
# CLI quick mode: consume 5 score events (or up to 5s) per visit
lemmings -hit http://127.0.0.1:8080/events \
  -protocol sse \
  -sse-max-events 5 \
  -sse-duration 5s \
  -lb-header X-Served-By \
  -terrain 2 -pack 5 -until 20s -save-to ./reports

# Multi-step YAML plan with want-event, want-json, and Last-Event-ID resumption
lemmings -hit http://127.0.0.1:8080/events \
  -plan examples/plans/sse-telemetry.yaml \
  -lb-header X-Served-By \
  -terrain 2 -pack 5 -until 20s -save-to ./reports
```
