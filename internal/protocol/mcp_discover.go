package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
)

const (
	maxSchemaDepth      = 8
	maxSchemaProperties = 128
	maxSynthStringLen   = 128
	maxSynthArrayItems  = 8
	maxHarvestProjects  = 64
	maxDiscoverRes      = 32
)

// MCPToolCall describes one runnable MCP operation discovered and verified
// against a live server. Args are excluded from JSON reports so runtime hints
// or domain values are not exposed accidentally.
type MCPToolCall struct {
	Method      string         `json:"method"`
	Tool        string         `json:"tool,omitempty"`
	ResourceURI string         `json:"resource_uri,omitempty"`
	Args        map[string]any `json:"-"`
	Weight      float64        `json:"weight"`
}

// MCPSkippedTool explains why a discovered MCP tool was excluded from the
// runnable workload.
type MCPSkippedTool struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// MCPWorkload captures the result of auto-discovering and probing an MCP
// server's callable surface.
type MCPWorkload struct {
	Server     MCPServerInfo    `json:"server"`
	Transport  string           `json:"transport"`
	Discovered []string         `json:"discovered"`
	Kept       []MCPToolCall    `json:"kept"`
	Skipped    []MCPSkippedTool `json:"skipped,omitempty"`
}

// MCPDiscoverOptions tunes safety filtering, argument seeding, and optional
// resource discovery in DiscoverMCPWorkload.
type MCPDiscoverOptions struct {
	AllowedTools     []string
	ArgHints         map[string]string
	AllowWrites      bool
	IncludeResources bool
}

var mutatingWordTokens = map[string]bool{
	"delete":  true,
	"remove":  true,
	"drop":    true,
	"destroy": true,
	"write":   true,
	"create":  true,
	"update":  true,
	"patch":   true,
	"put":     true,
	"exec":    true,
	"execute": true,
	"shell":   true,
	"bash":    true,
	"revoke":  true,
	"ban":     true,
	"kill":    true,
	"publish": true,
	"reset":   true,
	"mutate":  true,
}

var mutatingPrefixPatterns = []string{
	"propose_",
	"run_",
	"send_",
	"set_",
}

// IsMutatingTool reports whether an MCP tool should be treated as mutating or
// potentially destructive based on its annotations and conservative name rules.
//
// Honors destructiveHint == true, readOnlyHint == false, and conservative
// mutating name patterns (delete, remove, drop, destroy, write, create, update,
// patch, put, propose_, exec, run_, shell, bash, revoke, ban, kill, send_,
// publish, reset, mutate, set_).
func IsMutatingTool(name string, readOnlyHint *bool, destructiveHint *bool) (bool, string) {
	if destructiveHint != nil && *destructiveHint {
		return true, "destructiveHint is true"
	}
	if readOnlyHint != nil && !*readOnlyHint {
		return true, "readOnlyHint is false"
	}

	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false, ""
	}

	for _, pat := range mutatingPrefixPatterns {
		if strings.HasPrefix(lower, pat) || strings.Contains(lower, "_"+pat) || strings.Contains(lower, "-"+pat) {
			return true, fmt.Sprintf("name matches mutating pattern %q", pat)
		}
	}

	tokens := splitIdentifierTokens(name)
	for _, tok := range tokens {
		if mutatingWordTokens[tok] {
			return true, fmt.Sprintf("name matches mutating token %q", tok)
		}
		switch tok {
		case "propose", "run", "send", "set":
			if len(tokens) > 1 {
				return true, fmt.Sprintf("name matches mutating verb %q", tok)
			}
		}
	}

	return false, ""
}

func splitIdentifierTokens(name string) []string {
	var tokens []string
	var cur strings.Builder
	runes := []rune(strings.TrimSpace(name))

	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, strings.ToLower(cur.String()))
			cur.Reset()
		}
	}

	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if i > 0 && unicode.IsUpper(r) && cur.Len() > 0 {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				flush()
			}
		}
		cur.WriteRune(r)
	}
	flush()
	return tokens
}

type rawJSONSchema struct {
	Type       json.RawMessage          `json:"type"`
	Properties map[string]rawJSONSchema `json:"properties"`
	Required   []string                 `json:"required"`
	Enum       []any                    `json:"enum"`
	Const      json.RawMessage          `json:"const"`
	Default    json.RawMessage          `json:"default"`
	Examples   []any                    `json:"examples"`
	Items      *rawJSONSchema           `json:"items"`
	Minimum    *float64                 `json:"minimum"`
	Maximum    *float64                 `json:"maximum"`
	MinLength  *int                     `json:"minLength"`
	MaxLength  *int                     `json:"maxLength"`
	MinItems   *int                     `json:"minItems"`
	Format     string                   `json:"format"`
	AnyOf      []rawJSONSchema          `json:"anyOf"`
	OneOf      []rawJSONSchema          `json:"oneOf"`
}

// SynthesizeArgs constructs a valid argument map for an MCP tool's JSON Schema
// inputSchema. It populates every required property, any property matching
// hints, and optional repo/project properties when hints or harvested projects
// provide a value.
//
// Returns (args, true) when valid arguments were synthesized, or (nil, false)
// when schema is malformed or contains unsatisfiable constraints. Bounds
// recursion depth, string length, and array length against hostile schemas.
func SynthesizeArgs(schema json.RawMessage, hints map[string]string, projects []string) (map[string]any, bool) {
	trimmed := bytes.TrimSpace(schema)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]any{}, true
	}

	var root rawJSONSchema
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return nil, false
	}

	lowerHints := make(map[string]string, len(hints))
	for k, v := range hints {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk != "" && v != "" {
			lowerHints[lk] = v
		}
	}

	return synthesizeObject(root, hints, lowerHints, projects, 0)
}

func synthesizeObject(
	schema rawJSONSchema,
	hints map[string]string,
	lowerHints map[string]string,
	projects []string,
	depth int,
) (map[string]any, bool) {
	if depth > maxSchemaDepth {
		return map[string]any{}, true
	}

	out := make(map[string]any)
	reqSet := make(map[string]bool, len(schema.Required))
	for _, r := range schema.Required {
		if r != "" {
			reqSet[r] = true
		}
	}

	// Deterministic iteration order over properties.
	propNames := make([]string, 0, len(schema.Properties))
	for k := range schema.Properties {
		propNames = append(propNames, k)
	}
	slices.Sort(propNames)
	if len(propNames) > maxSchemaProperties {
		propNames = propNames[:maxSchemaProperties]
	}

	for _, name := range propNames {
		prop := schema.Properties[name]
		required := reqSet[name]
		hintVal, hasHint := lookupHint(name, hints, lowerHints)
		wantProject := isProjectParam(name) && len(projects) > 0

		if !required && !hasHint && !wantProject {
			continue
		}
		val, ok := synthesizeValue(name, prop, hintVal, hasHint, hints, lowerHints, projects, depth+1)
		if !ok {
			if required {
				return nil, false
			}
			continue
		}
		out[name] = val
	}

	// Fill any required keys omitted from properties.
	for _, name := range schema.Required {
		if name == "" {
			continue
		}
		if _, exists := out[name]; exists {
			continue
		}
		hintVal, hasHint := lookupHint(name, hints, lowerHints)
		val, ok := synthesizeValue(name, rawJSONSchema{}, hintVal, hasHint, hints, lowerHints, projects, depth+1)
		if !ok {
			return nil, false
		}
		out[name] = val
	}

	return out, true
}

func synthesizeValue(
	propName string,
	schema rawJSONSchema,
	hintVal string,
	hasHint bool,
	hints map[string]string,
	lowerHints map[string]string,
	projects []string,
	depth int,
) (any, bool) {
	if depth > maxSchemaDepth {
		return "test", true
	}

	typ := primarySchemaType(schema.Type)

	// 1. Explicit caller hint takes top priority.
	if hasHint {
		if coerced, ok := coerceHintValue(hintVal, typ); ok {
			return coerced, true
		}
	}

	// 2. Harvested project ID for repo/project parameters.
	if isProjectParam(propName) && len(projects) > 0 && (typ == "" || typ == "string") {
		return projects[0], true
	}

	// 3. Schema const.
	if len(bytes.TrimSpace(schema.Const)) > 0 {
		var v any
		if json.Unmarshal(schema.Const, &v) == nil {
			return v, true
		}
	}

	// 4. Schema default.
	if len(bytes.TrimSpace(schema.Default)) > 0 && !bytes.Equal(bytes.TrimSpace(schema.Default), []byte("null")) {
		var v any
		if json.Unmarshal(schema.Default, &v) == nil {
			return v, true
		}
	}

	// 5. Schema enum.
	if len(schema.Enum) > 0 {
		return schema.Enum[0], true
	}

	// 6. Schema examples.
	if len(schema.Examples) > 0 {
		return schema.Examples[0], true
	}

	// 7. anyOf / oneOf union branches (prefer first non-null branch).
	if typ == "" {
		branches := schema.AnyOf
		if len(branches) == 0 {
			branches = schema.OneOf
		}
		for _, br := range branches {
			if primarySchemaType(br.Type) == "null" {
				continue
			}
			if v, ok := synthesizeValue(propName, br, hintVal, hasHint, hints, lowerHints, projects, depth+1); ok {
				return v, true
			}
		}
	}

	// 8. Safe typed defaults.
	switch typ {
	case "string", "":
		return synthesizeString(propName, schema)
	case "integer":
		return synthesizeInteger(schema)
	case "number":
		return synthesizeNumber(schema)
	case "boolean":
		return false, true
	case "array":
		return synthesizeArray(propName, schema, hints, lowerHints, projects, depth)
	case "object":
		return synthesizeObject(schema, hints, lowerHints, projects, depth)
	case "null":
		return nil, true
	default:
		return "test", true
	}
}

func primarySchemaType(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var single string
	if json.Unmarshal(trimmed, &single) == nil {
		return strings.ToLower(strings.TrimSpace(single))
	}
	var list []string
	if json.Unmarshal(trimmed, &list) == nil {
		for _, item := range list {
			t := strings.ToLower(strings.TrimSpace(item))
			if t != "" && t != "null" {
				return t
			}
		}
		if len(list) > 0 {
			return strings.ToLower(strings.TrimSpace(list[0]))
		}
	}
	return ""
}

func isProjectParam(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "repo", "repository", "project", "project_id", "projectid", "codebase", "workspace":
		return true
	default:
		return false
	}
}

func lookupHint(name string, hints map[string]string, lowerHints map[string]string) (string, bool) {
	if v, ok := hints[name]; ok && v != "" {
		return v, true
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	if v, ok := lowerHints[lower]; ok && v != "" {
		return v, true
	}
	if isProjectParam(lower) {
		for _, alias := range []string{"repo", "project", "project_id", "repository"} {
			if v, ok := lowerHints[alias]; ok && v != "" {
				return v, true
			}
		}
	}
	return "", false
}

func coerceHintValue(raw, typ string) (any, bool) {
	switch typ {
	case "integer":
		n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil {
			return nil, false
		}
		return n, true
	case "number":
		f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		return f, true
	case "boolean":
		b, err := strconv.ParseBool(strings.TrimSpace(raw))
		if err != nil {
			return nil, false
		}
		return b, true
	case "array":
		var arr []any
		if json.Unmarshal([]byte(raw), &arr) == nil {
			return arr, true
		}
		parts := strings.Split(raw, ",")
		out := make([]any, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				out = append(out, p)
			}
		}
		return out, true
	case "object":
		var obj map[string]any
		if json.Unmarshal([]byte(raw), &obj) == nil {
			return obj, true
		}
		return nil, false
	default:
		return raw, true
	}
}

func synthesizeString(propName string, schema rawJSONSchema) (string, bool) {
	minLen := 0
	if schema.MinLength != nil && *schema.MinLength > 0 {
		minLen = min(*schema.MinLength, maxSynthStringLen)
	}
	maxLen := maxSynthStringLen
	hasMax := false
	if schema.MaxLength != nil {
		if *schema.MaxLength < 0 {
			return "", false
		}
		maxLen = min(*schema.MaxLength, maxSynthStringLen)
		hasMax = true
	}
	if hasMax && minLen > maxLen {
		return "", false
	}

	var s string
	switch strings.ToLower(strings.TrimSpace(schema.Format)) {
	case "uuid":
		s = "00000000-0000-0000-0000-000000000000"
	case "date":
		s = "2026-01-01"
	case "date-time":
		s = "2026-01-01T00:00:00Z"
	case "uri", "url":
		s = "https://example.com"
	case "email":
		s = "probe@example.com"
	default:
		lower := strings.ToLower(strings.TrimSpace(propName))
		switch {
		case strings.Contains(lower, "query") || lower == "q" || strings.Contains(lower, "search") || strings.Contains(lower, "symbol") || strings.Contains(lower, "pattern"):
			s = "main"
		case strings.Contains(lower, "path") || strings.Contains(lower, "file"):
			s = "README.md"
		default:
			s = "test"
		}
	}

	if hasMax && len(s) > maxLen {
		s = s[:maxLen]
	}
	if len(s) < minLen {
		s += strings.Repeat("a", minLen-len(s))
	}
	return s, true
}

func synthesizeInteger(schema rawJSONSchema) (int64, bool) {
	if schema.Minimum != nil && (math.IsNaN(*schema.Minimum) || math.IsInf(*schema.Minimum, 0)) {
		return 0, false
	}
	if schema.Maximum != nil && (math.IsNaN(*schema.Maximum) || math.IsInf(*schema.Maximum, 0)) {
		return 0, false
	}
	if schema.Minimum != nil && schema.Maximum != nil && *schema.Minimum > *schema.Maximum {
		return 0, false
	}
	val := int64(1)
	if schema.Minimum != nil {
		minV := math.Ceil(*schema.Minimum)
		if minV > float64(math.MaxInt64/2) || minV < float64(math.MinInt64/2) {
			return 0, false
		}
		if int64(minV) > val {
			val = int64(minV)
		}
	}
	if schema.Maximum != nil {
		maxV := math.Floor(*schema.Maximum)
		if maxV > float64(math.MaxInt64/2) || maxV < float64(math.MinInt64/2) {
			return 0, false
		}
		if int64(maxV) < val {
			val = int64(maxV)
		}
		if schema.Minimum != nil && float64(val) < *schema.Minimum {
			return 0, false
		}
	}
	return val, true
}

func synthesizeNumber(schema rawJSONSchema) (float64, bool) {
	if schema.Minimum != nil && (math.IsNaN(*schema.Minimum) || math.IsInf(*schema.Minimum, 0)) {
		return 0, false
	}
	if schema.Maximum != nil && (math.IsNaN(*schema.Maximum) || math.IsInf(*schema.Maximum, 0)) {
		return 0, false
	}
	if schema.Minimum != nil && schema.Maximum != nil && *schema.Minimum > *schema.Maximum {
		return 0, false
	}
	val := 1.0
	if schema.Minimum != nil && *schema.Minimum > val {
		val = *schema.Minimum
	}
	if schema.Maximum != nil && *schema.Maximum < val {
		val = *schema.Maximum
	}
	return val, true
}

func synthesizeArray(
	propName string,
	schema rawJSONSchema,
	hints map[string]string,
	lowerHints map[string]string,
	projects []string,
	depth int,
) ([]any, bool) {
	count := 0
	if schema.MinItems != nil && *schema.MinItems > 0 {
		count = min(*schema.MinItems, maxSynthArrayItems)
	}
	if count == 0 {
		return []any{}, true
	}
	itemSchema := rawJSONSchema{}
	if schema.Items != nil {
		itemSchema = *schema.Items
	}
	out := make([]any, 0, count)
	for range count {
		elem, ok := synthesizeValue(propName, itemSchema, "", false, hints, lowerHints, projects, depth+1)
		if !ok {
			return nil, false
		}
		out = append(out, elem)
	}
	return out, true
}

// DiscoverMCPWorkload initializes client, enumerates tools (and optionally
// resources), auto-seeds project IDs via list_projects when available, filters
// mutating tools unless opts.AllowWrites or explicitly allowlisted, synthesizes
// arguments, and probes each candidate once.
//
// If the server exposes zero tools, DiscoverMCPWorkload falls back to
// tools/list (and ping when supported). If the server exposes tools but none
// pass probing, DiscoverMCPWorkload returns the populated MCPWorkload (with
// Discovered and Skipped reasons) alongside an error explaining why each tool
// was skipped.
func DiscoverMCPWorkload(ctx context.Context, client *MCPClient, opts MCPDiscoverOptions) (*MCPWorkload, error) {
	if ctx == nil {
		return nil, errors.New("mcp discover: nil context")
	}
	if client == nil {
		return nil, errors.New("mcp discover: nil client")
	}

	if _, err := client.Initialize(ctx); err != nil {
		return nil, fmt.Errorf("mcp discover initialize: %w", err)
	}

	workload := &MCPWorkload{
		Server:    client.ServerInfo(),
		Transport: client.Transport(),
	}

	listOut := client.CallRPC(ctx, "tools/list", map[string]any{}, false)
	if listOut.Err != nil {
		return nil, fmt.Errorf("mcp discover tools/list: %w", listOut.Err)
	}

	type toolAnnotation struct {
		ReadOnlyHint    *bool `json:"readOnlyHint,omitempty"`
		DestructiveHint *bool `json:"destructiveHint,omitempty"`
	}
	type mcpToolDef struct {
		Name        string          `json:"name"`
		InputSchema json.RawMessage `json:"inputSchema"`
		Annotations *toolAnnotation `json:"annotations,omitempty"`
	}
	var toolsPayload struct {
		Tools []mcpToolDef `json:"tools"`
	}
	if len(listOut.ResultJSON) > 0 {
		if err := json.Unmarshal(listOut.ResultJSON, &toolsPayload); err != nil {
			return nil, fmt.Errorf("mcp discover decode tools/list: %w", err)
		}
	}

	var listProjectsDef *mcpToolDef
	for i := range toolsPayload.Tools {
		t := &toolsPayload.Tools[i]
		if t.Name == "" {
			continue
		}
		workload.Discovered = append(workload.Discovered, t.Name)
		if listProjectsDef == nil && strings.EqualFold(t.Name, "list_projects") {
			listProjectsDef = t
		}
	}

	// Graphicle auto-seeding: when list_projects exists (and is not flagged as
	// destructive/mutating) and neither repo nor project was hinted, probe
	// list_projects once to harvest project IDs.
	var (
		harvestedProjects []string
		cachedListProjOut *CallOutcome
		listProjectsName  string
	)
	if listProjectsDef != nil && !hasProjectHint(opts.ArgHints) {
		var roHint, destHint *bool
		if listProjectsDef.Annotations != nil {
			roHint = listProjectsDef.Annotations.ReadOnlyHint
			destHint = listProjectsDef.Annotations.DestructiveHint
		}
		if mutating, _ := IsMutatingTool(listProjectsDef.Name, roHint, destHint); !mutating || opts.AllowWrites {
			listProjectsName = listProjectsDef.Name
			probeOut := client.CallTool(ctx, listProjectsName, map[string]any{})
			cachedListProjOut = &probeOut
			if probeOut.Err == nil {
				harvestedProjects = harvestProjectsFromResult(probeOut.ResultJSON)
			}
		}
	}

	allowSet := make(map[string]bool, len(opts.AllowedTools))
	for _, name := range opts.AllowedTools {
		name = strings.TrimSpace(name)
		if name != "" {
			allowSet[name] = true
		}
	}

	for _, tool := range toolsPayload.Tools {
		if tool.Name == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		explicitlyAllowed := allowSet[tool.Name]
		if len(allowSet) > 0 && !explicitlyAllowed {
			workload.Skipped = append(workload.Skipped, MCPSkippedTool{
				Name:   tool.Name,
				Reason: "not in allowlist",
			})
			continue
		}

		var roHint, destHint *bool
		if tool.Annotations != nil {
			roHint = tool.Annotations.ReadOnlyHint
			destHint = tool.Annotations.DestructiveHint
		}
		if mutating, why := IsMutatingTool(tool.Name, roHint, destHint); mutating && !opts.AllowWrites && !explicitlyAllowed {
			workload.Skipped = append(workload.Skipped, MCPSkippedTool{
				Name:   tool.Name,
				Reason: "skipped mutating tool: " + why,
			})
			continue
		}

		args, ok := SynthesizeArgs(tool.InputSchema, opts.ArgHints, harvestedProjects)
		if !ok {
			workload.Skipped = append(workload.Skipped, MCPSkippedTool{
				Name:   tool.Name,
				Reason: "could not synthesize valid arguments from inputSchema",
			})
			continue
		}

		var probeOut CallOutcome
		if cachedListProjOut != nil && tool.Name == listProjectsName && len(args) == 0 {
			probeOut = *cachedListProjOut
		} else {
			probeOut = client.CallTool(ctx, tool.Name, args)
		}
		if probeOut.Err != nil {
			reason := discovery.Clip(secrets.ScrubText(probeOut.Err.Error()), 256)
			workload.Skipped = append(workload.Skipped, MCPSkippedTool{
				Name:   tool.Name,
				Reason: "probe failed: " + reason,
			})
			continue
		}

		workload.Kept = append(workload.Kept, MCPToolCall{
			Method: "tools/call",
			Tool:   tool.Name,
			Args:   args,
			Weight: 1.0,
		})
	}

	if opts.IncludeResources && ctx.Err() == nil {
		discoverResources(ctx, client, workload)
	}

	if len(workload.Discovered) == 0 && len(workload.Kept) == 0 {
		workload.Kept = append(workload.Kept, MCPToolCall{
			Method: "tools/list",
			Weight: 1.0,
		})
		if pingOut := client.CallRPC(ctx, "ping", map[string]any{}, false); pingOut.Err == nil {
			workload.Kept = append(workload.Kept, MCPToolCall{
				Method: "ping",
				Weight: 1.0,
			})
		}
		return workload, nil
	}

	if len(workload.Discovered) > 0 && len(workload.Kept) == 0 {
		var details []string
		for _, sk := range workload.Skipped {
			details = append(details, fmt.Sprintf("%s (%s)", sk.Name, sk.Reason))
		}
		summary := discovery.Clip(secrets.ScrubText(strings.Join(details, "; ")), 1024)
		return workload, fmt.Errorf("mcp discovery: 0 of %d tools passed probe: %s", len(workload.Discovered), summary)
	}

	return workload, nil
}

func discoverResources(ctx context.Context, client *MCPClient, workload *MCPWorkload) {
	resOut := client.CallRPC(ctx, "resources/list", map[string]any{}, false)
	if resOut.Err != nil || len(resOut.ResultJSON) == 0 {
		return
	}
	var resPayload struct {
		Resources []struct {
			URI string `json:"uri"`
		} `json:"resources"`
	}
	if json.Unmarshal(resOut.ResultJSON, &resPayload) != nil {
		return
	}
	count := min(len(resPayload.Resources), maxDiscoverRes)
	for i := range count {
		uri := strings.TrimSpace(resPayload.Resources[i].URI)
		if uri == "" || ctx.Err() != nil {
			continue
		}
		readOut := client.CallRPC(ctx, "resources/read", map[string]any{"uri": uri}, false)
		if readOut.Err == nil {
			workload.Kept = append(workload.Kept, MCPToolCall{
				Method:      "resources/read",
				ResourceURI: uri,
				Weight:      1.0,
			})
		}
	}
}

func hasProjectHint(hints map[string]string) bool {
	for k, v := range hints {
		if v == "" {
			continue
		}
		if isProjectParam(k) {
			return true
		}
	}
	return false
}

// harvestProjectsFromResult extracts candidate project/repo identifiers from
// an MCP list_projects result (supporting structuredContent, direct JSON
// arrays/objects, and JSON or plain-text content[].text blocks).
func harvestProjectsFromResult(resultJSON json.RawMessage) []string {
	if len(bytes.TrimSpace(resultJSON)) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len(s) > 256 || seen[s] || len(out) >= maxHarvestProjects {
			return
		}
		if strings.ContainsAny(s, "\r\n\x00") {
			return
		}
		seen[s] = true
		out = append(out, s)
	}

	var root map[string]any
	if json.Unmarshal(resultJSON, &root) == nil {
		extractProjectIDsFromAny(root["structuredContent"], add, 0)
		extractProjectIDsFromAny(root["projects"], add, 0)
		extractProjectIDsFromAny(root["repos"], add, 0)
		extractProjectIDsFromAny(root["items"], add, 0)
	}

	var contentRes struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(resultJSON, &contentRes) == nil {
		for _, item := range contentRes.Content {
			text := strings.TrimSpace(item.Text)
			if text == "" {
				continue
			}
			var parsed any
			if json.Unmarshal([]byte(text), &parsed) == nil {
				extractProjectIDsFromAny(parsed, add, 0)
				continue
			}
			// Plain-text fallback: line-delimited project names (strip leading bullet/dash).
			for line := range strings.SplitSeq(text, "\n") {
				line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*•"))
				if line == "" || strings.ContainsAny(line, " \t:") {
					continue
				}
				add(line)
			}
		}
	}

	return out
}

func extractProjectIDsFromAny(v any, add func(string), depth int) {
	if v == nil || depth > 4 {
		return
	}
	switch x := v.(type) {
	case string:
		add(x)
	case []any:
		for _, elem := range x {
			switch e := elem.(type) {
			case string:
				add(e)
			case map[string]any:
				for _, key := range []string{"id", "project", "project_id", "repo", "name", "slug"} {
					if s, ok := e[key].(string); ok && strings.TrimSpace(s) != "" {
						add(s)
						break
					}
				}
			}
		}
	case map[string]any:
		for _, key := range []string{"projects", "repos", "repositories", "items", "data"} {
			if sub, ok := x[key]; ok {
				extractProjectIDsFromAny(sub, add, depth+1)
			}
		}
		for _, key := range []string{"id", "project", "project_id", "repo", "name", "slug"} {
			if s, ok := x[key].(string); ok && strings.TrimSpace(s) != "" {
				add(s)
				break
			}
		}
	}
}
