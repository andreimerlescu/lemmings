// Package importer converts cURL commands, HAR 1.2 archives, and OpenAPI
// 3.0/3.1 specifications into validated, credential-free Lemmings YAML plans.
//
// Security contract (S1-S10, SEC-10): Importers never emit raw credentials
// (Authorization, Proxy-Authorization, Cookie, Set-Cookie, API key/token
// headers, curl -u/--user basic auth, or embedded URL userinfo) into generated
// YAML. Sensitive headers are stripped, their canonical names are recorded in
// Result.RedactedHeaders, and the generated YAML header instructs operators to
// supply credentials at runtime via -auth-bearer-file or -header-file (chmod 600).
// Every generated document is round-trip validated with plan.ParsePlanYAML
// before being returned.
package importer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
	"gopkg.in/yaml.v3"
)

// Supported import formats and resource bounds (R3).
const (
	// FormatCurl identifies POSIX/shell cURL command input.
	FormatCurl = "curl"
	// FormatHAR identifies HTTP Archive (HAR 1.2) JSON input.
	FormatHAR = "har"
	// FormatOpenAPI identifies OpenAPI 3.0 or 3.1 JSON/YAML specifications.
	FormatOpenAPI = "openapi"

	// DefaultMaxSteps is the default cap on generated steps when Options.MaxSteps <= 0.
	DefaultMaxSteps = 100
	// MaxInputBytes bounds how many bytes any importer reads from an io.Reader (R3).
	MaxInputBytes = 16 << 20

	maxRefDepth     = 16
	maxAllowedSteps = 10000
	maxStepNameLen  = 96
)

// Options configures plan naming, origin scoping, filtering, and step limits
// across Import, ImportCurl, ImportHAR, and ImportOpenAPI.
//
// Zero-value Options is valid: Name is derived from format and host, BaseURL is
// inferred from the input, mutating OpenAPI operations are excluded, HAR static
// assets are excluded, and MaxSteps defaults to DefaultMaxSteps (100).
type Options struct {
	// Name overrides the top-level YAML plan name.
	Name string
	// BaseURL overrides the inferred target origin (http:// or https:// without
	// embedded userinfo). When BaseURL includes a path prefix, OpenAPI paths are
	// joined beneath it.
	BaseURL string
	// IncludeMutations controls whether ImportOpenAPI includes state-changing
	// operations (POST, PUT, PATCH, DELETE, OPTIONS). Default false emits only
	// safe read-only GET and HEAD operations.
	IncludeMutations bool
	// IncludeAssets controls whether ImportHAR retains static asset requests
	// (CSS, JS, images, fonts). Default false skips them.
	IncludeAssets bool
	// MaxSteps caps the number of emitted steps. Values <= 0 use DefaultMaxSteps.
	MaxSteps int
}

// Result holds the validated Lemmings YAML plan and import diagnostics.
// Callers own the returned Result and its slices; slices are freshly allocated
// and never aliased with package state.
type Result struct {
	// YAML is the complete Lemmings YAML document with leading comment banner,
	// verified against plan.ParsePlanYAML before return.
	YAML string
	// BaseURL is the normalized target origin (scheme://host[:port]) with no
	// embedded userinfo, query, or fragment.
	BaseURL string
	// StepCount is the number of plan steps emitted in YAML.
	StepCount int
	// RedactedHeaders lists the sorted, unique sensitive header/credential names
	// stripped from the input.
	RedactedHeaders []string
	// Warnings lists non-fatal import notices (skipped off-origin entries,
	// filtered assets, skipped mutations, scrubbed secret query parameters,
	// ignored TLS bypass flags, or truncation at MaxSteps).
	Warnings []string
}

// sensitiveHeaders is immutable after package initialization (R1). Keys are
// lowercase canonical header names that must never be written to YAML (SEC-10).
var sensitiveHeaders = map[string]bool{
	"authorization":        true,
	"proxy-authorization":  true,
	"cookie":               true,
	"set-cookie":           true,
	"x-api-key":            true,
	"api-key":              true,
	"apikey":               true,
	"x-auth-token":         true,
	"x-access-token":       true,
	"x-secret-key":         true,
	"x-session-token":      true,
	"x-amz-security-token": true,
	"x-csrf-token":         true,
	"x-xsrf-token":         true,
	"x-api-token":          true,
	"x-private-token":      true,
	"private-token":        true,
	"access-token":         true,
	"auth-token":           true,
	"session-token":        true,
}

// sensitiveQueryKeys is immutable after package initialization (R1). Keys are
// lowercased with hyphens normalized to underscores.
var sensitiveQueryKeys = map[string]bool{
	"token":                true,
	"access_token":         true,
	"auth_token":           true,
	"id_token":             true,
	"refresh_token":        true,
	"session_token":        true,
	"csrf_token":           true,
	"api_key":              true,
	"apikey":               true,
	"x_api_key":            true,
	"key":                  true,
	"secret":               true,
	"client_secret":        true,
	"api_secret":           true,
	"secret_key":           true,
	"password":             true,
	"passwd":               true,
	"pwd":                  true,
	"pass":                 true,
	"auth":                 true,
	"authorization":        true,
	"sig":                  true,
	"signature":            true,
	"x_amz_credential":     true,
	"x_amz_signature":      true,
	"x_amz_security_token": true,
	"awsaccesskeyid":       true,
}

// allowedHTTPMethods mirrors internal/plan's permitted HTTP methods and is
// immutable after package initialization (R1).
var allowedHTTPMethods = map[string]bool{
	http.MethodGet:     true,
	http.MethodPost:    true,
	http.MethodPut:     true,
	http.MethodPatch:   true,
	http.MethodDelete:  true,
	http.MethodHead:    true,
	http.MethodOptions: true,
}

// Import converts input read from r in the specified format ("curl", "har", or
// "openapi") into a validated, credential-free Lemmings YAML plan.
//
// Parameters:
//   - format: Case-insensitive format selector (FormatCurl, FormatHAR, or FormatOpenAPI).
//   - r: Source input stream; read is bounded to MaxInputBytes. The caller retains
//     ownership and responsibility for closing r if applicable.
//   - opts: Plan naming, origin override, filtering, and step-cap options.
//
// Returns a validated Result on success, or an error without echoing raw secrets
// when format is unknown, r is nil/oversized, input is malformed, or no valid
// steps can be produced.
func Import(format string, r io.Reader, opts Options) (*Result, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case FormatCurl:
		return ImportCurl(r, opts)
	case FormatHAR:
		return ImportHAR(r, opts)
	case FormatOpenAPI:
		return ImportOpenAPI(r, opts)
	default:
		return nil, fmt.Errorf("unsupported import format %q (allowed: %s, %s, %s)",
			discovery.Clip(sanitizeLine(format), 32), FormatCurl, FormatHAR, FormatOpenAPI)
	}
}

type importedStep struct {
	Name       string
	Path       string
	Method     string
	Headers    []plan.PlanHeader
	Body       string
	WithBody   []plan.PlanBody
	Multipart  []plan.MultipartField
	WantStatus int
}

type importAccumulator struct {
	format     string
	baseURL    string
	steps      []importedStep
	redacted   map[string]string
	warnings   []string
	authNotice bool
	truncated  int
	maxSteps   int
}

// newImportAccumulator creates a single-owner accumulator bounded by opts.MaxSteps.
func newImportAccumulator(format string, opts Options) *importAccumulator {
	return &importAccumulator{
		format:   format,
		redacted: make(map[string]string),
		maxSteps: effectiveMaxSteps(opts.MaxSteps),
	}
}

// recordRedacted records a stripped credential or header name without retaining
// its value (S5, SEC-10).
func (a *importAccumulator) recordRedacted(name string) {
	clean := sanitizeLine(name)
	if clean == "" {
		return
	}
	canon := http.CanonicalHeaderKey(clean)
	lower := strings.ToLower(canon)
	if _, exists := a.redacted[lower]; !exists {
		a.redacted[lower] = canon
	}
}

// warn appends a sanitized, credential-scrubbed non-fatal warning message to
// the accumulator (S5).
func (a *importAccumulator) warn(format string, args ...any) {
	msg := sanitizeLine(secrets.ScrubText(fmt.Sprintf(format, args...)))
	if msg != "" {
		a.warnings = append(a.warnings, msg)
	}
}

// addStep appends step when below maxSteps, otherwise increments the truncation counter.
func (a *importAccumulator) addStep(step importedStep) {
	if len(a.steps) >= a.maxSteps {
		a.truncated++
		return
	}
	a.steps = append(a.steps, step)
}

// redactedList returns a freshly allocated, deterministically sorted slice of
// stripped header names.
func (a *importAccumulator) redactedList() []string {
	if len(a.redacted) == 0 {
		return nil
	}
	out := make([]string, 0, len(a.redacted))
	for _, v := range a.redacted {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

// effectiveMaxSteps resolves opts.MaxSteps into a bounded positive limit (R3).
func effectiveMaxSteps(n int) int {
	if n <= 0 {
		return DefaultMaxSteps
	}
	if n > maxAllowedSteps {
		return maxAllowedSteps
	}
	return n
}

// readBoundedInput reads at most MaxInputBytes from r, failing closed if r is
// nil or exceeds the byte budget (R3, R4).
func readBoundedInput(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, errors.New("input reader must not be nil")
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxInputBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read input: %w", err)
	}
	if len(data) > MaxInputBytes {
		return nil, fmt.Errorf("input exceeds maximum size of %d bytes", MaxInputBytes)
	}
	return data, nil
}

// validateBaseURL parses and validates an explicit or inferred base URL,
// rejecting non-http(s) schemes, empty hosts, and embedded userinfo (S9).
// It returns the normalized scheme://host origin and any non-root base path
// prefix with trailing slashes removed.
func validateBaseURL(raw string) (origin, basePath string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", errors.New("base URL must not be empty")
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		return "", "", errors.New("base URL must not contain CR, LF, or NUL")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "", errors.New("invalid base URL")
	}
	if u.User != nil {
		return "", "", errors.New("base URL must not contain embedded userinfo")
	}
	parsedOrigin, err := discovery.ParseOrigin(trimmed)
	if err != nil {
		return "", "", fmt.Errorf("invalid base URL: %w", err)
	}
	p := strings.TrimRight(u.EscapedPath(), "/")
	if p == "/" {
		p = ""
	}
	return parsedOrigin, p, nil
}

// isSensitiveHeader reports whether a header name or value carries credentials
// that must never be emitted into generated YAML (S1, S5, SEC-10).
func isSensitiveHeader(name, value string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	if sensitiveHeaders[lower] {
		return true
	}
	// Normalize underscores to hyphens so variants like X_API_KEY are caught too.
	norm := strings.ReplaceAll(lower, "_", "-")
	if sensitiveHeaders[norm] {
		return true
	}
	if strings.Contains(norm, "authorization") ||
		strings.Contains(norm, "api-key") ||
		strings.Contains(norm, "apikey") ||
		strings.Contains(norm, "auth-token") ||
		strings.Contains(norm, "access-token") ||
		strings.Contains(norm, "secret-key") ||
		strings.Contains(norm, "session-token") ||
		strings.Contains(norm, "private-token") {
		return true
	}
	// Catch inline Bearer/Basic credentials even when placed on a custom header.
	vTrim := strings.TrimSpace(value)
	vLower := strings.ToLower(vTrim)
	if strings.HasPrefix(vLower, "bearer ") || strings.HasPrefix(vLower, "basic ") {
		return true
	}
	return false
}

// isAllowedHTTPMethod reports whether method is supported by Lemmings plans.
func isAllowedHTTPMethod(method string) bool {
	return allowedHTTPMethods[strings.ToUpper(strings.TrimSpace(method))]
}

// isSensitiveQueryKey reports whether a URL query parameter key looks like a
// credential or token that must be scrubbed from imported URLs (S4, S5, SEC-10).
func isSensitiveQueryKey(key string) bool {
	norm := strings.ToLower(strings.TrimSpace(key))
	if norm == "" {
		return false
	}
	norm = strings.ReplaceAll(norm, "-", "_")
	if sensitiveQueryKeys[norm] {
		return true
	}
	if strings.HasSuffix(norm, "_token") ||
		strings.HasSuffix(norm, "_secret") ||
		strings.HasSuffix(norm, "_api_key") ||
		strings.HasSuffix(norm, "_apikey") ||
		strings.HasSuffix(norm, "_password") ||
		strings.HasSuffix(norm, "_passwd") {
		return true
	}
	return false
}

// scrubSensitiveQuery removes query parameters whose keys match sensitive
// credential names while preserving parameter order for all other pairs.
// It returns the scrubbed raw query string and the unique list of removed keys.
func scrubSensitiveQuery(rawQuery string) (string, []string) {
	if rawQuery == "" {
		return "", nil
	}
	parts := strings.Split(rawQuery, "&")
	kept := make([]string, 0, len(parts))
	var scrubbed []string
	seenScrubbed := make(map[string]bool)

	for _, part := range parts {
		if part == "" {
			continue
		}
		rawKey, _, _ := strings.Cut(part, "=")
		decodedKey, err := url.QueryUnescape(rawKey)
		if err != nil {
			decodedKey = rawKey
		}
		if isSensitiveQueryKey(decodedKey) {
			cleanKey := sanitizeLine(decodedKey)
			lowerKey := strings.ToLower(cleanKey)
			if cleanKey != "" && !seenScrubbed[lowerKey] {
				seenScrubbed[lowerKey] = true
				scrubbed = append(scrubbed, cleanKey)
			}
			continue
		}
		// Keep non-sensitive query pairs free of control chars and literal {{.
		cleanPart := sanitizeQueryFragment(part)
		if cleanPart != "" {
			kept = append(kept, cleanPart)
		}
	}
	return strings.Join(kept, "&"), scrubbed
}

// sanitizeQueryFragment removes control characters and encodes raw spaces or
// literal template delimiters so imported query values stay valid URLs.
func sanitizeQueryFragment(s string) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x1f || c == 0x7f {
			continue
		}
		switch c {
		case ' ':
			b.WriteString("%20")
		case '{':
			b.WriteString("%7B")
		case '}':
			b.WriteString("%7D")
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// normalizeStepPath builds a single-leading-slash relative path (preventing
// protocol-relative "//host" confusion in plan.ParsePlanYAML) with sensitive
// query parameters scrubbed.
func normalizeStepPath(rawPath, rawQuery string) (string, []string) {
	p := strings.ToValidUTF8(rawPath, "")
	p = stripControlBytes(p)
	// Collapse multiple leading slashes so "//evil.test/x" cannot parse as a
	// protocol-relative URL during ParsePlanYAML origin validation (S9).
	trimmed := strings.TrimLeft(p, "/")
	if trimmed == "" {
		p = "/"
	} else {
		p = "/" + trimmed
	}
	// Escape literal template braces, backslashes, and spaces in recorded URL
	// paths so they remain literal and pass ParsePlanYAML origin validation (S9).
	p = strings.ReplaceAll(p, `\`, "%5C")
	p = strings.ReplaceAll(p, "{{", "%7B%7B")
	p = strings.ReplaceAll(p, "}}", "%7D%7D")
	p = strings.ReplaceAll(p, " ", "%20")

	cleanQuery, scrubbed := scrubSensitiveQuery(rawQuery)
	if cleanQuery != "" {
		return p + "?" + cleanQuery, scrubbed
	}
	return p, scrubbed
}

// joinBasePath joins an optional origin base path prefix (such as "/v1") with
// an operation path (such as "/users/{{uuid}}"), guaranteeing a single leading
// slash and no protocol-relative "//" prefix.
func joinBasePath(basePath, relPath string) string {
	bp := strings.TrimRight(strings.TrimLeft(stripControlBytes(basePath), "/"), "/")
	rp := strings.TrimLeft(stripControlBytes(relPath), "/")
	switch {
	case bp == "" && rp == "":
		return "/"
	case bp == "":
		return "/" + rp
	case rp == "":
		return "/" + bp
	default:
		return "/" + bp + "/" + rp
	}
}

// stripControlBytes removes ASCII C0 control characters (0x00..0x1f) and DEL (0x7f).
func stripControlBytes(s string) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x1f || c == 0x7f {
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// sanitizeText ensures valid UTF-8 and strips NUL bytes while preserving
// intentional newlines in multiline request bodies.
func sanitizeText(s string) string {
	s = strings.ToValidUTF8(s, "")
	if !strings.ContainsRune(s, '\x00') {
		return s
	}
	return strings.ReplaceAll(s, "\x00", "")
}

// sanitizeLine strips CR, LF, NUL, and control characters, collapsing runs of
// horizontal whitespace into single spaces so values are safe in YAML comments,
// step names, and header fields (S9).
func sanitizeLine(s string) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if r == 0 || unicode.IsControl(r) {
			continue
		}
		if r == ' ' {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

// escapeEnvRefs escapes "$" as "$$" whenever followed by "$" or "{" so that
// literal imported values containing "${...}" or "$$" round-trip verbatim through
// plan.ParsePlanYAML's strict ${ENV_VAR} expansion.
func escapeEnvRefs(s string) string {
	if !strings.ContainsRune(s, '$') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i := 0; i < len(s); i++ {
		if s[i] == '$' && i+1 < len(s) && (s[i+1] == '$' || s[i+1] == '{') {
			b.WriteString("$$")
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// escapeTemplateBraces escapes literal "{{" as "\{{" so recorded payloads from
// cURL or HAR are not misinterpreted as Lemmings runtime template expressions.
func escapeTemplateBraces(s string) string {
	if !strings.Contains(s, "{{") {
		return s
	}
	return strings.ReplaceAll(s, "{{", `\{{`)
}

// sanitizeStepName cleans raw into a safe, concise step name with fallback
// "step-<index>".
func sanitizeStepName(raw string, index int) string {
	clean := sanitizeLine(raw)
	if clean == "" {
		return fmt.Sprintf("step-%d", index)
	}
	return discovery.Clip(clean, maxStepNameLen)
}

// deriveStepName builds a readable slug-style step name from method and path
// (for example, "get-v1-users").
func deriveStepName(method, pathStr string, index int) string {
	m := strings.ToLower(strings.TrimSpace(method))
	if m == "" {
		m = "get"
	}
	basePath := pathStr
	if q := strings.IndexByte(basePath, '?'); q >= 0 {
		basePath = basePath[:q]
	}
	var b strings.Builder
	b.WriteString(m)
	needDash := true
	for _, r := range basePath {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			if needDash {
				b.WriteByte('-')
				needDash = false
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			needDash = true
		}
	}
	name := strings.Trim(b.String(), "-")
	if name == m {
		name = m + "-root"
	}
	return sanitizeStepName(name, index)
}

type yamlPlanDoc struct {
	Name string         `yaml:"name"`
	Loop bool           `yaml:"loop"`
	Plan []yamlPlanStep `yaml:"plan"`
}

type yamlPlanStep struct {
	Name       string               `yaml:"name"`
	Path       string               `yaml:"path"`
	Method     string               `yaml:"method,omitempty"`
	Headers    []plan.PlanHeader    `yaml:"with-headers,omitempty"`
	Body       string               `yaml:"body,omitempty"`
	WithBody   []plan.PlanBody      `yaml:"with-body,omitempty"`
	Multipart  []yamlMultipartField `yaml:"multipart,omitempty"`
	WantStatus int                  `yaml:"want-status,omitempty"`
}

type yamlMultipartField struct {
	Name        string  `yaml:"name"`
	Value       *string `yaml:"value,omitempty"`
	File        string  `yaml:"file,omitempty"`
	Filename    string  `yaml:"filename,omitempty"`
	ContentType string  `yaml:"content-type,omitempty"`
}

// renderPlanYAML encodes acc into a commented, strictly formatted Lemmings YAML
// document and round-trip validates it against plan.ParsePlanYAML before
// returning. Any validation failure fails closed with an error.
func renderPlanYAML(acc *importAccumulator, opts Options) (*Result, error) {
	if acc == nil {
		return nil, errors.New("internal importer state is nil")
	}
	if len(acc.steps) == 0 {
		return nil, fmt.Errorf("no valid HTTP steps found in %s input", acc.format)
	}

	origin, _, err := validateBaseURL(acc.baseURL)
	if err != nil {
		return nil, err
	}
	safeOrigin := discovery.SafeURL(origin)

	planName := sanitizeLine(opts.Name)
	if planName == "" {
		planName = fmt.Sprintf("%s-%s", acc.format, discovery.DomainFromURL(safeOrigin))
	}

	if acc.truncated > 0 {
		acc.warn("truncated plan to %d steps (skipped %d additional step(s); increase MaxSteps to include more)",
			acc.maxSteps, acc.truncated)
	}

	seenNames := make(map[string]int, len(acc.steps))
	yamlSteps := make([]yamlPlanStep, 0, len(acc.steps))
	for i, st := range acc.steps {
		stepName := sanitizeStepName(st.Name, i+1)
		seenNames[stepName]++
		if seenNames[stepName] > 1 {
			stepName = sanitizeStepName(fmt.Sprintf("%s-%d", stepName, seenNames[stepName]), i+1)
		}

		method := strings.ToUpper(strings.TrimSpace(st.Method))
		if method == "" {
			method = http.MethodGet
		}
		if !isAllowedHTTPMethod(method) {
			return nil, fmt.Errorf("step %q uses unsupported HTTP method %q", stepName, method)
		}

		stepPath := stripControlBytes(st.Path)
		if stepPath == "" {
			stepPath = "/"
		}

		var headers []plan.PlanHeader
		for _, h := range st.Headers {
			k := sanitizeLine(h.Key)
			v := sanitizeLine(h.Value)
			if k == "" || strings.HasPrefix(k, ":") || strings.EqualFold(k, "Host") {
				continue
			}
			// Defense in depth: never allow a sensitive header to reach YAML (SEC-10).
			if isSensitiveHeader(k, v) {
				acc.recordRedacted(k)
				continue
			}
			headers = append(headers, plan.PlanHeader{Key: k, Value: v})
		}

		ys := yamlPlanStep{
			Name:    stepName,
			Path:    stepPath,
			Method:  method,
			Headers: headers,
		}

		// Enforce mutual exclusion between multipart, with-body, and body as
		// required by plan.ParsePlanYAML.
		switch {
		case len(st.Multipart) > 0:
			mp := make([]yamlMultipartField, 0, len(st.Multipart))
			for _, f := range st.Multipart {
				fname := sanitizeLine(f.Name)
				if fname == "" {
					continue
				}
				entry := yamlMultipartField{
					Name:        fname,
					Filename:    sanitizeLine(f.Filename),
					ContentType: sanitizeLine(f.ContentType),
				}
				if f.File != "" {
					entry.File = sanitizeLine(f.File)
				} else {
					v := sanitizeText(f.Value)
					entry.Value = &v
				}
				mp = append(mp, entry)
			}
			ys.Multipart = mp
		case len(st.WithBody) > 0:
			wb := make([]plan.PlanBody, 0, len(st.WithBody))
			for _, kv := range st.WithBody {
				k := sanitizeLine(kv.Key)
				if k == "" {
					continue
				}
				wb = append(wb, plan.PlanBody{
					Key:   k,
					Value: sanitizeText(kv.Value),
				})
			}
			ys.WithBody = wb
		case st.Body != "":
			ys.Body = sanitizeText(st.Body)
		}

		if st.WantStatus >= 100 && st.WantStatus <= 599 {
			ys.WantStatus = st.WantStatus
		}

		yamlSteps = append(yamlSteps, ys)
	}

	doc := yamlPlanDoc{
		Name: planName,
		Loop: false,
		Plan: yamlSteps,
	}

	var yamlBuf bytes.Buffer
	enc := yaml.NewEncoder(&yamlBuf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("encode YAML plan: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("finalize YAML plan: %w", err)
	}

	redacted := acc.redactedList()
	var banner strings.Builder
	fmt.Fprintf(&banner, "# Generated by Lemmings importer (format: %s)\n", sanitizeLine(acc.format))
	fmt.Fprintf(&banner, "# Detected base URL: %s\n", sanitizeLine(safeOrigin))
	if len(redacted) > 0 {
		fmt.Fprintf(&banner, "# Redacted credentials (%s) were stripped and never written to this file.\n",
			sanitizeLine(strings.Join(redacted, ", ")))
		banner.WriteString("# Supply runtime auth securely with -auth-bearer-file or -header-file (chmod 600).\n")
	} else if acc.authNotice {
		banner.WriteString("# Authentication required by specification: supply runtime auth with -auth-bearer-file or -header-file (chmod 600).\n")
	}
	banner.WriteString("\n")
	banner.Write(yamlBuf.Bytes())

	fullYAML := banner.String()

	// Round-trip validate the exact generated document before returning so
	// callers can trust that the output loads cleanly in Lemmings.
	if _, err := plan.ParsePlanYAML(strings.NewReader(fullYAML), planName, safeOrigin, acc.maxSteps); err != nil {
		return nil, fmt.Errorf("generated YAML failed plan validation: %s", secrets.ScrubText(err.Error()))
	}

	return &Result{
		YAML:            fullYAML,
		BaseURL:         safeOrigin,
		StepCount:       len(yamlSteps),
		RedactedHeaders: redacted,
		Warnings:        slices.Clone(acc.warnings),
	}, nil
}
