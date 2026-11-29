// Package discovery builds the read-only, origin-scoped URL surface indexed at
// boot and provides strict URL origin scoping, safe URL redaction, and hashing.
package discovery

import (
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// ParseOrigin extracts scheme://host from hit, rejecting missing schemes,
// non-http(s) schemes, empty hosts, and embedded userinfo.
func ParseOrigin(hit string) (string, error) {
	u, err := url.Parse(hit)
	if err != nil {
		return "", err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("URL must include http(s) scheme and host without userinfo")
	}
	return u.Scheme + "://" + u.Host, nil
}

// ParseEndpointOrigin extracts a canonical scheme://host origin from raw for
// http, https, ws, wss, grpc, grpcs, and stdio endpoints. HTTP(S), WS(S), and
// gRPC(S) URLs require a non-empty hostname and no userinfo. Stdio endpoints
// must begin with stdio://, reject userinfo, and return "stdio://" + host or
// "stdio://local" when host is empty. Errors never embed raw URL strings that
// could contain credentials.
func ParseEndpointOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return "", fmt.Errorf("invalid endpoint URL: %w", ue.Err)
		}
		return "", fmt.Errorf("invalid endpoint URL: %w", err)
	}
	if u.User != nil {
		return "", errors.New("endpoint URL must not contain embedded userinfo")
	}
	switch u.Scheme {
	case "http", "https", "ws", "wss", "grpc", "grpcs":
		if u.Host == "" || u.Hostname() == "" {
			return "", fmt.Errorf("endpoint URL with %s scheme must include a host", u.Scheme)
		}
		return u.Scheme + "://" + u.Host, nil
	case "stdio":
		if u.Opaque != "" || !strings.HasPrefix(strings.ToLower(raw), "stdio://") {
			return "", errors.New("stdio endpoint URL must use stdio:// form")
		}
		if u.Host == "" {
			return "stdio://local", nil
		}
		return "stdio://" + u.Host, nil
	default:
		return "", errors.New("endpoint URL must use http, https, ws, wss, grpc, grpcs, or stdio scheme")
	}
}

func endpointSchemeFamily(origin string) string {
	switch {
	case strings.HasPrefix(origin, "http://"), strings.HasPrefix(origin, "https://"):
		return "http"
	case strings.HasPrefix(origin, "ws://"), strings.HasPrefix(origin, "wss://"):
		return "ws"
	case strings.HasPrefix(origin, "grpc://"), strings.HasPrefix(origin, "grpcs://"):
		return "grpc"
	case strings.HasPrefix(origin, "stdio://"):
		return "stdio"
	default:
		return ""
	}
}

// ParseTargets splits comma-separated target URLs, trims whitespace, rejects
// empty entries, validates each entry with ParseEndpointOrigin, enforces a
// homogeneous scheme family across the pool (http/https together, ws/wss
// together, grpc/grpcs together, and at most one stdio target), and
// deduplicates entries while preserving first-seen order.
func ParseTargets(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	targets := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	var family string

	for i, part := range parts {
		entry := strings.TrimSpace(part)
		if entry == "" {
			return nil, fmt.Errorf("target %d: empty target entry", i+1)
		}
		origin, err := ParseEndpointOrigin(entry)
		if err != nil {
			return nil, fmt.Errorf("target %d: %w", i+1, err)
		}
		f := endpointSchemeFamily(origin)
		if family == "" {
			family = f
		} else if f != family {
			return nil, fmt.Errorf("target %d: mixed target scheme families (%s and %s cannot be combined)", i+1, family, f)
		}
		if !seen[entry] {
			seen[entry] = true
			targets = append(targets, entry)
		}
	}
	if family == "stdio" && len(parts) > 1 {
		return nil, errors.New("stdio scheme supports only a single target")
	}
	return targets, nil
}

func isWebOriginScheme(scheme string) bool {
	return scheme == "http" || scheme == "https" || scheme == "ws" || scheme == "wss"
}

// SameOrigin compares parsed origins by scheme, case-folded hostname, and
// effective port (80 for http/ws, 443 for https/wss), rejecting userinfo and
// unsupported schemes.
func SameOrigin(a, b string) bool {
	x, err := url.Parse(a)
	if err != nil {
		return false
	}
	y, err := url.Parse(b)
	if err != nil {
		return false
	}
	if x.User != nil || y.User != nil || !isWebOriginScheme(x.Scheme) || x.Scheme != y.Scheme || x.Hostname() == "" {
		return false
	}
	port := func(u *url.URL) string {
		if u.Port() != "" {
			return u.Port()
		}
		if u.Scheme == "https" || u.Scheme == "wss" {
			return "443"
		}
		return "80"
	}
	return strings.EqualFold(x.Hostname(), y.Hostname()) && port(x) == port(y)
}

// ResolveURL resolves href against origin (an http, https, ws, or wss origin or
// page URL). Returns "" if the result is off-origin, unparseable, or a
// non-navigable link (fragment, mailto:, javascript:, tel:, data:).
func ResolveURL(origin, href string) string {
	href = strings.TrimSpace(href)
	lower := strings.ToLower(href)
	if href == "" ||
		strings.HasPrefix(href, "#") ||
		strings.HasPrefix(lower, "mailto:") ||
		strings.HasPrefix(lower, "javascript:") ||
		strings.HasPrefix(lower, "tel:") ||
		strings.HasPrefix(lower, "data:") {
		return ""
	}

	base, err := url.Parse(origin)
	if err != nil || !isWebOriginScheme(base.Scheme) || base.User != nil || base.Hostname() == "" {
		return ""
	}
	ref, err := url.Parse(href)
	if err != nil {
		return ""
	}

	resolved := base.ResolveReference(ref)
	resolved.Fragment = ""

	out := resolved.String()
	if !SameOrigin(out, base.String()) {
		return ""
	}
	return out
}

// SafeURL removes userinfo, query parameters, and fragments before a URL is
// written to reports, traces, logs, or the dashboard.
func SafeURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "[invalid URL]"
	}
	u.User = nil
	u.Fragment = ""
	u.RawFragment = ""
	u.RawQuery = ""
	u.ForceQuery = false
	return Clip(u.String(), 2048)
}

// PathOf returns the URL path component (without query/fragment), defaulting to "/".
func PathOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Path == "" {
		return "/"
	}
	return u.Path
}

// DomainFromURL extracts a filesystem-safe host[-port] identifier from hit,
// supporting http(s)://, ws(s)://, grpc(s)://, stdio://, and comma-separated
// multi-target pools (sanitizing the first target host and appending "-pool"
// when more than one target is specified). Path separators, traversal
// sequences, and unexpected characters are stripped.
func DomainFromURL(hit string) string {
	first := strings.TrimSpace(hit)
	isPool := false

	if strings.Contains(first, ",") {
		if targets, err := ParseTargets(first); err == nil && len(targets) > 0 {
			first = targets[0]
			isPool = len(targets) > 1
		} else {
			parts := strings.Split(first, ",")
			var urlParts []string
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if strings.Contains(p, "://") {
					urlParts = append(urlParts, p)
				}
			}
			if len(urlParts) > 1 {
				first = urlParts[0]
				isPool = true
			}
		}
	}

	host := ""
	if u, err := url.Parse(first); err == nil && u.Host != "" {
		host = u.Host
	} else if err == nil && u != nil && u.Scheme == "stdio" && strings.HasPrefix(strings.ToLower(first), "stdio://") {
		host = "local"
	} else {
		host = first
		lower := strings.ToLower(host)
		for _, prefix := range []string{"https://", "http://", "wss://", "ws://", "grpcs://", "grpc://", "stdio://"} {
			if strings.HasPrefix(lower, prefix) {
				host = host[len(prefix):]
				break
			}
		}
		host = strings.Split(host, "/")[0]
		if at := strings.LastIndex(host, "@"); at >= 0 {
			host = host[at+1:]
		}
	}
	host = strings.NewReplacer(":", "-", "[", "", "]", "").Replace(host)
	var b strings.Builder
	for _, r := range host {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" || strings.Contains(out, "..") {
		return "unknown"
	}
	if isPool {
		return out + "-pool"
	}
	return out
}

// SHA512Hex returns the lowercase 128-char hex SHA-512 digest of b.
func SHA512Hex(b []byte) string {
	h := sha512.New()
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// Clip truncates s to at most n bytes without splitting a UTF-8 rune.
func Clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
