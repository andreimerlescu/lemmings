# Architecture

Lemmings v2.1 is organized into a thin composition root (`cmd/lemmings`) and **14 cohesive, acyclic bounded-context packages** under `internal/`. Every cross-package dependency flows downward toward domain leaves, and all concurrency boundaries use bounded queues, explicit contexts, and clean goroutine joins.

---

## Bounded Contexts & Package DAG

```mermaid
flowchart TD
    CMD["cmd/lemmings<br/>(CLI composition root, capacity runner & compare subcommand)"]

    CLI["internal/cli<br/>(Synthwave terminal UI, ticker, capacity tables, dry-run)"]
    DASH["internal/dashboard<br/>(Loopback Admin Portal, SSE, CSRF, Observatory)"]
    MET["internal/metrics<br/>(Isolated Prometheus /metrics observer — 32 metrics)"]
    DEL["internal/delivery<br/>(Local os.Root, S3, hardened SMTP)"]
    REP["internal/report<br/>(Histograms, timelines, SVG curves, templates, compare)"]
    SWARM["internal/swarm<br/>(Swarm, Terrain, Lemming, multi-protocol exec, LB pools, Ramp)"]
    FOR["internal/forensics<br/>(Pure-Go CDP client, Store, Coordinator, Scouts)"]
    PLN["internal/plan<br/>(YAML plans, VarStore extract/{{var}}, want-json, assets, errors)"]
    PROTO["internal/protocol<br/>(MCP HTTP/SSE/stdio + auto-discover, JSON-RPC, WS, SSE)"]
    CAP["internal/capacity<br/>(Doubling → binary search → confirm + peak knee leaf)"]
    DISC["internal/discovery<br/>(Multi-scheme origins, multi-target pools, SafeDialContext, URLPool)"]
    EVT["internal/events<br/>(Lock-free EventBus & ring EventLog)"]
    SEC["internal/secrets<br/>(Redacting Secret & Header, 0600 loaders, ScrubText)"]
    VER["internal/version<br/>(Release version & ldflags Build)"]

    CMD --> CLI & DASH & MET & DEL & REP & SWARM & FOR & PLN & PROTO & CAP & DISC & EVT & SEC & VER
    CLI --> CAP & DISC & PROTO & REP & SWARM
    DASH --> DISC & EVT & FOR & REP & SEC & SWARM
    MET --> EVT & REP & SWARM
    DEL --> REP & SEC & SWARM
    REP --> CAP & DISC & EVT & FOR & PLN & PROTO & SWARM
    SWARM --> DISC & EVT & FOR & PLN & PROTO & SEC
    FOR --> DISC & EVT & PLN & SEC
    PLN --> DISC & SEC
    PROTO --> DISC & SEC
```

### Package Responsibilities

| Package | Role |
| --- | --- |
| `cmd/lemmings` | Parses CLI flags (`figtree/v2`), the `capacity` subcommand (`cmd/lemmings/capacity.go`), and the `compare` subcommand (`-max-capacity-drop`), resolves secrets safely (`-auth-bearer-file`, `-auth-bearer-stdin`, `-header-file`, `-smtp-pass-file`), wires all 14 bounded contexts, owns graceful signal handling, and translates outcomes to exit codes (`0`/`1`/`2`/`130`). |
| `internal/version` | Holds semantic version (`v2.1.0`) overridable at link time via `-ldflags`. |
| `internal/secrets` | Provides redacting `Secret` and `Header` value objects (`[REDACTED]` in `fmt`, JSON, text, `slog`), TOCTOU-safe `0600` file/env/stdin loaders (`FromFile`, `LoadHeadersFile`, `ResolveOptional`), HMAC cookie fingerprinting, and `ScrubText` for untrusted bodies/console logs. |
| `internal/events` | Lock-free `atomic.Pointer`-backed `Bus` (`Emit` never blocks or allocates on the hot path), `Filter`/`Tee` combinators, v2.1 protocol/LB/capacity scalar fields (`CapacityLevel`, `CapacityDone`), and a bounded ring-buffer `Log` that strips heavy `Payload` pointers on storage. |
| `internal/capacity` | Pure-stdlib leaf package implementing protocol-agnostic host capacity discovery: Phase 1 exponential doubling, Phase 2 binary-search narrowing, Phase 3 confirmation re-run with fallback, throughput peak knee tracking, SLO evaluation (`p95`, `failure_rate`, `plan_pass_rate`), and human-readable verdict generation. Zero imports of other `internal/*` packages. |
| `internal/discovery` | Strict scheme/host/port origin parsing (`ParseOrigin`, `ParseEndpointOrigin` for `http`/`https`/`ws`/`wss`/`stdio`, `SameOrigin`, `ResolveURL`), homogeneous multi-target pool parsing (`ParseTargets`, `<host>-pool` naming), URL credential/query stripping (`SafeURL`), dial-time network guard (`SafeDialContext`, `CheckTargetAddr`, `IsLoopbackURL`, `MinTLSConfig` TLS 1.2+), and fixed-worker-pool (`indexConcurrency = 8`) sitemap/robots/HTML crawler building a read-only `URLPool` (auto-throttling to sequential hydration on waiting-room detection). |
| `internal/protocol` | Bounded, security-hardened clients for **MCP** (`2025-06-18` over Streamable HTTP, Legacy HTTP+SSE with same-origin `endpoint` validation, and shell-free `stdio` with `SplitCommand` + scrubbed env + bounded 8 KiB stderr ring), safe read-only MCP auto-discovery (`DiscoverMCPWorkload`, `IsMutatingTool`, Graphicle `list_projects` seeding, `SynthesizeArgs`), **JSON-RPC 2.0** (HTTP POST & WebSocket), **WebSockets** (`DialWS` with `101` upgrade header sniffing), and **SSE** (W3C streaming parser + TTFE + `Last-Event-ID`). Shared `ResolveLBBackend` and `ApplyAuthHeaders` helpers. |
| `internal/plan` | Parses and validates strict YAML plans and multi-persona suites (`KnownFields(true)`, single YAML document per file, `LoadSuite`, `MaxSuitePlans = 100`, fail-closed `${ENV_VAR}` expansion with `$$` escaping, deterministic weight-proportional `Suite.Pick`); v2.1 per-lemming single-owner `VarStore` (`extract:` `header`/`json`/`regex`, `LookupJSONPath`, single-pass `{{var}}` / `\{{` interpolation, 64-var / 16 KiB bounds, unconditional redaction); deep HTTP and protocol response assertions (`want-status`, `want-headers`, `want-cookies`, `want-body`, `want-json`, `want-event`, `ws-expect`, HTML parity checks); same-origin subresource asset extraction (`ExtractAssets`, `ExtractCSSAssets`); and structured error extraction. |
| `internal/forensics` | Pure-Go Chrome DevTools Protocol client over `golang.org/x/net/websocket` routed through `SafeDialContext` & `MinTLSConfig()`, fail-closed loopback-only `-cdp-url` (`-allow-remote-cdp` opt-in), hardened local Chromium launcher (scrubbed child environment + `0700` ephemeral profile), isolated per-capture incognito contexts with RFC 6265 cookie-domain filtering and screenshot grace budgets (`min(2s, timeout/4)`), `context.WithoutCancel` Ctrl-C capture draining, HTTP-only forensics fallback for failed non-GET / request-body / non-HTTP steps, bounded async `Coordinator` worker pool, concurrency-safe `Store`, and real-browser Scouts (skipped outright on non-HTTP runs/plans, and falling back to `URLPool` when an HTTP plan has non-GET steps). |
| `internal/swarm` | Core simulation: `Config` (multi-protocol, multi-target pools, `-target-strategy`, `-conn-mode`, `-lb-header`, auth secrets, capacity settings), `RampDelays` (`linear`/`fibonacci`/`step`), RFC 6265 / public-suffix scoped `InspectingJar` (bounded at `maxTrackedCookies = 256`), `Terrain` (strict single-owner lifecycle accounting + per-mode transport builder `reuse`/`http1`/`fresh`), stateful `Lemming` (HTTP, MCP, JSON-RPC, WebSocket, and SSE executors, per-lemming `VarStore` with runtime same-origin validation, multi-target routing, Concert queue protocol, opt-in `-assets` tier with 2,048-entry cache, `ErrTruncatedBody` detection), and `Swarm`. |
| `internal/report` | High-precision latency series (`exactGlobalSamples = 8192`, `exactPathSamples = 1024`, then `<= 0.5%` relative-error 4096-bin `uint64` histogram), compacted monotonic timeline, `0600` `O_EXCL` JSONL `TraceWriter`, `schema_version: "2.1"` JSON/HTML/SMTP-HTML/Markdown renderers with `Capacity` (`CapacitySVG` inline curve), `Protocol` (bounded at 256 ops + `[other operations]`, TTFE, WS/SSE counters), `LoadBalancer` (bounded at 128 backends + `[other backends]`, Jain's Fairness Index, Max Skew %, `balanced`/`skewed`/`pinned`/`single` verdict), `PlanReport`, `mdCell`/`mdFence` escaping, `DATA DROPPED` banners, and `Compare` regression engine (including `-max-capacity-drop`). |
| `internal/delivery` | Pluggable `report.Target` adapters: `LocalTarget` using atomic temp-file + `Sync` + `Close` + `Rename` confined via `os.OpenRoot`, `S3Target` (AWS SDK v2) with strict `validateSafeComponent` path validation, and `MailTarget` (CRLF-hardened MIME + TLS 1.2+ fail-closed SMTP). |
| `internal/dashboard` | Embedded Synthwave '84 Admin Portal served exclusively on `127.0.0.1` with strict hash-based CSP, zero `innerHTML`/`outerHTML`/`document.write`, HMAC-SHA256 session cookies, per-IP (`15/min`, `1024`-IP cap) + global (`60/min`) auth limiter, `http.NewCrossOriginProtection()`, live SSE streaming (including `#capacity-section` live Synthwave canvas chart capped at 256 levels, `#lb-section` backend distribution bars, and `#proto-section` per-operation table), and `-review` hold orchestration. |
| `internal/metrics` | Isolated `prometheus.Registry` exposing **32** `lemmings_*` metrics (24 v2.0 + 8 v2.1 capacity/protocol/streaming/LB metrics) on loopback with Host-header DNS-rebinding protection and strict cardinality caps (`999` URLs, `256` operations, `128` backends). |
| `internal/cli` | Truecolor Synthwave terminal renderer honoring `NO_COLOR`, `-color=false`, and `-tty=false`, including MCP discovery summaries, tabular capacity search progress, capacity verdicts, and protocol/LB/capacity summary blocks. |

---

## Concurrency & Backpressure Pipeline

```mermaid
flowchart LR
    subgraph Execution["Swarm / Capacity Runner"]
        CAP["Capacity Engine (optional)<br/>Doubling → Narrowing → Confirm"] --> T["Terrains (1..N)"]
        T --> L["Lemmings (#1..Total)<br/>HTTP · MCP · JSON-RPC · WS · SSE<br/>Bounded by Semaphore (-limit)"]
        L -->|"VisitComplete / VisitError"| BUS["Lock-Free EventBus"]
        CAP -->|"CapacityLevel / CapacityDone"| BUS
        L -->|"On Failure (O(1) non-blocking)"| Q["Forensics Queue<br/>(TryReserve dedup & cap)"]
        L -->|"On Death (primary → overflow → drop)"| COL["Dual-Channel LifeLog Collector"]
    end

    subgraph Forensics["Forensics Pool"]
        Q --> W["CDP Workers (-capture-workers)<br/>Ephemeral Incognito Context"]
        SC["Browser Scouts (-scouts)"] --> ST["Bounded Artifact Store"]
        W --> ST
        ST -->|"ArtifactCaptured / ArtifactReviewed"| BUS
    end

    subgraph Consumers["Live & Final Observers"]
        BUS --> OBS["Observatory & SSE (5 fps + instant cards & capacity)"]
        BUS --> REP["Reporter (streaming stats, LB/proto, trace JSONL)"]
        BUS --> PROM["Prometheus Observer (/metrics — 32 metrics)"]
        COL --> REP
    end
```

### Key Engineering Invariants

1. **Zero hot-path blocking from browser captures:** When a lemming hits a `500` or check failure, `Coordinator.Submit` performs an O(1) mutex reservation (`TryReserve`) and non-blocking channel send. If the fingerprint already hit `-capture-per-error`, the global cap `-capture-max` was reached, or the queue is full, the request is counted in drop metrics and returns immediately — load generation never stalls waiting for Chrome.
2. **Single-owner lifecycle & per-lemming state:** Only `Terrain` emits `LemmingBorn`, `LemmingDied`, and `LemmingFailed`, guaranteeing `alive` returns to `0`. Each lemming exclusively owns its `InspectingJar`, `VarStore`, `MCPClient`, `WSClient`, and `SSEClient` (zero cross-lemming state mutation; shared `PlanItem` templates are deep-copied via `VarStore.InterpolateAny` before interpolation).
3. **Strict cardinality & memory bounds at scale:**
   - Dashboard stage caps rendered sprites at `160` lemmings (`5 fps` batching) and capacity history at `256` levels.
   - Latency uses exact sorted samples up to `exactGlobalSamples = 8192` global (`exactPathSamples = 1024` per path/op/backend), then switches cleanly to a fixed-size 32 KiB 4096-bin `uint64` logarithmic histogram (`histogramGrowth = 1.005`, `<= 0.5%` relative error from 10µs to >24h).
   - Per-lemming state is bounded: `InspectingJar` (`256` cookies), `-assets` cache (`2,048` URLs), `VarStore` (`64` variables × `16 KiB`), stdio stderr ring (`8 KiB`), in-flight RPC maps (`1,024` pending IDs), and SSE collection (`10,000` events).
   - Cardinality caps protect both reports and Prometheus: `999` URLs (`1,000` paths in reports), `256` protocol operations, and `128` load-balancer backends.
   - Artifact screenshots are bounded per image (`2 MiB`), per run (`-capture-max`), and per HTML export (`12 MiB` local/S3, `2 MiB` email).
4. **Clean shutdown & post-interrupt delivery:** `Swarm.Run`, `MCPClient.Close` (including `stdio` stdin-EOF → grace → kill → `cmd.Wait` reaping and legacy-SSE reader joining), `WSClient.Close`, `Coordinator.DrainAndClose`, `Dashboard.Shutdown`, and `PrometheusObserver.Detach` explicitly join every goroutine they spawn. `Coordinator` detaches its worker context via `context.WithoutCancel(parent)` so Ctrl-C cancels load while allowing queued captures to drain within 15 seconds before delivering the partial report.
