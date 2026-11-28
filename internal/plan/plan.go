// Package plan implements the YAML Plan & multi-persona Suite engine for
// Lemmings, along with HTTP response inspection, asset extraction, and
// structured error-body diagnostics.
package plan

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"gopkg.in/yaml.v3"
)

// Navigation modes for -navigation and suite limits.
const (
	NavigationLinks     = "links"
	NavigationRandom    = "random"
	DefaultMaxPlanItems = 999
	MaxSuitePlans       = 100
)

const (
	minPlanReadBytes     int64 = 1 << 20  // 1 MiB floor
	maxPlanReadBytes     int64 = 64 << 20 // 64 MiB ceiling
	planReadBytesPerItem int64 = 4096

	MaxMultipartFields          = 64       // maximum multipart fields per step
	MaxMultipartFileBytes int64 = 8 << 20  // 8 MiB ceiling per multipart file or synthetic bytes part
	MaxMultipartBodyBytes int64 = 32 << 20 // 32 MiB aggregate ceiling across all multipart fields in a step
	DefaultPollInterval         = 500 * time.Millisecond
	minPollInterval             = 10 * time.Millisecond
	maxPollTimeout              = 5 * time.Minute
	maxRetryAttempts            = 20
)

var (
	simpleSelector = regexp.MustCompile(`^(?:[a-zA-Z][a-zA-Z0-9-]*|[#.][a-zA-Z_][a-zA-Z0-9_-]*)$`)

	allowedMethods = map[string]bool{
		http.MethodGet:     true,
		http.MethodPost:    true,
		http.MethodPut:     true,
		http.MethodPatch:   true,
		http.MethodDelete:  true,
		http.MethodHead:    true,
		http.MethodOptions: true,
	}

	allowedProtocols = map[string]bool{
		"":        true,
		"http":    true,
		"mcp":     true,
		"jsonrpc": true,
		"ws":      true,
		"sse":     true,
		"grpc":    true,
	}

	canonicalGRPCCodes = map[string]string{
		"OK":                  "OK",
		"CANCELLED":           "CANCELLED",
		"CANCELED":            "CANCELLED",
		"UNKNOWN":             "UNKNOWN",
		"INVALID_ARGUMENT":    "INVALID_ARGUMENT",
		"INVALIDARGUMENT":     "INVALID_ARGUMENT",
		"DEADLINE_EXCEEDED":   "DEADLINE_EXCEEDED",
		"DEADLINEEXCEEDED":    "DEADLINE_EXCEEDED",
		"NOT_FOUND":           "NOT_FOUND",
		"NOTFOUND":            "NOT_FOUND",
		"ALREADY_EXISTS":      "ALREADY_EXISTS",
		"ALREADYEXISTS":       "ALREADY_EXISTS",
		"PERMISSION_DENIED":   "PERMISSION_DENIED",
		"PERMISSIONDENIED":    "PERMISSION_DENIED",
		"RESOURCE_EXHAUSTED":  "RESOURCE_EXHAUSTED",
		"RESOURCEEXHAUSTED":   "RESOURCE_EXHAUSTED",
		"FAILED_PRECONDITION": "FAILED_PRECONDITION",
		"FAILEDPRECONDITION":  "FAILED_PRECONDITION",
		"ABORTED":             "ABORTED",
		"OUT_OF_RANGE":        "OUT_OF_RANGE",
		"OUTOFRANGE":          "OUT_OF_RANGE",
		"UNIMPLEMENTED":       "UNIMPLEMENTED",
		"INTERNAL":            "INTERNAL",
		"UNAVAILABLE":         "UNAVAILABLE",
		"DATA_LOSS":           "DATA_LOSS",
		"DATALOSS":            "DATA_LOSS",
		"UNAUTHENTICATED":     "UNAUTHENTICATED",
	}
)

// NameValue is a canonical name/value pair in YAML that also accepts "key" as
// an unambiguous alias for "name" (rejecting entries where both are set).
// Scalar values such as numbers or booleans decode cleanly to strings.
type NameValue struct {
	Name  string `yaml:"name" json:"-"`
	Value string `yaml:"value" json:"-"`
}

// UnmarshalYAML decodes a NameValue mapping strictly, rejecting unknown keys,
// duplicate keys, and entries specifying both "name" and "key".
func (nv *NameValue) UnmarshalYAML(node *yaml.Node) error {
	k, v, err := decodePairNode(node, "name", "key")
	if err != nil {
		return err
	}
	nv.Name = k
	nv.Value = v
	return nil
}

// KeyValue is a canonical key/value pair in YAML that also accepts "name" as
// an unambiguous alias for "key" (rejecting entries where both are set).
// Scalar values such as numbers or booleans decode cleanly to strings.
type KeyValue struct {
	Key   string `yaml:"key" json:"-"`
	Value string `yaml:"value" json:"-"`
}

// UnmarshalYAML decodes a KeyValue mapping strictly, rejecting unknown keys,
// duplicate keys, and entries specifying both "key" and "name".
func (kv *KeyValue) UnmarshalYAML(node *yaml.Node) error {
	k, v, err := decodePairNode(node, "key", "name")
	if err != nil {
		return err
	}
	kv.Key = k
	kv.Value = v
	return nil
}

// PlanCookie is a cookie entry seeded via with-cookies (using NameValue semantics).
type PlanCookie struct {
	Name  string `yaml:"name" json:"-"`
	Value string `yaml:"value" json:"-"`
}

// UnmarshalYAML decodes a PlanCookie using NameValue semantics.
func (c *PlanCookie) UnmarshalYAML(node *yaml.Node) error {
	k, v, err := decodePairNode(node, "name", "key")
	if err != nil {
		return err
	}
	c.Name = k
	c.Value = v
	return nil
}

// PlanHeader is a per-step HTTP request header via with-headers (using KeyValue semantics).
type PlanHeader struct {
	Key   string `yaml:"key" json:"-"`
	Value string `yaml:"value" json:"-"`
}

// UnmarshalYAML decodes a PlanHeader using KeyValue semantics.
func (h *PlanHeader) UnmarshalYAML(node *yaml.Node) error {
	k, v, err := decodePairNode(node, "key", "name")
	if err != nil {
		return err
	}
	h.Key = k
	h.Value = v
	return nil
}

// PlanBody is a key/value request body field via with-body (using KeyValue semantics).
type PlanBody struct {
	Key   string `yaml:"key" json:"-"`
	Value string `yaml:"value" json:"-"`
}

// UnmarshalYAML decodes a PlanBody using KeyValue semantics.
func (b *PlanBody) UnmarshalYAML(node *yaml.Node) error {
	k, v, err := decodePairNode(node, "key", "name")
	if err != nil {
		return err
	}
	b.Key = k
	b.Value = v
	return nil
}

// StringList decodes either a YAML sequence of scalar values or a
// comma-separated scalar string.
type StringList []string

// UnmarshalYAML decodes a StringList from a YAML sequence or comma-separated scalar.
func (sl *StringList) UnmarshalYAML(node *yaml.Node) error {
	node = derefAlias(node)
	if node == nil {
		return errors.New("is-one must not be empty")
	}
	switch node.Kind {
	case yaml.SequenceNode:
		if len(node.Content) == 0 {
			return fmt.Errorf("line %d: is-one list must not be empty", node.Line)
		}
		out := make([]string, 0, len(node.Content))
		for _, item := range node.Content {
			s, err := scalarToString(item, "is-one")
			if err != nil {
				return err
			}
			out = append(out, s)
		}
		*sl = out
		return nil
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			return fmt.Errorf("line %d: is-one must not be empty", node.Line)
		}
		raw, err := scalarToString(node, "is-one")
		if err != nil {
			return err
		}
		parts := strings.Split(raw, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		if len(out) == 0 {
			return fmt.Errorf("line %d: is-one must contain at least one value", node.Line)
		}
		*sl = out
		return nil
	default:
		return fmt.Errorf("line %d: is-one must be a string or list of strings", node.Line)
	}
}

// ExpectHeader asserts response header presence and/or value matchers.
// When no matcher is specified, only header presence is checked.
type ExpectHeader struct {
	Key         string     `yaml:"key" json:"key"`
	Contains    string     `yaml:"contains,omitempty" json:"contains,omitempty"`
	NotContains string     `yaml:"not-contains,omitempty" json:"not_contains,omitempty"`
	Is          string     `yaml:"is,omitempty" json:"is,omitempty"`
	BeginsWith  string     `yaml:"begins-with,omitempty" json:"begins_with,omitempty"`
	EndsWith    string     `yaml:"ends-with,omitempty" json:"ends_with,omitempty"`
	IsOne       StringList `yaml:"is-one,omitempty" json:"is_one,omitempty"`
}

// UnmarshalYAML decodes ExpectHeader strictly, accepting "name" as an alias
// for "key" while rejecting entries that specify both or contain unknown keys.
func (eh *ExpectHeader) UnmarshalYAML(node *yaml.Node) error {
	node = derefAlias(node)
	if node == nil || node.Kind != yaml.MappingNode {
		line := nodeLine(node)
		return fmt.Errorf("line %d: want-headers entry must be a mapping", line)
	}
	var out ExpectHeader
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		kNode := derefAlias(node.Content[i])
		vNode := derefAlias(node.Content[i+1])
		k, err := scalarToString(kNode, "want-headers")
		if err != nil {
			return err
		}
		if seen[k] {
			return fmt.Errorf("line %d: duplicate field %q in want-headers", kNode.Line, k)
		}
		seen[k] = true
		switch k {
		case "key", "name":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.Key = val
		case "contains":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.Contains = val
		case "not-contains":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.NotContains = val
		case "is":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.Is = val
		case "begins-with":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.BeginsWith = val
		case "ends-with":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.EndsWith = val
		case "is-one":
			if err := out.IsOne.UnmarshalYAML(vNode); err != nil {
				return err
			}
		default:
			return fmt.Errorf("line %d: unknown field %q in want-headers", kNode.Line, k)
		}
	}
	if seen["key"] && seen["name"] {
		return fmt.Errorf("line %d: want-headers entry cannot set both \"key\" and \"name\"", node.Line)
	}
	*eh = out
	return nil
}

// ExpectCookie asserts active cookie presence, absence, or value matchers.
// Value is an alias for exact Is (mutually exclusive). Absent cannot be
// combined with any value matcher.
type ExpectCookie struct {
	Name            string     `yaml:"name" json:"name"`
	Value           string     `yaml:"value,omitempty" json:"-"`
	Is              string     `yaml:"is,omitempty" json:"-"`
	Contains        string     `yaml:"contains,omitempty" json:"-"`
	NotContains     string     `yaml:"not-contains,omitempty" json:"-"`
	BeginsWith      string     `yaml:"begins-with,omitempty" json:"-"`
	EndsWith        string     `yaml:"ends-with,omitempty" json:"-"`
	IsOne           StringList `yaml:"is-one,omitempty" json:"-"`
	Absent          bool       `yaml:"absent,omitempty" json:"absent,omitempty"`
	hasValueMatcher bool
}

func (ec ExpectCookie) hasAnyMatcher() bool {
	return ec.hasValueMatcher ||
		ec.Value != "" ||
		ec.Is != "" ||
		ec.Contains != "" ||
		ec.NotContains != "" ||
		ec.BeginsWith != "" ||
		ec.EndsWith != "" ||
		len(ec.IsOne) > 0
}

func (ec ExpectCookie) exactValue() string {
	if ec.Is != "" {
		return ec.Is
	}
	return ec.Value
}

// UnmarshalYAML decodes ExpectCookie strictly, accepting "key" as an alias for
// "name" and "value" as an alias for "is", while rejecting ambiguous dual keys,
// unknown keys, and combining absent: true with value matchers.
func (ec *ExpectCookie) UnmarshalYAML(node *yaml.Node) error {
	node = derefAlias(node)
	if node == nil || node.Kind != yaml.MappingNode {
		line := nodeLine(node)
		return fmt.Errorf("line %d: want-cookies entry must be a mapping", line)
	}
	var out ExpectCookie
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		kNode := derefAlias(node.Content[i])
		vNode := derefAlias(node.Content[i+1])
		k, err := scalarToString(kNode, "want-cookies")
		if err != nil {
			return err
		}
		if seen[k] {
			return fmt.Errorf("line %d: duplicate field %q in want-cookies", kNode.Line, k)
		}
		seen[k] = true
		switch k {
		case "name", "key":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.Name = val
		case "value":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.Value = val
			out.hasValueMatcher = true
		case "is":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.Is = val
			out.hasValueMatcher = true
		case "contains":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.Contains = val
			out.hasValueMatcher = true
		case "not-contains":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.NotContains = val
			out.hasValueMatcher = true
		case "begins-with":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.BeginsWith = val
			out.hasValueMatcher = true
		case "ends-with":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.EndsWith = val
			out.hasValueMatcher = true
		case "is-one":
			if err := out.IsOne.UnmarshalYAML(vNode); err != nil {
				return err
			}
			out.hasValueMatcher = true
		case "absent":
			if vNode == nil || vNode.Kind != yaml.ScalarNode || vNode.Tag != "!!bool" {
				return fmt.Errorf("line %d: field \"absent\" in want-cookies must be a boolean", nodeLine(vNode))
			}
			if err := vNode.Decode(&out.Absent); err != nil {
				return fmt.Errorf("line %d: invalid \"absent\" boolean: %w", vNode.Line, err)
			}
		default:
			return fmt.Errorf("line %d: unknown field %q in want-cookies", kNode.Line, k)
		}
	}
	if seen["name"] && seen["key"] {
		return fmt.Errorf("line %d: want-cookies entry cannot set both \"name\" and \"key\"", node.Line)
	}
	if seen["value"] && seen["is"] {
		return fmt.Errorf("line %d: want-cookies entry cannot set both \"value\" and \"is\"", node.Line)
	}
	if out.Absent && out.hasValueMatcher {
		return fmt.Errorf("line %d: want-cookies entry cannot combine \"absent: true\" with value matchers", node.Line)
	}
	*ec = out
	return nil
}

// ExpectBody asserts response body substring inclusion and/or exclusion.
type ExpectBody struct {
	Contains    string `yaml:"contains,omitempty" json:"contains,omitempty"`
	NotContains string `yaml:"not-contains,omitempty" json:"not_contains,omitempty"`
}

// PlanExtract extracts a runtime variable from a response header, JSON dotted
// path, or regular expression into a lemming's VarStore. Exactly one of Header,
// JSON, or Regex must be non-empty. Regex is compiled once at plan load time.
type PlanExtract struct {
	Name     string         `yaml:"name" json:"name"`
	Header   string         `yaml:"header,omitempty" json:"header,omitempty"`
	JSON     string         `yaml:"json,omitempty" json:"json,omitempty"`
	Regex    string         `yaml:"regex,omitempty" json:"regex,omitempty"`
	Optional bool           `yaml:"optional,omitempty" json:"optional,omitempty"`
	re       *regexp.Regexp `yaml:"-" json:"-"`
}

// ExpectJSON asserts presence, absence, or stringified value matchers against
// a dotted JSON path resolved via LookupJSONPath. Exists: false cannot be
// combined with positive value matchers.
type ExpectJSON struct {
	Path              string     `yaml:"path" json:"path"`
	Exists            *bool      `yaml:"exists,omitempty" json:"exists,omitempty"`
	Is                string     `yaml:"is,omitempty" json:"is,omitempty"`
	Contains          string     `yaml:"contains,omitempty" json:"contains,omitempty"`
	NotContains       string     `yaml:"not-contains,omitempty" json:"not_contains,omitempty"`
	BeginsWith        string     `yaml:"begins-with,omitempty" json:"begins_with,omitempty"`
	EndsWith          string     `yaml:"ends-with,omitempty" json:"ends_with,omitempty"`
	IsOne             StringList `yaml:"is-one,omitempty" json:"is_one,omitempty"`
	hasPositiveOption bool
}

func (ej ExpectJSON) hasPositiveMatcher() bool {
	return ej.hasPositiveOption ||
		ej.Is != "" ||
		ej.Contains != "" ||
		ej.BeginsWith != "" ||
		ej.EndsWith != "" ||
		len(ej.IsOne) > 0
}

// UnmarshalYAML decodes ExpectJSON strictly, coercing scalar matcher values to
// strings and rejecting duplicate keys, unknown keys, non-boolean exists, and
// combining exists: false with positive value matchers.
func (ej *ExpectJSON) UnmarshalYAML(node *yaml.Node) error {
	node = derefAlias(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: want-json entry must be a mapping", nodeLine(node))
	}
	var out ExpectJSON
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		kNode := derefAlias(node.Content[i])
		vNode := derefAlias(node.Content[i+1])
		k, err := scalarToString(kNode, "want-json")
		if err != nil {
			return err
		}
		if seen[k] {
			return fmt.Errorf("line %d: duplicate field %q in want-json", kNode.Line, k)
		}
		seen[k] = true
		switch k {
		case "path":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.Path = val
		case "exists":
			if vNode == nil || vNode.Kind != yaml.ScalarNode || vNode.Tag != "!!bool" {
				return fmt.Errorf("line %d: field \"exists\" in want-json must be a boolean", nodeLine(vNode))
			}
			var b bool
			if err := vNode.Decode(&b); err != nil {
				return fmt.Errorf("line %d: invalid \"exists\" boolean: %w", vNode.Line, err)
			}
			out.Exists = &b
		case "is":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.Is = val
			out.hasPositiveOption = true
		case "contains":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.Contains = val
			out.hasPositiveOption = true
		case "not-contains":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.NotContains = val
		case "begins-with":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.BeginsWith = val
			out.hasPositiveOption = true
		case "ends-with":
			val, err := scalarToString(vNode, k)
			if err != nil {
				return err
			}
			out.EndsWith = val
			out.hasPositiveOption = true
		case "is-one":
			if err := out.IsOne.UnmarshalYAML(vNode); err != nil {
				return err
			}
			out.hasPositiveOption = true
		default:
			return fmt.Errorf("line %d: unknown field %q in want-json", kNode.Line, k)
		}
	}
	if out.Exists != nil && !*out.Exists && out.hasPositiveMatcher() {
		return fmt.Errorf("line %d: want-json entry cannot combine \"exists: false\" with positive value matchers", node.Line)
	}
	*ej = out
	return nil
}

// StatusRange is an inclusive HTTP status code range [Min, Max].
type StatusRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// String formats the StatusRange as "200" or "200-299".
func (r StatusRange) String() string {
	if r.Min == r.Max {
		return strconv.Itoa(r.Min)
	}
	return fmt.Sprintf("%d-%d", r.Min, r.Max)
}

// StatusSpec is a list of acceptable HTTP status ranges.
// An empty StatusSpec matches any 2xx status (200..299).
type StatusSpec []StatusRange

// IsEmpty reports whether no explicit status ranges were configured.
func (s StatusSpec) IsEmpty() bool {
	return len(s) == 0
}

// Matches reports whether HTTP status code matches this spec (empty = 200..299).
func (s StatusSpec) Matches(code int) bool {
	if len(s) == 0 {
		return code >= 200 && code <= 299
	}
	for _, r := range s {
		if code >= r.Min && code <= r.Max {
			return true
		}
	}
	return false
}

// Allows2xx reports whether this spec permits at least one 2xx status code.
func (s StatusSpec) Allows2xx() bool {
	if len(s) == 0 {
		return true
	}
	for _, r := range s {
		if r.Min <= 299 && r.Max >= 200 {
			return true
		}
	}
	return false
}

// Exclusively3xx reports whether this spec is non-empty and every allowed code
// lies within 300..399.
func (s StatusSpec) Exclusively3xx() bool {
	if len(s) == 0 {
		return false
	}
	for _, r := range s {
		if r.Min < 300 || r.Max > 399 {
			return false
		}
	}
	return true
}

// String renders the StatusSpec as a comma-separated list (or "2xx" when empty).
func (s StatusSpec) String() string {
	if len(s) == 0 {
		return "2xx"
	}
	parts := make([]string, len(s))
	for i, r := range s {
		parts[i] = r.String()
	}
	return strings.Join(parts, ",")
}

// ParseStatusSpec parses a status specification string such as "200",
// "200,201", "2xx", "200-299", or comma-separated combinations thereof.
func ParseStatusSpec(raw string) (StatusSpec, error) {
	parts := strings.Split(raw, ",")
	out := make(StatusSpec, 0, len(parts))
	for _, p := range parts {
		r, err := parseStatusToken(p)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil, errors.New("status spec must not be empty")
	}
	return out, nil
}

// UnmarshalYAML decodes StatusSpec from a scalar int, scalar string, or YAML
// sequence of ints/strings.
func (s *StatusSpec) UnmarshalYAML(node *yaml.Node) error {
	node = derefAlias(node)
	if node == nil {
		return errors.New("want-status must not be empty")
	}
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			*s = nil
			return nil
		}
		if node.Tag != "!!int" && node.Tag != "!!str" {
			return fmt.Errorf("line %d: want-status must be an integer, string, or list, got %s", node.Line, node.Tag)
		}
		parsed, err := ParseStatusSpec(node.Value)
		if err != nil {
			return fmt.Errorf("line %d: invalid want-status %q: %w", node.Line, node.Value, err)
		}
		*s = parsed
		return nil
	case yaml.SequenceNode:
		if len(node.Content) == 0 {
			return fmt.Errorf("line %d: want-status list must not be empty", node.Line)
		}
		var out StatusSpec
		for _, elem := range node.Content {
			elem = derefAlias(elem)
			if elem == nil || elem.Kind != yaml.ScalarNode || (elem.Tag != "!!int" && elem.Tag != "!!str") {
				return fmt.Errorf("line %d: want-status list elements must be integers or strings", nodeLine(elem))
			}
			parsed, err := ParseStatusSpec(elem.Value)
			if err != nil {
				return fmt.Errorf("line %d: invalid want-status element %q: %w", elem.Line, elem.Value, err)
			}
			out = append(out, parsed...)
		}
		*s = out
		return nil
	default:
		return fmt.Errorf("line %d: want-status must be an integer, string, or list", node.Line)
	}
}

func parseStatusToken(tok string) (StatusRange, error) {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return StatusRange{}, errors.New("empty status token")
	}
	if len(tok) == 3 && tok[0] >= '1' && tok[0] <= '5' && (tok[1] == 'x' || tok[1] == 'X') && (tok[2] == 'x' || tok[2] == 'X') {
		base := int(tok[0]-'0') * 100
		return StatusRange{Min: base, Max: base + 99}, nil
	}
	if strings.Contains(tok, "-") {
		parts := strings.Split(tok, "-")
		if len(parts) != 2 {
			return StatusRange{}, fmt.Errorf("invalid status range %q", tok)
		}
		lo, err := parseStatusCode(parts[0])
		if err != nil {
			return StatusRange{}, fmt.Errorf("invalid status range %q: %w", tok, err)
		}
		hi, err := parseStatusCode(parts[1])
		if err != nil {
			return StatusRange{}, fmt.Errorf("invalid status range %q: %w", tok, err)
		}
		if lo > hi {
			return StatusRange{}, fmt.Errorf("invalid status range %q: min %d > max %d", tok, lo, hi)
		}
		return StatusRange{Min: lo, Max: hi}, nil
	}
	code, err := parseStatusCode(tok)
	if err != nil {
		return StatusRange{}, err
	}
	return StatusRange{Min: code, Max: code}, nil
}

func parseStatusCode(s string) (int, error) {
	s = strings.TrimSpace(s)
	code, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid status code %q", s)
	}
	if code < 100 || code > 599 {
		return 0, fmt.Errorf("status code %d out of range 100..599", code)
	}
	return code, nil
}

// PlanRetry configures bounded per-step retry behavior on transport errors or
// matching HTTP status codes (E4, R3).
type PlanRetry struct {
	Attempts   int            `yaml:"attempts" json:"attempts"`
	Backoff    *time.Duration `yaml:"backoff,omitempty" json:"backoff,omitempty"`
	MaxBackoff *time.Duration `yaml:"max-backoff,omitempty" json:"max_backoff,omitempty"`
	OnStatus   StatusSpec     `yaml:"on-status,omitempty" json:"on_status,omitempty"`
}

// PlanPoll configures bounded step polling until the response satisfies
// WantStatus, WantJSON, and WantBody (R3).
type PlanPoll struct {
	Timeout    time.Duration  `yaml:"timeout" json:"timeout"`
	Interval   *time.Duration `yaml:"interval,omitempty" json:"interval,omitempty"`
	WantStatus StatusSpec     `yaml:"want-status,omitempty" json:"want_status,omitempty"`
	WantJSON   []ExpectJSON   `yaml:"want-json,omitempty" json:"want_json,omitempty"`
	WantBody   []ExpectBody   `yaml:"want-body,omitempty" json:"want_body,omitempty"`
}

// EffectiveInterval returns the configured poll interval, defaulting to
// DefaultPollInterval (500ms) when unset.
func (p *PlanPoll) EffectiveInterval() time.Duration {
	if p == nil || p.Interval == nil {
		return DefaultPollInterval
	}
	return *p.Interval
}

// MultipartField describes one field or file part in a multipart/form-data
// request body. Exactly one of Value, File, or Bytes (> 0) must be set.
type MultipartField struct {
	Name        string `yaml:"name" json:"name"`
	Value       string `yaml:"value,omitempty" json:"-"`
	File        string `yaml:"file,omitempty" json:"file,omitempty"`
	Filename    string `yaml:"filename,omitempty" json:"filename,omitempty"`
	ContentType string `yaml:"content-type,omitempty" json:"content_type,omitempty"`
	Bytes       int64  `yaml:"bytes,omitempty" json:"bytes,omitempty"`
}

// PlanItem is one ordered HTTP or protocol step in a Plan.
//
// PlanItem values returned by ParsePlanYAML/LoadSuite are immutable templates
// shared across lemming goroutines (R1). Callers interpolating runtime
// variables into MCPArgs, RPCParams, or GRPCBody must use
// VarStore.InterpolateAny / VarStore.RenderAny to deep-copy before mutating or
// marshaling.
type PlanItem struct {
	Name            string           `yaml:"name" json:"name"`
	Path            string           `yaml:"path" json:"path"`
	Method          string           `yaml:"method,omitempty" json:"method,omitempty"`
	Protocol        string           `yaml:"protocol,omitempty" json:"protocol,omitempty"`
	If              string           `yaml:"if,omitempty" json:"if,omitempty"`
	Chill           *time.Duration   `yaml:"chill,omitempty" json:"chill,omitempty"`
	FollowRedirects *bool            `yaml:"follow-redirects,omitempty" json:"follow_redirects,omitempty"`
	StopOnFail      *bool            `yaml:"stop-on-fail,omitempty" json:"stop_on_fail,omitempty"`
	Retry           *PlanRetry       `yaml:"retry,omitempty" json:"retry,omitempty"`
	PollUntil       *PlanPoll        `yaml:"poll-until,omitempty" json:"poll_until,omitempty"`
	WithCookies     []PlanCookie     `yaml:"with-cookies,omitempty" json:"-"`
	WithHeaders     []PlanHeader     `yaml:"with-headers,omitempty" json:"-"`
	WithBody        []PlanBody       `yaml:"with-body,omitempty" json:"-"`
	Body            string           `yaml:"body,omitempty" json:"-"`
	Multipart       []MultipartField `yaml:"multipart,omitempty" json:"-"`
	WantStatus      StatusSpec       `yaml:"want-status,omitempty" json:"want_status,omitempty"`
	WantHeaders     []ExpectHeader   `yaml:"want-headers,omitempty" json:"want_headers,omitempty"`
	WantCookies     []ExpectCookie   `yaml:"want-cookies,omitempty" json:"want_cookies,omitempty"`
	WantBody        []ExpectBody     `yaml:"want-body,omitempty" json:"want_body,omitempty"`
	WantContentType string           `yaml:"want-content-type,omitempty" json:"want_content_type,omitempty"`
	WantTitle       string           `yaml:"want-title,omitempty" json:"want_title,omitempty"`
	WantSelectors   []string         `yaml:"want-selectors,omitempty" json:"want_selectors,omitempty"`
	Extract         []PlanExtract    `yaml:"extract,omitempty" json:"extract,omitempty"`
	WantJSON        []ExpectJSON     `yaml:"want-json,omitempty" json:"want_json,omitempty"`
	MCPMethod       string           `yaml:"mcp-method,omitempty" json:"mcp_method,omitempty"`
	MCPTool         string           `yaml:"mcp-tool,omitempty" json:"mcp_tool,omitempty"`
	MCPArgs         map[string]any   `yaml:"mcp-args,omitempty" json:"-"`
	RPCMethod       string           `yaml:"rpc-method,omitempty" json:"rpc_method,omitempty"`
	RPCParams       any              `yaml:"rpc-params,omitempty" json:"-"`
	WSSend          string           `yaml:"ws-send,omitempty" json:"-"`
	WSExpect        string           `yaml:"ws-expect,omitempty" json:"ws_expect,omitempty"`
	WSWait          *time.Duration   `yaml:"ws-wait,omitempty" json:"ws_wait,omitempty"`
	WSClose         bool             `yaml:"ws-close,omitempty" json:"ws_close,omitempty"`
	SSEEvents       int              `yaml:"sse-events,omitempty" json:"sse_events,omitempty"`
	SSEDuration     *time.Duration   `yaml:"sse-duration,omitempty" json:"sse_duration,omitempty"`
	WantEvent       string           `yaml:"want-event,omitempty" json:"want_event,omitempty"`
	GRPCMethod      string           `yaml:"grpc-method,omitempty" json:"grpc_method,omitempty"`
	GRPCBody        any              `yaml:"grpc-body,omitempty" json:"-"`
	GRPCMetadata    []PlanHeader     `yaml:"grpc-metadata,omitempty" json:"-"`
	WantGRPCCode    string           `yaml:"want-grpc-code,omitempty" json:"want_grpc_code,omitempty"`
}

// EffectiveMethod returns the canonical uppercase HTTP method, defaulting to GET.
func (item PlanItem) EffectiveMethod() string {
	m := strings.ToUpper(strings.TrimSpace(item.Method))
	if m == "" {
		return http.MethodGet
	}
	return m
}

// EffectiveProtocol resolves the step's effective protocol, inferring from
// protocol-specific fields first ("mcp", "jsonrpc", "ws", "sse", "grpc"), then
// falling back through item.Protocol -> planProto -> defaultProto -> "http".
func (item PlanItem) EffectiveProtocol(planProto, defaultProto string) string {
	switch {
	case item.MCPTool != "" || item.MCPMethod != "":
		return "mcp"
	case item.RPCMethod != "":
		return "jsonrpc"
	case item.WSSend != "" || item.WSExpect != "" || item.WSClose:
		return "ws"
	case item.SSEEvents > 0 || item.SSEDuration != nil || item.WantEvent != "":
		return "sse"
	case item.GRPCMethod != "":
		return "grpc"
	}
	if p := normalizeProtocol(item.Protocol); p != "" {
		return p
	}
	if p := normalizeProtocol(planProto); p != "" {
		return p
	}
	if p := normalizeProtocol(defaultProto); p != "" {
		return p
	}
	return "http"
}

// ShouldFollowRedirects reports whether HTTP redirects should be followed for
// this step. When FollowRedirects is unset, redirects are followed unless
// WantStatus expects exclusively 3xx codes.
func (item PlanItem) ShouldFollowRedirects() bool {
	if item.FollowRedirects != nil {
		return *item.FollowRedirects
	}
	return !item.WantStatus.Exclusively3xx()
}

// ShouldStopOnFail reports whether a failing step should abort the remaining
// plan for the lemming, falling back to planDefault when unset on the step.
func (item PlanItem) ShouldStopOnFail(planDefault bool) bool {
	if item.StopOnFail != nil {
		return *item.StopOnFail
	}
	return planDefault
}

// HasRequestBody reports whether the step carries a request payload via
// WithBody, Body, or Multipart.
func (item PlanItem) HasRequestBody() bool {
	return len(item.WithBody) > 0 || item.Body != "" || len(item.Multipart) > 0
}

// Plan is one ordered sequence of HTTP or protocol steps representing a user
// persona or scenario.
type Plan struct {
	Name          string             `yaml:"name,omitempty" json:"name"`
	Weight        int                `yaml:"weight,omitempty" json:"weight"`
	StopOnFail    bool               `yaml:"stop-on-fail,omitempty" json:"stop_on_fail,omitempty"`
	Loop          bool               `yaml:"loop,omitempty" json:"loop,omitempty"`
	Protocol      string             `yaml:"protocol,omitempty" json:"protocol,omitempty"`
	Feeders       []FeederConfig     `yaml:"feeders,omitempty" json:"feeders,omitempty"`
	Setup         []PlanItem         `yaml:"setup,omitempty" json:"setup,omitempty"`
	Teardown      []PlanItem         `yaml:"teardown,omitempty" json:"teardown,omitempty"`
	Items         []PlanItem         `yaml:"plan" json:"plan"`
	LoadedFeeders map[string]*Feeder `yaml:"-" json:"-"`
}

// HasNonHTTP reports whether any step in the plan (including setup and
// teardown) resolves to a protocol other than "http" (such as mcp, jsonrpc,
// ws, sse, or grpc).
func (p *Plan) HasNonHTTP() bool {
	if p == nil {
		return false
	}
	for _, list := range [][]PlanItem{p.Setup, p.Items, p.Teardown} {
		for _, item := range list {
			if item.EffectiveProtocol(p.Protocol, "http") != "http" {
				return true
			}
		}
	}
	return false
}

// HasNonGET reports whether any step in the plan (including setup and
// teardown) uses a non-HTTP protocol or an HTTP method other than GET (keeping
// browser Scouts safely off non-HTTP and state-changing steps).
func (p *Plan) HasNonGET() bool {
	if p == nil {
		return false
	}
	for _, list := range [][]PlanItem{p.Setup, p.Items, p.Teardown} {
		for _, item := range list {
			if item.EffectiveProtocol(p.Protocol, "http") != "http" {
				return true
			}
			if item.EffectiveMethod() != http.MethodGet {
				return true
			}
		}
	}
	return false
}

// Suite holds one or more validated Plans assigned to non-rogue lemmings in
// proportion to each Plan's Weight.
type Suite struct {
	Plans       []*Plan `json:"plans"`
	TotalWeight int     `json:"total_weight"`
	TotalSteps  int     `json:"total_steps"`
}

// NewSuite validates suite-wide invariants (1..MaxSuitePlans, unique names,
// positive weights) and constructs a Suite from plans.
func NewSuite(plans []*Plan) (*Suite, error) {
	if len(plans) == 0 {
		return nil, errors.New("plan suite must contain at least 1 plan")
	}
	if len(plans) > MaxSuitePlans {
		return nil, fmt.Errorf("plan suite cannot exceed %d plans (got %d)", MaxSuitePlans, len(plans))
	}
	seen := make(map[string]bool, len(plans))
	totalWeight := 0
	totalSteps := 0
	for i, p := range plans {
		if p == nil {
			return nil, fmt.Errorf("plan suite entry %d is nil", i)
		}
		if strings.TrimSpace(p.Name) == "" {
			return nil, fmt.Errorf("plan suite entry %d has empty name", i)
		}
		if seen[p.Name] {
			return nil, fmt.Errorf("duplicate plan name %q in suite", p.Name)
		}
		seen[p.Name] = true
		if p.Weight < 0 {
			return nil, fmt.Errorf("plan %q: weight must be >= 0, got %d", p.Name, p.Weight)
		}
		if p.Weight == 0 {
			p.Weight = 1
		}
		if totalWeight > math.MaxInt-p.Weight {
			return nil, fmt.Errorf("plan suite total weight overflows int at plan %q", p.Name)
		}
		totalWeight += p.Weight
		totalSteps += len(p.Items)
	}
	return &Suite{
		Plans:       plans,
		TotalWeight: totalWeight,
		TotalSteps:  totalSteps,
	}, nil
}

// Pick deterministically selects a Plan for the given 0-based plan cohort index
// in proportion to each Plan's Weight.
func (s *Suite) Pick(planCohortIndex int64) *Plan {
	if s == nil || len(s.Plans) == 0 || s.TotalWeight <= 0 {
		return nil
	}
	w := int64(s.TotalWeight)
	slot := planCohortIndex % w
	if slot < 0 {
		slot += w
	}
	var acc int64
	for _, p := range s.Plans {
		acc += int64(p.Weight)
		if slot < acc {
			return p
		}
	}
	return s.Plans[len(s.Plans)-1]
}

// HasNonHTTP reports whether any plan in the suite contains a non-HTTP step.
func (s *Suite) HasNonHTTP() bool {
	if s == nil {
		return false
	}
	for _, p := range s.Plans {
		if p.HasNonHTTP() {
			return true
		}
	}
	return false
}

// HasNonGET reports whether any plan in the suite contains a non-HTTP or non-GET step.
func (s *Suite) HasNonGET() bool {
	if s == nil {
		return false
	}
	for _, p := range s.Plans {
		if p.HasNonGET() {
			return true
		}
	}
	return false
}

// PrimaryName returns the first plan's name, or "" if the suite is empty.
func (s *Suite) PrimaryName() string {
	if s == nil || len(s.Plans) == 0 {
		return ""
	}
	return s.Plans[0].Name
}

// Names returns a slice of all plan names in suite order.
func (s *Suite) Names() []string {
	if s == nil || len(s.Plans) == 0 {
		return nil
	}
	out := make([]string, len(s.Plans))
	for i, p := range s.Plans {
		out[i] = p.Name
	}
	return out
}

// LoadSuite loads one or more YAML plan files or directories specified as a
// comma-separated list in spec, validating every step against hit's origin and
// enforcing 1..maxItems steps per plan and 1..MaxSuitePlans total plans.
func LoadSuite(spec, hit string, maxItems int) (*Suite, error) {
	if maxItems <= 0 {
		maxItems = DefaultMaxPlanItems
	}
	if strings.TrimSpace(spec) == "" {
		return nil, errors.New("plan spec must not be empty")
	}

	rawEntries := strings.Split(spec, ",")
	var files []string
	for _, rawEntry := range rawEntries {
		entry := strings.TrimSpace(rawEntry)
		if entry == "" {
			return nil, fmt.Errorf("plan spec %q contains an empty entry", spec)
		}
		info, err := os.Stat(entry)
		if err != nil {
			return nil, fmt.Errorf("plan %q: %w", entry, err)
		}
		if info.IsDir() {
			dirEntries, err := os.ReadDir(entry)
			if err != nil {
				return nil, fmt.Errorf("read plan directory %q: %w", entry, err)
			}
			var dirFiles []string
			for _, de := range dirEntries {
				if de.IsDir() {
					continue
				}
				ext := strings.ToLower(filepath.Ext(de.Name()))
				if ext != ".yaml" && ext != ".yml" {
					continue
				}
				full := filepath.Join(entry, de.Name())
				if de.Type()&os.ModeSymlink != 0 {
					st, err := os.Stat(full)
					if err != nil {
						return nil, fmt.Errorf("plan %q: %w", full, err)
					}
					if st.IsDir() {
						continue
					}
				}
				dirFiles = append(dirFiles, full)
			}
			if len(dirFiles) == 0 {
				return nil, fmt.Errorf("plan directory %q contains no .yaml or .yml files", entry)
			}
			files = append(files, dirFiles...)
		} else {
			files = append(files, entry)
		}
	}

	var allPlans []*Plan
	for _, file := range files {
		plans, err := loadPlanFile(file, hit, maxItems)
		if err != nil {
			return nil, err
		}
		allPlans = append(allPlans, plans...)
		if len(allPlans) > MaxSuitePlans {
			return nil, fmt.Errorf("plan suite cannot exceed %d plans (got at least %d)", MaxSuitePlans, len(allPlans))
		}
	}
	return NewSuite(allPlans)
}

func loadPlanFile(file, hit string, maxItems int) ([]*Plan, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("open plan %q: %w", file, err)
	}
	defer f.Close() // read-only handle

	base := filepath.Base(file)
	defaultName := strings.TrimSuffix(base, filepath.Ext(base))
	plans, err := ParsePlanYAML(f, defaultName, hit, maxItems)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}

	planDir := filepath.Dir(file)
	for _, p := range plans {
		if len(p.Feeders) > 0 {
			p.LoadedFeeders = make(map[string]*Feeder, len(p.Feeders))
			for _, fc := range p.Feeders {
				loaded, err := LoadFeeder(fc, planDir)
				if err != nil {
					return nil, fmt.Errorf("%s: plan %q: %w", file, p.Name, err)
				}
				p.LoadedFeeders[loaded.Name()] = loaded
			}
		}
		if err := resolveMultipartFiles(p.Name, p.Setup, planDir); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if err := resolveMultipartFiles(p.Name, p.Items, planDir); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if err := resolveMultipartFiles(p.Name, p.Teardown, planDir); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
	}
	return plans, nil
}

func resolveMultipartFiles(planName string, items []PlanItem, planDir string) error {
	for i := range items {
		if len(items[i].Multipart) > MaxMultipartFields {
			return fmt.Errorf("plan %q step %q: multipart cannot exceed %d fields (got %d)", planName, items[i].Name, MaxMultipartFields, len(items[i].Multipart))
		}
		var totalBytes int64
		for j := range items[i].Multipart {
			mf := &items[i].Multipart[j]
			if mf.Bytes < 0 {
				return fmt.Errorf("plan %q step %q: multipart[%d] %q bytes must be >= 0", planName, items[i].Name, j, mf.Name)
			}
			valBytes := int64(len(mf.Value))
			if valBytes > MaxMultipartBodyBytes-totalBytes {
				return fmt.Errorf("plan %q step %q: multipart total payload exceeds maximum of %d bytes", planName, items[i].Name, MaxMultipartBodyBytes)
			}
			totalBytes += valBytes
			if mf.Bytes > MaxMultipartBodyBytes-totalBytes {
				return fmt.Errorf("plan %q step %q: multipart total payload exceeds maximum of %d bytes", planName, items[i].Name, MaxMultipartBodyBytes)
			}
			totalBytes += mf.Bytes
			if mf.File == "" {
				continue
			}
			label := fmt.Sprintf("plan %q step %q multipart[%d] %q", planName, items[i].Name, j, mf.Name)
			fh, resolved, err := openConfinedRegularFile(mf.File, planDir, MaxMultipartFileBytes, label)
			if err != nil {
				return err
			}
			fi, statErr := fh.Stat()
			_ = fh.Close()
			if statErr != nil {
				return fmt.Errorf("%s: stat %q: %w", label, mf.File, statErr)
			}
			fileBytes := fi.Size()
			if fileBytes < 0 || fileBytes > MaxMultipartBodyBytes-totalBytes {
				return fmt.Errorf("plan %q step %q: multipart total payload exceeds maximum of %d bytes", planName, items[i].Name, MaxMultipartBodyBytes)
			}
			totalBytes += fileBytes
			mf.File = resolved
		}
	}
	return nil
}

// ParsePlanYAML decodes and validates either a single-plan YAML document
// (top-level `plan:`) or a multi-persona bundle YAML document (top-level
// `plans:`) using strict KnownFields(true) decoding and single-document
// enforcement.
func ParsePlanYAML(r io.Reader, defaultName, hit string, maxItems int) ([]*Plan, error) {
	if maxItems <= 0 {
		maxItems = DefaultMaxPlanItems
	}
	limit := planReadLimit(maxItems)
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read plan %q: %w", defaultName, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("plan %q exceeds maximum size of %d bytes", defaultName, limit)
	}

	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)

	var raw rawPlanFile
	if err := dec.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("plan %q: YAML document is empty", defaultName)
		}
		return nil, fmt.Errorf("plan %q: %w", defaultName, err)
	}

	var trailing yaml.Node
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("plan %q: invalid trailing YAML content: %w", defaultName, err)
		}
		return nil, fmt.Errorf("plan %q: file must contain a single YAML document", defaultName)
	}

	if raw.Plan != nil && raw.Plans != nil {
		return nil, fmt.Errorf("plan %q: cannot specify both top-level \"plan\" and \"plans\"", defaultName)
	}
	if raw.Plan == nil && raw.Plans == nil {
		return nil, fmt.Errorf("plan %q: must specify top-level \"plan\" or \"plans\"", defaultName)
	}

	baseHit, err := resolveBaseHit(hit)
	if err != nil {
		return nil, fmt.Errorf("plan %q: invalid target: %w", defaultName, err)
	}

	baseName := strings.TrimSpace(defaultName)
	if baseName == "" {
		baseName = "plan"
	}

	var plans []*Plan
	if raw.Plan != nil {
		rp := rawPlan{
			Name:       raw.Name,
			Weight:     raw.Weight,
			StopOnFail: raw.StopOnFail,
			Loop:       raw.Loop,
			Protocol:   raw.Protocol,
			Feeders:    raw.Feeders,
			Setup:      raw.Setup,
			Teardown:   raw.Teardown,
			Items:      raw.Plan,
		}
		p, err := buildPlan(rp, baseName, baseHit, maxItems)
		if err != nil {
			return nil, err
		}
		plans = []*Plan{p}
	} else {
		if raw.Name != "" || raw.Weight != 0 || raw.StopOnFail || raw.Loop || raw.Protocol != "" ||
			len(raw.Feeders) > 0 || len(raw.Setup) > 0 || len(raw.Teardown) > 0 {
			return nil, fmt.Errorf("plan %q: top-level name, weight, stop-on-fail, loop, protocol, feeders, setup, and teardown cannot be set alongside \"plans\"", defaultName)
		}
		if len(*raw.Plans) == 0 {
			return nil, fmt.Errorf("plan %q: \"plans\" must contain at least 1 plan", defaultName)
		}
		if len(*raw.Plans) > MaxSuitePlans {
			return nil, fmt.Errorf("plan %q: cannot exceed %d plans (got %d)", defaultName, MaxSuitePlans, len(*raw.Plans))
		}
		plans = make([]*Plan, 0, len(*raw.Plans))
		seenNames := make(map[string]bool, len(*raw.Plans))
		for i, rp := range *raw.Plans {
			fallback := fmt.Sprintf("%s-%d", baseName, i+1)
			p, err := buildPlan(rp, fallback, baseHit, maxItems)
			if err != nil {
				return nil, err
			}
			if seenNames[p.Name] {
				return nil, fmt.Errorf("duplicate plan name %q", p.Name)
			}
			seenNames[p.Name] = true
			plans = append(plans, p)
		}
	}

	return plans, nil
}

func planReadLimit(maxItems int) int64 {
	if maxItems <= 0 {
		maxItems = DefaultMaxPlanItems
	}
	if int64(maxItems) > maxPlanReadBytes/planReadBytesPerItem {
		return maxPlanReadBytes
	}
	limit := int64(maxItems) * planReadBytesPerItem
	if limit < minPlanReadBytes {
		return minPlanReadBytes
	}
	if limit > maxPlanReadBytes {
		return maxPlanReadBytes
	}
	return limit
}

// --- Internal raw YAML decoding types (preserve KnownFields(true) everywhere) ---

type yamlDuration time.Duration

func (d *yamlDuration) UnmarshalYAML(node *yaml.Node) error {
	parsed, err := unmarshalYAMLDuration(node, "chill")
	if err != nil {
		return err
	}
	*d = yamlDuration(parsed)
	return nil
}

type yamlWSWait time.Duration

func (d *yamlWSWait) UnmarshalYAML(node *yaml.Node) error {
	parsed, err := unmarshalYAMLDuration(node, "ws-wait")
	if err != nil {
		return err
	}
	*d = yamlWSWait(parsed)
	return nil
}

type yamlSSEDuration time.Duration

func (d *yamlSSEDuration) UnmarshalYAML(node *yaml.Node) error {
	parsed, err := unmarshalYAMLDuration(node, "sse-duration")
	if err != nil {
		return err
	}
	*d = yamlSSEDuration(parsed)
	return nil
}

type yamlBackoff time.Duration

func (d *yamlBackoff) UnmarshalYAML(node *yaml.Node) error {
	parsed, err := unmarshalYAMLDuration(node, "backoff")
	if err != nil {
		return err
	}
	*d = yamlBackoff(parsed)
	return nil
}

type yamlMaxBackoff time.Duration

func (d *yamlMaxBackoff) UnmarshalYAML(node *yaml.Node) error {
	parsed, err := unmarshalYAMLDuration(node, "max-backoff")
	if err != nil {
		return err
	}
	*d = yamlMaxBackoff(parsed)
	return nil
}

type yamlPollTimeout time.Duration

func (d *yamlPollTimeout) UnmarshalYAML(node *yaml.Node) error {
	parsed, err := unmarshalYAMLDuration(node, "poll-until.timeout")
	if err != nil {
		return err
	}
	*d = yamlPollTimeout(parsed)
	return nil
}

type yamlPollInterval time.Duration

func (d *yamlPollInterval) UnmarshalYAML(node *yaml.Node) error {
	parsed, err := unmarshalYAMLDuration(node, "poll-until.interval")
	if err != nil {
		return err
	}
	*d = yamlPollInterval(parsed)
	return nil
}

func unmarshalYAMLDuration(node *yaml.Node, field string) (time.Duration, error) {
	node = derefAlias(node)
	if node == nil || node.Kind != yaml.ScalarNode {
		return 0, fmt.Errorf("line %d: %s must be a duration string (e.g. \"30s\", \"500ms\", \"0s\")", nodeLine(node), field)
	}
	if node.Tag == "!!null" {
		return 0, nil
	}
	raw := strings.TrimSpace(node.Value)
	if raw == "" {
		return 0, fmt.Errorf("line %d: %s duration must not be empty", node.Line, field)
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("line %d: invalid %s duration %q: %w", node.Line, field, node.Value, err)
	}
	if parsed < 0 {
		return 0, fmt.Errorf("line %d: %s duration %q must not be negative", node.Line, field, node.Value)
	}
	return parsed, nil
}

type rawPlanRetry struct {
	Attempts   int             `yaml:"attempts"`
	Backoff    *yamlBackoff    `yaml:"backoff"`
	MaxBackoff *yamlMaxBackoff `yaml:"max-backoff"`
	OnStatus   StatusSpec      `yaml:"on-status"`
}

type rawPlanPoll struct {
	Timeout    *yamlPollTimeout  `yaml:"timeout"`
	Interval   *yamlPollInterval `yaml:"interval"`
	WantStatus StatusSpec        `yaml:"want-status"`
	WantJSON   []ExpectJSON      `yaml:"want-json"`
	WantBody   []ExpectBody      `yaml:"want-body"`
}

type rawMultipartField struct {
	Name        string  `yaml:"name"`
	Value       *string `yaml:"value"`
	File        string  `yaml:"file"`
	Filename    string  `yaml:"filename"`
	ContentType string  `yaml:"content-type"`
	Bytes       int64   `yaml:"bytes"`
}

type rawPlanFile struct {
	Name       string         `yaml:"name"`
	Weight     int            `yaml:"weight"`
	StopOnFail bool           `yaml:"stop-on-fail"`
	Loop       bool           `yaml:"loop"`
	Protocol   string         `yaml:"protocol"`
	Feeders    []FeederConfig `yaml:"feeders"`
	Setup      []rawPlanItem  `yaml:"setup"`
	Teardown   []rawPlanItem  `yaml:"teardown"`
	Plan       *[]rawPlanItem `yaml:"plan"`
	Plans      *[]rawPlan     `yaml:"plans"`
}

type rawPlan struct {
	Name       string         `yaml:"name"`
	Weight     int            `yaml:"weight"`
	StopOnFail bool           `yaml:"stop-on-fail"`
	Loop       bool           `yaml:"loop"`
	Protocol   string         `yaml:"protocol"`
	Feeders    []FeederConfig `yaml:"feeders"`
	Setup      []rawPlanItem  `yaml:"setup"`
	Teardown   []rawPlanItem  `yaml:"teardown"`
	Items      *[]rawPlanItem `yaml:"plan"`
}

type rawPlanItem struct {
	Name            string               `yaml:"name"`
	Path            string               `yaml:"path"`
	Method          string               `yaml:"method"`
	Protocol        string               `yaml:"protocol"`
	If              string               `yaml:"if"`
	Chill           *yamlDuration        `yaml:"chill"`
	FollowRedirects *bool                `yaml:"follow-redirects"`
	StopOnFail      *bool                `yaml:"stop-on-fail"`
	Retry           *rawPlanRetry        `yaml:"retry"`
	PollUntil       *rawPlanPoll         `yaml:"poll-until"`
	WithCookies     []PlanCookie         `yaml:"with-cookies"`
	WithHeaders     []PlanHeader         `yaml:"with-headers"`
	WithBody        *[]PlanBody          `yaml:"with-body"`
	Body            *string              `yaml:"body"`
	Multipart       *[]rawMultipartField `yaml:"multipart"`
	WantStatus      StatusSpec           `yaml:"want-status"`
	WantHeaders     []ExpectHeader       `yaml:"want-headers"`
	WantCookies     []ExpectCookie       `yaml:"want-cookies"`
	WantBody        []ExpectBody         `yaml:"want-body"`
	WantContentType string               `yaml:"want-content-type"`
	WantTitle       string               `yaml:"want-title"`
	WantSelectors   []string             `yaml:"want-selectors"`
	Extract         []PlanExtract        `yaml:"extract"`
	WantJSON        []ExpectJSON         `yaml:"want-json"`
	MCPMethod       string               `yaml:"mcp-method"`
	MCPTool         string               `yaml:"mcp-tool"`
	MCPArgs         map[string]any       `yaml:"mcp-args"`
	RPCMethod       string               `yaml:"rpc-method"`
	RPCParams       any                  `yaml:"rpc-params"`
	WSSend          string               `yaml:"ws-send"`
	WSExpect        string               `yaml:"ws-expect"`
	WSWait          *yamlWSWait          `yaml:"ws-wait"`
	WSClose         bool                 `yaml:"ws-close"`
	SSEEvents       int                  `yaml:"sse-events"`
	SSEDuration     *yamlSSEDuration     `yaml:"sse-duration"`
	WantEvent       string               `yaml:"want-event"`
	GRPCMethod      string               `yaml:"grpc-method"`
	GRPCBody        any                  `yaml:"grpc-body"`
	GRPCMetadata    []PlanHeader         `yaml:"grpc-metadata"`
	WantGRPCCode    string               `yaml:"want-grpc-code"`
}

func buildPlan(rp rawPlan, fallbackName, hit string, maxItems int) (*Plan, error) {
	name := strings.TrimSpace(rp.Name)
	if name == "" {
		name = fallbackName
	}
	if rp.Weight < 0 {
		return nil, fmt.Errorf("plan %q: weight must be >= 0, got %d", name, rp.Weight)
	}
	weight := rp.Weight
	if weight == 0 {
		weight = 1
	}

	planProto := normalizeProtocol(rp.Protocol)
	if !allowedProtocols[planProto] {
		return nil, fmt.Errorf("plan %q: unsupported protocol %q", name, rp.Protocol)
	}

	var feeders []FeederConfig
	if len(rp.Feeders) > 0 {
		if len(rp.Feeders) > MaxFeedersPerPlan {
			return nil, fmt.Errorf("plan %q: cannot exceed %d feeders (got %d)", name, MaxFeedersPerPlan, len(rp.Feeders))
		}
		feeders = make([]FeederConfig, len(rp.Feeders))
		seenFeeders := make(map[string]bool, len(rp.Feeders))
		for i, fc := range rp.Feeders {
			normFmt, normMode, _, err := validateFeederConfig(fc, true)
			if err != nil {
				return nil, fmt.Errorf("plan %q: feeders[%d]: %w", name, i, err)
			}
			if seenFeeders[fc.Name] {
				return nil, fmt.Errorf("plan %q: duplicate feeder name %q", name, fc.Name)
			}
			seenFeeders[fc.Name] = true
			feeders[i] = FeederConfig{
				Name:      fc.Name,
				File:      fc.File,
				Format:    normFmt,
				Mode:      normMode,
				Delimiter: fc.Delimiter,
			}
		}
	}

	var rawItems []rawPlanItem
	if rp.Items != nil {
		rawItems = *rp.Items
	}
	if len(rawItems) == 0 {
		return nil, fmt.Errorf("plan %q must contain at least 1 plan item", name)
	}
	if len(rawItems) > maxItems {
		return nil, fmt.Errorf("cannot have more than %d plan items in %q — have %d (override with -max-plan-items)", maxItems, name, len(rawItems))
	}
	if len(rp.Setup) > maxItems {
		return nil, fmt.Errorf("cannot have more than %d setup steps in %q — have %d", maxItems, name, len(rp.Setup))
	}
	if len(rp.Teardown) > maxItems {
		return nil, fmt.Errorf("cannot have more than %d teardown steps in %q — have %d", maxItems, name, len(rp.Teardown))
	}

	var setup []PlanItem
	if len(rp.Setup) > 0 {
		setup = make([]PlanItem, len(rp.Setup))
		for i, ri := range rp.Setup {
			item, err := convertAndValidateItem(name, planProto, "setup", i, ri, hit)
			if err != nil {
				return nil, err
			}
			setup[i] = item
		}
	}

	items := make([]PlanItem, len(rawItems))
	for i, ri := range rawItems {
		item, err := convertAndValidateItem(name, planProto, "step", i, ri, hit)
		if err != nil {
			return nil, err
		}
		items[i] = item
	}

	var teardown []PlanItem
	if len(rp.Teardown) > 0 {
		teardown = make([]PlanItem, len(rp.Teardown))
		for i, ri := range rp.Teardown {
			item, err := convertAndValidateItem(name, planProto, "teardown", i, ri, hit)
			if err != nil {
				return nil, err
			}
			teardown[i] = item
		}
	}

	return &Plan{
		Name:       name,
		Weight:     weight,
		StopOnFail: rp.StopOnFail,
		Loop:       rp.Loop,
		Protocol:   planProto,
		Feeders:    feeders,
		Setup:      setup,
		Teardown:   teardown,
		Items:      items,
	}, nil
}

func convertAndValidateItem(planName, planProto, defaultPrefix string, idx int, ri rawPlanItem, hit string) (PlanItem, error) {
	stepName := strings.TrimSpace(ri.Name)
	if stepName == "" {
		stepName = fmt.Sprintf("%s-%d", defaultPrefix, idx+1)
	}

	itemProto := normalizeProtocol(ri.Protocol)
	if !allowedProtocols[itemProto] {
		return PlanItem{}, fmt.Errorf("plan %q step %q: unsupported protocol %q", planName, stepName, ri.Protocol)
	}

	if ri.If != "" {
		if err := ValidateExpr(ri.If); err != nil {
			return PlanItem{}, fmt.Errorf("plan %q step %q: if: %w", planName, stepName, err)
		}
	}

	var retryCfg *PlanRetry
	if ri.Retry != nil {
		if ri.Retry.Attempts < 1 || ri.Retry.Attempts > maxRetryAttempts {
			return PlanItem{}, fmt.Errorf("plan %q step %q: retry.attempts must be between 1 and %d (got %d)", planName, stepName, maxRetryAttempts, ri.Retry.Attempts)
		}
		var backoff, maxBackoff *time.Duration
		if ri.Retry.Backoff != nil {
			d := time.Duration(*ri.Retry.Backoff)
			if d < 0 || d > maxPollTimeout {
				return PlanItem{}, fmt.Errorf("plan %q step %q: retry.backoff must be between 0s and %s", planName, stepName, maxPollTimeout)
			}
			backoff = &d
		}
		if ri.Retry.MaxBackoff != nil {
			d := time.Duration(*ri.Retry.MaxBackoff)
			if d < 0 || d > maxPollTimeout {
				return PlanItem{}, fmt.Errorf("plan %q step %q: retry.max-backoff must be between 0s and %s", planName, stepName, maxPollTimeout)
			}
			maxBackoff = &d
		}
		if backoff != nil && maxBackoff != nil && *maxBackoff < *backoff {
			return PlanItem{}, fmt.Errorf("plan %q step %q: retry.max-backoff (%s) must be >= retry.backoff (%s)", planName, stepName, *maxBackoff, *backoff)
		}
		for _, r := range ri.Retry.OnStatus {
			if r.Min < 100 || r.Max > 599 || r.Min > r.Max {
				return PlanItem{}, fmt.Errorf("plan %q step %q: invalid retry.on-status range %d-%d", planName, stepName, r.Min, r.Max)
			}
		}
		retryCfg = &PlanRetry{
			Attempts:   ri.Retry.Attempts,
			Backoff:    backoff,
			MaxBackoff: maxBackoff,
			OnStatus:   ri.Retry.OnStatus,
		}
	}

	var pollCfg *PlanPoll
	if ri.PollUntil != nil {
		if ri.PollUntil.Timeout == nil {
			return PlanItem{}, fmt.Errorf("plan %q step %q: poll-until.timeout is required", planName, stepName)
		}
		timeout := time.Duration(*ri.PollUntil.Timeout)
		if timeout <= 0 || timeout > maxPollTimeout {
			return PlanItem{}, fmt.Errorf("plan %q step %q: poll-until.timeout must be > 0 and <= %s (got %s)", planName, stepName, maxPollTimeout, timeout)
		}
		interval := DefaultPollInterval
		if ri.PollUntil.Interval != nil {
			interval = time.Duration(*ri.PollUntil.Interval)
			if interval < minPollInterval || interval > maxPollTimeout {
				return PlanItem{}, fmt.Errorf("plan %q step %q: poll-until.interval must be between %s and %s (got %s)", planName, stepName, minPollInterval, maxPollTimeout, interval)
			}
		}
		for _, r := range ri.PollUntil.WantStatus {
			if r.Min < 100 || r.Max > 599 || r.Min > r.Max {
				return PlanItem{}, fmt.Errorf("plan %q step %q: invalid poll-until.want-status range %d-%d", planName, stepName, r.Min, r.Max)
			}
		}
		for j, wb := range ri.PollUntil.WantBody {
			if wb.Contains == "" && wb.NotContains == "" {
				return PlanItem{}, fmt.Errorf("plan %q step %q: poll-until.want-body[%d] must specify contains or not-contains", planName, stepName, j)
			}
		}
		for j, ej := range ri.PollUntil.WantJSON {
			if strings.TrimSpace(ej.Path) == "" {
				return PlanItem{}, fmt.Errorf("plan %q step %q: poll-until.want-json[%d] path must not be empty", planName, stepName, j)
			}
			if ej.Exists != nil && !*ej.Exists && ej.hasPositiveMatcher() {
				return PlanItem{}, fmt.Errorf("plan %q step %q: poll-until.want-json[%d] %q cannot combine \"exists: false\" with positive value matchers", planName, stepName, j, ej.Path)
			}
		}
		pollCfg = &PlanPoll{
			Timeout:    timeout,
			Interval:   &interval,
			WantStatus: ri.PollUntil.WantStatus,
			WantJSON:   ri.PollUntil.WantJSON,
			WantBody:   ri.PollUntil.WantBody,
		}
	}

	grpcMethod := ""
	if ri.GRPCMethod != "" {
		validated, err := validateGRPCMethod(ri.GRPCMethod)
		if err != nil {
			return PlanItem{}, fmt.Errorf("plan %q step %q: grpc-method: %w", planName, stepName, err)
		}
		grpcMethod = validated
	}

	wantGRPCCode := ""
	if strings.TrimSpace(ri.WantGRPCCode) != "" {
		canon, ok := canonicalGRPCCode(ri.WantGRPCCode)
		if !ok {
			return PlanItem{}, fmt.Errorf("plan %q step %q: invalid want-grpc-code %q", planName, stepName, ri.WantGRPCCode)
		}
		wantGRPCCode = canon
	}

	var grpcBody any
	if ri.GRPCBody != nil {
		expanded, err := expandEnvAny(ri.GRPCBody, 0)
		if err != nil {
			return PlanItem{}, fmt.Errorf("plan %q step %q: grpc-body: %w", planName, stepName, err)
		}
		grpcBody = expanded
	}

	var grpcMetadata []PlanHeader
	if len(ri.GRPCMetadata) > 0 {
		grpcMetadata = make([]PlanHeader, len(ri.GRPCMetadata))
		for j, md := range ri.GRPCMetadata {
			if strings.TrimSpace(md.Key) == "" {
				return PlanItem{}, fmt.Errorf("plan %q step %q: grpc-metadata[%d] key must not be empty", planName, stepName, j)
			}
			if hasControlChars(md.Key) {
				return PlanItem{}, fmt.Errorf("plan %q step %q: grpc-metadata[%d] key must not contain CR, LF, or NUL", planName, stepName, j)
			}
			if strings.IndexFunc(md.Key, unicode.IsSpace) >= 0 {
				return PlanItem{}, fmt.Errorf("plan %q step %q: grpc-metadata[%d] key must not contain whitespace", planName, stepName, j)
			}
			if strings.HasPrefix(md.Key, ":") {
				return PlanItem{}, fmt.Errorf("plan %q step %q: grpc-metadata[%d] key %q must not start with ':'", planName, stepName, j, md.Key)
			}
			if strings.EqualFold(md.Key, "host") {
				return PlanItem{}, fmt.Errorf("plan %q step %q: grpc-metadata[%d] cannot override Host metadata", planName, stepName, j)
			}
			val, err := expandEnvStrict(md.Value)
			if err != nil {
				return PlanItem{}, fmt.Errorf("plan %q step %q: grpc-metadata[%d] %q: %w", planName, stepName, j, md.Key, err)
			}
			if hasControlChars(val) {
				return PlanItem{}, fmt.Errorf("plan %q step %q: grpc-metadata[%d] %q value must not contain CR, LF, or NUL", planName, stepName, j, md.Key)
			}
			grpcMetadata[j] = PlanHeader{Key: md.Key, Value: val}
		}
	}

	var wsWait *time.Duration
	if ri.WSWait != nil {
		d := time.Duration(*ri.WSWait)
		if d < 0 {
			return PlanItem{}, fmt.Errorf("plan %q step %q: ws-wait must not be negative", planName, stepName)
		}
		wsWait = &d
	}

	if ri.SSEEvents < 0 {
		return PlanItem{}, fmt.Errorf("plan %q step %q: sse-events must be >= 0, got %d", planName, stepName, ri.SSEEvents)
	}

	var sseDuration *time.Duration
	if ri.SSEDuration != nil {
		d := time.Duration(*ri.SSEDuration)
		if d < 0 {
			return PlanItem{}, fmt.Errorf("plan %q step %q: sse-duration must not be negative", planName, stepName)
		}
		sseDuration = &d
	}

	wsSend := ri.WSSend
	if wsSend != "" {
		expanded, err := expandEnvStrict(wsSend)
		if err != nil {
			return PlanItem{}, fmt.Errorf("plan %q step %q: ws-send: %w", planName, stepName, err)
		}
		wsSend = expanded
	}

	var mcpArgs map[string]any
	if ri.MCPArgs != nil {
		expanded, err := expandEnvMap(ri.MCPArgs, 0)
		if err != nil {
			return PlanItem{}, fmt.Errorf("plan %q step %q: mcp-args: %w", planName, stepName, err)
		}
		mcpArgs = expanded
	}

	var rpcParams any
	if ri.RPCParams != nil {
		expanded, err := expandEnvAny(ri.RPCParams, 0)
		if err != nil {
			return PlanItem{}, fmt.Errorf("plan %q step %q: rpc-params: %w", planName, stepName, err)
		}
		rpcParams = expanded
	}

	probeItem := PlanItem{
		Protocol:    itemProto,
		MCPMethod:   ri.MCPMethod,
		MCPTool:     ri.MCPTool,
		RPCMethod:   ri.RPCMethod,
		WSSend:      wsSend,
		WSExpect:    ri.WSExpect,
		WSClose:     ri.WSClose,
		SSEEvents:   ri.SSEEvents,
		SSEDuration: sseDuration,
		WantEvent:   ri.WantEvent,
		GRPCMethod:  grpcMethod,
	}
	stepProto := probeItem.EffectiveProtocol(planProto, "http")

	if stepProto == "http" {
		if strings.TrimSpace(ri.Path) == "" || !validateStepPath(hit, ri.Path) {
			return PlanItem{}, fmt.Errorf("plan %q step %q: path %q must stay on %s", planName, stepName, ri.Path, discovery.SafeURL(hit))
		}
	} else if strings.TrimSpace(ri.Path) != "" {
		if !validateStepPath(hit, ri.Path) {
			return PlanItem{}, fmt.Errorf("plan %q step %q: path %q must stay on %s", planName, stepName, ri.Path, discovery.SafeURL(hit))
		}
	}

	method := strings.ToUpper(strings.TrimSpace(ri.Method))
	if method == "" {
		method = http.MethodGet
	}
	if !allowedMethods[method] {
		return PlanItem{}, fmt.Errorf("plan %q step %q: unsupported HTTP method %q", planName, stepName, ri.Method)
	}

	var chill *time.Duration
	if ri.Chill != nil {
		d := time.Duration(*ri.Chill)
		if d < 0 {
			return PlanItem{}, fmt.Errorf("plan %q step %q: chill must not be negative", planName, stepName)
		}
		chill = &d
	}

	if ri.WithBody != nil && ri.Body != nil {
		return PlanItem{}, fmt.Errorf("plan %q step %q: with-body and body are mutually exclusive", planName, stepName)
	}
	if ri.Multipart != nil && (ri.WithBody != nil || ri.Body != nil) {
		return PlanItem{}, fmt.Errorf("plan %q step %q: multipart, body, and with-body are mutually exclusive", planName, stepName)
	}

	var multipart []MultipartField
	if ri.Multipart != nil {
		if len(*ri.Multipart) == 0 {
			return PlanItem{}, fmt.Errorf("plan %q step %q: multipart must contain at least 1 field", planName, stepName)
		}
		if len(*ri.Multipart) > MaxMultipartFields {
			return PlanItem{}, fmt.Errorf("plan %q step %q: multipart cannot exceed %d fields (got %d)", planName, stepName, MaxMultipartFields, len(*ri.Multipart))
		}
		multipart = make([]MultipartField, len(*ri.Multipart))
		var totalMultipartBytes int64
		for j, rm := range *ri.Multipart {
			if strings.TrimSpace(rm.Name) == "" {
				return PlanItem{}, fmt.Errorf("plan %q step %q: multipart[%d] name must not be empty", planName, stepName, j)
			}
			if hasControlChars(rm.Name) {
				return PlanItem{}, fmt.Errorf("plan %q step %q: multipart[%d] name must not contain CR, LF, or NUL", planName, stepName, j)
			}
			if hasControlChars(rm.Filename) {
				return PlanItem{}, fmt.Errorf("plan %q step %q: multipart[%d] %q filename must not contain CR, LF, or NUL", planName, stepName, j, rm.Name)
			}
			if hasControlChars(rm.ContentType) {
				return PlanItem{}, fmt.Errorf("plan %q step %q: multipart[%d] %q content-type must not contain CR, LF, or NUL", planName, stepName, j, rm.Name)
			}
			if rm.Bytes < 0 {
				return PlanItem{}, fmt.Errorf("plan %q step %q: multipart[%d] %q bytes must be >= 0", planName, stepName, j, rm.Name)
			}
			if rm.Bytes > MaxMultipartFileBytes {
				return PlanItem{}, fmt.Errorf("plan %q step %q: multipart[%d] %q bytes exceeds maximum of %d", planName, stepName, j, rm.Name, MaxMultipartFileBytes)
			}
			sources := 0
			if rm.Value != nil {
				sources++
			}
			if rm.File != "" {
				sources++
			}
			if rm.Bytes > 0 {
				sources++
			}
			if sources != 1 {
				return PlanItem{}, fmt.Errorf("plan %q step %q: multipart[%d] %q must specify exactly one of value, file, or bytes", planName, stepName, j, rm.Name)
			}
			var val string
			if rm.Value != nil {
				expanded, err := expandEnvStrict(*rm.Value)
				if err != nil {
					return PlanItem{}, fmt.Errorf("plan %q step %q: multipart[%d] %q: %w", planName, stepName, j, rm.Name, err)
				}
				val = expanded
			}
			if rm.File != "" {
				if hasControlChars(rm.File) {
					return PlanItem{}, fmt.Errorf("plan %q step %q: multipart[%d] %q file must not contain CR, LF, or NUL", planName, stepName, j, rm.Name)
				}
				if !filepath.IsAbs(rm.File) {
					if _, err := validateRelativePathLexical(rm.File); err != nil {
						return PlanItem{}, fmt.Errorf("plan %q step %q: multipart[%d] %q: %w", planName, stepName, j, rm.Name, err)
					}
				}
			}
			valBytes := int64(len(val))
			if valBytes > MaxMultipartBodyBytes-totalMultipartBytes {
				return PlanItem{}, fmt.Errorf("plan %q step %q: multipart total payload exceeds maximum of %d bytes", planName, stepName, MaxMultipartBodyBytes)
			}
			totalMultipartBytes += valBytes
			if rm.Bytes > MaxMultipartBodyBytes-totalMultipartBytes {
				return PlanItem{}, fmt.Errorf("plan %q step %q: multipart total payload exceeds maximum of %d bytes", planName, stepName, MaxMultipartBodyBytes)
			}
			totalMultipartBytes += rm.Bytes
			multipart[j] = MultipartField{
				Name:        rm.Name,
				Value:       val,
				File:        rm.File,
				Filename:    rm.Filename,
				ContentType: rm.ContentType,
				Bytes:       rm.Bytes,
			}
		}
	}

	// Validate and env-expand with-cookies.
	var withCookies []PlanCookie
	if len(ri.WithCookies) > 0 {
		withCookies = make([]PlanCookie, len(ri.WithCookies))
		for j, c := range ri.WithCookies {
			if strings.TrimSpace(c.Name) == "" {
				return PlanItem{}, fmt.Errorf("plan %q step %q: with-cookies[%d] name must not be empty", planName, stepName, j)
			}
			if hasControlChars(c.Name) {
				return PlanItem{}, fmt.Errorf("plan %q step %q: with-cookies[%d] name must not contain CR, LF, or NUL", planName, stepName, j)
			}
			val, err := expandEnvStrict(c.Value)
			if err != nil {
				return PlanItem{}, fmt.Errorf("plan %q step %q: with-cookies[%d] %q: %w", planName, stepName, j, c.Name, err)
			}
			if hasControlChars(val) {
				return PlanItem{}, fmt.Errorf("plan %q step %q: with-cookies[%d] %q value must not contain CR, LF, or NUL", planName, stepName, j, c.Name)
			}
			withCookies[j] = PlanCookie{Name: c.Name, Value: val}
		}
	}

	// Validate and env-expand with-headers.
	var withHeaders []PlanHeader
	if len(ri.WithHeaders) > 0 {
		withHeaders = make([]PlanHeader, len(ri.WithHeaders))
		for j, h := range ri.WithHeaders {
			if strings.TrimSpace(h.Key) == "" {
				return PlanItem{}, fmt.Errorf("plan %q step %q: with-headers[%d] key must not be empty", planName, stepName, j)
			}
			if hasControlChars(h.Key) {
				return PlanItem{}, fmt.Errorf("plan %q step %q: with-headers[%d] key must not contain CR, LF, or NUL", planName, stepName, j)
			}
			if strings.EqualFold(strings.TrimSpace(h.Key), "Host") {
				return PlanItem{}, fmt.Errorf("plan %q step %q: with-headers[%d] cannot override Host header", planName, stepName, j)
			}
			val, err := expandEnvStrict(h.Value)
			if err != nil {
				return PlanItem{}, fmt.Errorf("plan %q step %q: with-headers[%d] %q: %w", planName, stepName, j, h.Key, err)
			}
			if hasControlChars(val) {
				return PlanItem{}, fmt.Errorf("plan %q step %q: with-headers[%d] %q value must not contain CR, LF, or NUL", planName, stepName, j, h.Key)
			}
			withHeaders[j] = PlanHeader{Key: h.Key, Value: val}
		}
	}

	// Validate and env-expand with-body or body.
	var withBody []PlanBody
	if ri.WithBody != nil && len(*ri.WithBody) > 0 {
		withBody = make([]PlanBody, len(*ri.WithBody))
		for j, b := range *ri.WithBody {
			if strings.TrimSpace(b.Key) == "" {
				return PlanItem{}, fmt.Errorf("plan %q step %q: with-body[%d] key must not be empty", planName, stepName, j)
			}
			val, err := expandEnvStrict(b.Value)
			if err != nil {
				return PlanItem{}, fmt.Errorf("plan %q step %q: with-body[%d] %q: %w", planName, stepName, j, b.Key, err)
			}
			withBody[j] = PlanBody{Key: b.Key, Value: val}
		}
	}

	var rawBody string
	if ri.Body != nil {
		expanded, err := expandEnvStrict(*ri.Body)
		if err != nil {
			return PlanItem{}, fmt.Errorf("plan %q step %q: body: %w", planName, stepName, err)
		}
		rawBody = expanded
	}

	// Validate want-status ranges.
	for _, r := range ri.WantStatus {
		if r.Min < 100 || r.Max > 599 || r.Min > r.Max {
			return PlanItem{}, fmt.Errorf("plan %q step %q: invalid want-status range %d-%d", planName, stepName, r.Min, r.Max)
		}
	}

	// Validate want-headers.
	for j, h := range ri.WantHeaders {
		if strings.TrimSpace(h.Key) == "" {
			return PlanItem{}, fmt.Errorf("plan %q step %q: want-headers[%d] key must not be empty", planName, stepName, j)
		}
		if hasControlChars(h.Key) {
			return PlanItem{}, fmt.Errorf("plan %q step %q: want-headers[%d] key must not contain CR, LF, or NUL", planName, stepName, j)
		}
	}

	// Validate want-cookies.
	for j, c := range ri.WantCookies {
		if strings.TrimSpace(c.Name) == "" {
			return PlanItem{}, fmt.Errorf("plan %q step %q: want-cookies[%d] name must not be empty", planName, stepName, j)
		}
		if hasControlChars(c.Name) {
			return PlanItem{}, fmt.Errorf("plan %q step %q: want-cookies[%d] name must not contain CR, LF, or NUL", planName, stepName, j)
		}
		if c.Value != "" && c.Is != "" {
			return PlanItem{}, fmt.Errorf("plan %q step %q: want-cookies[%d] %q cannot set both \"value\" and \"is\"", planName, stepName, j, c.Name)
		}
		if c.Absent && c.hasAnyMatcher() {
			return PlanItem{}, fmt.Errorf("plan %q step %q: want-cookies[%d] %q cannot combine \"absent: true\" with value matchers", planName, stepName, j, c.Name)
		}
	}

	// Validate want-body.
	for j, b := range ri.WantBody {
		if b.Contains == "" && b.NotContains == "" {
			return PlanItem{}, fmt.Errorf("plan %q step %q: want-body[%d] must specify contains or not-contains", planName, stepName, j)
		}
	}

	// Validate want-selectors.
	for _, sel := range ri.WantSelectors {
		if !simpleSelector.MatchString(sel) {
			return PlanItem{}, fmt.Errorf("plan %q step %q: selector %q must be a tag, #id or .class", planName, stepName, sel)
		}
	}

	// Validate and pre-compile extract rules.
	var extracts []PlanExtract
	if len(ri.Extract) > 0 {
		extracts = make([]PlanExtract, len(ri.Extract))
		for j, ex := range ri.Extract {
			if !isEnvVarName(ex.Name) {
				return PlanItem{}, fmt.Errorf("plan %q step %q: extract[%d] name %q must match [A-Za-z_][A-Za-z0-9_]*", planName, stepName, j, ex.Name)
			}
			sources := 0
			if ex.Header != "" {
				sources++
			}
			if ex.JSON != "" {
				sources++
			}
			if ex.Regex != "" {
				sources++
			}
			if sources != 1 {
				return PlanItem{}, fmt.Errorf("plan %q step %q: extract[%d] %q must specify exactly one of header, json, or regex", planName, stepName, j, ex.Name)
			}
			if ex.Header != "" {
				if strings.TrimSpace(ex.Header) == "" {
					return PlanItem{}, fmt.Errorf("plan %q step %q: extract[%d] %q header must not be empty", planName, stepName, j, ex.Name)
				}
				if hasControlChars(ex.Header) {
					return PlanItem{}, fmt.Errorf("plan %q step %q: extract[%d] %q header must not contain CR, LF, or NUL", planName, stepName, j, ex.Name)
				}
			}
			if ex.JSON != "" {
				if strings.TrimSpace(ex.JSON) == "" || hasEmptyPathSegment(ex.JSON) {
					return PlanItem{}, fmt.Errorf("plan %q step %q: extract[%d] %q invalid json path %q", planName, stepName, j, ex.Name, ex.JSON)
				}
			}
			var compiled *regexp.Regexp
			if ex.Regex != "" {
				re, err := regexp.Compile(ex.Regex)
				if err != nil {
					return PlanItem{}, fmt.Errorf("plan %q step %q: extract[%d] %q invalid regex: %w", planName, stepName, j, ex.Name, err)
				}
				compiled = re
			}
			extracts[j] = PlanExtract{
				Name:     ex.Name,
				Header:   ex.Header,
				JSON:     ex.JSON,
				Regex:    ex.Regex,
				Optional: ex.Optional,
				re:       compiled,
			}
		}
	}

	// Validate want-json.
	for j, ej := range ri.WantJSON {
		if strings.TrimSpace(ej.Path) == "" {
			return PlanItem{}, fmt.Errorf("plan %q step %q: want-json[%d] path must not be empty", planName, stepName, j)
		}
		if ej.Exists != nil && !*ej.Exists && ej.hasPositiveMatcher() {
			return PlanItem{}, fmt.Errorf("plan %q step %q: want-json[%d] %q cannot combine \"exists: false\" with positive value matchers", planName, stepName, j, ej.Path)
		}
	}

	return PlanItem{
		Name:            stepName,
		Path:            ri.Path,
		Method:          method,
		Protocol:        itemProto,
		If:              ri.If,
		Chill:           chill,
		FollowRedirects: ri.FollowRedirects,
		StopOnFail:      ri.StopOnFail,
		Retry:           retryCfg,
		PollUntil:       pollCfg,
		WithCookies:     withCookies,
		WithHeaders:     withHeaders,
		WithBody:        withBody,
		Body:            rawBody,
		Multipart:       multipart,
		WantStatus:      ri.WantStatus,
		WantHeaders:     ri.WantHeaders,
		WantCookies:     ri.WantCookies,
		WantBody:        ri.WantBody,
		WantContentType: ri.WantContentType,
		WantTitle:       ri.WantTitle,
		WantSelectors:   ri.WantSelectors,
		Extract:         extracts,
		WantJSON:        ri.WantJSON,
		MCPMethod:       ri.MCPMethod,
		MCPTool:         ri.MCPTool,
		MCPArgs:         mcpArgs,
		RPCMethod:       ri.RPCMethod,
		RPCParams:       rpcParams,
		WSSend:          wsSend,
		WSExpect:        ri.WSExpect,
		WSWait:          wsWait,
		WSClose:         ri.WSClose,
		SSEEvents:       ri.SSEEvents,
		SSEDuration:     sseDuration,
		WantEvent:       ri.WantEvent,
		GRPCMethod:      grpcMethod,
		GRPCBody:        grpcBody,
		GRPCMetadata:    grpcMetadata,
		WantGRPCCode:    wantGRPCCode,
	}, nil
}

// --- Shared YAML & string helpers ---

func derefAlias(node *yaml.Node) *yaml.Node {
	for depth := 0; node != nil && node.Kind == yaml.AliasNode && depth < 16; depth++ {
		node = node.Alias
	}
	return node
}

func nodeLine(node *yaml.Node) int {
	if node == nil {
		return 0
	}
	return node.Line
}

func scalarToString(node *yaml.Node, field string) (string, error) {
	node = derefAlias(node)
	if node == nil || node.Kind != yaml.ScalarNode {
		return "", fmt.Errorf("line %d: field %q must be a scalar value", nodeLine(node), field)
	}
	if node.Tag == "!!null" {
		return "", nil
	}
	return node.Value, nil
}

func decodePairNode(node *yaml.Node, canonicalKey, aliasKey string) (string, string, error) {
	node = derefAlias(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return "", "", fmt.Errorf("line %d: entry must be a mapping with %q and \"value\"", nodeLine(node), canonicalKey)
	}
	var keyVal, val string
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		kNode := derefAlias(node.Content[i])
		vNode := derefAlias(node.Content[i+1])
		k, err := scalarToString(kNode, canonicalKey)
		if err != nil {
			return "", "", err
		}
		if seen[k] {
			return "", "", fmt.Errorf("line %d: duplicate field %q", kNode.Line, k)
		}
		seen[k] = true
		switch k {
		case canonicalKey, aliasKey:
			s, err := scalarToString(vNode, k)
			if err != nil {
				return "", "", err
			}
			keyVal = s
		case "value":
			s, err := scalarToString(vNode, "value")
			if err != nil {
				return "", "", err
			}
			val = s
		default:
			return "", "", fmt.Errorf("line %d: unknown field %q (allowed: %q, %q, \"value\")", kNode.Line, k, canonicalKey, aliasKey)
		}
	}
	if seen[canonicalKey] && seen[aliasKey] {
		return "", "", fmt.Errorf("line %d: cannot set both %q and %q on the same entry", node.Line, canonicalKey, aliasKey)
	}
	return keyVal, val, nil
}

func hasControlChars(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

// expandEnvStrict expands ${ENV_VAR} references matching
// \$\{([A-Za-z_][A-Za-z0-9_]*)\} and unescapes $$ to a literal $.
// It fails closed naming the missing variable (never printing values) if any
// referenced variable is unset.
func expandEnvStrict(s string) (string, error) {
	if !strings.ContainsRune(s, '$') {
		return s, nil
	}
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		if s[i] != '$' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if i+1 < n && s[i+1] == '$' {
			b.WriteByte('$')
			i += 2
			continue
		}
		if i+2 < n && s[i+1] == '{' {
			if closeRel := strings.IndexByte(s[i+2:], '}'); closeRel > 0 {
				name := s[i+2 : i+2+closeRel]
				if isEnvVarName(name) {
					val, ok := os.LookupEnv(name)
					if !ok {
						return "", fmt.Errorf("environment variable %s is not set", name)
					}
					b.WriteString(val)
					i += 2 + closeRel + 1
					continue
				}
			}
		}
		b.WriteByte('$')
		i++
	}
	return b.String(), nil
}

func isEnvVarName(s string) bool {
	if len(s) == 0 {
		return false
	}
	c0 := s[0]
	if !((c0 >= 'A' && c0 <= 'Z') || (c0 >= 'a' && c0 <= 'z') || c0 == '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func normalizeProtocol(p string) string {
	return strings.ToLower(strings.TrimSpace(p))
}

func resolveBaseHit(hit string) (string, error) {
	raw := strings.TrimSpace(hit)
	if raw == "" {
		return "", nil
	}
	if strings.Contains(raw, ",") {
		targets, err := discovery.ParseTargets(raw)
		if err != nil {
			return "", err
		}
		if len(targets) == 0 {
			return "", errors.New("no valid targets")
		}
		return targets[0], nil
	}
	return raw, nil
}

func validateStepPath(baseHit, rawPath string) bool {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || hasControlChars(trimmed) {
		return false
	}
	if !strings.Contains(trimmed, "{{") {
		return discovery.ResolveURL(baseHit, trimmed) != ""
	}
	// Dynamic runtime template path containing {{var}} (or \{{).
	// Reject protocol-relative prefixes, leading backslashes, and leading
	// template placeholders that could escape origin at runtime (S9).
	if strings.HasPrefix(trimmed, "//") ||
		strings.HasPrefix(trimmed, "\\") ||
		strings.HasPrefix(trimmed, "/\\") ||
		strings.HasPrefix(trimmed, "{{") {
		return false
	}
	if schemeIdx := strings.Index(trimmed, "://"); schemeIdx >= 0 {
		delimBefore := strings.IndexAny(trimmed[:schemeIdx], "/?#")
		if delimBefore < 0 {
			authRest := trimmed[schemeIdx+3:]
			authEnd := strings.IndexAny(authRest, "/?#")
			authPrefix := trimmed
			if authEnd >= 0 {
				authPrefix = trimmed[:schemeIdx+3+authEnd]
			}
			if strings.Contains(authPrefix, "{{") || strings.Contains(authPrefix, "\\") {
				return false
			}
		}
	} else {
		prefixEnd := strings.IndexAny(trimmed, "/?#")
		prefix := trimmed
		if prefixEnd >= 0 {
			prefix = trimmed[:prefixEnd]
		}
		if strings.Contains(prefix, ":") {
			return false
		}
	}
	substituted := substituteRuntimeVars(trimmed)
	return discovery.ResolveURL(baseHit, substituted) != ""
}

func substituteRuntimeVars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		if s[i] == '\\' && i+2 < n && s[i+1] == '{' && s[i+2] == '{' {
			b.WriteString("lit")
			i += 3
			continue
		}
		if s[i] == '{' && i+1 < n && s[i+1] == '{' {
			if closeIdx, ok := findTemplateClose(s, i+2); ok {
				inner := strings.TrimSpace(s[i+2 : closeIdx])
				if inner != "" && !strings.Contains(inner, "{{") && !hasControlChars(inner) {
					b.WriteString("var")
					i = closeIdx + 2
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func validateGRPCMethod(raw string) (string, error) {
	m := strings.TrimSpace(raw)
	if m == "" {
		return "", errors.New("must not be empty")
	}
	if hasControlChars(m) || strings.ContainsAny(m, " \t") {
		return "", errors.New("must not contain whitespace or control characters")
	}
	trimmed := strings.TrimPrefix(m, "/")
	svc, meth, ok := strings.Cut(trimmed, "/")
	if !ok || svc == "" || meth == "" || strings.Contains(meth, "/") {
		return "", fmt.Errorf("invalid gRPC method %q (expected Service/Method)", m)
	}
	if strings.HasPrefix(svc, ".") || strings.HasSuffix(svc, ".") || strings.Contains(svc, "..") {
		return "", fmt.Errorf("invalid gRPC service name in %q", m)
	}
	return m, nil
}

func canonicalGRPCCode(raw string) (string, bool) {
	key := strings.ToUpper(strings.TrimSpace(raw))
	if key == "" {
		return "", false
	}
	canon, ok := canonicalGRPCCodes[key]
	return canon, ok
}

func hasEmptyPathSegment(p string) bool {
	if p == "" {
		return true
	}
	for _, seg := range strings.Split(p, ".") {
		if seg == "" {
			return true
		}
	}
	return false
}

func expandEnvMap(m map[string]any, depth int) (map[string]any, error) {
	if depth > maxNestingDepth {
		return nil, fmt.Errorf("nested value exceeds maximum depth of %d", maxNestingDepth)
	}
	if m == nil {
		return nil, nil
	}
	out := make(map[string]any, len(m))
	for k, elem := range m {
		val, err := expandEnvAny(elem, depth+1)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", k, err)
		}
		out[k] = val
	}
	return out, nil
}

func expandEnvAny(v any, depth int) (any, error) {
	if depth > maxNestingDepth {
		return nil, fmt.Errorf("nested value exceeds maximum depth of %d", maxNestingDepth)
	}
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		return expandEnvStrict(x)
	case map[string]any:
		return expandEnvMap(x, depth)
	case map[any]any:
		if x == nil {
			return nil, nil
		}
		out := make(map[any]any, len(x))
		for k, elem := range x {
			val, err := expandEnvAny(elem, depth+1)
			if err != nil {
				return nil, err
			}
			out[k] = val
		}
		return out, nil
	case []any:
		if x == nil {
			return nil, nil
		}
		out := make([]any, len(x))
		for i, elem := range x {
			val, err := expandEnvAny(elem, depth+1)
			if err != nil {
				return nil, fmt.Errorf("index %d: %w", i, err)
			}
			out[i] = val
		}
		return out, nil
	default:
		return v, nil
	}
}
