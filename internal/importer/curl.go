package importer

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
)

// ImportCurl parses one or more POSIX shell cURL commands from r and generates
// a validated, credential-free Lemmings YAML plan.
//
// Input reading is bounded by MaxInputBytes. Multiple cURL commands separated
// by newlines, blank lines, or semicolons—as well as backslash line
// continuations (\ followed by newline)—are supported. Sensitive headers
// (Authorization, Cookie, API keys/tokens), -b/--cookie, -u/--user,
// --oauth2-bearer, --proxy-user, embedded URL userinfo, and sensitive query
// parameters are stripped cleanly and never written to the output YAML.
//
// Parameters:
//   - r: Reader containing shell cURL commands; bounded to MaxInputBytes.
//   - opts: Plan naming, BaseURL override, and MaxSteps limit.
//
// Returns a validated Result or a secret-free error if input is unreadable,
// malformed, or yields no valid HTTP requests.
func ImportCurl(r io.Reader, opts Options) (*Result, error) {
	raw, err := readBoundedInput(r)
	if err != nil {
		return nil, err
	}

	commands, warnings, err := tokenizeCurlCommands(string(raw))
	if err != nil {
		return nil, err
	}

	acc := newImportAccumulator(FormatCurl, opts)
	for _, w := range warnings {
		acc.warn("%s", w)
	}

	if opts.BaseURL != "" {
		origin, _, err := validateBaseURL(opts.BaseURL)
		if err != nil {
			return nil, err
		}
		acc.baseURL = origin
	}

	foundCurl := false
	for idx, argv := range commands {
		if len(argv) == 0 {
			continue
		}
		cmdName := strings.ToLower(filepath.Base(argv[0]))
		if cmdName != "curl" {
			acc.warn("skipped non-curl command #%d (%q)", idx+1, discovery.Clip(sanitizeLine(argv[0]), 32))
			continue
		}
		foundCurl = true

		step, cmdOrigin, ok, parseErr := parseCurlCommand(argv[1:], idx+1, acc)
		if parseErr != nil {
			return nil, parseErr
		}
		if !ok {
			continue
		}

		if acc.baseURL == "" {
			acc.baseURL = cmdOrigin
		} else if !discovery.SameOrigin(acc.baseURL, cmdOrigin) {
			acc.warn("skipped off-origin cURL command #%d targeting %s (plan origin is %s)",
				idx+1, discovery.SafeURL(cmdOrigin), discovery.SafeURL(acc.baseURL))
			continue
		}

		acc.addStep(step)
	}

	if !foundCurl {
		return nil, errors.New("no curl commands found in input")
	}
	if acc.baseURL == "" || len(acc.steps) == 0 {
		return nil, errors.New("no eligible curl requests found in input")
	}

	return renderPlanYAML(acc, opts)
}

// tokenizeCurlCommands splits raw shell input into per-command token slices
// using POSIX quoting rules: single quotes ('...'), double quotes ("..." with
// POSIX escapes), ANSI-C quotes ($'...'), unquoted backslash escapes, and
// backslash-newline line continuations.
func tokenizeCurlCommands(input string) ([][]string, []string, error) {
	// Normalize CRLF to LF before lexing so line continuations work identically
	// across Unix and Windows line endings.
	src := strings.ReplaceAll(input, "\r\n", "\n")

	var (
		commands [][]string
		warnings []string
		curCmd   []string
		curTok   strings.Builder
		hasTok   bool
		n        = len(src)
	)

	flushTok := func() {
		if hasTok {
			curCmd = append(curCmd, curTok.String())
			curTok.Reset()
			hasTok = false
		}
	}
	flushCmd := func() {
		flushTok()
		if len(curCmd) > 0 {
			commands = append(commands, curCmd)
			curCmd = nil
		}
	}

	for i := 0; i < n; {
		c := src[i]

		switch {
		case c == ' ' || c == '\t':
			flushTok()
			i++

		case c == '\n' || c == ';':
			flushCmd()
			i++

		case c == '&' && i+1 < n && src[i+1] == '&':
			flushCmd()
			i += 2

		case c == '|' && !hasTok:
			// Ignore downstream shell pipelines such as `curl ... | jq .` up to
			// the next newline while preserving the upstream curl command.
			flushCmd()
			warnings = append(warnings, "ignored shell pipe suffix after curl command")
			for i < n && src[i] != '\n' {
				i++
			}

		case c == '#' && !hasTok:
			for i < n && src[i] != '\n' {
				i++
			}

		case c == '\\':
			if i+1 < n && src[i+1] == '\n' {
				// Backslash-newline line continuation outside quotes.
				i += 2
				continue
			}
			if i+1 < n {
				hasTok = true
				curTok.WriteByte(src[i+1])
				i += 2
				continue
			}
			hasTok = true
			curTok.WriteByte('\\')
			i++

		case c == '\'':
			hasTok = true
			i++
			closed := false
			for i < n {
				if src[i] == '\'' {
					i++
					closed = true
					break
				}
				curTok.WriteByte(src[i])
				i++
			}
			if !closed {
				return nil, nil, errors.New("unterminated single-quoted string in cURL input")
			}

		case c == '"':
			hasTok = true
			i++
			closed := false
			for i < n {
				ch := src[i]
				if ch == '"' {
					i++
					closed = true
					break
				}
				if ch == '\\' && i+1 < n {
					next := src[i+1]
					switch next {
					case '\n':
						// Backslash-newline inside double quotes is removed per POSIX.
						i += 2
						continue
					case '"', '\\', '$', '`':
						curTok.WriteByte(next)
						i += 2
						continue
					default:
						curTok.WriteByte('\\')
						curTok.WriteByte(next)
						i += 2
						continue
					}
				}
				curTok.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, nil, errors.New("unterminated double-quoted string in cURL input")
			}

		case c == '$' && i+1 < n && src[i+1] == '\'':
			hasTok = true
			i += 2
			closed := false
			for i < n {
				ch := src[i]
				if ch == '\'' {
					i++
					closed = true
					break
				}
				if ch == '\\' && i+1 < n {
					decoded, consumed := decodeANSICEscape(src[i+1:])
					curTok.WriteString(decoded)
					i += 1 + consumed
					continue
				}
				curTok.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, nil, errors.New("unterminated ANSI-C quoted string ($'...') in cURL input")
			}

		default:
			hasTok = true
			curTok.WriteByte(c)
			i++
		}
	}

	flushCmd()
	return commands, warnings, nil
}

// decodeANSICEscape decodes a single escape sequence immediately following '\'
// inside an ANSI-C $'...' string and returns the decoded text plus bytes consumed.
func decodeANSICEscape(rest string) (string, int) {
	if len(rest) == 0 {
		return `\`, 0
	}
	switch rest[0] {
	case 'a':
		return "\a", 1
	case 'b':
		return "\b", 1
	case 'e', 'E':
		return "\x1b", 1
	case 'f':
		return "\f", 1
	case 'n':
		return "\n", 1
	case 'r':
		return "\r", 1
	case 't':
		return "\t", 1
	case 'v':
		return "\v", 1
	case '\\', '\'', '"', '?':
		return string(rest[0]), 1
	case 'x':
		// \xH or \xHH hex byte escape.
		end := 1
		for end < len(rest) && end < 3 && isHexDigit(rest[end]) {
			end++
		}
		if end > 1 {
			if v, err := strconv.ParseUint(rest[1:end], 16, 8); err == nil {
				return string([]byte{byte(v)}), end
			}
		}
		return `\x`, 1
	case 'u':
		if len(rest) >= 5 {
			if v, err := strconv.ParseUint(rest[1:5], 16, 32); err == nil {
				return string(rune(v)), 5
			}
		}
		return `\u`, 1
	default:
		// Octal escape \NNN (1 to 3 octal digits).
		if rest[0] >= '0' && rest[0] <= '7' {
			end := 1
			for end < len(rest) && end < 3 && rest[end] >= '0' && rest[end] <= '7' {
				end++
			}
			if v, err := strconv.ParseUint(rest[:end], 8, 8); err == nil {
				return string([]byte{byte(v)}), end
			}
		}
		return `\` + string(rest[0]), 1
	}
}

// isHexDigit reports whether b is an ASCII hexadecimal digit.
func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

type curlDataPart struct {
	raw        string
	urlEncoded bool
}

// parseCurlCommand converts one tokenized curl argv (excluding the leading
// "curl" binary token) into an importedStep and its normalized scheme://host
// origin. Returns ok=false when the command should be skipped with a warning.
func parseCurlCommand(args []string, cmdNum int, acc *importAccumulator) (importedStep, string, bool, error) {
	var (
		methodExplicit string
		rawURL         string
		forceGet       bool
		forceHead      bool
		isJSON         bool
		headers        []plan.PlanHeader
		dataParts      []curlDataPart
		multipart      []plan.MultipartField
		endOfFlags     bool
	)

	addHeader := func(rawHdr string) {
		name, val, ok := strings.Cut(rawHdr, ":")
		if !ok {
			return
		}
		k := sanitizeLine(name)
		v := sanitizeLine(val)
		if k == "" || v == "" {
			// cURL uses `-H "Header:"` to suppress a default header; nothing to emit.
			return
		}
		if strings.HasPrefix(k, ":") ||
			strings.EqualFold(k, "Host") ||
			strings.EqualFold(k, "Content-Length") ||
			strings.EqualFold(k, "Transfer-Encoding") ||
			strings.EqualFold(k, "Connection") {
			return
		}
		if isSensitiveHeader(k, v) {
			acc.recordRedacted(k)
			return
		}
		headers = append(headers, plan.PlanHeader{
			Key:   k,
			Value: escapeTemplateBraces(escapeEnvRefs(v)),
		})
	}

	addData := func(flagName, val string, urlEncode bool) {
		// Never read local files referenced via -d @file (S9).
		if !urlEncode && flagName != "--data-raw" && strings.HasPrefix(val, "@") {
			acc.warn("curl command #%d: skipped file-backed %s reference (supply payload inline or via multipart)", cmdNum, flagName)
			return
		}
		dataParts = append(dataParts, curlDataPart{raw: val, urlEncoded: urlEncode})
	}

	addForm := func(spec string, literalOnly bool) {
		k, rhs, ok := strings.Cut(spec, "=")
		if !ok {
			acc.warn("curl command #%d: ignored malformed -F/--form entry", cmdNum)
			return
		}
		name := sanitizeLine(k)
		if name == "" {
			acc.warn("curl command #%d: ignored -F/--form entry with empty field name", cmdNum)
			return
		}
		if !literalOnly && strings.HasPrefix(rhs, "@") {
			mf, ok := parseCurlFormFile(name, rhs[1:], cmdNum, acc)
			if ok {
				multipart = append(multipart, mf)
			}
			return
		}
		if !literalOnly && strings.HasPrefix(rhs, "<") {
			acc.warn("curl command #%d: skipped -F %q file-content (<path) directive for safety", cmdNum, name)
			return
		}
		val := rhs
		var contentType string
		if !literalOnly {
			val, contentType = splitFormTextType(rhs)
		}
		multipart = append(multipart, plan.MultipartField{
			Name:        name,
			Value:       escapeTemplateBraces(escapeEnvRefs(sanitizeText(val))),
			ContentType: sanitizeLine(contentType),
		})
	}

	nextArg := func(i *int, flagName string) (string, bool) {
		if *i+1 >= len(args) {
			acc.warn("curl command #%d: flag %s missing required value", cmdNum, flagName)
			return "", false
		}
		*i++
		return args[*i], true
	}

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "" {
			continue
		}
		if endOfFlags {
			if rawURL == "" {
				rawURL = tok
			}
			continue
		}
		if tok == "--" {
			endOfFlags = true
			continue
		}

		// Handle long flags (--flag or --flag=value).
		if strings.HasPrefix(tok, "--") {
			flagName, inlineVal, hasInline := strings.Cut(tok, "=")
			takeVal := func() (string, bool) {
				if hasInline {
					return inlineVal, true
				}
				return nextArg(&i, flagName)
			}
			switch flagName {
			case "--request":
				if v, ok := takeVal(); ok {
					methodExplicit = strings.ToUpper(strings.TrimSpace(v))
				}
			case "--header":
				if v, ok := takeVal(); ok {
					addHeader(v)
				}
			case "--data", "--data-ascii", "--data-raw", "--data-binary":
				if v, ok := takeVal(); ok {
					addData(flagName, v, false)
				}
			case "--data-urlencode":
				if v, ok := takeVal(); ok {
					addData(flagName, v, true)
				}
			case "--json":
				if v, ok := takeVal(); ok {
					isJSON = true
					addData(flagName, v, false)
				}
			case "--form":
				if v, ok := takeVal(); ok {
					addForm(v, false)
				}
			case "--form-string":
				if v, ok := takeVal(); ok {
					addForm(v, true)
				}
			case "--cookie":
				if _, ok := takeVal(); ok {
					acc.recordRedacted("Cookie")
				}
			case "--user":
				if _, ok := takeVal(); ok {
					acc.recordRedacted("Authorization")
					acc.warn("curl command #%d: stripped -u/--user basic credentials; supply auth via -header-file (chmod 600)", cmdNum)
				}
			case "--oauth2-bearer":
				if _, ok := takeVal(); ok {
					acc.recordRedacted("Authorization")
					acc.warn("curl command #%d: stripped --oauth2-bearer token; supply auth via -auth-bearer-file (chmod 600)", cmdNum)
				}
			case "--proxy-user":
				if _, ok := takeVal(); ok {
					acc.recordRedacted("Proxy-Authorization")
				}
			case "--get":
				forceGet = true
			case "--head":
				forceHead = true
			case "--url":
				if v, ok := takeVal(); ok {
					rawURL = v
				}
			case "--insecure":
				acc.warn("curl command #%d: ignored -k/--insecure because Lemmings enforces strict TLS 1.2+ verification", cmdNum)
			case "--location", "--silent", "--show-error", "--verbose", "--include",
				"--compressed", "--fail", "--fail-with-body", "--no-buffer",
				"--http1.0", "--http1.1", "--http2", "--http3", "--ipv4", "--ipv6",
				"--globoff", "--tr-encoding", "--remote-name", "--remote-header-name",
				"--raw", "--disable", "--no-keepalive", "--tcp-nodelay",
				"--ssl", "--ssl-reqd", "--tlsv1.2", "--tlsv1.3", "--location-trusted":
				// Harmless display/transport flags; skip cleanly.
			case "--output", "--write-out", "--max-time", "--connect-timeout",
				"--retry", "--retry-delay", "--retry-max-time", "--user-agent",
				"--referer", "--cookie-jar", "--dump-header", "--proxy",
				"--resolve", "--cacert", "--capath", "--cert", "--key",
				"--ciphers", "--interface", "--limit-rate", "--max-redirs",
				"--config", "--upload-file", "--proto", "--request-target",
				"--unix-socket", "--abstract-unix-socket", "--dns-servers",
				"--noproxy", "--proxy-header":
				if _, ok := takeVal(); ok {
					if flagName == "--cert" || flagName == "--key" {
						acc.warn("curl command #%d: ignored %s; supply client TLS credentials via -tls-cert / -tls-key", cmdNum, flagName)
					}
				}
			default:
				// Unknown long flag; if no '=' was attached, consume nothing so we
				// do not swallow a positional URL.
			}
			continue
		}

		// Handle short flags (-X, -XPOST, -sSL, -H"...", etc.).
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			flags := tok[1:]
			for j := 0; j < len(flags); j++ {
				ch := flags[j]
				rest := flags[j+1:]
				takeShortVal := func(flagLabel string) (string, bool) {
					if rest != "" {
						j = len(flags) // consume remainder of token as flag value
						return rest, true
					}
					return nextArg(&i, flagLabel)
				}
				switch ch {
				case 'X':
					if v, ok := takeShortVal("-X"); ok {
						methodExplicit = strings.ToUpper(strings.TrimSpace(v))
					}
				case 'H':
					if v, ok := takeShortVal("-H"); ok {
						addHeader(v)
					}
				case 'd':
					if v, ok := takeShortVal("-d"); ok {
						addData("-d", v, false)
					}
				case 'F':
					if v, ok := takeShortVal("-F"); ok {
						addForm(v, false)
					}
				case 'b':
					if _, ok := takeShortVal("-b"); ok {
						acc.recordRedacted("Cookie")
					}
				case 'u':
					if _, ok := takeShortVal("-u"); ok {
						acc.recordRedacted("Authorization")
						acc.warn("curl command #%d: stripped -u/--user basic credentials; supply auth via -header-file (chmod 600)", cmdNum)
					}
				case 'U':
					if _, ok := takeShortVal("-U"); ok {
						acc.recordRedacted("Proxy-Authorization")
					}
				case 'G':
					forceGet = true
				case 'I':
					forceHead = true
				case 'k':
					acc.warn("curl command #%d: ignored -k/--insecure because Lemmings enforces strict TLS 1.2+ verification", cmdNum)
				case 's', 'S', 'v', 'i', 'L', 'f', 'N', 'g', '4', '6', '0', 'O', 'J', 'q', 'B', 'l':
					// Harmless no-arg transport/display flags.
				case 'o', 'w', 'm', 'A', 'e', 'c', 'D', 'x', 'E', 'K', 'T', 'r', 'Y', 'y', 'z':
					if _, ok := takeShortVal("-" + string(ch)); ok && ch == 'E' {
						acc.warn("curl command #%d: ignored -E; supply client TLS credentials via -tls-cert / -tls-key", cmdNum)
					}
				default:
					// Unknown short flag; skip single character.
				}
			}
			continue
		}

		// Positional argument: first URL wins.
		if rawURL == "" {
			rawURL = tok
		}
	}

	if rawURL == "" {
		acc.warn("curl command #%d: no target URL found; skipped", cmdNum)
		return importedStep{}, "", false, nil
	}

	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" {
		acc.warn("curl command #%d: skipped unsupported or invalid URL", cmdNum)
		return importedStep{}, "", false, nil
	}

	if u.User != nil {
		u.User = nil
		acc.recordRedacted("Authorization")
		acc.warn("curl command #%d: stripped embedded URL userinfo; supply auth via -header-file (chmod 600)", cmdNum)
	}

	cmdOrigin, err := discovery.ParseOrigin(u.Scheme + "://" + u.Host)
	if err != nil {
		acc.warn("curl command #%d: skipped URL with invalid origin", cmdNum)
		return importedStep{}, "", false, nil
	}

	// Determine effective HTTP method matching curl's precedence rules.
	method := methodExplicit
	if method == "" {
		switch {
		case forceHead:
			method = http.MethodHead
		case forceGet:
			method = http.MethodGet
		case len(multipart) > 0 || len(dataParts) > 0:
			method = http.MethodPost
		default:
			method = http.MethodGet
		}
	}
	if !isAllowedHTTPMethod(method) {
		acc.warn("curl command #%d: skipped unsupported HTTP method %q", cmdNum, sanitizeLine(method))
		return importedStep{}, "", false, nil
	}

	// --json automatically adds Content-Type and Accept JSON headers unless
	// already provided explicitly by the command.
	if isJSON {
		if !hasHeaderFold(headers, "Content-Type") {
			headers = append(headers, plan.PlanHeader{Key: "Content-Type", Value: "application/json"})
		}
		if !hasHeaderFold(headers, "Accept") {
			headers = append(headers, plan.PlanHeader{Key: "Accept", Value: "application/json"})
		}
	}

	rawQuery := u.RawQuery
	var (
		bodyStr  string
		withBody []plan.PlanBody
	)

	if forceGet && len(dataParts) > 0 {
		// curl -G appends -d/--data-urlencode payloads onto the URL query string.
		joined := joinCurlDataParts(dataParts)
		if rawQuery == "" {
			rawQuery = joined
		} else if joined != "" {
			rawQuery = rawQuery + "&" + joined
		}
		dataParts = nil
	}

	stepPath, scrubbedKeys := normalizeStepPath(u.EscapedPath(), rawQuery)
	for _, k := range scrubbedKeys {
		acc.warn("curl command #%d: stripped sensitive query parameter %q from URL", cmdNum, k)
	}

	// Plan steps cannot mix multipart with body/with-body.
	if len(multipart) > 0 && len(dataParts) > 0 {
		acc.warn("curl command #%d: combined -F/--form with -d/--data; keeping multipart fields", cmdNum)
		dataParts = nil
	}

	if len(multipart) == 0 && len(dataParts) > 0 {
		if !isJSON && !hasNonFormContentType(headers) {
			if pairs, ok := parseCurlFormPairs(dataParts); ok {
				withBody = pairs
			}
		}
		if len(withBody) == 0 {
			joined := joinCurlDataParts(dataParts)
			bodyStr = escapeTemplateBraces(escapeEnvRefs(sanitizeText(joined)))
		}
	}

	step := importedStep{
		Name:      deriveStepName(method, stepPath, cmdNum),
		Path:      stepPath,
		Method:    method,
		Headers:   headers,
		Body:      bodyStr,
		WithBody:  withBody,
		Multipart: multipart,
	}
	return step, cmdOrigin, true, nil
}

// parseCurlFormFile parses the right-hand side after `-F name=@` into a
// validated MultipartField, guarding relative paths against traversal so
// ParsePlanYAML's lexical confinement check always succeeds (S9).
func parseCurlFormFile(fieldName, spec string, cmdNum int, acc *importAccumulator) (plan.MultipartField, bool) {
	parts := strings.Split(spec, ";")
	rawPath := strings.TrimSpace(parts[0])
	if rawPath == "" {
		acc.warn("curl command #%d: ignored -F %q with empty file path", cmdNum, fieldName)
		return plan.MultipartField{}, false
	}

	var filename, contentType string
	for _, directive := range parts[1:] {
		dk, dv, ok := strings.Cut(strings.TrimSpace(directive), "=")
		if !ok {
			continue
		}
		dv = strings.Trim(strings.TrimSpace(dv), `"`)
		switch strings.ToLower(strings.TrimSpace(dk)) {
		case "filename":
			filename = sanitizeLine(dv)
		case "type":
			contentType = sanitizeLine(dv)
		}
	}

	safePath, safe := sanitizeMultipartFilePath(rawPath)
	if !safe {
		acc.warn("curl command #%d: normalized unsafe relative path on -F %q to %q", cmdNum, fieldName, safePath)
	}
	if safePath == "" {
		acc.warn("curl command #%d: skipped -F %q with invalid file path", cmdNum, fieldName)
		return plan.MultipartField{}, false
	}

	return plan.MultipartField{
		Name:        fieldName,
		File:        safePath,
		Filename:    filename,
		ContentType: contentType,
	}, true
}

// sanitizeMultipartFilePath validates rawPath against plan.ParsePlanYAML's
// lexical relative-path rules. Absolute paths are cleaned and preserved; unsafe
// relative paths (containing "..", backslashes, or volume prefixes) are reduced
// to their safe base filename.
func sanitizeMultipartFilePath(rawPath string) (string, bool) {
	clean := sanitizeLine(rawPath)
	if clean == "" {
		return "", false
	}
	if filepath.IsAbs(clean) {
		return filepath.Clean(clean), true
	}
	if filepath.VolumeName(clean) == "" && !strings.ContainsRune(clean, '\\') {
		cleaned := filepath.Clean(clean)
		if cleaned != "." && cleaned != ".." &&
			!strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) &&
			!filepath.IsAbs(cleaned) {
			return cleaned, true
		}
	}
	// Strip unsafe path traversal segments down to a plain filename.
	slashNorm := strings.ReplaceAll(clean, `\`, "/")
	base := slashNorm
	if idx := strings.LastIndexByte(slashNorm, '/'); idx >= 0 {
		base = slashNorm[idx+1:]
	}
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." || filepath.VolumeName(base) != "" {
		return "", false
	}
	return base, false
}

// splitFormTextType separates an optional trailing `;type=<mime>` directive
// from a cURL `-F key=value;type=application/json` text field.
func splitFormTextType(rhs string) (string, string) {
	idx := strings.LastIndex(strings.ToLower(rhs), ";type=")
	if idx < 0 {
		return rhs, ""
	}
	ct := strings.TrimSpace(rhs[idx+len(";type="):])
	if ct == "" || strings.ContainsAny(ct, " \t;") {
		return rhs, ""
	}
	return rhs[:idx], ct
}

// hasHeaderFold reports whether headers already contains a key matching name
// case-insensitively.
func hasHeaderFold(headers []plan.PlanHeader, name string) bool {
	for _, h := range headers {
		if strings.EqualFold(h.Key, name) {
			return true
		}
	}
	return false
}

// hasNonFormContentType reports whether headers specifies an explicit
// Content-Type other than application/x-www-form-urlencoded.
func hasNonFormContentType(headers []plan.PlanHeader) bool {
	for _, h := range headers {
		if strings.EqualFold(h.Key, "Content-Type") {
			ct := strings.ToLower(strings.TrimSpace(h.Value))
			return !strings.HasPrefix(ct, "application/x-www-form-urlencoded")
		}
	}
	return false
}

// joinCurlDataParts joins multiple -d/--data-urlencode payloads with "&" using
// curl's concatenation semantics.
func joinCurlDataParts(parts []curlDataPart) string {
	encoded := make([]string, 0, len(parts))
	for _, p := range parts {
		if p.urlEncoded {
			if k, v, ok := strings.Cut(p.raw, "="); ok {
				if k == "" {
					encoded = append(encoded, url.QueryEscape(v))
				} else {
					encoded = append(encoded, k+"="+url.QueryEscape(v))
				}
			} else {
				encoded = append(encoded, url.QueryEscape(p.raw))
			}
		} else {
			encoded = append(encoded, p.raw)
		}
	}
	return strings.Join(encoded, "&")
}

// parseCurlFormPairs parses simple `key=value` URL-encoded form payloads into
// Lemmings with-body pairs. Returns false when the payload looks like JSON, XML,
// or arbitrary non-form text so raw payloads stay verbatim in `body:`.
func parseCurlFormPairs(parts []curlDataPart) ([]plan.PlanBody, bool) {
	joined := joinCurlDataParts(parts)
	trimmed := strings.TrimSpace(joined)
	if trimmed == "" {
		return nil, false
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "<") {
		return nil, false
	}

	rawPairs := strings.Split(joined, "&")
	out := make([]plan.PlanBody, 0, len(rawPairs))
	for _, pair := range rawPairs {
		kRaw, vRaw, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(kRaw) == "" {
			return nil, false
		}
		k, err := url.QueryUnescape(kRaw)
		if err != nil {
			return nil, false
		}
		v, err := url.QueryUnescape(vRaw)
		if err != nil {
			return nil, false
		}
		k = sanitizeLine(k)
		if k == "" || strings.ContainsAny(k, " \t") {
			return nil, false
		}
		out = append(out, plan.PlanBody{
			Key:   k,
			Value: escapeTemplateBraces(escapeEnvRefs(sanitizeText(v))),
		})
	}
	return out, len(out) > 0
}
