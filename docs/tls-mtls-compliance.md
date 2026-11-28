# TLS & mTLS Compliance Guide

Lemmings enforces modern, fail-closed transport security across **every** outbound network protocol — HTTP/HTTPS, WebSockets (`wss://`), gRPC (`grpcs://`), MCP (Streamable HTTP & Legacy HTTP+SSE), JSON-RPC 2.0, Server-Sent Events, and SMTP report delivery.

Unlike load testers that offer `--insecure` or `-k` flags that quietly normalize broken certificate chains in staging and CI, Lemmings **never disables certificate verification** and restricts TLS 1.2 to forward-secret AEAD cipher suites by default.

---

## Strict TLS 1.2 & TLS 1.3 Policy

Every outbound TLS connection is constructed through `discovery.BuildTLSConfig` (or `discovery.MinTLSConfig()`):

- **Default minimum version (`-tls-min-version 1.2`):** Permits **TLS 1.2** and **TLS 1.3**.
- **Strict TLS 1.3 mode (`-tls-min-version 1.3`):** Rejects any server that cannot negotiate TLS 1.3.
- **Fail-closed version parsing:** Legacy versions (`1.0`, `1.1`, or unknown strings) fail at startup with exit code `1`.

### Allowed TLS 1.2 Cipher Suites (AEAD + PFS Only)

When TLS 1.2 is permitted, Lemmings restricts the cipher suite list exclusively to these 6 forward-secret AEAD suites:

| Cipher Suite | Key Exchange | AEAD Cipher | Hash |
| --- | --- | --- | --- |
| `TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256` | ECDHE (PFS) | AES-128-GCM | SHA-256 |
| `TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256` | ECDHE (PFS) | AES-128-GCM | SHA-256 |
| `TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384` | ECDHE (PFS) | AES-256-GCM | SHA-384 |
| `TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384` | ECDHE (PFS) | AES-256-GCM | SHA-384 |
| `TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256` | ECDHE (PFS) | ChaCha20-Poly1305 | SHA-256 |
| `TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256` | ECDHE (PFS) | ChaCha20-Poly1305 | SHA-256 |

Weak and legacy suites (CBC mode, RC4, 3DES, static RSA key exchange, and SHA-1 MACs) are never offered. When `-tls-min-version 1.3` is set, Go's built-in TLS 1.3 AEAD/PFS suites (`TLS_AES_128_GCM_SHA256`, `TLS_AES_256_GCM_SHA384`, `TLS_CHACHA20_POLY1305_SHA256`) are negotiated exclusively.

---

## Zero `-tls-insecure` Guarantee

Lemmings intentionally provides **no** `-tls-insecure`, `--insecure`, or `-k` CLI flag:

1. **Always verified:** `tls.Config.InsecureSkipVerify` is never set to `true` anywhere in the codebase. Even when internal callers inject a pre-built `*tls.Config`, `swarm.Config.Validate()`, `swarm.NewHTTPTransport()`, `discovery.BuildURLPool()`, and `protocol.tlsConfigForAuth()` defensively clone the config, force `InsecureSkipVerify = false`, and clamp `MinVersion >= tls.VersionTLS12` (with modern TLS 1.2 cipher suites enforced whenever `MinVersion == tls.VersionTLS12`).
2. **Private PKI & staging environments:** Testing a service signed by an internal corporate CA, a Kubernetes `cert-manager` issuer, or `mkcert` should **never** turn off certificate validation. Supply the root or intermediate CA certificate via `-tls-ca-file` instead so hostname checks, expiration checks, and chain validation stay active.
3. **cURL importer guard:** When importing commands with `lemmings import curl`, any `-k` or `--insecure` flag is stripped with an explicit warning reminding you to pass `-tls-ca-file` at runtime instead.
4. **gRPC plaintext guard:** Plaintext `grpc://` endpoints fail closed (`ErrGRPCPlaintextDisallowed`) unless you explicitly opt in with `-grpc-plaintext` (typically for loopback development). Production gRPC targets should always use `grpcs://`.

---

## Mutual TLS (mTLS) & Custom CA Configuration

### TLS CLI Flags

| Flag | Default | Bounds / Requirements | Description |
| --- | --- | --- | --- |
| `-tls-cert` | `""` | Regular file, max `1 MiB`, valid PEM; requires `-tls-key` | Client certificate (or leaf + intermediate chain) for mutual TLS. |
| `-tls-key` | `""` | Regular file, mode **`0600` or stricter** on Unix, max `256 KiB`, valid PEM; requires `-tls-cert` | Client private key for mutual TLS. Loaded via `secrets.ReadPrivateKeyFile` (TOCTOU-safe open + `f.Stat()`). |
| `-tls-ca-file` | `""` | Regular file, max `1 MiB`, at least one valid PEM cert | Custom root/intermediate CA bundle appended to a cloned copy of the system root cert pool. |
| `-tls-min-version` | `1.2` | `1.2` or `1.3` | Minimum TLS protocol version enforced on every outbound handshake. |
| `-tls-server-name` | `""` | Must not contain CR, LF, or NUL | Overrides TLS SNI and server certificate hostname verification (useful when targeting an ingress IP or backend pool). |

### Fail-Closed File & Secret Protections

- **Strict pairing:** Specifying `-tls-cert` without `-tls-key` (or vice versa) fails immediately at startup with exit code `1`.
- **Mode `0600` private keys:** On Unix systems, `-tls-key` is rejected if group or world permission bits (`0077`) are set. Run `chmod 600` before launching Lemmings.
- **No key leaks in errors or reports:** Malformed key parse failures are normalized and scrubbed (`secrets.ScrubText`) so raw PEM or key material never prints to `stderr`. All TLS file paths (`TLSCertFile`, `TLSKeyFile`, `TLSCAFile`) and `TLSConfig` are tagged `json:"-"` and never serialize into JSON, HTML, or Markdown reports, traces, Admin Portal APIs, or Prometheus metrics.
- **System trust preserved:** `-tls-ca-file` clones `x509.SystemCertPool()` and appends your custom CA certificates rather than discarding public roots (falling back to a fresh pool only if the host has no system trust store).

---

## Practical Recipes

### 1. Enforce Strict TLS 1.3 Against an HTTPS Endpoint

```bash
lemmings \
  -hit https://api.example.test/healthz \
  -tls-min-version 1.3 \
  -vus 20 -duration 30s \
  -capture=false -save-to ./reports
```

### 2. Mutual TLS (mTLS) + Custom Private CA

```bash
# Lock down client private key permissions first (required on Unix)
chmod 600 ~/.config/lemmings/client.key

lemmings \
  -hit https://mtls.internal.example.test/api/v1/orders \
  -tls-cert ~/.config/lemmings/client.crt \
  -tls-key ~/.config/lemmings/client.key \
  -tls-ca-file ~/.config/lemmings/internal-ca.pem \
  -tls-min-version 1.3 \
  -vus 16 -duration 60s \
  -capture=false -save-to ./reports
```

### 3. mTLS + Bearer Auth Over gRPC (`grpcs://`)

```bash
chmod 600 ~/.config/lemmings/client.key ~/.config/lemmings/grpc.token

lemmings \
  -hit grpcs://grpc.internal.example.test:443 \
  -protocol grpc \
  -plan examples/plans/grpc-arcade.yaml \
  -tls-cert ~/.config/lemmings/client.crt \
  -tls-key ~/.config/lemmings/client.key \
  -tls-ca-file ~/.config/lemmings/internal-ca.pem \
  -auth-bearer-file ~/.config/lemmings/grpc.token \
  -lb-header x-served-by \
  -vus 12 -duration 30s \
  -capture=false -save-to ./reports
```

### 4. Override SNI When Testing a Specific Ingress IP

```bash
lemmings \
  -hit https://198.51.100.42/ \
  -tls-server-name app.example.test \
  -tls-ca-file ~/.config/lemmings/staging-ca.pem \
  -vus 10 -duration 20s \
  -capture=false -save-to ./reports
```

---

## TLS Telemetry in Reports, Admin Portal & Prometheus

Every completed TLS handshake captures scalar, secret-free telemetry (`discovery.TLSInfo`) across HTTP (`httptrace.ClientTrace.TLSHandshakeDone` + `resp.TLS` on reused connections), WebSockets (`wss://`), MCP, JSON-RPC, SSE, and gRPC (`peer.Peer.AuthInfo`).

### Reports (`schema_version: "2.1"` JSON, HTML & Markdown)

When TLS handshakes, TLS errors, or explicit TLS flags are present, reports include a `tls` section (`TLSReport`):

| JSON Field | Type | Description |
| --- | --- | --- |
| `min_version_configured` | `string` | Configured floor (`"TLS 1.2"` or `"TLS 1.3"`). |
| `mutual_tls` | `bool` | `true` when client certificate authentication (`-tls-cert`/`-tls-key`) was active. |
| `handshakes` | `int64` | Total visits reporting completed TLS telemetry. |
| `handshake_errors` | `int64` | Total visits failing with `ErrorKind == "tls"` (untrusted CA, hostname mismatch, expired cert, or rejected cipher/version). |
| `versions` | `CountRow[]` | Negotiated TLS protocol version breakdown (e.g. `TLS 1.3`, `TLS 1.2`). |
| `ciphers` | `CountRow[]` | Negotiated cipher suite breakdown. |
| `alpns` | `CountRow[]` | Negotiated ALPN protocol breakdown (e.g. `h2`, `http/1.1`). |
| `cert_subject` | `string` | Leaf server certificate subject (`CommonName` or DN, clipped to 256 bytes). |
| `cert_issuer` | `string` | Leaf server certificate issuer (`CommonName` or DN, clipped to 256 bytes). |
| `cert_not_after` | `RFC3339` | UTC expiration timestamp of the leaf server certificate. |
| `cert_days_left` | `int` | Whole days remaining until `cert_not_after` (negative if already expired). |
| `expiry_warning` | `bool` | Automatically `true` whenever `!cert_not_after.IsZero()` and `cert_days_left < 30`. |

Both the self-contained Synthwave '84 HTML report and GitHub-ready Markdown report render a **TLS Compliance & Certificate Telemetry** section displaying the mTLS badge, negotiated version/cipher/ALPN distributions, and a prominent `< 30d` certificate expiry warning banner when `expiry_warning` is `true`.

### Live Admin Portal

The authenticated localhost Admin Portal (`http://localhost:4000/#token=...`) includes a live **TLS Compliance** panel updating over SSE so you can verify TLS 1.3 negotiation, mTLS status, cipher suite uniformity across load-balanced nodes, and upcoming certificate renewals during the run.

### Prometheus Exporter (`-observe`)

When `-observe` is enabled, Lemmings exports TLS handshake telemetry on `127.0.0.1:9090/metrics`:

- **`lemmings_tls_handshakes_total{version,cipher}`** (`CounterVec`): counts completed TLS handshakes broken down by negotiated TLS version and cipher suite with strict cardinality bounds so untrusted label values can never exhaust memory.

```promql
# Verify 100% TLS 1.3 adoption across the run
sum(lemmings_tls_handshakes_total{version="TLS 1.3"})
  / sum(lemmings_tls_handshakes_total)
```

---

## Troubleshooting TLS Errors

| Error / Signal | Cause | Fix |
| --- | --- | --- |
| `secret file permissions too open (require 0600 or stricter)` | `-tls-key` is readable by group or other users | Run `chmod 600 <key-file>`. |
| `TLS client certificate and private key must both be specified` | Only one of `-tls-cert` or `-tls-key` was provided | Pass both `-tls-cert` and `-tls-key`. |
| `unsupported TLS min version` | `-tls-min-version` set to `1.0`, `1.1`, or typo | Use `1.2` (default) or `1.3`. |
| `ErrorKind: "tls"` / `x509: certificate signed by unknown authority` | Target uses a self-signed or private internal CA | Pass `-tls-ca-file /path/to/ca.pem` (never bypass verification). |
| `ErrorKind: "tls"` / `certificate is valid for ..., not ...` | Target hit by IP or alternate hostname | Pass `-tls-server-name <expected-dns-name>`. |
| `ErrorKind: "tls"` / handshake alert with `-tls-min-version 1.3` | Server or load balancer only supports TLS 1.2 | Upgrade server TLS config or test with `-tls-min-version 1.2` to inspect negotiated ciphers in `data.tls`. |
