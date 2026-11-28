// Package secrets holds credential values so they cannot be printed,
// logged, or marshaled by accident, and provides scrubbing helpers for
// untrusted error bodies and browser console output.
package secrets

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

// Placeholder is what every formatting, serialization, and logging path prints
// in place of a Secret's raw value.
const Placeholder = "[REDACTED]"

// Secret is a credential value object. Its zero value is empty and reports IsZero.
// Secret is a value type; copies share no mutable state. Every standard
// formatting, JSON, text, and slog path prints Placeholder. Call Reveal at the
// single point where the raw credential is consumed.
type Secret struct {
	v string
}

// New wraps raw in a Secret. Prefer FromFile, FromEnv, or FromReader at entry points.
func New(raw string) Secret { return Secret{v: raw} }

// Reveal returns the raw credential value. Call only at the single sink where it is required.
func (s Secret) Reveal() string { return s.v }

// IsZero reports whether the secret is unset.
func (s Secret) IsZero() bool { return s.v == "" }

// String returns Placeholder.
func (Secret) String() string { return Placeholder }

// GoString returns a redacted Go-syntax representation.
func (Secret) GoString() string { return "secrets.Secret{" + Placeholder + "}" }

// Format catches every fmt verb (%v, %+v, %#v, %s, %q, %x, ...) so raw values never escape.
func (Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, Placeholder) }

// MarshalText encodes Placeholder.
func (Secret) MarshalText() ([]byte, error) { return []byte(Placeholder), nil }

// MarshalJSON encodes Placeholder as a JSON string.
func (Secret) MarshalJSON() ([]byte, error) { return json.Marshal(Placeholder) }

// LogValue ensures log/slog always emits Placeholder.
func (Secret) LogValue() slog.Value { return slog.StringValue(Placeholder) }

var (
	_ fmt.Stringer           = Secret{}
	_ fmt.GoStringer         = Secret{}
	_ fmt.Formatter          = Secret{}
	_ json.Marshaler         = Secret{}
	_ encoding.TextMarshaler = Secret{}
	_ slog.LogValuer         = Secret{}
)

// Header is a single sensitive HTTP/WebSocket request header loaded from a
// credentials file. Both fields are excluded from JSON marshaling, and every
// formatting and logging path redacts Value while preserving Key.
type Header struct {
	Key   string `json:"-"`
	Value Secret `json:"-"`
}

// String returns the header key with a redacted value placeholder.
func (h Header) String() string { return h.Key + ": " + Placeholder }

// GoString returns a redacted Go-syntax representation of Header.
func (h Header) GoString() string {
	return fmt.Sprintf("secrets.Header{Key: %q, Value: %s}", h.Key, Placeholder)
}

// Format catches every fmt verb (%v, %+v, %#v, %s, %q, %x, ...) so raw values never escape.
func (h Header) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('#') {
		_, _ = io.WriteString(f, h.GoString())
		return
	}
	_, _ = io.WriteString(f, h.String())
}

// LogValue ensures log/slog emits a redacted representation of Header.
func (h Header) LogValue() slog.Value { return slog.StringValue(h.String()) }

var (
	_ fmt.Stringer   = Header{}
	_ fmt.GoStringer = Header{}
	_ fmt.Formatter  = Header{}
	_ slog.LogValuer = Header{}
)

// Sentinel errors returned by secret loaders. None ever embed secret values.
var (
	ErrNotSet      = errors.New("secret not set")
	ErrEmpty       = errors.New("secret is empty")
	ErrPlaceholder = errors.New("secret looks like a placeholder")
	ErrTooLarge    = errors.New("secret source too large")
	ErrPermissions = errors.New("secret file permissions too open (require 0600 or stricter; run chmod 600)")
	ErrNotRegular  = errors.New("secret source is not a regular file")
)

const (
	maxSecretBytes     = 64 << 10
	maxPrivateKeyBytes = 256 << 10
)

// ReadPrivateKeyFile reads raw TLS private key bytes from path. It opens once
// and stats the open handle (avoiding stat/open TOCTOU), requires a regular
// file, enforces mode 0600 or stricter on Unix-like systems, bounds the read to
// maxPrivateKeyBytes (256 KiB), and rejects empty or whitespace-only files with
// ErrEmpty. Returned errors name the path and failed check, never file bytes.
func ReadPrivateKeyFile(path string) ([]byte, error) {
	f, err := openSecretFile(path, "TLS private key file")
	if err != nil {
		return nil, err
	}
	defer f.Close() // read-only handle

	b, err := io.ReadAll(io.LimitReader(f, maxPrivateKeyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read TLS private key file %q: %w", path, err)
	}
	if len(b) > maxPrivateKeyBytes {
		return nil, fmt.Errorf("TLS private key file %q: %w", path, ErrTooLarge)
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, fmt.Errorf("TLS private key file %q: %w", path, ErrEmpty)
	}
	return b, nil
}

// FromFile reads a credential from path. It opens first and stats the open handle
// (avoiding stat/open TOCTOU), requires a regular file, enforces mode 0600 or
// stricter on Unix-like systems, bounds the read, trims surrounding whitespace,
// and rejects empty or placeholder values.
func FromFile(path string) (Secret, error) {
	f, err := openSecretFile(path, "secret file")
	if err != nil {
		return Secret{}, err
	}
	defer f.Close() // read-only handle
	return FromReader(f, path)
}

// LoadHeadersFile loads sensitive Key: Value headers from path. It opens once
// and stats the open handle (avoiding stat/open TOCTOU), requires a regular
// file, enforces mode 0600 or stricter on Unix-like systems, bounds the read
// to 64 KiB, ignores blank and '#' comment lines, trims horizontal spaces,
// rejects empty keys/values, rejects the Host header (case-insensitive),
// rejects CR/LF/NUL characters in keys or values, and validates each value
// against placeholder rules. Returned errors never embed raw secret values.
func LoadHeadersFile(path string) ([]Header, error) {
	f, err := openSecretFile(path, "headers file")
	if err != nil {
		return nil, err
	}
	defer f.Close() // read-only handle

	b, err := io.ReadAll(io.LimitReader(f, maxSecretBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read headers file %q: %w", path, err)
	}
	if len(b) > maxSecretBytes {
		return nil, fmt.Errorf("headers file %q: %w", path, ErrTooLarge)
	}
	return parseHeaders(string(b), path)
}

func openSecretFile(path, label string) (*os.File, error) {
	if path == "" {
		return nil, ErrNotSet
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s %q: %w", label, path, err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close() // best-effort cleanup on stat error
		return nil, fmt.Errorf("stat %s %q: %w", label, path, err)
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%s %q: %w", label, path, ErrNotRegular)
	}
	if fi.Mode().Perm()&0o077 != 0 && !permissionsNotEnforced() {
		_ = f.Close()
		return nil, fmt.Errorf("%s %q has mode %04o: %w", label, path, fi.Mode().Perm(), ErrPermissions)
	}
	return f, nil
}

func parseHeaders(raw, path string) ([]Header, error) {
	lines := strings.Split(raw, "\n")
	headers := make([]Header, 0, len(lines))
	for i, line := range lines {
		lineNum := i + 1
		// Strip a single CR from standard CRLF line terminators while leaving
		// embedded or bare CR characters intact so they are rejected below.
		if i < len(lines)-1 && strings.HasSuffix(line, "\r") {
			line = strings.TrimSuffix(line, "\r")
		}
		trimmed := strings.Trim(line, " \t")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		h, err := parseHeaderLine(line, fmt.Sprintf("%s:%d", path, lineNum))
		if err != nil {
			return nil, err
		}
		headers = append(headers, h)
	}
	if len(headers) == 0 {
		return nil, fmt.Errorf("headers file %q: %w", path, ErrEmpty)
	}
	return headers, nil
}

func parseHeaderLine(line, src string) (Header, error) {
	rawKey, rawVal, ok := strings.Cut(line, ":")
	if !ok {
		return Header{}, fmt.Errorf("headers file %s: malformed header line (expected Key: Value)", src)
	}
	if strings.ContainsAny(rawKey, "\r\n\x00") || strings.ContainsAny(rawVal, "\r\n\x00") {
		return Header{}, fmt.Errorf("headers file %s: header contains forbidden CR, LF, or NUL character", src)
	}
	key := strings.Trim(rawKey, " \t")
	val := strings.Trim(rawVal, " \t")
	if key == "" {
		return Header{}, fmt.Errorf("headers file %s: empty header name", src)
	}
	if strings.ContainsAny(key, " \t") {
		return Header{}, fmt.Errorf("headers file %s: header name must not contain whitespace", src)
	}
	if strings.EqualFold(key, "host") {
		return Header{}, fmt.Errorf("headers file %s: Host header is not allowed", src)
	}
	sec, err := validate(val, src)
	if err != nil {
		return Header{}, err
	}
	return Header{Key: key, Value: sec}, nil
}

// FromReader reads a bounded credential from r (for example stdin or an open file).
func FromReader(r io.Reader, source string) (Secret, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxSecretBytes+1))
	if err != nil {
		return Secret{}, fmt.Errorf("read secret from %s: %w", source, err)
	}
	if len(b) > maxSecretBytes {
		return Secret{}, fmt.Errorf("secret from %s: %w", source, ErrTooLarge)
	}
	return validate(strings.TrimSpace(string(b)), source)
}

// FromEnv reads a credential from environment variable name.
func FromEnv(name string) (Secret, error) {
	raw, ok := os.LookupEnv(name)
	if !ok {
		return Secret{}, fmt.Errorf("environment variable %s: %w", name, ErrNotSet)
	}
	return validate(strings.TrimSpace(raw), "$"+name)
}

// ResolveOptional loads an optional credential using explicit precedence:
// 1. filePath (from CLI flag like -smtp-pass-file)
// 2. stdin (when useStdin is true)
// 3. <envName>_FILE environment variable
// 4. <envName> environment variable
//
// If none of the sources is configured, it returns (Secret{}, false, nil).
// If a source is configured but invalid (empty, world-readable, placeholder, unreadable),
// it fails closed and returns an error naming the source, never the value.
func ResolveOptional(filePath, envName string, useStdin bool, stdin io.Reader) (Secret, bool, error) {
	if filePath != "" {
		s, err := FromFile(filePath)
		return s, err == nil, err
	}
	if useStdin {
		if stdin == nil {
			return Secret{}, false, errors.New("stdin reader is nil")
		}
		s, err := FromReader(stdin, "stdin")
		return s, err == nil, err
	}
	if envName != "" {
		if p := os.Getenv(envName + "_FILE"); p != "" {
			s, err := FromFile(p)
			return s, err == nil, err
		}
		if raw, ok := os.LookupEnv(envName); ok && raw != "" {
			s, err := validate(strings.TrimSpace(raw), "$"+envName)
			return s, err == nil, err
		}
	}
	return Secret{}, false, nil
}

// NewEphemeralKey generates a 32-byte cryptographically random key for per-run
// HMAC fingerprinting and session signing.
func NewEphemeralKey() ([]byte, error) {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, fmt.Errorf("generate ephemeral key: %w", err)
	}
	return k, nil
}

// Fingerprint returns a short, non-reversible 12-hex-character HMAC-SHA256 tag
// of raw under key. Useful for tracking whether a cookie or token changed across
// requests without logging the value or an unsalted hash.
func Fingerprint(raw string, key []byte) string {
	if raw == "" {
		return ""
	}
	if len(key) > 0 {
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(raw))
		return hex.EncodeToString(mac.Sum(nil))[:12]
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:12]
}

func validate(raw, src string) (Secret, error) {
	if raw == "" {
		return Secret{}, fmt.Errorf("secret from %s: %w", src, ErrEmpty)
	}
	if looksLikePlaceholder(raw) {
		return Secret{}, fmt.Errorf("secret from %s: %w", src, ErrPlaceholder)
	}
	return Secret{v: raw}, nil
}

func looksLikePlaceholder(s string) bool {
	switch strings.ToLower(s) {
	case "changeme", "change-me", "change_me", "replace-me", "replace_me",
		"placeholder", "password", "your-api-key", "your_api_key",
		"your-password", "your_password", "xxx", "todo", "tbd", "none", "null",
		"<redacted>", "[redacted]":
		return true
	}
	return false
}
