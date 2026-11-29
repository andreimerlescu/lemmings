package importer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
	"gopkg.in/yaml.v3"
)

const (
	defaultOpenAPIBaseURL = "https://api.example.test"
	maxSchemaProperties   = 64
	maxEnumChoices        = 32
	maxJSONBodyNodes      = 512
	maxJSONBodyBytes      = 64 << 10
)

// jsonBodyBudget bounds total schema node visits and emitted output bytes for a
// single synthesized JSON body so acyclic $ref DAGs and YAML alias DAGs
// ("billion laughs") terminate in O(1) time and memory (R3).
type jsonBodyBudget struct {
	nodes      int
	maxNodes   int
	maxBytes   int
	extraBytes int
}

func newJSONBodyBudget() *jsonBodyBudget {
	return &jsonBodyBudget{
		maxNodes: maxJSONBodyNodes,
		maxBytes: maxJSONBodyBytes,
	}
}

func (b *jsonBodyBudget) usedBytes(buf *strings.Builder) int {
	n := b.extraBytes
	if buf != nil {
		n += buf.Len()
	}
	return n
}

func (b *jsonBodyBudget) exhausted(buf *strings.Builder) bool {
	if b == nil {
		return false
	}
	return b.nodes >= b.maxNodes || b.usedBytes(buf) >= b.maxBytes
}

func (b *jsonBodyBudget) canFit(buf *strings.Builder, extra, depth int) bool {
	if b == nil || buf == nil {
		return true
	}
	// Reserve room for closing brackets and indentation of open frames up to depth.
	openFrames := depth + 1
	closingReserve := openFrames * (openFrames + 1)
	return b.usedBytes(buf)+extra+closingReserve <= b.maxBytes
}

func (b *jsonBodyBudget) consume(buf *strings.Builder) bool {
	if b == nil {
		return true
	}
	if b.exhausted(buf) {
		return false
	}
	b.nodes++
	return true
}

func (b *jsonBodyBudget) addEnvEscapeOverhead(raw string) {
	if b == nil || !strings.ContainsRune(raw, '$') {
		return
	}
	escapedLen := len(escapeEnvRefs(raw))
	if escapedLen > len(raw) {
		b.extraBytes += escapedLen - len(raw)
	}
}

// openAPIMethodOrder defines deterministic method traversal per path. Immutable
// after package initialization (R1).
var openAPIMethodOrder = []string{
	"get",
	"head",
	"options",
	"post",
	"put",
	"patch",
	"delete",
}

// ImportOpenAPI parses an OpenAPI 3.0 or 3.1 specification (JSON or YAML) from
// r and generates a validated, credential-free Lemmings YAML plan.
//
// Input reading is bounded by MaxInputBytes, and internal $ref resolution is
// bounded by maxRefDepth (16) with explicit cycle detection so cyclic schemas
// terminate deterministically. By default (!opts.IncludeMutations), only safe
// read-only GET and HEAD operations are emitted; set opts.IncludeMutations to
// include POST, PUT, PATCH, DELETE, and OPTIONS operations as well.
//
// Path parameters, required query parameters, and JSON request bodies use
// Lemmings v2.1 template generators ({{uuid}}, {{email}}, {{now_rfc3339}},
// {{now_iso_date}}, {{ipv4}}, {{ipv6}}, {{slug}}, {{word}}, {{pick ...}},
// {{rand_int ...}}, {{rand_float ...}}, {{rand_bool}}) formatted so JSON bodies
// render cleanly via plan.VarStore.Render into valid JSON.
//
// Parameters:
//   - r: Reader containing an OpenAPI 3.0/3.1 JSON or YAML document.
//   - opts: Plan naming, BaseURL override, IncludeMutations toggle, and MaxSteps limit.
//
// Returns a validated Result or a secret-free error if the document is not a
// valid OpenAPI 3.x specification or produces no eligible operations.
func ImportOpenAPI(r io.Reader, opts Options) (*Result, error) {
	raw, err := readBoundedInput(r)
	if err != nil {
		return nil, err
	}

	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("parse OpenAPI document: %w", err)
	}

	docNode := unwrapDocumentNode(&root)
	if docNode == nil || docNode.Kind != yaml.MappingNode {
		return nil, errors.New("OpenAPI document must be a JSON or YAML mapping")
	}

	// Detect OpenAPI 3.x vs unsupported Swagger 2.0 before traversing paths.
	versionStr := mappingString(docNode, "openapi")
	if versionStr == "" {
		if swaggerVer := mappingString(docNode, "swagger"); swaggerVer != "" {
			return nil, fmt.Errorf("OpenAPI/Swagger version %q is not supported; provide an OpenAPI 3.0 or 3.1 specification", sanitizeLine(swaggerVer))
		}
		return nil, errors.New("OpenAPI document missing required \"openapi\" version field")
	}
	if !strings.HasPrefix(strings.TrimSpace(versionStr), "3.") {
		return nil, fmt.Errorf("unsupported OpenAPI version %q (expected 3.0.x or 3.1.x)", sanitizeLine(versionStr))
	}

	pathsNode := mappingValue(docNode, "paths")
	if pathsNode == nil || pathsNode.Kind != yaml.MappingNode || len(pathsNode.Content) == 0 {
		return nil, errors.New("OpenAPI document contains no \"paths\"")
	}

	acc := newImportAccumulator(FormatOpenAPI, opts)
	resolver := &openAPIResolver{root: docNode, acc: acc}

	// Determine target BaseURL and optional path prefix from opts.BaseURL or servers[0].
	origin, basePath, err := resolveOpenAPIServer(docNode, opts, acc)
	if err != nil {
		return nil, err
	}
	acc.baseURL = origin

	// Detect top-level security requirements or securitySchemes.
	if hasOpenAPISecurity(docNode) {
		acc.authNotice = true
	}

	// Collect and sort paths deterministically.
	pathKeys := make([]string, 0, len(pathsNode.Content)/2)
	pathItems := make(map[string]*yaml.Node, len(pathsNode.Content)/2)
	for i := 0; i+1 < len(pathsNode.Content); i += 2 {
		kNode := unwrapAlias(pathsNode.Content[i])
		vNode := unwrapAlias(pathsNode.Content[i+1])
		if kNode == nil || kNode.Kind != yaml.ScalarNode || vNode == nil {
			continue
		}
		pKey := kNode.Value
		if _, exists := pathItems[pKey]; !exists {
			pathKeys = append(pathKeys, pKey)
		}
		pathItems[pKey] = vNode
	}
	slices.Sort(pathKeys)

	skippedMutations := 0
	stepCounter := 0

	for _, rawPath := range pathKeys {
		pathItem := resolver.resolveNode(pathItems[rawPath], 0, nil)
		if pathItem == nil || pathItem.Kind != yaml.MappingNode {
			continue
		}
		pathParams := resolver.collectParameters(mappingValue(pathItem, "parameters"))

		for _, lowerMethod := range openAPIMethodOrder {
			opNode := mappingValue(pathItem, lowerMethod)
			if opNode == nil {
				continue
			}
			opNode = resolver.resolveNode(opNode, 0, nil)
			if opNode == nil || opNode.Kind != yaml.MappingNode {
				continue
			}

			method := strings.ToUpper(lowerMethod)
			if !opts.IncludeMutations && method != http.MethodGet && method != http.MethodHead {
				skippedMutations++
				continue
			}

			// Operation-level security triggers the auth banner comment as well.
			if opSec := mappingValue(opNode, "security"); opSec != nil && opSec.Kind == yaml.SequenceNode && len(opSec.Content) > 0 {
				acc.authNotice = true
			}

			stepCounter++
			opParams := mergeOpenAPIParams(pathParams, resolver.collectParameters(mappingValue(opNode, "parameters")))

			step := buildOpenAPIStep(resolver, method, basePath, rawPath, opNode, opParams, stepCounter, acc)
			acc.addStep(step)
		}
	}

	if skippedMutations > 0 {
		acc.warn("skipped %d mutating/non-read-only operation(s); set IncludeMutations to include POST, PUT, PATCH, DELETE, and OPTIONS", skippedMutations)
	}

	if len(acc.steps) == 0 {
		if skippedMutations > 0 {
			return nil, errors.New("no read-only GET/HEAD operations found in OpenAPI document (set IncludeMutations to include mutating operations)")
		}
		return nil, errors.New("no eligible HTTP operations found in OpenAPI document")
	}

	return renderPlanYAML(acc, opts)
}

// resolveOpenAPIServer determines the plan origin and optional base path prefix
// from opts.BaseURL and the spec's servers[0] entry (expanding server variables
// to their defaults). Falls back to defaultOpenAPIBaseURL with a warning.
func resolveOpenAPIServer(docNode *yaml.Node, opts Options, acc *importAccumulator) (origin, basePath string, err error) {
	serverURL := ""
	if serversNode := mappingValue(docNode, "servers"); serversNode != nil && serversNode.Kind == yaml.SequenceNode && len(serversNode.Content) > 0 {
		first := unwrapAlias(serversNode.Content[0])
		if first != nil && first.Kind == yaml.MappingNode {
			serverURL = expandServerVariables(first)
		}
	}

	if opts.BaseURL != "" {
		o, bp, err := validateBaseURL(opts.BaseURL)
		if err != nil {
			return "", "", err
		}
		// If opts.BaseURL has no path prefix and servers[0] is a relative path
		// (like "/api/v1"), preserve that API base path beneath opts.BaseURL.
		if bp == "" && strings.HasPrefix(serverURL, "/") && !strings.HasPrefix(serverURL, "//") {
			bp = strings.TrimRight(stripControlBytes(serverURL), "/")
		}
		return o, bp, nil
	}

	if serverURL == "" {
		acc.warn("no OpenAPI servers defined; defaulting base URL to %s", defaultOpenAPIBaseURL)
		return defaultOpenAPIBaseURL, "", nil
	}

	if strings.HasPrefix(serverURL, "/") && !strings.HasPrefix(serverURL, "//") {
		bp := strings.TrimRight(stripControlBytes(serverURL), "/")
		acc.warn("OpenAPI server URL %q is relative; defaulting base URL to %s", sanitizeLine(serverURL), defaultOpenAPIBaseURL)
		return defaultOpenAPIBaseURL, bp, nil
	}

	u, parseErr := url.Parse(serverURL)
	if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" || strings.ContainsAny(u.Host, "{}") {
		acc.warn("OpenAPI server URL could not be resolved to an http(s) origin; defaulting base URL to %s", defaultOpenAPIBaseURL)
		return defaultOpenAPIBaseURL, "", nil
	}

	if u.User != nil {
		u.User = nil
		acc.recordRedacted("Authorization")
		acc.warn("stripped embedded userinfo from OpenAPI server URL; supply auth via -header-file (chmod 600)")
	}

	parsedOrigin, err := discovery.ParseOrigin(u.Scheme + "://" + u.Host)
	if err != nil {
		acc.warn("OpenAPI server URL has invalid origin; defaulting base URL to %s", defaultOpenAPIBaseURL)
		return defaultOpenAPIBaseURL, "", nil
	}
	bp := strings.TrimRight(u.EscapedPath(), "/")
	if bp == "/" {
		bp = ""
	}
	return parsedOrigin, bp, nil
}

// expandServerVariables substitutes `{var}` placeholders in a server object's
// url using each variable's `default` (or first `enum` entry when default is empty).
func expandServerVariables(serverNode *yaml.Node) string {
	rawURL := strings.TrimSpace(mappingString(serverNode, "url"))
	if rawURL == "" || !strings.ContainsRune(rawURL, '{') {
		return rawURL
	}
	varsNode := mappingValue(serverNode, "variables")
	if varsNode == nil || varsNode.Kind != yaml.MappingNode {
		return rawURL
	}
	out := rawURL
	for i := 0; i+1 < len(varsNode.Content); i += 2 {
		kNode := unwrapAlias(varsNode.Content[i])
		vNode := unwrapAlias(varsNode.Content[i+1])
		if kNode == nil || kNode.Kind != yaml.ScalarNode || vNode == nil || vNode.Kind != yaml.MappingNode {
			continue
		}
		repl := mappingString(vNode, "default")
		if repl == "" {
			if enumNode := mappingValue(vNode, "enum"); enumNode != nil && enumNode.Kind == yaml.SequenceNode && len(enumNode.Content) > 0 {
				if first := unwrapAlias(enumNode.Content[0]); first != nil && first.Kind == yaml.ScalarNode {
					repl = first.Value
				}
			}
		}
		if repl != "" {
			out = strings.ReplaceAll(out, "{"+kNode.Value+"}", sanitizeLine(repl))
		}
	}
	return out
}

// hasOpenAPISecurity reports whether the document declares top-level security
// requirements or non-empty components.securitySchemes.
func hasOpenAPISecurity(docNode *yaml.Node) bool {
	if sec := mappingValue(docNode, "security"); sec != nil && sec.Kind == yaml.SequenceNode && len(sec.Content) > 0 {
		return true
	}
	if comps := mappingValue(docNode, "components"); comps != nil && comps.Kind == yaml.MappingNode {
		if schemes := mappingValue(comps, "securitySchemes"); schemes != nil && schemes.Kind == yaml.MappingNode && len(schemes.Content) > 0 {
			return true
		}
	}
	return false
}

type openAPIParam struct {
	Name     string
	In       string
	Required bool
	Schema   *yaml.Node
}

type openAPIResolver struct {
	root *yaml.Node
	acc  *importAccumulator
}

// resolveNode follows internal JSON Pointer `$ref` links (such as
// `#/components/schemas/User` or `#/components/parameters/Page`) up to
// maxRefDepth with active-path cycle detection. External refs are never fetched
// over the network or filesystem (S9).
func (r *openAPIResolver) resolveNode(node *yaml.Node, depth int, active map[string]bool) *yaml.Node {
	node = unwrapAlias(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return node
	}
	ref := mappingString(node, "$ref")
	if ref == "" {
		return node
	}
	if depth >= maxRefDepth {
		return nil
	}
	if !strings.HasPrefix(ref, "#/") {
		r.acc.warn("skipped external OpenAPI $ref %q (only local #/... references are resolved)", discovery.Clip(sanitizeLine(ref), 64))
		return nil
	}
	if active != nil && active[ref] {
		return nil
	}
	target := lookupJSONPointer(r.root, ref)
	if target == nil {
		r.acc.warn("unresolved OpenAPI $ref %q", discovery.Clip(sanitizeLine(ref), 64))
		return nil
	}
	nextActive := cloneVisited(active)
	nextActive[ref] = true
	return r.resolveNode(target, depth+1, nextActive)
}

// collectParameters decodes a YAML sequence of OpenAPI parameter objects,
// resolving local `$ref` references.
func (r *openAPIResolver) collectParameters(seq *yaml.Node) []openAPIParam {
	seq = unwrapAlias(seq)
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return nil
	}
	out := make([]openAPIParam, 0, len(seq.Content))
	for _, elem := range seq.Content {
		pNode := r.resolveNode(elem, 0, nil)
		if pNode == nil || pNode.Kind != yaml.MappingNode {
			continue
		}
		name := sanitizeLine(mappingString(pNode, "name"))
		in := strings.ToLower(strings.TrimSpace(mappingString(pNode, "in")))
		if name == "" || in == "" {
			continue
		}
		out = append(out, openAPIParam{
			Name:     name,
			In:       in,
			Required: mappingBool(pNode, "required"),
			Schema:   mappingValue(pNode, "schema"),
		})
	}
	return out
}

// mergeOpenAPIParams merges path-level and operation-level parameters, letting
// operation parameters override path parameters with the same (name, in) pair.
func mergeOpenAPIParams(pathParams, opParams []openAPIParam) []openAPIParam {
	if len(pathParams) == 0 {
		return opParams
	}
	if len(opParams) == 0 {
		return pathParams
	}
	index := make(map[string]int, len(pathParams)+len(opParams))
	merged := make([]openAPIParam, 0, len(pathParams)+len(opParams))
	for _, p := range pathParams {
		key := p.In + "\x00" + p.Name
		index[key] = len(merged)
		merged = append(merged, p)
	}
	for _, p := range opParams {
		key := p.In + "\x00" + p.Name
		if pos, exists := index[key]; exists {
			merged[pos] = p
		} else {
			index[key] = len(merged)
			merged = append(merged, p)
		}
	}
	return merged
}

// buildOpenAPIStep converts one OpenAPI operation into a Lemmings importedStep
// with synthesized template parameters, headers, JSON/form request body, and
// expected 2xx status code.
func buildOpenAPIStep(
	resolver *openAPIResolver,
	method, basePath, rawPath string,
	opNode *yaml.Node,
	params []openAPIParam,
	stepIndex int,
	acc *importAccumulator,
) importedStep {
	pathParamMap := make(map[string]openAPIParam)
	var (
		queryParts []string
		headers    []plan.PlanHeader
	)

	for _, p := range params {
		switch p.In {
		case "path":
			pathParamMap[p.Name] = p
		case "query":
			if !p.Required {
				continue
			}
			val := resolver.synthScalarTemplate(p.Schema, true, 0, nil)
			queryParts = append(queryParts, url.QueryEscape(p.Name)+"="+val)
		case "header":
			if !p.Required {
				continue
			}
			if strings.EqualFold(p.Name, "Host") || strings.HasPrefix(p.Name, ":") {
				continue
			}
			if isSensitiveHeader(p.Name, "") {
				acc.authNotice = true
				acc.recordRedacted(p.Name)
				continue
			}
			val := resolver.synthScalarTemplate(p.Schema, false, 0, nil)
			headers = append(headers, plan.PlanHeader{
				Key:   p.Name,
				Value: escapeEnvRefs(val),
			})
		}
	}

	// Substitute {param} placeholders in the OpenAPI path template.
	renderedPath := substituteOpenAPIPathParams(rawPath, pathParamMap, resolver)
	fullPath := joinBasePath(basePath, renderedPath)
	if len(queryParts) > 0 {
		sep := "?"
		if strings.ContainsRune(fullPath, '?') {
			sep = "&"
		}
		fullPath = fullPath + sep + strings.Join(queryParts, "&")
	}

	var (
		bodyStr   string
		withBody  []plan.PlanBody
		multipart []plan.MultipartField
	)

	if rbNode := mappingValue(opNode, "requestBody"); rbNode != nil {
		rbNode = resolver.resolveNode(rbNode, 0, nil)
		if rbNode != nil && rbNode.Kind == yaml.MappingNode {
			contentNode := mappingValue(rbNode, "content")
			if contentNode != nil && contentNode.Kind == yaml.MappingNode {
				mediaType, mediaObj := pickOpenAPIRequestMedia(contentNode)
				if mediaObj != nil {
					schemaNode := mappingValue(mediaObj, "schema")
					switch {
					case isJSONMediaType(mediaType):
						bodyStr = resolver.synthJSONBody(schemaNode)
						if !hasHeaderFold(headers, "Content-Type") {
							headers = append(headers, plan.PlanHeader{
								Key:   "Content-Type",
								Value: sanitizeLine(mediaType),
							})
						}
					case mediaType == "application/x-www-form-urlencoded":
						withBody = resolver.synthFormBody(schemaNode)
					case mediaType == "multipart/form-data":
						multipart = resolver.synthMultipartBody(schemaNode)
					}
				}
			}
		}
	}

	opID := sanitizeLine(mappingString(opNode, "operationId"))
	stepName := opID
	if stepName == "" {
		stepName = deriveStepName(method, rawPath, stepIndex)
	}

	return importedStep{
		Name:       stepName,
		Path:       fullPath,
		Method:     method,
		Headers:    headers,
		Body:       bodyStr,
		WithBody:   withBody,
		Multipart:  multipart,
		WantStatus: pickOpenAPIWantStatus(mappingValue(opNode, "responses")),
	}
}

// substituteOpenAPIPathParams replaces `{param}` tokens in an OpenAPI path with
// URL-safe Lemmings template generators derived from each parameter's schema.
// Malformed braces, backslashes, spaces, and invalid percent escapes are
// neutralized so the resulting path always passes plan.ParsePlanYAML validation.
func substituteOpenAPIPathParams(rawPath string, params map[string]openAPIParam, resolver *openAPIResolver) string {
	// Strip any fragment component from malformed OpenAPI path keys.
	if frag := strings.IndexByte(rawPath, '#'); frag >= 0 {
		rawPath = rawPath[:frag]
	}
	// Preserve and scrub any inline query string separately from the path template.
	var inlineQuery string
	if qIdx := strings.IndexByte(rawPath, '?'); qIdx >= 0 {
		inlineQuery = rawPath[qIdx+1:]
		rawPath = rawPath[:qIdx]
	}

	rawPath = strings.ToValidUTF8(rawPath, "")
	var b strings.Builder
	b.Grow(len(rawPath) + 16)
	for i := 0; i < len(rawPath); {
		c := rawPath[i]
		if c == '{' {
			closeRel := strings.IndexByte(rawPath[i+1:], '}')
			if closeRel > 0 {
				pName := rawPath[i+1 : i+1+closeRel]
				if !strings.ContainsAny(pName, "{}/?#\\ \t\r\n") {
					if p, ok := params[pName]; ok {
						b.WriteString(resolver.synthPathTemplate(p.Schema))
					} else {
						b.WriteString("{{slug}}")
					}
					i += closeRel + 2
					continue
				}
			}
			b.WriteString("%7B")
			i++
			continue
		}
		if c == '}' {
			b.WriteString("%7D")
			i++
			continue
		}
		if c == '\\' {
			b.WriteString("%5C")
			i++
			continue
		}
		if c == '%' {
			if i+2 < len(rawPath) && isHexDigit(rawPath[i+1]) && isHexDigit(rawPath[i+2]) {
				b.WriteString(rawPath[i : i+3])
				i += 3
				continue
			}
			b.WriteString("%25")
			i++
			continue
		}
		if c == ' ' {
			b.WriteString("%20")
		} else if c > 0x1f && c != 0x7f {
			b.WriteByte(c)
		}
		i++
	}
	out := b.String()
	if inlineQuery != "" {
		if cleaned, _ := scrubSensitiveQuery(inlineQuery); cleaned != "" {
			return out + "?" + cleaned
		}
	}
	return out
}

// synthPathTemplate generates a URL-safe template expression for an OpenAPI
// path parameter (defaulting generic strings to {{slug}}).
func (r *openAPIResolver) synthPathTemplate(schema *yaml.Node) string {
	val := r.synthScalarTemplate(schema, true, 0, nil)
	if val == "{{word}}" {
		return "{{slug}}"
	}
	return val
}

// synthScalarTemplate synthesizes a Lemmings template expression for scalar
// schemas (strings, formats, enums, integers, numbers, booleans). When urlSafe
// is true, enum choices and string formats stay safe for URL path/query segments.
func (r *openAPIResolver) synthScalarTemplate(schema *yaml.Node, urlSafe bool, depth int, active map[string]bool) string {
	if depth > maxRefDepth {
		return "{{word}}"
	}
	s := r.resolveSchema(schema, depth, active)
	if s == nil {
		return "{{word}}"
	}

	if enumNode := mappingValue(s, "enum"); enumNode != nil && enumNode.Kind == yaml.SequenceNode && len(enumNode.Content) > 0 {
		choices := extractEnumStrings(enumNode, urlSafe)
		if expr, ok := buildPickExpr(choices); ok {
			return expr
		}
	}

	primaryType := primarySchemaType(s)
	format := strings.ToLower(strings.TrimSpace(mappingString(s, "format")))

	switch primaryType {
	case "integer":
		return synthIntTemplate(s)
	case "number":
		return synthFloatTemplate(s)
	case "boolean":
		return "{{rand_bool}}"
	case "string", "":
		switch format {
		case "uuid":
			return "{{uuid}}"
		case "email":
			return "{{email}}"
		case "date-time":
			return "{{now_rfc3339}}"
		case "date":
			return "{{now_iso_date}}"
		case "ipv4":
			return "{{ipv4}}"
		case "ipv6":
			return "{{ipv6}}"
		case "uri", "url":
			if urlSafe {
				return url.QueryEscape("https://example.test/") + "{{slug}}"
			}
			return "https://example.test/{{slug}}"
		default:
			if urlSafe {
				return "{{slug}}"
			}
			return "{{word}}"
		}
	default:
		return "{{word}}"
	}
}

// synthJSONBody synthesizes a formatted JSON request body from schema using
// Lemmings template expressions that render via plan.VarStore.Render into
// syntactically valid JSON (numbers and booleans unquoted, strings quoted).
// Per-body node and byte budgets prevent exponential $ref or YAML alias DAG
// blowup (R3).
func (r *openAPIResolver) synthJSONBody(schema *yaml.Node) string {
	var buf strings.Builder
	budget := newJSONBodyBudget()
	r.writeJSONValue(&buf, schema, 0, 0, nil, budget)
	return escapeEnvRefs(buf.String())
}

// writeCompactJSONFallback writes a minimal valid JSON placeholder ({}, [], or
// "{{word}}") without resolving $ref links when depth or budget is exhausted.
func writeCompactJSONFallback(buf *strings.Builder, schema *yaml.Node) {
	s := unwrapAlias(schema)
	if s != nil && s.Kind == yaml.MappingNode {
		switch primarySchemaType(s) {
		case "array":
			buf.WriteString("[]")
			return
		case "string":
			buf.WriteString(`"{{word}}"`)
			return
		case "object":
			buf.WriteString("{}")
			return
		default:
			if mappingValue(s, "items") != nil {
				buf.WriteString("[]")
				return
			}
		}
	}
	buf.WriteString("{}")
}

// writeJSONValue recursively writes a JSON representation of schema to buf,
// respecting maxRefDepth, active-ref cycle sets, and per-body node/byte budgets (R3).
func (r *openAPIResolver) writeJSONValue(buf *strings.Builder, schema *yaml.Node, indent, depth int, active map[string]bool, budget *jsonBodyBudget) {
	if depth >= maxRefDepth || !budget.consume(buf) {
		writeCompactJSONFallback(buf, schema)
		return
	}

	s, nextActive := r.resolveSchemaWithCycle(schema, depth, active)
	if s == nil {
		buf.WriteString("{}")
		return
	}

	// Handle enum values before falling back to generic type synthesis.
	if enumNode := mappingValue(s, "enum"); enumNode != nil && enumNode.Kind == yaml.SequenceNode && len(enumNode.Content) > 0 {
		if r.writeJSONEnum(buf, s, enumNode, depth, budget) {
			return
		}
	}

	// Merge allOf sub-schemas into a single object representation.
	if allOf := mappingValue(s, "allOf"); allOf != nil && allOf.Kind == yaml.SequenceNode && len(allOf.Content) > 0 {
		props, mergedActive := r.collectMergedObjectProps(allOf, depth+1, nextActive, buf, budget)
		if len(props) > 0 {
			r.writeJSONObjectProps(buf, props, indent, depth, mergedActive, budget)
			return
		}
		if budget.exhausted(buf) {
			buf.WriteString("{}")
			return
		}
	}

	// Pick the first non-null branch for oneOf / anyOf.
	for _, comb := range []string{"oneOf", "anyOf"} {
		if seq := mappingValue(s, comb); seq != nil && seq.Kind == yaml.SequenceNode && len(seq.Content) > 0 {
			for _, branch := range seq.Content {
				if !budget.consume(buf) {
					writeCompactJSONFallback(buf, s)
					return
				}
				resolved, branchActive := r.resolveSchemaWithCycle(branch, depth+1, nextActive)
				if resolved != nil && primarySchemaType(resolved) != "null" {
					r.writeJSONValue(buf, resolved, indent, depth+1, branchActive, budget)
					return
				}
			}
		}
	}

	primaryType := primarySchemaType(s)
	if primaryType == "" {
		switch {
		case mappingValue(s, "properties") != nil:
			primaryType = "object"
		case mappingValue(s, "items") != nil:
			primaryType = "array"
		default:
			primaryType = "string"
		}
	}

	switch primaryType {
	case "object":
		props := collectObjectProps(s)
		if len(props) == 0 {
			if addProps := mappingValue(s, "additionalProperties"); addProps != nil && addProps.Kind == yaml.MappingNode {
				props = []namedSchemaProp{{Name: "key", Schema: addProps}}
			}
		}
		if len(props) == 0 {
			buf.WriteString("{}")
			return
		}
		r.writeJSONObjectProps(buf, props, indent, depth, nextActive, budget)

	case "array":
		items := mappingValue(s, "items")
		if items == nil {
			buf.WriteString("[]")
			return
		}
		// Prevent unbounded recursion when a cyclic schema lives inside array items
		// or the per-body synthesis budget is exhausted (R3).
		if depth+1 >= maxRefDepth || budget.exhausted(buf) || !budget.canFit(buf, indent+16, depth+1) {
			buf.WriteString("[]")
			return
		}
		if ref := mappingString(unwrapAlias(items), "$ref"); ref != "" && nextActive[ref] {
			buf.WriteString("[]")
			return
		}
		buf.WriteString("[\n")
		writeIndent(buf, indent+2)
		r.writeJSONValue(buf, items, indent+2, depth+1, nextActive, budget)
		buf.WriteByte('\n')
		writeIndent(buf, indent)
		buf.WriteByte(']')

	case "integer":
		buf.WriteString(synthIntTemplate(s))

	case "number":
		buf.WriteString(synthFloatTemplate(s))

	case "boolean":
		buf.WriteString("{{rand_bool}}")

	case "null":
		buf.WriteString("null")

	default:
		// String (including format-driven generators).
		buf.WriteByte('"')
		buf.WriteString(r.synthScalarTemplate(s, false, depth, nextActive))
		buf.WriteByte('"')
	}
}

// writeJSONEnum writes an enum-backed JSON value using {{pick ...}} so strings
// stay quoted and numeric/boolean enums remain unquoted JSON literals, falling
// back cleanly when the rendered expression would exceed the body byte budget.
func (r *openAPIResolver) writeJSONEnum(buf *strings.Builder, schema, enumNode *yaml.Node, depth int, budget *jsonBodyBudget) bool {
	primary := primarySchemaType(schema)
	var (
		rawVals   []string
		allNumber = true
		allBool   = true
	)
	for _, elem := range enumNode.Content {
		if len(rawVals) >= maxEnumChoices {
			break
		}
		elem = unwrapAlias(elem)
		if elem == nil || elem.Kind != yaml.ScalarNode || elem.Tag == "!!null" {
			continue
		}
		val := sanitizeLine(elem.Value)
		if elem.Tag != "!!int" && elem.Tag != "!!float" {
			allNumber = false
		}
		if elem.Tag != "!!bool" {
			allBool = false
		}
		rawVals = append(rawVals, val)
	}
	if len(rawVals) == 0 {
		return false
	}

	unquoted := primary == "integer" || primary == "number" || primary == "boolean" ||
		(primary == "" && (allNumber || allBool))

	if unquoted {
		// Validate every literal is a clean JSON number or boolean before leaving unquoted.
		for _, v := range rawVals {
			if !isJSONNumberOrBool(v) {
				unquoted = false
				break
			}
		}
	}

	if unquoted {
		candidate := rawVals[0]
		if len(rawVals) > 1 {
			if expr, ok := buildPickExpr(rawVals); ok {
				candidate = expr
			}
		}
		if !budget.canFit(buf, len(candidate), depth) {
			if len(rawVals[0]) <= 32 && budget.canFit(buf, len(rawVals[0]), depth) {
				buf.WriteString(rawVals[0])
				return true
			}
			return false
		}
		buf.WriteString(candidate)
		return true
	}

	// String enum: escape each value for JSON first so rendered text inside "..."
	// is guaranteed to remain valid JSON even when choices contain quotes or backslashes.
	jsonEscaped := make([]string, 0, len(rawVals))
	for _, v := range rawVals {
		jsonEscaped = append(jsonEscaped, escapeJSONStringInner(v))
	}
	var inner string
	if len(jsonEscaped) == 1 && strings.Contains(jsonEscaped[0], ",") {
		inner = escapeTemplateBraces(jsonEscaped[0])
	} else if expr, ok := buildPickExpr(jsonEscaped); ok {
		inner = expr
	} else {
		inner = escapeTemplateBraces(jsonEscaped[0])
	}
	if !budget.canFit(buf, len(escapeEnvRefs(inner))+2, depth) {
		buf.WriteString(`"{{word}}"`)
		return true
	}
	budget.addEnvEscapeOverhead(inner)
	buf.WriteByte('"')
	buf.WriteString(inner)
	buf.WriteByte('"')
	return true
}

type namedSchemaProp struct {
	Name   string
	Schema *yaml.Node
}

// collectObjectProps extracts object `properties` sorted deterministically by
// property name and capped at maxSchemaProperties (R3).
func collectObjectProps(schema *yaml.Node) []namedSchemaProp {
	propsNode := mappingValue(schema, "properties")
	if propsNode == nil || propsNode.Kind != yaml.MappingNode {
		return nil
	}
	names := make([]string, 0, len(propsNode.Content)/2)
	byName := make(map[string]*yaml.Node, len(propsNode.Content)/2)
	for i := 0; i+1 < len(propsNode.Content); i += 2 {
		kNode := unwrapAlias(propsNode.Content[i])
		vNode := unwrapAlias(propsNode.Content[i+1])
		if kNode == nil || kNode.Kind != yaml.ScalarNode || vNode == nil {
			continue
		}
		if _, exists := byName[kNode.Value]; !exists {
			names = append(names, kNode.Value)
		}
		byName[kNode.Value] = vNode
	}
	slices.Sort(names)
	if len(names) > maxSchemaProperties {
		names = names[:maxSchemaProperties]
	}
	out := make([]namedSchemaProp, 0, len(names))
	for _, name := range names {
		out = append(out, namedSchemaProp{Name: name, Schema: byName[name]})
	}
	return out
}

// collectMergedObjectProps merges object properties across an `allOf` sequence
// within budget and returns the combined active-ref map for downstream cycle detection.
func (r *openAPIResolver) collectMergedObjectProps(allOf *yaml.Node, depth int, active map[string]bool, buf *strings.Builder, budget *jsonBodyBudget) ([]namedSchemaProp, map[string]bool) {
	if allOf == nil || budget.exhausted(buf) {
		return nil, active
	}
	byName := make(map[string]*yaml.Node)
	var names []string
	mergedActive := cloneVisited(active)
	for _, sub := range allOf.Content {
		if !budget.consume(buf) {
			break
		}
		resolved, subActive := r.resolveSchemaWithCycle(sub, depth, active)
		if resolved == nil {
			continue
		}
		for k, v := range subActive {
			if v {
				mergedActive[k] = true
			}
		}
		for _, prop := range collectObjectProps(resolved) {
			if _, exists := byName[prop.Name]; !exists {
				if len(names) >= maxSchemaProperties {
					break
				}
				names = append(names, prop.Name)
			}
			byName[prop.Name] = prop.Schema
		}
	}
	slices.Sort(names)
	out := make([]namedSchemaProp, 0, len(names))
	for _, name := range names {
		out = append(out, namedSchemaProp{Name: name, Schema: byName[name]})
	}
	return out, mergedActive
}

// writeJSONObjectProps renders sorted object properties to buf with 2-space
// indentation, falling back cleanly to {} or stopping before the next property
// when the per-body node or byte budget is exhausted (R3).
func (r *openAPIResolver) writeJSONObjectProps(buf *strings.Builder, props []namedSchemaProp, indent, depth int, active map[string]bool, budget *jsonBodyBudget) {
	if len(props) == 0 || budget.exhausted(buf) {
		buf.WriteString("{}")
		return
	}
	written := 0
	for _, prop := range props {
		if budget.exhausted(buf) {
			break
		}
		escapedName := escapeTemplateBraces(escapeJSONStringInner(prop.Name))
		// Account for env-ref escaping ("$" -> "$$"), key punctuation, indentation,
		// and at least a compact fallback value so the final body stays bounded (R3).
		need := len(escapeEnvRefs(escapedName)) + indent + 24
		if !budget.canFit(buf, need, depth+1) {
			break
		}
		if written == 0 {
			buf.WriteString("{\n")
		} else {
			buf.WriteString(",\n")
		}
		writeIndent(buf, indent+2)
		buf.WriteByte('"')
		buf.WriteString(escapedName)
		buf.WriteString(`": `)
		budget.addEnvEscapeOverhead(escapedName)
		r.writeJSONValue(buf, prop.Schema, indent+2, depth+1, active, budget)
		written++
	}
	if written == 0 {
		buf.WriteString("{}")
		return
	}
	buf.WriteByte('\n')
	writeIndent(buf, indent)
	buf.WriteByte('}')
}

// synthFormBody synthesizes key/value pairs for application/x-www-form-urlencoded request bodies.
func (r *openAPIResolver) synthFormBody(schema *yaml.Node) []plan.PlanBody {
	s, active := r.resolveSchemaWithCycle(schema, 0, nil)
	if s == nil {
		return nil
	}
	props := collectObjectProps(s)
	out := make([]plan.PlanBody, 0, len(props))
	for _, p := range props {
		out = append(out, plan.PlanBody{
			Key:   sanitizeLine(p.Name),
			Value: escapeEnvRefs(r.synthScalarTemplate(p.Schema, false, 1, active)),
		})
	}
	return out
}

// synthMultipartBody synthesizes text multipart fields for multipart/form-data request bodies.
func (r *openAPIResolver) synthMultipartBody(schema *yaml.Node) []plan.MultipartField {
	s, active := r.resolveSchemaWithCycle(schema, 0, nil)
	if s == nil {
		return nil
	}
	props := collectObjectProps(s)
	out := make([]plan.MultipartField, 0, len(props))
	for _, p := range props {
		out = append(out, plan.MultipartField{
			Name:  sanitizeLine(p.Name),
			Value: escapeEnvRefs(r.synthScalarTemplate(p.Schema, false, 1, active)),
		})
	}
	return out
}

// resolveSchema resolves local `$ref` chains on a schema node without exposing
// the updated cycle set.
func (r *openAPIResolver) resolveSchema(schema *yaml.Node, depth int, active map[string]bool) *yaml.Node {
	s, _ := r.resolveSchemaWithCycle(schema, depth, active)
	return s
}

// resolveSchemaWithCycle follows local `$ref` chains on schema and returns the
// resolved mapping node together with the updated active-reference set.
func (r *openAPIResolver) resolveSchemaWithCycle(schema *yaml.Node, depth int, active map[string]bool) (*yaml.Node, map[string]bool) {
	cur := unwrapAlias(schema)
	curActive := active
	for steps := 0; cur != nil && cur.Kind == yaml.MappingNode; steps++ {
		ref := mappingString(cur, "$ref")
		if ref == "" {
			return cur, curActive
		}
		if depth+steps >= maxRefDepth {
			return nil, curActive
		}
		if !strings.HasPrefix(ref, "#/") {
			r.acc.warn("skipped external OpenAPI $ref %q (only local #/... references are resolved)", discovery.Clip(sanitizeLine(ref), 64))
			return nil, curActive
		}
		if curActive != nil && curActive[ref] {
			return nil, curActive
		}
		target := lookupJSONPointer(r.root, ref)
		if target == nil {
			r.acc.warn("unresolved OpenAPI $ref %q", discovery.Clip(sanitizeLine(ref), 64))
			return nil, curActive
		}
		curActive = cloneVisited(curActive)
		curActive[ref] = true
		cur = unwrapAlias(target)
	}
	if cur == nil || cur.Kind != yaml.MappingNode {
		return nil, curActive
	}
	return cur, curActive
}

// synthIntTemplate returns a {{rand_int min max}} generator respecting sane
// OpenAPI integer minimum/maximum bounds when declared.
func synthIntTemplate(schema *yaml.Node) string {
	minVal, hasMin := mappingInt64(schema, "minimum")
	maxVal, hasMax := mappingInt64(schema, "maximum")
	switch {
	case hasMin && hasMax && minVal <= maxVal && minVal >= -1_000_000_000 && maxVal <= 1_000_000_000:
		return fmt.Sprintf("{{rand_int %d %d}}", minVal, maxVal)
	case hasMin && !hasMax && minVal >= -1_000_000_000 && minVal <= 1_000_000_000:
		return fmt.Sprintf("{{rand_int %d %d}}", minVal, minVal+1000)
	case !hasMin && hasMax && maxVal >= 1 && maxVal <= 1_000_000_000:
		return fmt.Sprintf("{{rand_int 1 %d}}", maxVal)
	default:
		return "{{rand_int 1 1000}}"
	}
}

// synthFloatTemplate returns a {{rand_float min max 2}} generator respecting
// sane finite OpenAPI numeric minimum/maximum bounds when declared.
func synthFloatTemplate(schema *yaml.Node) string {
	minVal, hasMin := mappingFloat64(schema, "minimum")
	maxVal, hasMax := mappingFloat64(schema, "maximum")
	if hasMin && hasMax &&
		!math.IsNaN(minVal) && !math.IsInf(minVal, 0) &&
		!math.IsNaN(maxVal) && !math.IsInf(maxVal, 0) &&
		minVal <= maxVal && math.Abs(minVal) <= 1e6 && math.Abs(maxVal) <= 1e6 {
		return fmt.Sprintf("{{rand_float %s %s 2}}",
			strconv.FormatFloat(minVal, 'f', -1, 64),
			strconv.FormatFloat(maxVal, 'f', -1, 64))
	}
	return "{{rand_float 1 100 2}}"
}

// primarySchemaType extracts the primary non-null JSON Schema type, supporting
// both OpenAPI 3.0 scalar `type: "string"` and OpenAPI 3.1 `type: ["string", "null"]`.
func primarySchemaType(schema *yaml.Node) string {
	tNode := mappingValue(schema, "type")
	if tNode == nil {
		return ""
	}
	switch tNode.Kind {
	case yaml.ScalarNode:
		return strings.ToLower(strings.TrimSpace(tNode.Value))
	case yaml.SequenceNode:
		first := ""
		for _, elem := range tNode.Content {
			elem = unwrapAlias(elem)
			if elem == nil || elem.Kind != yaml.ScalarNode {
				continue
			}
			v := strings.ToLower(strings.TrimSpace(elem.Value))
			if v == "" {
				continue
			}
			if first == "" {
				first = v
			}
			if v != "null" {
				return v
			}
		}
		return first
	default:
		return ""
	}
}

// extractEnumStrings extracts bounded, sanitized scalar enum values from an
// OpenAPI `enum` sequence node.
func extractEnumStrings(enumNode *yaml.Node, urlSafe bool) []string {
	out := make([]string, 0, min(len(enumNode.Content), maxEnumChoices))
	for _, elem := range enumNode.Content {
		if len(out) >= maxEnumChoices {
			break
		}
		elem = unwrapAlias(elem)
		if elem == nil || elem.Kind != yaml.ScalarNode || elem.Tag == "!!null" {
			continue
		}
		val := sanitizeLine(elem.Value)
		if val == "" {
			continue
		}
		if urlSafe {
			val = url.QueryEscape(val)
		}
		out = append(out, val)
	}
	return out
}

// buildPickExpr builds a `{{pick "..." "..."}}` template expression whose
// arguments are safely escaped for plan.VarStore.Render's template tokenizer.
func buildPickExpr(choices []string) (string, bool) {
	if len(choices) == 0 {
		return "", false
	}
	// Single choice containing a comma would be split by genPick's single-arg
	// CSV convenience rule; duplicate the choice so genPick receives len(args)==2.
	if len(choices) == 1 && strings.Contains(choices[0], ",") {
		choices = []string{choices[0], choices[0]}
	}
	var b strings.Builder
	b.WriteString("{{pick")
	for _, ch := range choices {
		b.WriteString(` "`)
		b.WriteString(escapeTemplateTokenDoubleQuoted(ch))
		b.WriteByte('"')
	}
	b.WriteString("}}")
	return b.String(), true
}

// escapeTemplateTokenDoubleQuoted escapes characters interpreted inside a
// double-quoted argument of plan.VarStore.Render's template tokenizer.
func escapeTemplateTokenDoubleQuoted(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// escapeJSONStringInner encodes s as a JSON string and strips the outer quotes.
func escapeJSONStringInner(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(sanitizeText(s)); err != nil {
		return ""
	}
	out := strings.TrimSuffix(buf.String(), "\n")
	if len(out) >= 2 && out[0] == '"' && out[len(out)-1] == '"' {
		return out[1 : len(out)-1]
	}
	return out
}

// isJSONNumberOrBool reports whether s is a valid unquoted JSON number or boolean.
func isJSONNumberOrBool(s string) bool {
	if s == "true" || s == "false" {
		return true
	}
	if _, err := strconv.ParseInt(s, 10, 64); err == nil {
		return true
	}
	f, err := strconv.ParseFloat(s, 64)
	return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && json.Valid([]byte(s))
}

// pickOpenAPIRequestMedia selects the preferred requestBody content entry in
// priority order: application/json, first *+json, application/x-www-form-urlencoded,
// then multipart/form-data.
func pickOpenAPIRequestMedia(contentNode *yaml.Node) (string, *yaml.Node) {
	if node := mappingValue(contentNode, "application/json"); node != nil && node.Kind == yaml.MappingNode {
		return "application/json", node
	}
	keys := make([]string, 0, len(contentNode.Content)/2)
	byKey := make(map[string]*yaml.Node, len(contentNode.Content)/2)
	for i := 0; i+1 < len(contentNode.Content); i += 2 {
		kNode := unwrapAlias(contentNode.Content[i])
		vNode := unwrapAlias(contentNode.Content[i+1])
		if kNode == nil || kNode.Kind != yaml.ScalarNode || vNode == nil || vNode.Kind != yaml.MappingNode {
			continue
		}
		keys = append(keys, kNode.Value)
		byKey[kNode.Value] = vNode
	}
	slices.Sort(keys)
	for _, k := range keys {
		if isJSONMediaType(k) {
			return k, byKey[k]
		}
	}
	if node := byKey["application/x-www-form-urlencoded"]; node != nil {
		return "application/x-www-form-urlencoded", node
	}
	if node := byKey["multipart/form-data"]; node != nil {
		return "multipart/form-data", node
	}
	return "", nil
}

// isJSONMediaType reports whether mediaType represents JSON content.
func isJSONMediaType(mediaType string) bool {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if semi := strings.IndexByte(mt, ';'); semi >= 0 {
		mt = strings.TrimSpace(mt[:semi])
	}
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

// pickOpenAPIWantStatus selects the lowest explicit numeric 2xx status code
// declared in an operation's `responses` mapping, or 0 if none is declared.
func pickOpenAPIWantStatus(responsesNode *yaml.Node) int {
	responsesNode = unwrapAlias(responsesNode)
	if responsesNode == nil || responsesNode.Kind != yaml.MappingNode {
		return 0
	}
	best := 0
	for i := 0; i+1 < len(responsesNode.Content); i += 2 {
		kNode := unwrapAlias(responsesNode.Content[i])
		if kNode == nil || kNode.Kind != yaml.ScalarNode {
			continue
		}
		code, err := strconv.Atoi(strings.TrimSpace(kNode.Value))
		if err != nil || code < 200 || code > 299 {
			continue
		}
		if best == 0 || code < best {
			best = code
		}
	}
	return best
}

// lookupJSONPointer resolves an RFC 6901 local JSON Pointer ("#/a/b/c") against
// root without modifying the AST.
func lookupJSONPointer(root *yaml.Node, ref string) *yaml.Node {
	if !strings.HasPrefix(ref, "#/") {
		return nil
	}
	parts := strings.Split(ref[2:], "/")
	if len(parts) > 64 {
		return nil
	}
	cur := unwrapAlias(root)
	for _, rawPart := range parts {
		// RFC 6901 unescaping: ~1 -> /, then ~0 -> ~.
		part := strings.ReplaceAll(rawPart, "~1", "/")
		part = strings.ReplaceAll(part, "~0", "~")
		if cur == nil {
			return nil
		}
		switch cur.Kind {
		case yaml.MappingNode:
			cur = mappingValue(cur, part)
		case yaml.SequenceNode:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(cur.Content) {
				return nil
			}
			cur = unwrapAlias(cur.Content[idx])
		default:
			return nil
		}
	}
	return unwrapAlias(cur)
}

// unwrapDocumentNode unwraps a top-level yaml.DocumentNode and alias nodes.
func unwrapDocumentNode(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	return unwrapAlias(n)
}

// unwrapAlias resolves up to maxRefDepth YAML anchor alias hops.
func unwrapAlias(n *yaml.Node) *yaml.Node {
	for depth := 0; n != nil && n.Kind == yaml.AliasNode && depth < maxRefDepth; depth++ {
		n = n.Alias
	}
	if n != nil && n.Kind == yaml.AliasNode {
		return nil
	}
	return n
}

// mappingValue looks up key in a YAML MappingNode and returns its unwrapped value.
func mappingValue(m *yaml.Node, key string) *yaml.Node {
	m = unwrapAlias(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := unwrapAlias(m.Content[i])
		if k != nil && k.Kind == yaml.ScalarNode && k.Value == key {
			return unwrapAlias(m.Content[i+1])
		}
	}
	return nil
}

// mappingString returns the scalar string value of key in m, or "" if absent/non-scalar.
func mappingString(m *yaml.Node, key string) string {
	v := mappingValue(m, key)
	if v == nil || v.Kind != yaml.ScalarNode || v.Tag == "!!null" {
		return ""
	}
	return v.Value
}

// mappingBool returns the boolean value of key in m, or false if absent/non-bool.
func mappingBool(m *yaml.Node, key string) bool {
	v := mappingValue(m, key)
	if v == nil || v.Kind != yaml.ScalarNode || v.Tag != "!!bool" {
		return false
	}
	var out bool
	if err := v.Decode(&out); err != nil {
		return false
	}
	return out
}

// mappingInt64 returns an integer value of key in m when encoded as a YAML integer scalar.
func mappingInt64(m *yaml.Node, key string) (int64, bool) {
	v := mappingValue(m, key)
	if v == nil || v.Kind != yaml.ScalarNode || v.Tag != "!!int" {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v.Value), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// mappingFloat64 returns a float64 value of key in m when encoded as a YAML numeric scalar.
func mappingFloat64(m *yaml.Node, key string) (float64, bool) {
	v := mappingValue(m, key)
	if v == nil || v.Kind != yaml.ScalarNode || (v.Tag != "!!int" && v.Tag != "!!float") {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v.Value), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// cloneVisited returns a shallow copy of the active $ref cycle map.
func cloneVisited(src map[string]bool) map[string]bool {
	dst := make(map[string]bool, len(src)+1)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// writeIndent writes n ASCII space characters to buf.
func writeIndent(buf *strings.Builder, n int) {
	for range n {
		buf.WriteByte(' ')
	}
}
