# Native gRPC Load Testing & Server Reflection

Lemmings v2.1.0 includes a native, zero-`protoc` **gRPC** load engine powered by `google.golang.org/grpc`, dynamic protobuf messages (`dynamicpb` + `protojson`), and **gRPC Server Reflection** (`grpc.reflection.v1` with automatic `codes.Unimplemented` fallback to `grpc.reflection.v1alpha`).

Point Lemmings at any gRPC server exposing Server Reflection — no `.proto` files, no generated stubs, and no external tooling required — and get full stateful workflows, automated capacity discovery (`lemmings capacity`), load-balancer metadata attribution (`x-served-by`), strict TLS/mTLS telemetry, Admin Portal live views, and Prometheus metrics.

---

## Security-First Transport: `grpcs://` vs. `grpc://`

| Scheme | Default Port | Transport Security | Behavior |
| --- | :---: | --- | --- |
| `grpcs://host[:port]` | `443` | **Strict TLS 1.2+ (AEAD/PFS)** + optional mTLS (`-tls-cert`, `-tls-key`, `-tls-ca-file`, `-tls-min-version`, `-tls-server-name`) | Recommended default for staging and production. Captures full `TLSInfo` telemetry from `peer.Peer.AuthInfo`. |
| `grpc://host[:port]` | `80` | Plaintext HTTP/2 (`h2c`) | **Fails closed** with `ErrGRPCPlaintextDisallowed` unless `-grpc-plaintext` is explicitly passed. Use only for loopback or isolated internal dev targets. |

Every gRPC channel dials through `passthrough:///` + `discovery.SafeDialContext` so Lemmings resolves DNS at dial time and blocks cloud IMDS (`169.254.169.254`, `fd00:ec2::254`), link-local, unspecified, and multicast targets identically to HTTP.

### Protocol Auto-Detection

When `-protocol auto` (default) is active, Lemmings automatically selects `-protocol grpc` whenever:
- `-hit` starts with `grpcs://` or `grpc://`, OR
- any gRPC flag (`-grpc-method`, `-grpc-allow-writes`) is set, OR
- the loaded YAML `-plan` specifies `protocol: grpc` or a step uses `grpc-method:`.

---

## Server Reflection & Bounded Discovery

When invoking methods dynamically (or running auto-discovery), Lemmings queries Server Reflection once and caches the compiled `*protoregistry.Files` descriptor registry cleanly across goroutines:

1. Tries **`grpc.reflection.v1.ServerReflection`** first.
2. Automatically falls back to **`grpc.reflection.v1alpha.ServerReflection`** if the server returns `codes.Unimplemented`.
3. Resolves all non-reflection services (filtering out `grpc.reflection.v1.*` and `grpc.reflection.v1alpha.*`) and their transitive `FileDescriptorProto` dependencies, falling back to compiled-in `protoregistry.GlobalFiles` for well-known protobuf imports when omitted by the server.
4. Enforces strict resource budgets against hostile or cyclic reflection servers:
   - Max **`128`** descriptor files (`maxReflectionFiles`)
   - Max **`4 MiB`** aggregate descriptor bytes (`maxReflectionBytes`)
   - Max **`256`** reflection RPC round-trips (`maxReflectionRequests`)
   - Max **`512`** services (`maxReflectionServices`)

### Streaming Method Support

- **Unary RPCs:** Full support across auto-discovery, `-grpc-method`, and YAML `-plan`.
- **Server-streaming RPCs:** Supported via `-grpc-method` and YAML `-plan` (responses are collected as a JSON array bounded to **`64`** messages and `-max-body-bytes` total JSON bytes; first-message arrival populates `TTFE`). Skipped during auto-discovery.
- **Client-streaming & bidirectional-streaming RPCs:** Fail explicitly with `ErrorKind: "grpc-unsupported-stream"`.

---

## Three Ways to Load-Test gRPC

### 1. Zero-Config Read-Only Auto-Discovery

Omit `-plan` and `-grpc-method` to let Lemmings reflect all services and build a safe read-only workload automatically:

```bash
# Inspect discovered, kept, and skipped methods without sending load
lemmings \
  -hit grpcs://api.example.test:443 \
  -auth-bearer-file ~/.config/lemmings/api.token \
  -dry-run

# Run load across all safe read-only unary RPCs
lemmings \
  -hit grpcs://api.example.test:443 \
  -auth-bearer-file ~/.config/lemmings/api.token \
  -vus 16 -duration 30s -capture=false -save-to ./reports
```

**Read-only safety filter (`isReadOnlyGRPCMethod`):** By default, auto-discovery keeps only unary methods whose name starts with one of these 18 case-insensitive prefixes:

`get`, `list`, `describe`, `health`, `check`, `ping`, `status`, `version`, `info`, `search`, `query`, `read`, `find`, `fetch`, `lookup`, `count`, `echo`, `sayhello`

All streaming methods and non-read-only unary methods (such as `SubmitScore`, `CreateOrder`, `DeleteUser`) are placed in `Skipped` with their reason recorded in reports. Pass `-grpc-allow-writes` on an isolated sandbox if you explicitly want auto-discovery to include mutating unary RPCs.

### 2. Quick Single-Method Mode (`-grpc-method` / `-grpc-body`)

Benchmark a single RPC directly from the CLI with an optional JSON request body (validated at startup; defaults to `{}`):

```bash
lemmings \
  -hit grpcs://api.example.test:443 \
  -grpc-method arcade.v1.ArcadeService/GetScore \
  -grpc-body '{"game":"cyber-runner","player":"demo_pilot"}' \
  -auth-bearer-file ~/.config/lemmings/api.token \
  -lb-header x-served-by \
  -vus 20 -duration 30s -capture=false -save-to ./reports
```

### 3. Stateful YAML Plans (`protocol: grpc`)

Chain multi-step gRPC workflows with `extract:` → `{{var}}`, built-in `{{gen}}` functions, CSV/JSONL `feeders:`, `grpc-metadata:`, `want-grpc-code:`, `want-headers:`, and `want-json:`:

```yaml
name: grpc-arcade
weight: 1
stop-on-fail: true
loop: true
protocol: grpc
plan:
  - name: get-status
    grpc-method: arcade.v1.ArcadeService/GetStatus
    grpc-body: "{}"
    want-grpc-code: OK
    want-headers:
      - key: x-served-by
    want-json:
      - path: status
        is: ok
    extract:
      - name: backend_node
        json: backend

  - name: list-games
    grpc-method: arcade.v1.ArcadeService/ListGames
    grpc-body: "{}"
    want-grpc-code: OK
    extract:
      - name: first_game
        json: games.0

  - name: get-score
    grpc-method: arcade.v1.ArcadeService/GetScore
    grpc-metadata:
      - key: x-request-id
        value: "{{uuid}}"
    grpc-body:
      game: "{{first_game}}"
      player: "{{username}}"
    want-grpc-code: OK
    want-json:
      - path: game
        is: cyber-runner
      - path: score
        exists: true
```

> **Important:** Omit `path:` on gRPC steps — gRPC routes via `grpc-method: pkg.Service/Method`, and setting `path:` on a gRPC step is rejected at runtime.

---

## gRPC CLI Flags & YAML Keys Reference

### CLI Flags

| Flag | Default | Description |
| --- | --- | --- |
| `-protocol grpc` | `auto` | Force gRPC mode (auto-detected for `grpc://`, `grpcs://`, or `-grpc-*` flags). |
| `-grpc-method` | `""` | Fully qualified RPC in `pkg.Service/Method` format (optional leading `/` stripped). |
| `-grpc-body` | `""` | JSON request payload for `-grpc-method` (defaults to `{}`; validated at startup). |
| `-grpc-plaintext` | `false` | Explicit opt-in required to dial plaintext `grpc://` targets. |
| `-grpc-allow-writes` | `false` | Include non-read-only unary methods during reflection auto-discovery (sandbox use only). |

**Outgoing auth metadata (`S4`):**
- `-auth-bearer-file <0600-file>` (or `-auth-bearer-stdin` / `LEMMINGS_AUTH_BEARER`) sends `authorization: Bearer <token>` in outgoing gRPC metadata.
- `-header-file <0600-file>` (or `LEMMINGS_HEADER_FILE`) forwards lowercased `key: value` pairs as outgoing gRPC metadata (taking precedence if `authorization` is explicitly set).

### YAML Step Fields

| YAML Key | Type | Notes |
| --- | --- | --- |
| `protocol` | `string` | Set `grpc` at plan or step level (also inferred automatically when `grpc-method` is present). |
| `grpc-method` | `string` | `pkg.Service/Method`; supports runtime `{{var}}` interpolation (whitespace & control chars rejected). |
| `grpc-body` | `string` or mapping | JSON string (e.g. `"{}"`) or YAML object marshaled to JSON; supports `${ENV_VAR}` and `{{...}}`. |
| `grpc-metadata` | list of `{key, value}` | Per-step outgoing gRPC metadata; rejects `:pseudo`, `host`, whitespace, and CR/LF/NUL; supports `${ENV_VAR}` and `{{...}}`. |
| `want-grpc-code` | `string` | Expected gRPC status code (defaults to `OK`). Accepts `SCREAMING_SNAKE_CASE` (e.g. `INVALID_ARGUMENT`, `NOT_FOUND`) or Go `codes.Code` form (`InvalidArgument`, `NotFound`). |

### Canonical gRPC Codes & HTTP Status Mapping

Lemmings recognizes all 17 canonical gRPC status codes and maps them cleanly to HTTP status classes for unified reporting and error classification:

| `want-grpc-code` (Canonical) | Go Form Alias | Mapped HTTP Status | ErrorKind (when unexpected) |
| --- | --- | :---: | --- |
| `OK` | `OK` | `200` | — |
| `CANCELLED` | `Canceled` | `500` | `grpc-canceled` |
| `UNKNOWN` | `Unknown` | `500` | `grpc-unknown` |
| `INVALID_ARGUMENT` | `InvalidArgument` | `400` | `grpc-invalidargument` |
| `DEADLINE_EXCEEDED` | `DeadlineExceeded` | `504` | `grpc-deadlineexceeded` |
| `NOT_FOUND` | `NotFound` | `404` | `grpc-notfound` |
| `ALREADY_EXISTS` | `AlreadyExists` | `409` | `grpc-alreadyexists` |
| `PERMISSION_DENIED` | `PermissionDenied` | `403` | `grpc-permissiondenied` |
| `RESOURCE_EXHAUSTED` | `ResourceExhausted` | `429` | `grpc-resourceexhausted` |
| `FAILED_PRECONDITION` | `FailedPrecondition` | `412` | `grpc-failedprecondition` |
| `ABORTED` | `Aborted` | `500` | `grpc-aborted` |
| `OUT_OF_RANGE` | `OutOfRange` | `500` | `grpc-outofrange` |
| `UNIMPLEMENTED` | `Unimplemented` | `501` | `grpc-unimplemented` |
| `INTERNAL` | `Internal` | `500` | `grpc-internal` |
| `UNAVAILABLE` | `Unavailable` | `503` | `grpc-unavailable` |
| `DATA_LOSS` | `DataLoss` | `500` | `grpc-dataloss` |
| `UNAUTHENTICATED` | `Unauthenticated` | `401` | `grpc-unauthenticated` |

**Negative testing:** When a step explicitly sets a non-`OK` `want-grpc-code` (for example `want-grpc-code: INVALID_ARGUMENT` to verify input validation) and the server returns that exact gRPC code (not a transport, SSRF block, or body-limit error), Lemmings clears the RPC error and evaluates any remaining `want-headers` / `want-json` assertions so the step passes cleanly. All server error messages are scrubbed through `secrets.ScrubText` before recording.

---

## Load-Balancer Metadata Attribution (`x-served-by`)

gRPC runs over persistent multiplexed HTTP/2 connections — one of the most common causes of silent L4 load-balancer pinning in Kubernetes and cloud ALBs/NLBs.

Lemmings converts both gRPC **response header metadata** and **response trailer metadata** into response headers so all LB diagnostics work identically to HTTP:

- Pass `-lb-header x-served-by` (or rely on automatic fallback headers `X-Served-By`, `X-Backend`, `Fly-Machine-ID`, or TCP `PeerAddr`).
- Inspect **Jain's Fairness Index**, **Max Skew %**, per-backend hit counts, p50/p95/p99 latency, and automated `balanced`/`skewed`/`pinned`/`single` verdicts in reports and the Admin Portal.
- Pass comma-separated `-hit grpcs://node-a.example.test:443,grpcs://node-b.example.test:443` with `-target-strategy round-robin|random|sticky-lemming` to test multi-endpoint gRPC pools directly.

---

## Neon Arcade `-grpc-addr` Walkthrough

The bundled **Neon Arcade** demo server (`examples/demo`) includes a pure-Go dynamic gRPC server with Server Reflection v1 & v1alpha, `grpc.health.v1.Health`, and `arcade.v1.ArcadeService` (`GetStatus`, `ListGames`, `GetScore`, `SubmitScore`), attaching `x-served-by` metadata and sharing Neon Arcade's `-mcp-slots` concurrency limit and `-lb-skew` controls.

### Terminal 1 — Start Neon Arcade with gRPC Enabled

```bash
make demo-grpc
# Equivalent to:
# go run ./examples/demo -addr 127.0.0.1:8080 -grpc-addr 127.0.0.1:9095
```

(Note: `-grpc-addr` enforces loopback-only binding just like `-addr`.)

### Terminal 2 — Run the Bundled gRPC Plan, Auto-Discovery, or Capacity Search

```bash
# 1. Run the bundled 3-step stateful plan (examples/plans/grpc-arcade.yaml)
make run-grpc

# 2. Preview Server Reflection auto-discovery (GetStatus, ListGames, GetScore, Health/Check kept; SubmitScore skipped)
lemmings -hit grpc://127.0.0.1:9095 -grpc-plaintext -dry-run

# 3. Discover sustainable gRPC concurrency against Neon Arcade's -mcp-slots ceiling
lemmings capacity \
  -hit grpc://127.0.0.1:9095 \
  -protocol grpc \
  -grpc-plaintext \
  -plan examples/plans/grpc-arcade.yaml \
  -capacity-start 1 -capacity-max 32 -capacity-level 5s -capacity-cooldown 1s \
  -p95-budget 150ms -max-failure-rate 0.01 \
  -lb-header x-served-by \
  -capture=false -save-to ./reports
```

Open the printed Admin Portal link (`http://localhost:4000/#token=...`) to watch per-method gRPC operations (`grpc:arcade.v1.ArcadeService/GetStatus`, etc.), `x-served-by` backend distribution bars, and live capacity curves in real time.
