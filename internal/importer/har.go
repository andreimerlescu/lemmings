package importer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/andreimerlescu/lemmings/v2/internal/discovery"
	"github.com/andreimerlescu/lemmings/v2/internal/plan"
)

// staticAssetExtensions is immutable after package initialization (R1).
var staticAssetExtensions = map[string]bool{
	".css":   true,
	".js":    true,
	".mjs":   true,
	".map":   true,
	".png":   true,
	".jpg":   true,
	".jpeg":  true,
	".gif":   true,
	".webp":  true,
	".svg":   true,
	".ico":   true,
	".woff":  true,
	".woff2": true,
	".ttf":   true,
	".eot":   true,
}

// harNoiseHeaders lists transport and browser-managed headers skipped during
// HAR import. Immutable after package initialization (R1).
var harNoiseHeaders = map[string]bool{
	"host":              true,
	"content-length":    true,
	"accept-encoding":   true,
	"connection":        true,
	"user-agent":        true,
	"referer":           true,
	"origin":            true,
	"transfer-encoding": true,
}

type harArchive struct {
	Log *harLog `json:"log"`
}

type harLog struct {
	Version string     `json:"version"`
	Entries []harEntry `json:"entries"`
}

type harEntry struct {
	Request  harRequest  `json:"request"`
	Response harResponse `json:"response"`
}

type harRequest struct {
	Method      string       `json:"method"`
	URL         string       `json:"url"`
	Headers     []harNameVal `json:"headers"`
	QueryString []harNameVal `json:"queryString"`
	Cookies     []harNameVal `json:"cookies"`
	PostData    *harPostData `json:"postData"`
}

type harResponse struct {
	Status  int          `json:"status"`
	Headers []harNameVal `json:"headers"`
	Content *harContent  `json:"content"`
}

type harContent struct {
	MimeType string `json:"mimeType"`
}

type harNameVal struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type harPostData struct {
	MimeType string         `json:"mimeType"`
	Text     string         `json:"text"`
	Params   []harPostParam `json:"params"`
}

type harPostParam struct {
	Name        string `json:"name"`
	Value       string `json:"value"`
	FileName    string `json:"fileName"`
	ContentType string `json:"contentType"`
}

// ImportHAR parses an HTTP Archive (HAR 1.2) JSON document from r and produces
// a validated, credential-free Lemmings YAML plan scoped to a single origin.
//
// Input reading is bounded by MaxInputBytes. By default (!opts.IncludeAssets),
// static asset requests (CSS, JS, images, fonts) are skipped. Sensitive headers,
// cookies, embedded URL userinfo, and secret-like query parameters are stripped
// and never written to the YAML output.
//
// Parameters:
//   - r: Reader containing HAR 1.2 JSON; bounded to MaxInputBytes.
//   - opts: Plan naming, BaseURL override, IncludeAssets toggle, and MaxSteps limit.
//
// Returns a validated Result or a secret-free error if JSON decoding fails or
// no eligible same-origin requests remain after filtering.
func ImportHAR(r io.Reader, opts Options) (*Result, error) {
	raw, err := readBoundedInput(r)
	if err != nil {
		return nil, err
	}

	var archive harArchive
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&archive); err != nil {
		return nil, fmt.Errorf("parse HAR JSON: %w", err)
	}
	if archive.Log == nil {
		return nil, errors.New("HAR document missing required \"log\" object")
	}
	if len(archive.Log.Entries) == 0 {
		return nil, errors.New("HAR log contains no entries")
	}

	acc := newImportAccumulator(FormatHAR, opts)

	if opts.BaseURL != "" {
		origin, _, err := validateBaseURL(opts.BaseURL)
		if err != nil {
			return nil, err
		}
		acc.baseURL = origin
	}

	var (
		skippedAssets    int
		skippedOffOrigin int
		skippedInvalid   int
	)

	for idx, entry := range archive.Log.Entries {
		rawURL := strings.TrimSpace(entry.Request.URL)
		if rawURL == "" {
			skippedInvalid++
			continue
		}
		u, err := url.Parse(rawURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" {
			skippedInvalid++
			continue
		}

		hadUserinfo := u.User != nil
		if hadUserinfo {
			u.User = nil
		}

		entryOrigin, err := discovery.ParseOrigin(u.Scheme + "://" + u.Host)
		if err != nil {
			skippedInvalid++
			continue
		}

		if !opts.IncludeAssets && isStaticAsset(u.Path, entry.Response) {
			skippedAssets++
			continue
		}

		if acc.baseURL == "" {
			acc.baseURL = entryOrigin
		} else if !discovery.SameOrigin(acc.baseURL, entryOrigin) {
			skippedOffOrigin++
			continue
		}

		if hadUserinfo {
			acc.recordRedacted("Authorization")
			acc.warn("HAR entry #%d: stripped embedded URL userinfo; supply auth via -header-file (chmod 600)", idx+1)
		}

		method := strings.ToUpper(strings.TrimSpace(entry.Request.Method))
		if method == "" {
			method = http.MethodGet
		}
		if !isAllowedHTTPMethod(method) {
			acc.warn("HAR entry #%d: skipped unsupported HTTP method %q", idx+1, sanitizeLine(method))
			continue
		}

		rawQuery := u.RawQuery
		if rawQuery == "" && len(entry.Request.QueryString) > 0 {
			rawQuery = encodeHARQueryString(entry.Request.QueryString)
		}

		stepPath, scrubbedKeys := normalizeStepPath(u.EscapedPath(), rawQuery)
		for _, k := range scrubbedKeys {
			acc.warn("HAR entry #%d: stripped sensitive query parameter %q from URL", idx+1, k)
		}

		if len(entry.Request.Cookies) > 0 {
			acc.recordRedacted("Cookie")
		}

		var headers []plan.PlanHeader
		for _, h := range entry.Request.Headers {
			k := sanitizeLine(h.Name)
			v := sanitizeLine(h.Value)
			if k == "" || strings.HasPrefix(k, ":") {
				continue
			}
			if isSensitiveHeader(k, v) {
				acc.recordRedacted(k)
				continue
			}
			lower := strings.ToLower(k)
			if harNoiseHeaders[lower] || strings.HasPrefix(lower, "sec-") {
				continue
			}
			headers = append(headers, plan.PlanHeader{
				Key:   k,
				Value: escapeTemplateBraces(escapeEnvRefs(v)),
			})
		}

		var (
			bodyStr   string
			withBody  []plan.PlanBody
			multipart []plan.MultipartField
		)
		if pd := entry.Request.PostData; pd != nil {
			mimeLower := strings.ToLower(strings.TrimSpace(pd.MimeType))
			if semi := strings.IndexByte(mimeLower, ';'); semi >= 0 {
				mimeLower = strings.TrimSpace(mimeLower[:semi])
			}
			switch {
			case len(pd.Params) > 0 && mimeLower == "multipart/form-data":
				for _, p := range pd.Params {
					name := sanitizeLine(p.Name)
					if name == "" {
						continue
					}
					if p.FileName != "" {
						safeFile, _ := sanitizeMultipartFilePath(p.FileName)
						if safeFile != "" {
							multipart = append(multipart, plan.MultipartField{
								Name:        name,
								File:        safeFile,
								Filename:    sanitizeLine(p.FileName),
								ContentType: sanitizeLine(p.ContentType),
							})
							continue
						}
					}
					multipart = append(multipart, plan.MultipartField{
						Name:        name,
						Value:       escapeTemplateBraces(escapeEnvRefs(sanitizeText(p.Value))),
						ContentType: sanitizeLine(p.ContentType),
					})
				}
			case len(pd.Params) > 0 && (pd.Text == "" || mimeLower == "application/x-www-form-urlencoded"):
				for _, p := range pd.Params {
					name := sanitizeLine(p.Name)
					if name == "" {
						continue
					}
					withBody = append(withBody, plan.PlanBody{
						Key:   name,
						Value: escapeTemplateBraces(escapeEnvRefs(sanitizeText(p.Value))),
					})
				}
			case pd.Text != "":
				bodyStr = escapeTemplateBraces(escapeEnvRefs(sanitizeText(pd.Text)))
				if pd.MimeType != "" && !hasHeaderFold(headers, "Content-Type") {
					ct := sanitizeLine(pd.MimeType)
					if ct != "" && !isSensitiveHeader("Content-Type", ct) {
						headers = append(headers, plan.PlanHeader{
							Key:   "Content-Type",
							Value: escapeTemplateBraces(escapeEnvRefs(ct)),
						})
					}
				}
			}
		}

		wantStatus := 0
		if entry.Response.Status >= 200 && entry.Response.Status <= 399 {
			wantStatus = entry.Response.Status
		}

		acc.addStep(importedStep{
			Name:       deriveStepName(method, stepPath, idx+1),
			Path:       stepPath,
			Method:     method,
			Headers:    headers,
			Body:       bodyStr,
			WithBody:   withBody,
			Multipart:  multipart,
			WantStatus: wantStatus,
		})
	}

	if skippedAssets > 0 {
		acc.warn("skipped %d static asset request(s); set IncludeAssets to include them", skippedAssets)
	}
	if skippedOffOrigin > 0 {
		acc.warn("skipped %d off-origin request(s) outside %s", skippedOffOrigin, discovery.SafeURL(acc.baseURL))
	}
	if skippedInvalid > 0 {
		acc.warn("skipped %d entry/entries with invalid or non-http(s) URLs", skippedInvalid)
	}

	if len(acc.steps) == 0 {
		if skippedAssets > 0 && skippedOffOrigin == 0 {
			return nil, errors.New("no eligible requests found in HAR (all entries were filtered as static assets; set IncludeAssets to include them)")
		}
		return nil, errors.New("no eligible same-origin HTTP requests found in HAR")
	}

	return renderPlanYAML(acc, opts)
}

// isStaticAsset reports whether a HAR entry matches a static asset file
// extension or response MIME type (CSS, JavaScript, images, or fonts).
func isStaticAsset(urlPath string, resp harResponse) bool {
	ext := strings.ToLower(path.Ext(urlPath))
	if staticAssetExtensions[ext] {
		return true
	}

	mime := ""
	if resp.Content != nil {
		mime = resp.Content.MimeType
	}
	if mime == "" {
		for _, h := range resp.Headers {
			if strings.EqualFold(strings.TrimSpace(h.Name), "Content-Type") {
				mime = h.Value
				break
			}
		}
	}
	return isStaticAssetMIME(mime)
}

// isStaticAssetMIME reports whether a MIME media type denotes CSS, image, font,
// or JavaScript content.
func isStaticAssetMIME(rawMIME string) bool {
	mime := strings.ToLower(strings.TrimSpace(rawMIME))
	if semi := strings.IndexByte(mime, ';'); semi >= 0 {
		mime = strings.TrimSpace(mime[:semi])
	}
	if mime == "" {
		return false
	}
	return mime == "text/css" ||
		strings.HasPrefix(mime, "image/") ||
		strings.HasPrefix(mime, "font/") ||
		strings.Contains(mime, "javascript") ||
		strings.Contains(mime, "font")
}

// encodeHARQueryString builds a raw URL query string from HAR request.queryString
// entries when request.url itself had no query component.
func encodeHARQueryString(entries []harNameVal) string {
	parts := make([]string, 0, len(entries))
	for _, kv := range entries {
		if kv.Name == "" {
			continue
		}
		parts = append(parts, url.QueryEscape(kv.Name)+"="+url.QueryEscape(kv.Value))
	}
	return strings.Join(parts, "&")
}
