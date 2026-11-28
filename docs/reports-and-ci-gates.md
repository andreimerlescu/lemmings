# Reports, Delivery & CI Gates

Every Lemmings run produces a complete multi-format report bundle containing aggregate latency distributions, per-path breakdowns, timeline charts, waiting-room statistics, notable lemmings, **v2.1 Capacity Benchmark curves, Protocol Operations tables, Load-Balancer Distribution analytics**, and all redacted **Error Forensics artifacts** (including screenshots and admin triage verdicts).

![Lemmings HTML Report](images/report.jpg)

---

## Output Formats

For every target directory or S3 prefix, Lemmings writes:

| File | Description |
| --- | --- |
| `<name>.html` | Self-contained Synthwave '84 dark/light interactive report with inline SVG traffic/latency charts, **inline SVG Capacity Curve** (`CapacitySVG` with Confirmed Max, Peak Knee, and dashed SLO line when capacity mode ran), **Protocol Operations** table (with MCP server/discovered/skipped tools, WS frames, SSE events & TTFE), **Load-Balancer Distribution** table (Jain's Fairness Index, Max Skew %, balance verdict, per-backend share/reuse/p95), `PlanReport` (plan cohort pass rate, rogue cohort breakdown, and per-persona ordered `PlanStepReport` tables), separated Page vs. Asset class tables, Waiting Room / Concert pass & ban metrics, Browser Scout totals, notable lemmings, `DATA DROPPED` integrity warnings, and inline base64 screenshots on local reports (`12 MiB` cap; omitted on remote S3/email reports by default unless `-include-remote-screenshots` is passed, where email uses a `2 MiB` cap). |
| `<name>.md` | GitHub-friendly Markdown report with ASCII sparklines, `mdCell`-escaped tables (**Capacity Benchmark**, **Protocol Operations** + **Skipped Tools**, **Load-Balancer Distribution**, **Plan Execution**, **Per-Path Breakdown**), adaptive `mdFence`-escaped error body excerpts, extracted error details, JS console summaries, and relative image links (`./<name>.artifacts/<id>.jpg`) on local reports (and remote S3/email reports when `-include-remote-screenshots` is passed). |
| `<name>.json` | Machine-readable report (`schema_version: "2.1"`) for CI pipelines, archival, and `lemmings compare`. Contains exact counters (`lemmings_started`, `lemmings_completed`, `lemmings_not_started`), high-precision percentiles (`exactGlobalSamples = 8192`, `exactPathSamples = 1024`, then `<= 0.5%` 4096-bin `uint64` histogram), additive `capacity`, `protocol`, and `load_balancer` sections, `plan`, `assets`, `waiting_room`, `concert`, `scouts`, gates, and forensics metadata with **zero base64 blobs**, **zero auth credentials (`AuthBearer`/`ExtraHeaders`/`MCPCmd`/`MCPArgs`)**, and **zero plan `with-*`/`body` inputs or raw cookie values**. |
| `<name>.artifacts/<id>.jpg` | Standalone compressed screenshot images written beside Local reports (and uploaded to S3 only when `-include-remote-screenshots` is passed). |

### v2.1 Report Sections (`schema_version: "2.1"`)

The `2.1` JSON schema is strictly additive over `2.0` (`omitempty` sections appear only when active):

- **`capacity` (`*capacity.Summary`):** `options`, `best`, `peak`, `levels[]` (per-level concurrency, visits, errors, failure_rate, plan_pass_rate, p50/p95/p99, rps, passed, phase, reason, duration_ns, backend_skew), `at_max`, `fell_back`, `unconfirmed`, `interrupted`, `recommended_max`, and `verdict`.
- **`protocol` (`*ProtocolReport`):** `name`, `transport`, `server_name`, `server_version`, `protocol_version`, `discovered_tools[]`, `skipped_tools[]` (`name` + `reason`), `operations[]` (bounded at `256` unique operations + `[other operations]`, with `hits`, `failed`, `fail_rate`, `bytes`, `p50_ns`, `p95_ns`, `p99_ns`), `ws_frames_sent`, `ws_frames_recv`, `sse_events`, `ttfe_p50_ns`, `ttfe_p95_ns`.
- **`load_balancer` (`*LBReport`):** `strategy`, `conn_mode`, `headers[]`, `backends_count`, `jain_fairness`, `max_skew_percent`, `balance_verdict` (`balanced`, `skewed`, `pinned`, `single`), and `backends[]` (bounded at `128` unique backends + `[other backends]`, with `hits`, `share_percent`, `failed`, `fail_rate`, `reused_percent`, `p50_ns`, `p95_ns`, `p99_ns`).

### Report Naming

By default, reports are named `lemmings.YYYY.MM.DD.<domain>` under `<save-to>/lemmings/<domain>/` (for multi-target `-hit` pools, `<domain>` is `<first-host>-pool`).

- **`-unique-report` (`-ur`):** Uses UTC timestamp `lemmings.YYYY.MM.DD.HHMMSSZ.<domain>` so multiple runs on the same day never overwrite each other.
- **`-report-name <slug>` (`-rn`):** Sets an explicit filename slug matching `[a-zA-Z0-9._-]+` (no `..` or path separators), e.g., `-report-name release-2.1.0-rc1`.

### Streaming Per-Visit Trace (`-trace-file`)

Pass `-trace-file /path/to/visits.jsonl` to stream every individual visit (pages, `-assets` fetches, and browser Scout navigations) as newline-delimited JSON while the swarm runs:
- Created with `O_CREATE|O_EXCL` and permissions **`0600`** — Lemmings never overwrites an existing trace file.
- Records `kind` (`"page"`, `"asset"`, `"scout"`), `asset_class`, `queue_polls`, `queue_admitted`, `concert_admit`, `room_ticket`, and `banned` alongside status, latency, and check failure metadata (never writing auth tokens, `VarStore` values, or plan `with-*`/`body` inputs).
- Every URL in the trace is passed through `discovery.SafeURL` (stripping credentials, query strings, and fragments).
- Any dropped trace entries (`trace_dropped > 0`) trigger a prominent `DATA DROPPED` integrity warning in the CLI summary and reports.

---

## Delivery Targets (`-save-to` / `LEMMINGS_SAVE_TO`)

Specify one or more comma-separated destinations via `-save-to` (and/or `LEMMINGS_SAVE_TO`):

### 1. Local Filesystem (`./reports`, `/var/reports`, `file:///tmp/reports`)
Writes `.md`, `.html`, `.json`, and `<name>.artifacts/` inside `<path>/lemmings/<domain>/` using atomic temp-file + `Sync` + `Close` + `Rename` writes confined inside Go's `os.OpenRoot` (`0750` dirs, `0640` files) with strict `validateSafeComponent` checks so partial writes, path traversal, or symlink escapes are impossible.

### 2. Amazon S3 (`s3://bucket/prefix`)
Validates `Domain`, `Filename`, and every artifact filename with `validateSafeComponent` before uploading `.md`, `.html`, and `.json` using the standard AWS SDK v2 credential chain (`AWS_PROFILE`, IAM role, `AWS_REGION` / `AWS_DEFAULT_REGION`). Because screenshots are not scrubbed, `.artifacts/<id>.<ext>` objects and inline base64 images are **omitted by default** on S3; pass `-include-remote-screenshots` to upload them.

```bash
AWS_REGION=us-east-1 lemmings -hit https://staging.example.com/ \
  -save-to ./reports,s3://ops-load-reports/staging
```

### 3. Hardened SMTP Email (`mailto:ops@example.com?cc=dev@example.com&subject=Nightly%20Run`)
Sends a MIME `multipart/mixed` email with the inline HTML report plus the Markdown report attached. Because screenshots are not scrubbed, inline screenshots are **omitted by default** on emailed reports; pass `-include-remote-screenshots` to embed screenshots (capped at `2 MiB` for SMTP deliverability).

> **Security Note (`S4`):** Lemmings never accepts an SMTP password as a CLI flag so credentials never appear in `ps aux` or shell history. Provide SMTP credentials via `-smtp-pass-file` (must be `0600`), `-smtp-pass-stdin`, `LEMMINGS_SMTP_PASS_FILE`, or `LEMMINGS_SMTP_PASS`.

```bash
chmod 600 ~/.config/lemmings/smtp.pass
lemmings -hit https://staging.example.com/ \
  -save-to "mailto:ops@example.com?subject=Release%20Check" \
  -smtp-host smtp.example.com \
  -smtp-port 587 \
  -smtp-user mailer@example.com \
  -smtp-from lemmings@example.com \
  -smtp-pass-file ~/.config/lemmings/smtp.pass \
  -smtp-require-tls
```

- Port `465` uses implicit TLS (`MinVersion: TLS 1.2`); other ports negotiate `STARTTLS` (`MinVersion: TLS 1.2`) and **never** downgrade to plaintext on a failed handshake.
- Remote SMTP hosts require TLS by default; pass `-smtp-require-tls` to enforce TLS even on loopback test relays.

---

## CI Gates

Fail a build automatically (exit code `2`) if reliability, plan cohort pass rate, capacity, or tail latency breaches your SLO:

```bash
lemmings -hit https://staging.example.com/ \
  -terrain 10 -pack 20 -limit 100 -until 60s -ramp 15s \
  -plan ./plans/ \
  -min-plan-pass-rate 0.99 \
  -max-failure-rate 0.01 \
  -p95-budget 750ms \
  -tty=false \
  -unique-report \
  -save-to ./artifacts
```

| Gate Flag | Default | Condition to Pass |
| --- | --- | --- |
| `-max-failure-rate` (`-mfr`) | `-1` *(disabled; `0.01` in capacity mode)* | Observed `failed_visits / (total_visits - cancelled_visits) <= value` (`0..1`). |
| `-p95-budget` (`-p95`) | `0` *(disabled; `2s` in capacity mode)* | Observed global `p95` visit latency `<= duration` (excludes admitted waiting-room wait and `-assets` fetches; includes `queue-timeout` visits that starved in line). |
| `-min-plan-pass-rate` (`-mppr`) | `-1` *(disabled)* | Observed plan cohort pass share `PlanPassed / PlanLemmings >= value` (`0..1`). Requires `-plan` (rogue lemmings are tracked separately in `PlanReport` and do not affect this ratio). |
| `-min-queue-held` (`-mqh`) | `0` *(disabled)* | Observed `waiting_room.held >= value`. Fails vacuously green fast-lane runs when the waiting room never actually filled. |
| `-max-queue-wait` (`-mqw`) | `0` *(disabled)* | Observed `waiting_room.p95_wait <= duration` (includes both admitted and `DiedInLine` waits). |
| Capacity benchmark *(automatic in capacity mode)* | `>= 1` lemming | In `lemmings capacity` / `-capacity` mode, if even `-capacity-start` misses the SLO (and the search was not interrupted), `capacity.recommended_max == 0` fails the `"capacity benchmark"` gate with exit code `2`. |

---

## Regression Comparison (`lemmings compare`)

Compare a baseline JSON report against a candidate release JSON report to catch latency regressions, rescued-rate drops, **capacity drops**, and newly introduced error signatures:

```bash
lemmings compare \
  -max-failure-delta 0.01 \
  -max-p95-delta 100ms \
  -max-rescued-drop 2.0 \
  -max-capacity-drop 2 \
  reports/baseline.json reports/candidate.json
```

### `compare` Flags

| Flag | Default | Description |
| --- | --- | --- |
| `-max-failure-delta` | `-1` *(disabled)* | Exit `2` if `candidate.failure_rate - baseline.failure_rate` exceeds this share (`0..1`). |
| `-max-p95-delta` | `0` *(disabled)* | Exit `2` if `candidate.p95 - baseline.p95` exceeds this duration (e.g. `100ms`). |
| `-max-rescued-drop` | `-1` *(disabled)* | Exit `2` if `baseline.rescued_percent - candidate.rescued_percent` exceeds this many percentage points. |
| `-max-capacity-drop` | `-1` *(disabled)* | Exit `2` if `baseline.capacity.recommended_max - candidate.capacity.recommended_max` exceeds this many concurrent lemmings (`0` forbids any drop; skipped when baseline has no capacity summary). |
| `-json` | `false` | Emit structured JSON diff (`CompareResult`) to stdout instead of a terminal table. |
| `-tty` / `-color` | `true` | Control terminal formatting and colors. |

Output includes:
- Overall deltas for `rescued %`, `failure rate`, `p50`, `p95`, `p99`, `asset_p95_delta_ms`, `queue_held_delta`, and `old_capacity` → `new_capacity` (`capacity_delta`, backward-compatible with v2.0 JSON reports).
- **New error signatures (`+`)** and **Resolved error signatures (`-`)** diffed by forensic `Fingerprint`.
- Top 10 paths sorted by p95 latency regression.

---

## CI Pipeline Recipes

### GitHub Actions (with Sidecar Chromium & Artifact Upload)

```yaml
name: Staging Load & Forensics Check
on:
  workflow_dispatch:
jobs:
  lemmings:
    runs-on: ubuntu-latest
    services:
      chrome:
        image: chromedp/headless-shell:latest
        ports:
          - 9222:9222
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.26.x'
      - name: Install Lemmings
        run: go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest
      - name: Run swarm with live CDP forensics
        run: |
          lemmings \
            -hit https://staging.example.com/ \
            -cdp-url http://127.0.0.1:9222 \
            -plan ./plans/ \
            -terrain 6 -pack 15 -limit 60 -until 45s -ramp 10s \
            -scouts 2 \
            -min-plan-pass-rate 0.99 \
            -max-failure-rate 0.02 \
            -p95-budget 800ms \
            -tty=false \
            -report-name ci-run \
            -save-to ./lemmings-out
      - name: Upload HTML, Markdown, JSON & Screenshots
        if: always()
        uses: actions/upload-artifact@v4
        with:
          name: lemmings-forensics-report
          path: ./lemmings-out
```

### GitLab CI (Capacity Regression Gate)

```yaml
capacity-gate:
  image: golang:1.26
  script:
    - go install github.com/andreimerlescu/lemmings/v2/cmd/lemmings@latest
    - lemmings capacity
        -hit "$STAGING_MCP_URL"
        -protocol mcp
        -capacity-start 1 -capacity-max 64 -capacity-level 20s
        -p95-budget 2s -max-failure-rate 0.01
        -capture=false -tty=false
        -report-name candidate -save-to ./reports
    - |
      if [ -f baseline/candidate.json ]; then
        lemmings compare -max-capacity-drop 2 -max-p95-delta 150ms -max-failure-delta 0.01 \
          baseline/candidate.json reports/lemmings/*/candidate.json
      fi
  artifacts:
    when: always
    paths:
      - reports/
```
