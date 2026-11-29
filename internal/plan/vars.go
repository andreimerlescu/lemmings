package plan

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
)

// Bounds for per-lemming runtime variable extraction and interpolation (R3).
const (
	MaxExtractedVars     = 64
	MaxExtractedVarBytes = 16 << 10

	maxInterpolatedBytes = 4 << 20
	maxNestingDepth      = 64
	maxJSONPathSegments  = 128
)

// VarStore holds per-lemming runtime variables extracted during plan execution.
//
// Concurrency and ownership policy (R1, C2): VarStore is owned by a single
// lemming goroutine and is NOT safe for concurrent use. Call Clone to produce
// an independent copy before handing state across goroutines.
//
// The zero value of VarStore is usable for Get, Set, Clone, Interpolate,
// InterpolateAny, and Extract. Extracted values may contain credentials or
// session tokens; String, GoString, and MarshalJSON always redact contents
// (S5, S6, SEC-10).
type VarStore struct {
	vars map[string]string
}

// NewVarStore constructs an empty single-owner VarStore.
func NewVarStore() *VarStore {
	return &VarStore{
		vars: make(map[string]string),
	}
}

// Clone returns a deep copy of vs with an independent backing map so the
// returned VarStore can be owned by another goroutine without aliasing.
func (vs *VarStore) Clone() *VarStore {
	if vs == nil || len(vs.vars) == 0 {
		return NewVarStore()
	}
	return &VarStore{
		vars: maps.Clone(vs.vars),
	}
}

// String implements fmt.Stringer with unconditional redaction (S5, S6).
func (vs *VarStore) String() string {
	return "[VarStore redacted]"
}

// GoString implements fmt.GoStringer with unconditional redaction (S5, S6).
func (vs *VarStore) GoString() string {
	return "[VarStore redacted]"
}

// MarshalJSON implements json.Marshaler with unconditional redaction (S5, S6).
func (vs *VarStore) MarshalJSON() ([]byte, error) {
	return []byte(`"[VarStore redacted]"`), nil
}

// Set validates name and value and stores them in vs.
//
// Name must match [A-Za-z_][A-Za-z0-9_]*. Value must not exceed
// MaxExtractedVarBytes and must not contain CR, LF, or NUL bytes so interpolated
// variables cannot inject HTTP headers, cookies, or URLs (S9). At most
// MaxExtractedVars distinct variable names may be stored; updating an existing
// variable is permitted when at capacity. Errors never echo value (S5).
func (vs *VarStore) Set(name, value string) error {
	if vs == nil {
		return errors.New("cannot set variable on nil VarStore")
	}
	if !isEnvVarName(name) {
		return fmt.Errorf("invalid variable name %q: must match [A-Za-z_][A-Za-z0-9_]*", name)
	}
	if len(value) > MaxExtractedVarBytes {
		return fmt.Errorf("variable %q exceeds maximum length of %d bytes", name, MaxExtractedVarBytes)
	}
	if hasControlChars(value) {
		return fmt.Errorf("variable %q value must not contain CR, LF, or NUL", name)
	}
	if vs.vars == nil {
		vs.vars = make(map[string]string)
	}
	if _, exists := vs.vars[name]; !exists && len(vs.vars) >= MaxExtractedVars {
		return fmt.Errorf("variable store limit reached (max %d)", MaxExtractedVars)
	}
	vs.vars[name] = value
	return nil
}

// Get returns the stored value for name and whether it is present.
func (vs *VarStore) Get(name string) (string, bool) {
	if vs == nil || vs.vars == nil {
		return "", false
	}
	v, ok := vs.vars[name]
	return v, ok
}

// Interpolate expands {{var}} references matching \{\{([A-Za-z_][A-Za-z0-9_]*)\}\}
// using variables stored in vs, and unescapes \{{ to a literal {{.
//
// Expansion runs in a single left-to-right pass so substituted values are never
// re-expanded. Startup ${ENV_VAR} references are left untouched. Missing
// variables fail closed with a secret-free error naming only the unset variable
// (S5, S7).
func (vs *VarStore) Interpolate(s string) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	var b strings.Builder
	b.Grow(min(len(s), maxInterpolatedBytes))
	n := len(s)
	for i := 0; i < n; {
		if s[i] == '\\' && i+2 < n && s[i+1] == '{' && s[i+2] == '{' {
			if b.Len()+2 > maxInterpolatedBytes {
				return "", fmt.Errorf("interpolated string exceeds maximum size of %d bytes", maxInterpolatedBytes)
			}
			b.WriteString("{{")
			i += 3
			continue
		}
		if s[i] == '{' && i+1 < n && s[i+1] == '{' {
			if closeRel := strings.Index(s[i+2:], "}}"); closeRel > 0 {
				name := s[i+2 : i+2+closeRel]
				if isEnvVarName(name) {
					val, ok := vs.Get(name)
					if !ok {
						return "", fmt.Errorf("variable %q is not set", name)
					}
					if b.Len()+len(val) > maxInterpolatedBytes {
						return "", fmt.Errorf("interpolated string exceeds maximum size of %d bytes", maxInterpolatedBytes)
					}
					b.WriteString(val)
					i += 2 + closeRel + 2
					continue
				}
			}
		}
		if b.Len()+1 > maxInterpolatedBytes {
			return "", fmt.Errorf("interpolated string exceeds maximum size of %d bytes", maxInterpolatedBytes)
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String(), nil
}

// InterpolateAny recursively deep-copies map[string]any, map[any]any,
// map[string]string, []any, []string, and []byte values while interpolating all
// string values via Interpolate. Shared plan templates are never mutated (R1).
func (vs *VarStore) InterpolateAny(v any) (any, error) {
	return vs.interpolateAnyDepth(v, 0)
}

func (vs *VarStore) interpolateAnyDepth(v any, depth int) (any, error) {
	if depth > maxNestingDepth {
		return nil, fmt.Errorf("nested value exceeds maximum depth of %d", maxNestingDepth)
	}
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		return vs.Interpolate(x)
	case map[string]any:
		if x == nil {
			return map[string]any(nil), nil
		}
		out := make(map[string]any, len(x))
		for k, elem := range x {
			val, err := vs.interpolateAnyDepth(elem, depth+1)
			if err != nil {
				return nil, fmt.Errorf("field %q: %w", k, err)
			}
			out[k] = val
		}
		return out, nil
	case map[any]any:
		if x == nil {
			return map[any]any(nil), nil
		}
		out := make(map[any]any, len(x))
		for k, elem := range x {
			val, err := vs.interpolateAnyDepth(elem, depth+1)
			if err != nil {
				return nil, err
			}
			out[k] = val
		}
		return out, nil
	case map[string]string:
		if x == nil {
			return map[string]string(nil), nil
		}
		out := make(map[string]string, len(x))
		for k, elem := range x {
			val, err := vs.Interpolate(elem)
			if err != nil {
				return nil, fmt.Errorf("field %q: %w", k, err)
			}
			out[k] = val
		}
		return out, nil
	case []any:
		if x == nil {
			return []any(nil), nil
		}
		out := make([]any, len(x))
		for i, elem := range x {
			val, err := vs.interpolateAnyDepth(elem, depth+1)
			if err != nil {
				return nil, fmt.Errorf("index %d: %w", i, err)
			}
			out[i] = val
		}
		return out, nil
	case []string:
		if x == nil {
			return []string(nil), nil
		}
		out := make([]string, len(x))
		for i, elem := range x {
			val, err := vs.Interpolate(elem)
			if err != nil {
				return nil, fmt.Errorf("index %d: %w", i, err)
			}
			out[i] = val
		}
		return out, nil
	case []byte:
		return slices.Clone(x), nil
	default:
		return v, nil
	}
}

// Render expands {{...}} expressions in s using variables in vs, data feeders
// in ctx.Feeds, and built-in generators in a single left-to-right pass so
// substituted values are NEVER re-expanded (S9).
//
// Resolution rules inside {{...}} (after trimming surrounding whitespace):
//   - feed.<name>.<col>: looks up ctx.Feeds[name][col]
//   - gen.<name> [args...]: invokes the named built-in generator unconditionally
//   - bare <name>: checks vs.Get(name) first for 100% backwards compatibility,
//     else invokes EvalGenerator if <name> is a registered built-in generator
//   - <name> <args...>: invokes EvalGenerator(name, args, ctx)
//
// Escaped \{{ emits literal {{, startup ${ENV_VAR} references are left
// untouched, output size is bounded at maxInterpolatedBytes (R3), and unknown
// or unset references fail closed without echoing secret values (S5, S7).
func (vs *VarStore) Render(s string, ctx *EvalContext) (string, error) {
	if !strings.Contains(s, "{{") {
		return s, nil
	}
	var b strings.Builder
	b.Grow(min(len(s), maxInterpolatedBytes))
	n := len(s)
	for i := 0; i < n; {
		if s[i] == '\\' && i+2 < n && s[i+1] == '{' && s[i+2] == '{' {
			if b.Len()+2 > maxInterpolatedBytes {
				return "", fmt.Errorf("rendered string exceeds maximum size of %d bytes", maxInterpolatedBytes)
			}
			b.WriteString("{{")
			i += 3
			continue
		}
		if s[i] == '{' && i+1 < n && s[i+1] == '{' {
			// Preserve outer '{' in JSON triple braces like {"nested":{{{id}}}}.
			if i+2 < n && s[i+2] == '{' {
				if b.Len()+1 > maxInterpolatedBytes {
					return "", fmt.Errorf("rendered string exceeds maximum size of %d bytes", maxInterpolatedBytes)
				}
				b.WriteByte('{')
				i++
				continue
			}
			closeIdx, ok := findTemplateClose(s, i+2)
			if !ok {
				return "", errors.New("unclosed template expression")
			}
			inner := s[i+2 : closeIdx]
			val, _, err := evalTemplateExpr(inner, vs, ctx, false)
			if err != nil {
				return "", err
			}
			if b.Len()+len(val) > maxInterpolatedBytes {
				return "", fmt.Errorf("rendered string exceeds maximum size of %d bytes", maxInterpolatedBytes)
			}
			b.WriteString(val)
			i = closeIdx + 2
			continue
		}
		if b.Len()+1 > maxInterpolatedBytes {
			return "", fmt.Errorf("rendered string exceeds maximum size of %d bytes", maxInterpolatedBytes)
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String(), nil
}

// RenderAny recursively deep-copies map[string]any, map[any]any,
// map[string]string, []any, []string, and []byte values while rendering all
// string values via Render. Shared plan templates are never mutated (R1).
func (vs *VarStore) RenderAny(v any, ctx *EvalContext) (any, error) {
	return vs.renderAnyDepth(v, ctx, 0)
}

func (vs *VarStore) renderAnyDepth(v any, ctx *EvalContext, depth int) (any, error) {
	if depth > maxNestingDepth {
		return nil, fmt.Errorf("nested value exceeds maximum depth of %d", maxNestingDepth)
	}
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		return vs.Render(x, ctx)
	case map[string]any:
		if x == nil {
			return map[string]any(nil), nil
		}
		out := make(map[string]any, len(x))
		for k, elem := range x {
			val, err := vs.renderAnyDepth(elem, ctx, depth+1)
			if err != nil {
				return nil, fmt.Errorf("field %q: %w", k, err)
			}
			out[k] = val
		}
		return out, nil
	case map[any]any:
		if x == nil {
			return map[any]any(nil), nil
		}
		out := make(map[any]any, len(x))
		for k, elem := range x {
			val, err := vs.renderAnyDepth(elem, ctx, depth+1)
			if err != nil {
				return nil, err
			}
			out[k] = val
		}
		return out, nil
	case map[string]string:
		if x == nil {
			return map[string]string(nil), nil
		}
		out := make(map[string]string, len(x))
		for k, elem := range x {
			val, err := vs.Render(elem, ctx)
			if err != nil {
				return nil, fmt.Errorf("field %q: %w", k, err)
			}
			out[k] = val
		}
		return out, nil
	case []any:
		if x == nil {
			return []any(nil), nil
		}
		out := make([]any, len(x))
		for i, elem := range x {
			val, err := vs.renderAnyDepth(elem, ctx, depth+1)
			if err != nil {
				return nil, fmt.Errorf("index %d: %w", i, err)
			}
			out[i] = val
		}
		return out, nil
	case []string:
		if x == nil {
			return []string(nil), nil
		}
		out := make([]string, len(x))
		for i, elem := range x {
			val, err := vs.Render(elem, ctx)
			if err != nil {
				return nil, fmt.Errorf("index %d: %w", i, err)
			}
			out[i] = val
		}
		return out, nil
	case []byte:
		return slices.Clone(x), nil
	default:
		return v, nil
	}
}

type templateToken struct {
	val    string
	quoted bool
}

// findTemplateClose finds the index of the closing "}}" starting from start,
// skipping over single- and double-quoted string literals inside the expression.
func findTemplateClose(s string, start int) (int, bool) {
	var quote byte
	n := len(s)
	for i := start; i < n; i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && i+1 < n {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '}' && i+1 < n && s[i+1] == '}' {
			return i, true
		}
	}
	return -1, false
}

func tokenizeTemplateExpr(s string) ([]templateToken, error) {
	var toks []templateToken
	n := len(s)
	i := 0
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
			i++
		}
		if i >= n {
			break
		}
		if s[i] == '"' || s[i] == '\'' {
			q := s[i]
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				c := s[i]
				if c == '\\' && i+1 < n {
					next := s[i+1]
					switch next {
					case 'n':
						sb.WriteByte('\n')
					case 'r':
						sb.WriteByte('\r')
					case 't':
						sb.WriteByte('\t')
					case '\\', '"', '\'':
						sb.WriteByte(next)
					default:
						sb.WriteByte('\\')
						sb.WriteByte(next)
					}
					i += 2
					continue
				}
				if c == q {
					i++
					closed = true
					break
				}
				sb.WriteByte(c)
				i++
			}
			if !closed {
				return nil, errors.New("unclosed quote in template expression")
			}
			toks = append(toks, templateToken{val: sb.String(), quoted: true})
			continue
		}
		start := i
		for i < n && s[i] != ' ' && s[i] != '\t' && s[i] != '\r' && s[i] != '\n' {
			if s[i] == '"' || s[i] == '\'' {
				return nil, errors.New("unexpected quote in template token")
			}
			i++
		}
		toks = append(toks, templateToken{val: s[start:i]})
	}
	return toks, nil
}

func parseFeedRef(ref string) (feedName, col string, err error) {
	rest := strings.TrimPrefix(ref, "feed.")
	feedName, col, ok := strings.Cut(rest, ".")
	if !ok || !isEnvVarName(feedName) || col == "" {
		return "", "", fmt.Errorf("invalid feeder reference %q (expected feed.<name>.<column>)", discovery.Clip(ref, 64))
	}
	return feedName, col, nil
}

func validateTemplateExprSyntax(inner string) error {
	trimmed := strings.TrimSpace(inner)
	if trimmed == "" {
		return errors.New("empty template expression")
	}
	toks, err := tokenizeTemplateExpr(trimmed)
	if err != nil {
		return err
	}
	if len(toks) == 0 {
		return errors.New("empty template expression")
	}
	head := toks[0]
	if head.quoted {
		return errors.New("template expression must start with a variable, feeder, or generator name")
	}
	if strings.HasPrefix(head.val, "feed.") {
		if len(toks) > 1 {
			return errors.New("feeder reference does not accept arguments")
		}
		_, _, err := parseFeedRef(head.val)
		return err
	}
	if strings.HasPrefix(head.val, "gen.") {
		genName := strings.TrimPrefix(head.val, "gen.")
		if !isRegisteredGenerator(genName) {
			return fmt.Errorf("unknown generator %q", discovery.Clip(genName, 64))
		}
		return nil
	}
	if len(toks) == 1 {
		if !isEnvVarName(head.val) && !isRegisteredGenerator(head.val) {
			return fmt.Errorf("invalid template expression %q", discovery.Clip(head.val, 64))
		}
		return nil
	}
	if !isRegisteredGenerator(head.val) {
		return fmt.Errorf("unknown generator %q", discovery.Clip(head.val, 64))
	}
	return nil
}

func evalTemplateExpr(inner string, vs *VarStore, ctx *EvalContext, missingAsAbsent bool) (string, bool, error) {
	trimmed := strings.TrimSpace(inner)
	if trimmed == "" {
		return "", false, errors.New("empty template expression")
	}
	toks, err := tokenizeTemplateExpr(trimmed)
	if err != nil {
		return "", false, err
	}
	if len(toks) == 0 {
		return "", false, errors.New("empty template expression")
	}
	head := toks[0]
	if head.quoted {
		return "", false, errors.New("template expression must start with a variable, feeder, or generator name")
	}

	if strings.HasPrefix(head.val, "feed.") {
		if len(toks) > 1 {
			return "", false, errors.New("feeder reference does not accept arguments")
		}
		feedName, col, err := parseFeedRef(head.val)
		if err != nil {
			return "", false, err
		}
		if ctx == nil || ctx.Feeds == nil {
			if missingAsAbsent {
				return "", false, nil
			}
			return "", false, fmt.Errorf("feeder %q is not loaded", feedName)
		}
		row, ok := ctx.Feeds[feedName]
		if !ok {
			if missingAsAbsent {
				return "", false, nil
			}
			return "", false, fmt.Errorf("feeder %q is not loaded", feedName)
		}
		val, ok := row[col]
		if !ok {
			if missingAsAbsent {
				return "", false, nil
			}
			return "", false, fmt.Errorf("feeder %q has no column %q", feedName, col)
		}
		return val, true, nil
	}

	if strings.HasPrefix(head.val, "gen.") {
		genName := strings.TrimPrefix(head.val, "gen.")
		args := make([]string, len(toks)-1)
		for i := 1; i < len(toks); i++ {
			args[i-1] = toks[i].val
		}
		val, err := EvalGenerator(genName, args, ctx)
		if err != nil {
			return "", false, err
		}
		return val, true, nil
	}

	if len(toks) == 1 {
		if val, ok := vs.Get(head.val); ok {
			return val, true, nil
		}
		if isRegisteredGenerator(head.val) {
			val, err := EvalGenerator(head.val, nil, ctx)
			if err != nil {
				return "", false, err
			}
			return val, true, nil
		}
		if missingAsAbsent && isEnvVarName(head.val) {
			return "", false, nil
		}
		if isEnvVarName(head.val) {
			return "", false, fmt.Errorf("variable %q is not set", head.val)
		}
		return "", false, fmt.Errorf("unknown template expression %q", discovery.Clip(head.val, 64))
	}

	args := make([]string, len(toks)-1)
	for i := 1; i < len(toks); i++ {
		args[i-1] = toks[i].val
	}
	val, err := EvalGenerator(head.val, args, ctx)
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// LookupJSONPath resolves a dotted path such as "result.tools.0.name",
// "data.token", or "id" against a single JSON document in body. Object keys and
// non-negative decimal array indices are supported.
//
// Scalars are returned stringified (strings unquoted, numbers with their exact
// JSON representation, booleans as "true"/"false", null as "null"); objects and
// arrays are returned as compact JSON. Returns ("", false) for invalid JSON,
// trailing non-JSON data, empty/malformed paths, missing keys, or out-of-bounds
// array indices.
func LookupJSONPath(body []byte, path string) (string, bool) {
	if len(body) == 0 || path == "" {
		return "", false
	}
	segments := strings.Split(path, ".")
	if len(segments) > maxJSONPathSegments {
		return "", false
	}
	for _, seg := range segments {
		if seg == "" {
			return "", false
		}
	}

	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return "", false
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return "", false
	}

	cur := root
	for _, seg := range segments {
		switch node := cur.(type) {
		case map[string]any:
			next, ok := node[seg]
			if !ok {
				return "", false
			}
			cur = next
		case []any:
			idx, ok := parseArrayIndex(seg)
			if !ok || idx >= len(node) {
				return "", false
			}
			cur = node[idx]
		default:
			return "", false
		}
	}

	return stringifyJSONValue(cur)
}

func parseArrayIndex(seg string) (int, bool) {
	if len(seg) == 0 || (len(seg) > 1 && seg[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(seg); i++ {
		if seg[i] < '0' || seg[i] > '9' {
			return 0, false
		}
	}
	idx, err := strconv.Atoi(seg)
	if err != nil || idx < 0 {
		return 0, false
	}
	return idx, true
}

func stringifyJSONValue(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case bool:
		return strconv.FormatBool(x), true
	case nil:
		return "null", true
	case map[string]any, []any:
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(x); err != nil {
			return "", false
		}
		out := buf.String()
		return strings.TrimSuffix(out, "\n"), true
	default:
		return "", false
	}
}

// Extract evaluates each PlanExtract rule against response headers and body,
// storing non-empty matches in vs and returning one CheckResult per rule.
//
// Raw extracted values are NEVER echoed in CheckResult.Detail (S5, SEC-10).
func (vs *VarStore) Extract(rules []PlanExtract, headers http.Header, body []byte) []CheckResult {
	if len(rules) == 0 {
		return nil
	}
	results := make([]CheckResult, 0, len(rules))
	for _, r := range rules {
		checkName := "extract:" + r.Name
		val, found, ruleErr := extractOne(r, headers, body)
		if ruleErr != nil {
			results = append(results, CheckResult{
				Name:   checkName,
				Passed: false,
				Detail: ruleErr.Error(),
			})
			continue
		}
		if !found || val == "" {
			if r.Optional {
				results = append(results, CheckResult{
					Name:   checkName,
					Passed: true,
					Detail: "optional value absent",
				})
			} else {
				results = append(results, CheckResult{
					Name:   checkName,
					Passed: false,
					Detail: "extract value missing",
				})
			}
			continue
		}
		if err := vs.Set(r.Name, val); err != nil {
			results = append(results, CheckResult{
				Name:   checkName,
				Passed: false,
				Detail: err.Error(),
			})
			continue
		}
		results = append(results, CheckResult{
			Name:   checkName,
			Passed: true,
			Detail: "extracted (value redacted)",
		})
	}
	return results
}

func extractOne(r PlanExtract, headers http.Header, body []byte) (string, bool, error) {
	switch {
	case r.Header != "":
		vals := headerValuesFold(headers, r.Header)
		for _, v := range vals {
			if v != "" {
				return v, true, nil
			}
		}
		return "", false, nil
	case r.JSON != "":
		v, ok := LookupJSONPath(body, r.JSON)
		if !ok || v == "" {
			return "", false, nil
		}
		return v, true, nil
	case r.Regex != "":
		re := r.re
		if re == nil {
			var err error
			re, err = regexp.Compile(r.Regex)
			if err != nil {
				return "", false, errors.New("invalid extract regex")
			}
		}
		matches := re.FindSubmatch(body)
		if len(matches) == 0 {
			return "", false, nil
		}
		var raw []byte
		if len(matches) > 1 {
			raw = matches[1]
		} else {
			raw = matches[0]
		}
		if len(raw) == 0 {
			return "", false, nil
		}
		return string(raw), true, nil
	default:
		return "", false, nil
	}
}
