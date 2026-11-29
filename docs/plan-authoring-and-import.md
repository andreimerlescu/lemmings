# Plan Authoring, Data Feeders, 46 Built-In Generators & Plan Importer

Lemmings v2.1.0 extends the strict `KnownFields(true)` YAML `-plan` engine with **CSV/TSV/JSONL data feeders**, **46 built-in synthetic data & transform generators**, **plan-level `setup:` and `teardown:` lifecycle hooks**, **conditional `if:` expressions**, **bounded `retry:` and `poll-until:` loops**, **`multipart:` file/synthetic uploads**, and **`lemmings import <curl|har|openapi>`** with automatic credential scrubbing.

For the foundational plan schema (personas, `weight`, `with-cookies`, `with-headers`, `want-status`, `want-json`, `extract:`, `mcp-*`/`rpc-*`/`ws-*`/`sse-*`), see [`docs/plans.md`](plans.md). For a ready-to-run showcase of every feature below, inspect [`examples/plans/feeders-generators-workflow.yaml`](../examples/plans/feeders-generators-workflow.yaml) and [`examples/plans/data/users.csv`](../examples/plans/data/users.csv).

---

## Data Feeders (`feeders:`)

Attach external CSV, TSV, or JSONL datasets to any plan and reference columns via `{{feed.<feeder_name>.<column>}}`:

```yaml
name: feeders-demo
loop: true
feeders:
  - name: users
    file: ./data/users.csv
    format: csv        # optional: csv, tsv, jsonl (or ndjson); auto-inferred from extension
    mode: circular     # circular (default) | random | unique | per-lemming
    # delimiter: ";"   # optional single UTF-8 rune for csv/tsv; invalid for jsonl
```

### Feeder Row Selection Modes (4 Modes)

| Mode | Selection Strategy | Loop (`loop: true`) Behavior |
| --- | --- | --- |
| `circular` *(default)* | Lock-free atomic counter wrapping `0, 1, ..., N-1, 0, ...` across all lemmings. | Draws the next row on every iteration. |
| `random` | Uniform random row using each lemming's private deterministic `*rand.Rand`. | Draws a fresh random row on every iteration. |
| `unique` | Lock-free CAS delivers each row **at most once globally**. Once exhausted, returns `ErrFeederExhausted` and exits the lemming cleanly with `ExitReason: "feeder-exhausted"` (not counted as a plan failure unless earlier steps failed). | Draws a new unique row each iteration until exhausted. |
| `per-lemming` | Deterministically pins row `(lemming_num - 1) mod N` to each lemming. | Keeps the exact same assigned row across all loop iterations. |

### Feeder Security & Resource Bounds

- **Path confinement (`S9`):** Relative `file:` paths are strictly confined inside the plan's directory via lexical validation and Go's `os.OpenInRoot` (blocking `..` traversal, backslashes, and symlink escapes). Explicit absolute paths are also supported.
- **Resource bounds:** Up to **`16`** feeders per plan, **`32 MiB`** max file size, **`250,000`** max rows, **`1,024`** max columns, automatic UTF-8 BOM stripping, and strict CSV column-count validation.
- **Unconditional redaction (`S5`/`S6`):** `Feeder` renders as `[Feeder redacted]` in logs and JSON, and parse errors report only line/row numbers — never raw cell values.

---

## Runtime Template Expressions (`{{...}}`)

Template rendering (`VarStore.Render` / `RenderAny`) runs in a **single left-to-right pass** (substituted values are never re-expanded, preventing template injection), caps rendered output at **`4 MiB`**, unescapes `\{{` to a literal `{{`, and preserves outer `{` in JSON triple braces like `{"nested":{{{id}}}}`.

### Resolution Precedence Inside `{{...}}`

1. **`{{feed.<name>.<col>}}`** — looks up column `<col>` in the lemming's current row for feeder `<name>`.
2. **`{{gen.<name> [args...]}}`** — unconditionally invokes built-in generator `<name>` (useful if an extracted variable shadows a generator name, e.g. `{{gen.email}}` vs. extracted `{{email}}`).
3. **`{{<name>}}` (no arguments)** — checks extracted/setup `VarStore` first (100% backwards-compatible), else invokes built-in generator `<name>` if registered.
4. **`{{<name> <args...>}}`** — invokes built-in generator `<name>` with whitespace-separated or `'single'`/`"double"`-quoted arguments.

> **Startup vs. Runtime Expansion:** `${ENV_VAR}` (`$$` literal escape) expands fail-closed at plan **load** time; `{{...}}` expands per lemming at step **execution** time.
>
> **Which fields render `{{...}}`?** Runtime templates are rendered in `path` (re-validated same-origin at runtime), `with-headers`, `with-cookies`, `with-body`, `body`, `multipart[].value`, `multipart[].filename`, `mcp-args`, `rpc-params`, `ws-send`, `grpc-method`, `grpc-body`, `grpc-metadata`, and `if:` expressions. Response assertions (`want-json`, `want-body`, `want-headers`) match static literal expectations.

---

## All 46 Built-In `{{gen}}` Functions

Every generator is pure Go stdlib, deterministic under each lemming's private RNG, uses safe synthetic/RFC-reserved data (RFC 5737 IPv4, RFC 3849 IPv6, `@example.test` emails, `+1-555-01XX-XXXX` phones), and fails closed on invalid arguments.

### Identity & Counters (10)

| Generator | Arguments | Output & Example |
| --- | --- | --- |
| `uuid` | *(none)* | RFC 4122 v4 UUID — `{{uuid}}` → `550e8400-e29b-41d4-a716-446655440000` |
| `ulid` | *(none)* | 26-char Crockford Base32 sortable ULID — `{{ulid}}` → `01JCZ9K7M8W2N4P6Q8R0S2T4V6` |
| `nanoid` | `[len]` (`1..128`, default `21`) | URL-safe 64-char alphabet ID — `{{nanoid 12}}` → `V1StGXR8_Z5j` |
| `hex` | `[bytes]` (`1..256`, default `16`) | Lowercase hex string (`2*bytes` chars) — `{{hex 8}}` → `4a7f0e2c91b8d305` |
| `base64` | `[bytes]` (`1..256`, default `16`) | Standard Base64 string — `{{base64 12}}` → `Sn8OLJG40wW2aQ==` |
| `seq` | `[key]` (default `"default"`, 4096-key FIFO cap) | Global atomic monotonic counter starting at `1` — `{{seq orders}}` → `1`, `2`, `3` |
| `lemming_num` | *(none)* | 1-based global lemming number — `{{lemming_num}}` → `7` |
| `lemming_id` | *(none)* | 32-char hex lemming ID — `{{lemming_id}}` → `a1b2c3d4...` |
| `step_num` | *(none)* | 1-based step index in the current plan — `{{step_num}}` → `2` |
| `iter_num` | *(none)* | 1-based loop iteration counter for the lemming — `{{iter_num}}` → `3` |

### Numbers & Selection (6)

| Generator | Arguments | Output & Example |
| --- | --- | --- |
| `rand_int` | `<min> <max>` (int64, `min <= max`) | Uniform inclusive integer in `[min, max]` — `{{rand_int 100 999}}` → `412` |
| `rand_float` | `<min> <max> [prec]` (`prec` `0..10`, default `2`) | Fixed-precision float in `[min, max)` — `{{rand_float 0 1 4}}` → `0.7318` |
| `rand_bool` | `[prob]` (`0..1`, default `0.5`) | `"true"` with probability `prob`, else `"false"` — `{{rand_bool 0.8}}` → `true` |
| `pick` | `<a b c>` or `<a,b,c>` (1+ choices) | Uniform random selection — `{{pick gold silver bronze}}` → `silver` |
| `weighted` | `<val:w ...>` or `<val:w,...>` (weights `> 0`) | Weighted random choice — `{{weighted free:70 pro:25 enterprise:5}}` → `free` |
| `range_seq` | `<min> <max>` (int64, `min <= max`) | Global atomic cycling counter wrapping `[min, max]` — `{{range_seq 1 4}}` → `1`, `2`, `3`, `4`, `1` |

### Timestamps (6)

| Generator | Arguments | Output & Example |
| --- | --- | --- |
| `now_unix` | *(none)* | Current UTC Unix seconds — `{{now_unix}}` → `1795900800` |
| `now_ms` | *(none)* | Current UTC Unix milliseconds — `{{now_ms}}` → `1795900800123` |
| `now_rfc3339` | *(none)* | Current UTC RFC 3339 timestamp — `{{now_rfc3339}}` → `2026-11-28T18:00:00Z` |
| `now_iso_date` | *(none)* | Current UTC ISO-8601 date — `{{now_iso_date}}` → `2026-11-28` |
| `past_rfc3339` | `[max_dur]` (Go duration or `<N>d`, default `24h`, max `100y`) | Random UTC RFC 3339 timestamp in `[now - max_dur, now]` — `{{past_rfc3339 7d}}` |
| `future_rfc3339` | `[max_dur]` (Go duration or `<N>d`, default `24h`, max `100y`) | Random UTC RFC 3339 timestamp in `[now, now + max_dur]` — `{{future_rfc3339 48h}}` |

### Entities (14)

| Generator | Arguments | Output & Example |
| --- | --- | --- |
| `email` | `[domain]` (default `example.test`) | Synthetic `first.last.NNNN@domain` — `{{email}}` → `ada.ellis.4821@example.test` |
| `username` | *(none)* | Synthetic `adj_noun_NNNN` — `{{username}}` → `neon_beacon_0419` |
| `first_name` | *(none)* | Synthetic first name — `{{first_name}}` → `Clara` |
| `last_name` | *(none)* | Synthetic last name — `{{last_name}}` → `Nakamura` |
| `full_name` | *(none)* | `<first_name> <last_name>` — `{{full_name}}` → `Soren Patel` |
| `company` | *(none)* | Synthetic `<Prefix> <Suffix>` — `{{company}}` → `Cobalt Systems` |
| `slug` | `[words]` (`1..20`, default `3`) | Hyphenated lowercase slug — `{{slug 4}}` → `aurora-lattice-core-relay` |
| `word` | *(none)* | Single lowercase vocabulary word — `{{word}}` → `prism` |
| `sentence` | `[words]` (`1..100`, default `8`) | Capitalized period-terminated sentence — `{{sentence 5}}` → `Beacon cipher matrix orbit pulse.` |
| `ipv4` | *(none)* | RFC 5737 documentation IPv4 (`192.0.2.x`, `198.51.100.x`, `203.0.113.x`) — `{{ipv4}}` → `198.51.100.42` |
| `ipv6` | *(none)* | RFC 3849 documentation IPv6 (`2001:db8::/32`) — `{{ipv6}}` → `2001:db8:4a1f::9c02` |
| `user_agent` | *(none)* | Realistic desktop or mobile browser `User-Agent` string |
| `country` | *(none)* | ISO 3166-1 alpha-2 country code — `{{country}}` → `DE` |
| `city` | *(none)* | Global city name — `{{city}}` → `Amsterdam` |

### Commerce & Transforms (10)

| Generator | Arguments | Output & Example |
| --- | --- | --- |
| `locale` | *(none)* | BCP 47 locale tag — `{{locale}}` → `en-US` |
| `currency` | *(none)* | ISO 4217 currency code — `{{currency}}` → `EUR` |
| `price` | `[min max]` (`0` or `2` args, default `1.00 999.99`) | 2-decimal price — `{{price 9.99 49.99}}` → `24.50` |
| `phone` | *(none)* | Fictional NANP `+1-555-01XX-XXXX` — `{{phone}}` → `+1-555-0142-8819` |
| `semver` | *(none)* | Synthetic semantic version — `{{semver}}` → `2.14.7` |
| `sha256` | `<text...>` (1+ args) | Lowercase 64-hex SHA-256 digest — `{{sha256 "hello world"}}` |
| `url_encode` | `<text...>` (1+ args) | Query-escaped string — `{{url_encode "a b&c"}}` → `a+b%26c` |
| `json_escape` | `<text...>` (1+ args) | JSON-escaped inner string (no outer quotes) — `{{json_escape 'say "hi"'}}` → `say \"hi\"` |
| `lower` | `<text...>` (1+ args) | Lowercased string — `{{lower "NEON"}}` → `neon` |
| `upper` | `<text...>` (1+ args) | Uppercased string — `{{upper "arcade"}}` → `ARCADE` |

---

## Lifecycle Hooks (`setup:` & `teardown:`)

Run one-time preparation before any lemming launches and guaranteed cleanup after the swarm stops:

```yaml
setup:
  - name: seed-fixture
    path: /api/seed
    method: POST
    want-status: 201
    extract:
      - name: seed_id
        json: seed_id

plan:
  - name: use-seed
    path: /api/jobs
    method: POST
    with-headers:
      - key: X-Seed-Id
        value: "{{seed_id}}"
    want-status: 202

teardown:
  - name: cleanup-fixture
    path: "/api/cleanup?seed={{seed_id}}"
    method: DELETE
    want-status: 200
```

- **Fail-fast `setup:`:** Executes sequentially once per plan before terrains or rate workers start. If any setup step fails, already-initialized plans run their `teardown:` hooks and the run aborts cleanly.
- **Immutable `setupVars` broadcast:** Every variable extracted in `setup:` is frozen into a read-only map and seeded into every lemming's initial `VarStore` (and every open-model rate iteration).
- **Cancel-safe `teardown:`:** Executes once per plan after all workers exit, using a detached **30-second** `context.WithoutCancel` timeout so cleanup runs even after `Ctrl-C` / `SIGTERM`, with access to all variables extracted in `setup:`.

---

## Conditional Steps (`if:`)

Guard any step with a safe, bounded boolean expression (`maxExprLen = 1024`, `maxExprDepth = 16`, zero scripting/eval):

```yaml
  - name: admin-only-action
    if: "{{feed.users.role}} == 'admin' && exists {{seed_id}}"
    path: /api/admin/audit
    method: POST
    want-status: 200
```

### Supported Operators (Lowest to Highest Precedence)

| Precedence | Syntax | Semantics |
| :---: | --- | --- |
| 1 | `a \|\| b` | Short-circuit logical OR |
| 2 | `a && b` | Short-circuit logical AND |
| 3 | `!expr`, `exists <op>` | Logical negation; presence check on `{{var}}`, `{{feed.name.col}}`, bare `var`, or `feed.name.col` |
| 4 | `(expr)` | Explicit grouping |
| 5 | `==`, `!=`, `contains`, `starts-with`, `ends-with` | Exact string equality/inequality and substring/prefix/suffix comparisons |
| 6 | `<operand>` | Truthiness: `""`, `"0"`, and case-insensitive `"false"` are falsy; all other values are truthy |

- Missing variables or feeder columns inside `if:` resolve safely as absent/empty instead of failing the step.
- When `if:` evaluates to `false`, the step is recorded as `Skipped` (excluded from failures and visit totals, while still advancing `PlanStepsCompleted`).

---

## Bounded Retries (`retry:`)

Recover gracefully from transient `429`/`5xx` or network errors on flaky steps without hiding persistent failures:

```yaml
  - name: fetch-with-retry
    path: /api/catalog
    method: GET
    retry:
      attempts: 3                # required: 1..20 total attempts (including initial try)
      backoff: 50ms              # optional initial delay (default 100ms, max 5m)
      max-backoff: 250ms         # optional exponential ceiling (default max(backoff*16, 5s))
      on-status: "429,500-599"   # optional StatusSpec; when omitted, retries on any failed attempt
    want-status: 200
```

- Backoff doubles each retry (`backoff * 2^i`, capped at `max-backoff`) with bounded jitter (`min(delay/5, 50ms)`).
- When `on-status` is set, retries fire on transport errors OR matching HTTP status codes; when omitted, retries fire on any failed attempt.
- `VarStore` rolls back to its pre-step snapshot before each retry so partial extractions never bleed across attempts.

---

## Async Polling (`poll-until:`)

Submit an asynchronous job (`202 Accepted`) and poll until it transitions to a terminal state:

```yaml
  - name: wait-job-ready
    path: "/api/jobs/{{job_id}}"
    method: GET
    poll-until:
      timeout: 5s           # required (> 0, <= 5m)
      interval: 50ms        # optional (10ms..5m, default 500ms)
      want-status: 200      # optional StatusSpec (defaults to 2xx for HTTP)
      want-json:            # optional ExpectJSON predicates
        - path: status
          is: ready
      # want-body: [...]    # optional ExpectBody predicates
    want-status: 200
    want-json:
      - path: status
        is: ready
    extract:
      - name: result_url
        json: result_url
        optional: true
```

- Repeats the request silently until every `poll-until` predicate passes or `timeout` elapses (failing with `ErrorKind: "poll-timeout"` and check `poll-until`).
- Once matched, executes the step's top-level assertions (`want-status`, `want-headers`, `want-json`, `want-body`, etc.) and `extract:` rules against the winning response.

---

## Multipart Uploads (`multipart:`)

Send `multipart/form-data` uploads with text fields, confined local files, or **zero-fixture synthetic byte streams**:

```yaml
  - name: upload-report
    path: /api/upload
    method: POST
    multipart:
      - name: user
        value: "{{feed.users.username}}"
      - name: payload
        filename: "report-{{feed.users.user_id}}.bin"
        content-type: application/octet-stream
        bytes: 1024                       # synthetic repeating payload — no fixture file needed!
      # Or attach a local file confined to the plan directory:
      # - name: avatar
      #   file: ./fixtures/sample.png
      #   content-type: image/png
    want-status: 200
```

- Mutually exclusive with `body:` and `with-body:`. Lemmings generates the boundary `Content-Type` header automatically (ignoring any manual `Content-Type` in `with-headers`).
- Each field must specify **exactly one** of `value`, `file`, or `bytes`.
- **Bounds & safety:** Max **`64`** fields per step, max **`8 MiB`** per `file:` or `bytes:` part, max **`32 MiB`** aggregate body per step, and relative `file:` paths are confined inside the plan directory via `os.OpenInRoot`.

---

## Importing Existing Specs & Traffic (`lemmings import`)

Convert existing **cURL** commands, browser **HAR 1.2** recordings, or **OpenAPI 3.0/3.1** (JSON or YAML) specifications into strictly validated, credential-free Lemmings YAML plans in one command:

```bash
# Import one or more cURL commands (supports \ line continuations, --json, -F multipart)
lemmings import -from curl -in ./requests.sh -out ./plans/imported-curl.yaml

# Import a browser DevTools HAR 1.2 recording (skips CSS/JS/images/fonts by default)
lemmings import -from har -in ./session.har -out ./plans/imported-har.yaml

# Import an OpenAPI 3.0/3.1 spec (safe read-only GET/HEAD by default; synthesizes {{gen}} payloads)
lemmings import -from openapi -in ./openapi.yaml -out ./plans/imported-api.yaml

# Include mutating operations (POST/PUT/PATCH/DELETE) or pipe from stdin
lemmings import -from openapi -include-mutations -base-url https://staging.example.test < ./openapi.yaml > ./plans/api-full.yaml
```

### Format Capabilities

| Source Format | Key Features | Safe Defaults |
| --- | --- | --- |
| **`curl`** | Full POSIX tokenizer (`'...'`, `"..."`, `$'...'`, `\` continuations, multi-command scripts, strips trailing `\| jq` pipes). Maps `-X`, `-H`, `-d`/`--data*`, `--json`, `-F`/`--form` (to `multipart:`), `-G`, `-L`, `-I`, `--url`. | Strips `-k`/`--insecure` with a strict-TLS warning; skips off-origin commands with a warning. |
| **`har`** | Parses HAR 1.2 JSON (`log.entries`), infers origin from first eligible entry or `-base-url`, maps `postData` to `body`/`with-body`/`multipart`, preserves 2xx/3xx `want-status`, drops browser noise headers (`Host`, `User-Agent`, `Referer`, `Sec-*`, `:pseudo`). | Skips static assets (`.css`, `.js`, images, fonts) unless `-include-assets` is passed; keeps same-origin requests only. |
| **`openapi`** | Parses OpenAPI 3.0 and 3.1 (JSON or YAML), resolves internal `$ref` (depth cap `16`, cycle-safe) and DAG/alias JSON body budgets (`512` nodes / `64 KiB`), maps path/query params and JSON schemas directly to Lemmings `{{uuid}}`, `{{email}}`, `{{now_rfc3339}}`, `{{now_iso_date}}`, `{{ipv4}}`, `{{ipv6}}`, `{{slug}}`, `{{word}}`, `{{pick ...}}`, `{{rand_int ...}}`, `{{rand_float ...}}`, `{{rand_bool}}` generators. | Emits read-only `GET`/`HEAD` operations only unless `-include-mutations` is passed. |

### Automatic Credential Scrubbing (`SEC-10`) & Round-Trip Validation

Every importer enforces Lemmings' strict zero-secret guarantee before writing a single byte:

1. **Sensitive headers stripped:** `Authorization`, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, `X-Api-Key`, `Api-Key`, `X-Auth-Token`, `X-Access-Token`, `X-Secret-Key`, `X-Session-Token`, `X-Amz-Security-Token`, `X-Csrf-Token`, `X-Xsrf-Token`, `Private-Token`, plus any custom header carrying a `Bearer ` or `Basic ` value.
2. **CLI & URL credentials stripped:** `curl -u`/`--user`, `-b`/`--cookie`, `--oauth2-bearer`, `--proxy-user`, embedded URL userinfo (RFC 3986 `userinfo@host` authority components), and 27+ secret query parameters (`token`, `access_token`, `api_key`, `key`, `secret`, `password`, `sig`, `x_amz_signature`, etc.).
3. **Actionable comment banner:** Every generated YAML file starts with comments listing the detected base URL and every stripped header name, reminding you to inject runtime credentials safely via `-auth-bearer-file` or `-header-file` (`chmod 600`).
4. **Guaranteed valid output:** Before returning, the importer round-trip validates the exact generated YAML through `plan.ParsePlanYAML` (with `MaxInputBytes = 16 MiB` and `DefaultMaxSteps = 100`, configurable up to `10,000`).
