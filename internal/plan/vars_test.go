package plan

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestVarStore_SetGetCloneAndBounds(t *testing.T) {
	vs := NewVarStore()

	// Valid identifier and value round-trip.
	if err := vs.Set("session_id", "sess-123"); err != nil {
		t.Fatalf("Set valid var: %v", err)
	}
	if err := vs.Set("_private1", "val-1"); err != nil {
		t.Fatalf("Set underscore var: %v", err)
	}
	if got, ok := vs.Get("session_id"); !ok || got != "sess-123" {
		t.Fatalf("Get(session_id) = (%q, %v), want (%q, true)", got, ok, "sess-123")
	}
	if _, ok := vs.Get("missing"); ok {
		t.Fatal("Get(missing) unexpectedly returned true")
	}

	// Zero-value and nil VarStore behavior.
	var zero VarStore
	if _, ok := zero.Get("x"); ok {
		t.Fatal("zero VarStore.Get returned true")
	}
	if err := zero.Set("x", "ok"); err != nil {
		t.Fatalf("zero VarStore.Set failed: %v", err)
	}
	if got, ok := zero.Get("x"); !ok || got != "ok" {
		t.Fatalf("zero VarStore.Get(x) = (%q, %v), want (ok, true)", got, ok)
	}
	var nilStore *VarStore
	if _, ok := nilStore.Get("x"); ok {
		t.Fatal("nil VarStore.Get returned true")
	}
	if err := nilStore.Set("x", "ok"); err == nil {
		t.Fatal("nil VarStore.Set should return error")
	}
	clonedFromNil := nilStore.Clone()
	if err := clonedFromNil.Set("a", "b"); err != nil {
		t.Fatalf("Clone of nil VarStore should be usable: %v", err)
	}

	// Clone independence: mutating clone must not affect original, and vice versa.
	cloned := vs.Clone()
	if err := cloned.Set("session_id", "mutated"); err != nil {
		t.Fatalf("cloned.Set: %v", err)
	}
	if err := cloned.Set("only_in_clone", "yes"); err != nil {
		t.Fatalf("cloned.Set new: %v", err)
	}
	if got, _ := vs.Get("session_id"); got != "sess-123" {
		t.Errorf("Clone aliased original map: got %q, want sess-123", got)
	}
	if _, ok := vs.Get("only_in_clone"); ok {
		t.Error("Clone mutation leaked new key into original VarStore")
	}

	// Invalid names rejected.
	for _, badName := range []string{"", "1abc", "a-b", "a.b", "a b", "foo\nbar", " lead", "trail "} {
		if err := vs.Set(badName, "val"); err == nil {
			t.Errorf("Set(%q, ...) expected error for invalid identifier", badName)
		}
	}

	// Control characters in value rejected without echoing the value (S5, S9).
	const ctrlSentinel = "SENTINEL-do-not-echo-ctrl"
	for _, badVal := range []string{
		ctrlSentinel + "\r\nX-Injected: 1",
		ctrlSentinel + "\nline2",
		ctrlSentinel + "\rcarriage",
		ctrlSentinel + "\x00nul",
	} {
		err := vs.Set("tok", badVal)
		if err == nil {
			t.Errorf("Set with control char %q expected error", badVal)
			continue
		}
		if strings.Contains(err.Error(), ctrlSentinel) {
			t.Errorf("Set error leaked value: %q", err.Error())
		}
	}

	// MaxExtractedVarBytes boundary.
	exactMax := strings.Repeat("a", MaxExtractedVarBytes)
	if err := vs.Set("max_ok", exactMax); err != nil {
		t.Fatalf("Set at exact MaxExtractedVarBytes failed: %v", err)
	}
	overMaxSentinel := "SENTINEL-OVERMAX-" + strings.Repeat("b", MaxExtractedVarBytes)
	err := vs.Set("over_max", overMaxSentinel)
	if err == nil {
		t.Fatal("Set above MaxExtractedVarBytes should fail")
	}
	if strings.Contains(err.Error(), "SENTINEL-OVERMAX") {
		t.Errorf("Set oversize error leaked value: %q", err.Error())
	}

	// MaxExtractedVars boundary (updating existing var at capacity still succeeds).
	capped := NewVarStore()
	for i := range MaxExtractedVars {
		if err := capped.Set(fmt.Sprintf("v_%d", i), "x"); err != nil {
			t.Fatalf("Set var %d failed: %v", i, err)
		}
	}
	if err := capped.Set("v_0", "updated"); err != nil {
		t.Fatalf("updating existing var at capacity should succeed: %v", err)
	}
	if err := capped.Set("overflow_var", "x"); err == nil {
		t.Fatal("Set exceeding MaxExtractedVars should fail")
	}
}

func TestVarStore_RedactionNoLeak(t *testing.T) {
	const sentinel = "SENTINEL-do-not-print-0123"
	vs := NewVarStore()
	if err := vs.Set("auth_token", sentinel); err != nil {
		t.Fatalf("Set: %v", err)
	}

	outputs := []string{
		vs.String(),
		vs.GoString(),
		fmt.Sprintf("%v", vs),
		fmt.Sprintf("%+v", vs),
		fmt.Sprintf("%#v", vs),
	}
	rawJSON, err := json.Marshal(vs)
	if err != nil {
		t.Fatalf("json.Marshal(vs): %v", err)
	}
	outputs = append(outputs, string(rawJSON))

	for i, out := range outputs {
		if strings.Contains(out, sentinel) {
			t.Errorf("SEC-10 violation in output[%d]: leaked sentinel in %q", i, out)
		}
		if strings.Contains(out, "auth_token") {
			t.Errorf("redaction output[%d] should not expose variable key names: %q", i, out)
		}
	}
}

func TestVarStore_Interpolate(t *testing.T) {
	vs := NewVarStore()
	if err := vs.Set("id", "42"); err != nil {
		t.Fatal(err)
	}
	if err := vs.Set("name", "outrun"); err != nil {
		t.Fatal(err)
	}
	if err := vs.Set("nested_ref", "{{id}}"); err != nil {
		t.Fatal(err)
	}
	if err := vs.Set("empty_val", ""); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain text", "/static/path", "/static/path"},
		{"single var", "/items/{{id}}", "/items/42"},
		{"multiple vars", "/games/{{name}}/scores/{{id}}", "/games/outrun/scores/42"},
		{"escaped braces", `\{{id}}`, "{{id}}"},
		{"escaped plus real", `\{{literal}}-{{id}}`, "{{literal}}-42"},
		{"json triple braces", `{"nested":{{{id}}}}`, `{"nested":{42}}`},
		{"no recursive re-expansion", "{{nested_ref}}", "{{id}}"},
		{"startup env var untouched", "Bearer ${API_TOKEN}-{{id}}", "Bearer ${API_TOKEN}-42"},
		{"non-brace backslash preserved", `{"msg":"a\nb","path":"c\\d","id":"{{id}}"}`, `{"msg":"a\nb","path":"c\\d","id":"42"}`},
		{"empty var value", "pre-{{empty_val}}-post", "pre--post"},
		{"invalid identifier left literal", "{{123}} {{bad-name}} {{}} {{unclosed", "{{123}} {{bad-name}} {{}} {{unclosed"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := vs.Interpolate(tc.in)
			if err != nil {
				t.Fatalf("Interpolate(%q) unexpected error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("Interpolate(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// Missing variable fails closed naming ONLY the unset variable (never stored values).
	if err := vs.Set("secret_tok", "SENTINEL-never-in-err-999"); err != nil {
		t.Fatal(err)
	}
	_, err := vs.Interpolate("{{secret_tok}}-{{UNSET_VAR_NAME}}")
	if err == nil {
		t.Fatal("Interpolate with unset variable should fail")
	}
	if !strings.Contains(err.Error(), "UNSET_VAR_NAME") {
		t.Errorf("error %q should name missing variable UNSET_VAR_NAME", err.Error())
	}
	if strings.Contains(err.Error(), "SENTINEL-never-in-err-999") {
		t.Errorf("error %q leaked already-expanded secret value", err.Error())
	}

	// Nil VarStore fails closed on {{var}} and still passes plain text / unescapes \{{.
	var nilVS *VarStore
	if got, err := nilVS.Interpolate("plain"); err != nil || got != "plain" {
		t.Errorf("nilVS.Interpolate(plain) = (%q, %v)", got, err)
	}
	if _, err := nilVS.Interpolate("{{id}}"); err == nil || !strings.Contains(err.Error(), "id") {
		t.Errorf("nilVS.Interpolate({{id}}) error = %v, want error naming id", err)
	}
}

func TestVarStore_InterpolateAny_Immutability(t *testing.T) {
	vs := NewVarStore()
	if err := vs.Set("game", "outrun"); err != nil {
		t.Fatal(err)
	}
	if err := vs.Set("id", "99"); err != nil {
		t.Fatal(err)
	}

	// Shared immutable plan template with nested maps and slices.
	template := map[string]any{
		"game":  "{{game}}",
		"count": 5,
		"flag":  true,
		"nested": map[string]any{
			"url":    "/games/{{game}}/{{id}}",
			"static": "unchanged",
			"items": []any{
				"{{id}}",
				map[string]any{"label": "item-{{id}}"},
				42,
			},
		},
		"tags":  []string{"{{game}}", "arcade"},
		"meta":  map[string]string{"env": "${KEEP_ENV}", "id": "{{id}}"},
		"bytes": []byte("raw"),
	}

	gotAny, err := vs.InterpolateAny(template)
	if err != nil {
		t.Fatalf("InterpolateAny: %v", err)
	}
	got, ok := gotAny.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T", gotAny)
	}

	if got["game"] != "outrun" || got["count"] != 5 || got["flag"] != true {
		t.Errorf("top-level mismatch: %+v", got)
	}
	nested := got["nested"].(map[string]any)
	if nested["url"] != "/games/outrun/99" || nested["static"] != "unchanged" {
		t.Errorf("nested mismatch: %+v", nested)
	}
	items := nested["items"].([]any)
	if items[0] != "99" || items[1].(map[string]any)["label"] != "item-99" || items[2] != 42 {
		t.Errorf("items mismatch: %+v", items)
	}
	if !reflect.DeepEqual(got["tags"], []string{"outrun", "arcade"}) {
		t.Errorf("tags mismatch: %+v", got["tags"])
	}
	if !reflect.DeepEqual(got["meta"], map[string]string{"env": "${KEEP_ENV}", "id": "99"}) {
		t.Errorf("meta mismatch: %+v", got["meta"])
	}

	// Mutate EVERY container in the returned deep copy and assert the shared template is 100% untouched (R1).
	got["game"] = "MUTATED"
	got["added"] = "leak"
	nested["static"] = "MUTATED"
	items[0] = "MUTATED"
	items[1].(map[string]any)["label"] = "MUTATED"
	got["tags"].([]string)[0] = "MUTATED"
	got["meta"].(map[string]string)["id"] = "MUTATED"
	got["bytes"].([]byte)[0] = 'X'

	if template["game"] != "{{game}}" {
		t.Errorf("template top-level mutated: %v", template["game"])
	}
	if _, leaked := template["added"]; leaked {
		t.Error("template map received added key from returned copy")
	}
	origNested := template["nested"].(map[string]any)
	if origNested["static"] != "unchanged" {
		t.Errorf("template nested map mutated: %v", origNested["static"])
	}
	origItems := origNested["items"].([]any)
	if origItems[0] != "{{id}}" || origItems[1].(map[string]any)["label"] != "item-{{id}}" {
		t.Errorf("template nested slice/map mutated: %+v", origItems)
	}
	if template["tags"].([]string)[0] != "{{game}}" {
		t.Errorf("template []string mutated: %+v", template["tags"])
	}
	if template["meta"].(map[string]string)["id"] != "{{id}}" {
		t.Errorf("template map[string]string mutated: %+v", template["meta"])
	}
	if string(template["bytes"].([]byte)) != "raw" {
		t.Errorf("template []byte mutated: %q", string(template["bytes"].([]byte)))
	}

	// Missing var inside nested structure fails closed.
	if _, err := vs.InterpolateAny(map[string]any{"deep": []any{"{{missing_nested}}"}}); err == nil || !strings.Contains(err.Error(), "missing_nested") {
		t.Errorf("expected error naming missing_nested, got %v", err)
	}
}

func TestLookupJSONPath(t *testing.T) {
	doc := []byte(`{
		"id": 9007199254740993,
		"price": 19.95,
		"ok": true,
		"disabled": false,
		"empty": "",
		"nothing": null,
		"data": {
			"token": "tok-abc",
			"expr": "a<b&c>d"
		},
		"result": {
			"tools": [
				{"name": "arcade_list_games", "tags": ["read", "fast"]},
				{"name": "arcade_query_scores"}
			]
		}
	}`)

	cases := []struct {
		name   string
		body   []byte
		path   string
		want   string
		wantOK bool
	}{
		{"top-level large int preserved", doc, "id", "9007199254740993", true},
		{"float preserved", doc, "price", "19.95", true},
		{"bool true", doc, "ok", "true", true},
		{"bool false", doc, "disabled", "false", true},
		{"empty string", doc, "empty", "", true},
		{"null literal", doc, "nothing", "null", true},
		{"nested string", doc, "data.token", "tok-abc", true},
		{"array element nested key", doc, "result.tools.0.name", "arcade_list_games", true},
		{"second array element", doc, "result.tools.1.name", "arcade_query_scores", true},
		{"nested array scalar", doc, "result.tools.0.tags.1", "fast", true},
		{"compact JSON object without HTML escaping", doc, "data", `{"expr":"a<b&c>d","token":"tok-abc"}`, true},
		{"compact JSON array", doc, "result.tools.0.tags", `["read","fast"]`, true},
		{"root array path", []byte(`[{"k":"v"}]`), "0.k", "v", true},
		{"missing key", doc, "data.missing", "", false},
		{"out of bounds index", doc, "result.tools.2.name", "", false},
		{"negative index", doc, "result.tools.-1.name", "", false},
		{"leading zero index rejected", doc, "result.tools.01.name", "", false},
		{"non-numeric array index", doc, "result.tools.first.name", "", false},
		{"traverse into scalar", doc, "data.token.sub", "", false},
		{"traverse into null", doc, "nothing.sub", "", false},
		{"empty path", doc, "", "", false},
		{"leading dot", doc, ".id", "", false},
		{"trailing dot", doc, "id.", "", false},
		{"double dot", doc, "data..token", "", false},
		{"empty body", nil, "id", "", false},
		{"invalid JSON", []byte("{broken"), "id", "", false},
		{"trailing garbage rejected", []byte(`{"id":1} trailing`), "id", "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := LookupJSONPath(tc.body, tc.path)
			if ok != tc.wantOK || got != tc.want {
				t.Errorf("LookupJSONPath(%q) = (%q, %v), want (%q, %v)", tc.path, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestVarStore_Extract_AndRedaction(t *testing.T) {
	const (
		headerSentinel = "SENTINEL-HEADER-SECRET-111"
		jsonSentinel   = "SENTINEL-JSON-SECRET-222"
		regexSentinel  = "SENTINEL-REGEX-SECRET-333"
		fullSentinel   = "CODE-444"
	)

	vs := NewVarStore()
	headers := http.Header{
		"Mcp-Session-Id": {headerSentinel},
		"X-Empty":        {""},
	}
	body := []byte(fmt.Sprintf(`{"result":{"token":%q,"items":[{"code":%q}]},"note":"csrf=%s; end"}`, jsonSentinel, fullSentinel, regexSentinel))

	rules := []PlanExtract{
		{Name: "session_id", Header: "mcp-session-id"}, // case-insensitive
		{Name: "api_token", JSON: "result.token"},
		{Name: "csrf_tok", Regex: `csrf=([A-Za-z0-9-]+)`, re: regexp.MustCompile(`csrf=([A-Za-z0-9-]+)`)},
		{Name: "item_code", Regex: `CODE-[0-9]+`}, // no capture group, tests full match + fallback compile
		{Name: "opt_missing", JSON: "result.absent", Optional: true},
		{Name: "req_missing_hdr", Header: "X-Does-Not-Exist"},
		{Name: "req_empty_hdr", Header: "X-Empty"},
		{Name: "req_missing_regex", Regex: `notfound=([0-9]+)`, re: regexp.MustCompile(`notfound=([0-9]+)`)},
	}

	checks := vs.Extract(rules, headers, body)
	if len(checks) != len(rules) {
		t.Fatalf("got %d checks, want %d", len(checks), len(rules))
	}

	wantChecks := []struct {
		name   string
		passed bool
		detail string
	}{
		{"extract:session_id", true, "extracted (value redacted)"},
		{"extract:api_token", true, "extracted (value redacted)"},
		{"extract:csrf_tok", true, "extracted (value redacted)"},
		{"extract:item_code", true, "extracted (value redacted)"},
		{"extract:opt_missing", true, "optional value absent"},
		{"extract:req_missing_hdr", false, "extract value missing"},
		{"extract:req_empty_hdr", false, "extract value missing"},
		{"extract:req_missing_regex", false, "extract value missing"},
	}

	for i, want := range wantChecks {
		got := checks[i]
		if got.Name != want.name || got.Passed != want.passed || got.Detail != want.detail {
			t.Errorf("checks[%d] = %+v, want {Name:%q Passed:%v Detail:%q}", i, got, want.name, want.passed, want.detail)
		}
		for _, leak := range []string{headerSentinel, jsonSentinel, regexSentinel, fullSentinel} {
			if strings.Contains(got.Detail, leak) {
				t.Errorf("SEC-10 violation: checks[%d].Detail leaked %q: %q", i, leak, got.Detail)
			}
		}
	}

	// Verify extracted values are stored in VarStore.
	for name, want := range map[string]string{
		"session_id": headerSentinel,
		"api_token":  jsonSentinel,
		"csrf_tok":   regexSentinel,
		"item_code":  fullSentinel,
	} {
		if got, ok := vs.Get(name); !ok || got != want {
			t.Errorf("vs.Get(%q) = (%q, %v), want (%q, true)", name, got, ok, want)
		}
	}

	// Control-char extracted value fails cleanly without echoing value.
	badHdr := http.Header{"X-Bad": {"SENTINEL-BAD\r\nInjected: 1"}}
	badChecks := vs.Extract([]PlanExtract{{Name: "bad_val", Header: "X-Bad"}}, badHdr, nil)
	if len(badChecks) != 1 || badChecks[0].Passed {
		t.Fatalf("expected CRLF extract to fail, got %+v", badChecks)
	}
	if strings.Contains(badChecks[0].Detail, "SENTINEL-BAD") {
		t.Errorf("SEC-10 violation: failed extract leaked CRLF value: %q", badChecks[0].Detail)
	}
}

func FuzzLookupJSONPath(f *testing.F) {
	f.Add([]byte(`{"result":{"tools":[{"name":"list"}]}}`), "result.tools.0.name")
	f.Add([]byte(`{"id":123,"ok":true,"nested":{"a":"b"}}`), "nested")
	f.Add([]byte(`[1,2,3]`), "2")
	f.Add([]byte(`{"null_val":null,"empty":""}`), "null_val")
	f.Add([]byte(`invalid json`), "a.b")
	f.Add([]byte(`{"a":1} trailing`), "a")

	f.Fuzz(func(t *testing.T, body []byte, path string) {
		val, ok := LookupJSONPath(body, path)
		if !ok {
			if val != "" {
				t.Fatalf("LookupJSONPath returned ok=false with non-empty val %q", val)
			}
			return
		}
		// Successful lookup must never accept empty/malformed paths.
		if path == "" || hasEmptyPathSegment(path) {
			t.Fatalf("LookupJSONPath accepted malformed path %q", path)
		}
		// Re-running on identical input must be deterministic.
		val2, ok2 := LookupJSONPath(body, path)
		if !ok2 || val2 != val {
			t.Fatalf("LookupJSONPath nondeterministic for path %q: (%q,%v) vs (%q,%v)", path, val, ok, val2, ok2)
		}
	})
}

func TestVarStore_Render_EdgeCasesAndBounds(t *testing.T) {
	// Nil VarStore renders plain text, unescapes \{{, invokes built-in generators, and fails closed on unset vars.
	var nilVS *VarStore
	if got, err := nilVS.Render("plain \\{{lit}} ${ENV}", nil); err != nil || got != "plain {{lit}} ${ENV}" {
		t.Fatalf("nilVS.Render plain = (%q, %v)", got, err)
	}
	if got, err := nilVS.Render("{{lower \"ABC\"}}", nil); err != nil || got != "abc" {
		t.Fatalf("nilVS.Render generator = (%q, %v)", got, err)
	}
	if _, err := nilVS.Render("{{unset_var}}", nil); err == nil {
		t.Fatal("nilVS.Render unset var expected error")
	}

	// RenderAny handles map[any]any, map[string]string, []byte, nil containers, and depth limit.
	vs := NewVarStore()
	_ = vs.Set("x", "ok")
	in := map[any]any{
		"s":    "{{x}}",
		"m":    map[string]string{"k": "{{upper \"hi\"}}"},
		"b":    []byte("raw"),
		"nilM": map[string]any(nil),
	}
	outAny, err := vs.RenderAny(in, nil)
	if err != nil {
		t.Fatalf("RenderAny: %v", err)
	}
	out := outAny.(map[any]any)
	if out["s"] != "ok" || out["m"].(map[string]string)["k"] != "HI" || string(out["b"].([]byte)) != "raw" {
		t.Fatalf("RenderAny mismatch: %+v", out)
	}
	out["b"].([]byte)[0] = 'X'
	if string(in["b"].([]byte)) != "raw" {
		t.Fatal("RenderAny aliased []byte")
	}

	// Oversized input containing template delimiters fails cleanly at maxInterpolatedBytes
	// without over-growing the builder beyond maxInterpolatedBytes.
	oversized := strings.Repeat("a", maxInterpolatedBytes+16) + "{{x}}"
	if _, err := vs.Interpolate(oversized); err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("Interpolate(oversized) error = %v, want max size error", err)
	}
	if _, err := vs.Render(oversized, nil); err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("Render(oversized) error = %v, want max size error", err)
	}

	// Exact maxInterpolatedBytes output succeeds for both Interpolate and Render.
	exact := strings.Repeat("a", maxInterpolatedBytes-2) + "{{x}}"
	if got, err := vs.Interpolate(exact); err != nil || len(got) != maxInterpolatedBytes {
		t.Fatalf("Interpolate(exact) = (len=%d, err=%v), want (len=%d, nil)", len(got), err, maxInterpolatedBytes)
	}
	if got, err := vs.Render(exact, nil); err != nil || len(got) != maxInterpolatedBytes {
		t.Fatalf("Render(exact) = (len=%d, err=%v), want (len=%d, nil)", len(got), err, maxInterpolatedBytes)
	}
}
