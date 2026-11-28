package plan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const testOrigin = "http://127.0.0.1:8080/"

func TestParsePlanYAML_SinglePlanFullSchema(t *testing.T) {
	t.Setenv("TEST_SESSION_TOKEN", "tok-abc-123")
	t.Setenv("TEST_API_KEY", "key-xyz-999")
	t.Setenv("TEST_PASSWORD", "s3cr3t!")

	doc := `---
name: shopper
weight: 3
stop-on-fail: true
loop: true
plan:
  - name: landing
    path: /
    chill: 500ms
    want-status: 200
    want-content-type: text/html
    want-title: Neon
    want-selectors: [nav, "#app", .ready]
    want-body:
      - contains: Welcome
        not-contains: Fatal
  - path: /login
    method: post
    chill: 0s
    follow-redirects: false
    stop-on-fail: false
    with-cookies:
      - name: pre_session
        value: "${TEST_SESSION_TOKEN}"
      - key: numeric_flag
        value: 1
      - name: bool_flag
        value: true
      - name: literal_dollar
        value: "$$100-$${NOT_A_VAR}"
    with-headers:
      - key: X-API-Key
        value: "${TEST_API_KEY}"
      - name: X-Bool
        value: false
    with-body:
      - key: user
        value: alice
      - name: pass
        value: "${TEST_PASSWORD}"
      - key: qty
        value: 42
    want-status: "302, 303"
    want-headers:
      - key: Location
        begins-with: /dashboard
      - name: X-Mode
        is-one: "fast, slow"
    want-cookies:
      - name: session
        begins-with: "s_"
      - key: old_session
        absent: true
  - name: api-raw
    path: /api/items
    method: PATCH
    with-headers:
      - key: Content-Type
        value: application/json
    body: '{"token":"${TEST_API_KEY}","price":"$$5"}'
    want-status:
      - 200
      - "201-204"
    want-headers:
      - key: X-Variant
        is-one: [alpha, beta]
...
`
	plans, err := ParsePlanYAML(strings.NewReader(doc), "ignored-default", testOrigin, DefaultMaxPlanItems)
	if err != nil {
		t.Fatalf("ParsePlanYAML failed: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d", len(plans))
	}
	p := plans[0]
	if p.Name != "shopper" || p.Weight != 3 || !p.StopOnFail || !p.Loop {
		t.Fatalf("unexpected plan metadata: %+v", p)
	}
	if !p.HasNonGET() {
		t.Error("expected HasNonGET() == true")
	}
	if len(p.Items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(p.Items))
	}

	// Step 1 checks
	s0 := p.Items[0]
	if s0.Name != "landing" || s0.EffectiveMethod() != http.MethodGet {
		t.Errorf("step 0 mismatch: %+v", s0)
	}
	if s0.Chill == nil || *s0.Chill != 500*time.Millisecond {
		t.Errorf("step 0 chill mismatch: %v", s0.Chill)
	}
	if !s0.ShouldFollowRedirects() || !s0.ShouldStopOnFail(p.StopOnFail) || s0.HasRequestBody() {
		t.Errorf("step 0 helper mismatch: follow=%v stop=%v body=%v", s0.ShouldFollowRedirects(), s0.ShouldStopOnFail(p.StopOnFail), s0.HasRequestBody())
	}

	// Step 2 checks
	s1 := p.Items[1]
	if s1.Name != "step-2" {
		t.Errorf("expected default step name step-2, got %q", s1.Name)
	}
	if s1.Method != http.MethodPost || s1.EffectiveMethod() != http.MethodPost {
		t.Errorf("expected normalized POST, got %q", s1.Method)
	}
	if s1.Chill == nil || *s1.Chill != 0 {
		t.Errorf("expected explicit 0s chill, got %v", s1.Chill)
	}
	if s1.ShouldFollowRedirects() {
		t.Error("expected ShouldFollowRedirects() == false")
	}
	if s1.ShouldStopOnFail(p.StopOnFail) {
		t.Error("expected step-level stop-on-fail=false to override plan default")
	}
	if !s1.HasRequestBody() {
		t.Error("expected HasRequestBody() == true for with-body")
	}
	wantCookies := []PlanCookie{
		{Name: "pre_session", Value: "tok-abc-123"},
		{Name: "numeric_flag", Value: "1"},
		{Name: "bool_flag", Value: "true"},
		{Name: "literal_dollar", Value: "$100-${NOT_A_VAR}"},
	}
	if !reflect.DeepEqual(s1.WithCookies, wantCookies) {
		t.Errorf("WithCookies mismatch:\ngot:  %+v\nwant: %+v", s1.WithCookies, wantCookies)
	}
	wantHeaders := []PlanHeader{
		{Key: "X-API-Key", Value: "key-xyz-999"},
		{Key: "X-Bool", Value: "false"},
	}
	if !reflect.DeepEqual(s1.WithHeaders, wantHeaders) {
		t.Errorf("WithHeaders mismatch:\ngot:  %+v\nwant: %+v", s1.WithHeaders, wantHeaders)
	}
	wantBody := []PlanBody{
		{Key: "user", Value: "alice"},
		{Key: "pass", Value: "s3cr3t!"},
		{Key: "qty", Value: "42"},
	}
	if !reflect.DeepEqual(s1.WithBody, wantBody) {
		t.Errorf("WithBody mismatch:\ngot:  %+v\nwant: %+v", s1.WithBody, wantBody)
	}
	if !reflect.DeepEqual(s1.WantHeaders[1].IsOne, StringList{"fast", "slow"}) {
		t.Errorf("WantHeaders IsOne mismatch: %+v", s1.WantHeaders[1].IsOne)
	}

	// Step 3 checks
	s2 := p.Items[2]
	if s2.Method != http.MethodPatch || !s2.HasRequestBody() {
		t.Errorf("step 2 mismatch: method=%q hasBody=%v", s2.Method, s2.HasRequestBody())
	}
	if s2.Body != `{"token":"key-xyz-999","price":"$5"}` {
		t.Errorf("step 2 Body mismatch: %q", s2.Body)
	}
	if s2.Chill != nil {
		t.Errorf("expected nil chill when omitted, got %v", s2.Chill)
	}
	if !reflect.DeepEqual(s2.WantHeaders[0].IsOne, StringList{"alpha", "beta"}) {
		t.Errorf("step 2 IsOne mismatch: %+v", s2.WantHeaders[0].IsOne)
	}

	// SEC-10: marshaling PlanItem to JSON must never emit sensitive with-*/body/cookie matcher values.
	rawJSON, err := json.Marshal(s1)
	if err != nil {
		t.Fatalf("json.Marshal(PlanItem): %v", err)
	}
	for _, secret := range []string{"tok-abc-123", "key-xyz-999", "s3cr3t!", "with-cookies", "with-headers", "with-body"} {
		if strings.Contains(string(rawJSON), secret) {
			t.Errorf("SEC-10 violation: JSON marshaled PlanItem leaked %q: %s", secret, rawJSON)
		}
	}
}

func TestParsePlanYAML_DefaultNameAndWeightAndAllowedMethods(t *testing.T) {
	doc := `
plan:
  - path: /get
    method: get
  - path: /post
    method: post
  - path: /put
    method: put
  - path: /patch
    method: patch
  - path: /del
    method: delete
  - path: /head
    method: head
  - path: /opt
    method: options
`
	plans, err := ParsePlanYAML(strings.NewReader(doc), "checkout-flow", testOrigin, DefaultMaxPlanItems)
	if err != nil {
		t.Fatalf("ParsePlanYAML: %v", err)
	}
	p := plans[0]
	if p.Name != "checkout-flow" || p.Weight != 1 {
		t.Fatalf("expected default name=checkout-flow weight=1, got %+v", p)
	}
	wantMethods := []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}
	for i, want := range wantMethods {
		if p.Items[i].Method != want {
			t.Errorf("item[%d].Method = %q, want %q", i, p.Items[i].Method, want)
		}
	}

	// GET-only plan HasNonGET == false
	getOnly, err := ParsePlanYAML(strings.NewReader("plan:\n  - path: /\n"), "get-only", testOrigin, DefaultMaxPlanItems)
	if err != nil {
		t.Fatalf("ParsePlanYAML get-only: %v", err)
	}
	if getOnly[0].HasNonGET() {
		t.Error("expected GET-only plan HasNonGET() == false")
	}
}

func TestParsePlanYAML_MultiPersonaBundle(t *testing.T) {
	doc := `
plans:
  - name: browser
    weight: 5
    plan:
      - path: /
  - name: buyer
    weight: 2
    stop-on-fail: true
    plan:
      - path: /cart
        method: POST
        body: "item=1"
  - weight: 0
    plan:
      - path: /about
`
	plans, err := ParsePlanYAML(strings.NewReader(doc), "bundle", testOrigin, DefaultMaxPlanItems)
	if err != nil {
		t.Fatalf("ParsePlanYAML bundle: %v", err)
	}
	if len(plans) != 3 {
		t.Fatalf("expected 3 plans, got %d", len(plans))
	}
	if plans[0].Name != "browser" || plans[0].Weight != 5 {
		t.Errorf("plan 0 mismatch: %+v", plans[0])
	}
	if plans[1].Name != "buyer" || plans[1].Weight != 2 || !plans[1].StopOnFail {
		t.Errorf("plan 1 mismatch: %+v", plans[1])
	}
	if plans[2].Name != "bundle-3" || plans[2].Weight != 1 {
		t.Errorf("plan 2 mismatch (default name + weight 0->1): %+v", plans[2])
	}
}

func TestParsePlanYAML_ValidationErrors(t *testing.T) {
	t.Setenv("BAD_CRLF_ENV", "ok\r\nX-Injected: evil")

	cases := []struct {
		name    string
		yaml    string
		wantSub string
	}{
		{
			name:    "empty doc",
			yaml:    "",
			wantSub: "empty",
		},
		{
			name:    "multi-document YAML rejected",
			yaml:    "plan:\n  - path: /\n---\nplan:\n  - path: /b\n",
			wantSub: "single YAML document",
		},
		{
			name:    "unknown top-level field",
			yaml:    "unknown_field: 1\nplan:\n  - path: /\n",
			wantSub: "unknown_field",
		},
		{
			name:    "unknown step field",
			yaml:    "plan:\n  - path: /\n    bogus: true\n",
			wantSub: "bogus",
		},
		{
			name:    "unknown with-cookies field",
			yaml:    "plan:\n  - path: /\n    with-cookies:\n      - name: a\n        value: b\n        extra: c\n",
			wantSub: "unknown field",
		},
		{
			name:    "unknown want-headers field",
			yaml:    "plan:\n  - path: /\n    want-headers:\n      - key: Server\n        bogus: x\n",
			wantSub: "unknown field",
		},
		{
			name:    "unknown want-cookies field",
			yaml:    "plan:\n  - path: /\n    want-cookies:\n      - name: sid\n        bogus: x\n",
			wantSub: "unknown field",
		},
		{
			name:    "unknown want-body field",
			yaml:    "plan:\n  - path: /\n    want-body:\n      - bogus: x\n",
			wantSub: "bogus",
		},
		{
			name:    "both plan and plans",
			yaml:    "plan:\n  - path: /\nplans:\n  - name: a\n    plan:\n      - path: /\n",
			wantSub: "both top-level",
		},
		{
			name:    "neither plan nor plans",
			yaml:    "name: empty\n",
			wantSub: "must specify top-level",
		},
		{
			name:    "top-level metadata with plans bundle",
			yaml:    "weight: 2\nplans:\n  - name: a\n    plan:\n      - path: /\n",
			wantSub: "cannot be set alongside",
		},
		{
			name:    "empty plans list",
			yaml:    "plans: []\n",
			wantSub: "at least 1 plan",
		},
		{
			name:    "empty plan items",
			yaml:    "plan: []\n",
			wantSub: "at least 1 plan item",
		},
		{
			name:    "negative weight",
			yaml:    "weight: -1\nplan:\n  - path: /\n",
			wantSub: "weight must be >= 0",
		},
		{
			name:    "off-origin path",
			yaml:    "plan:\n  - path: https://evil.test/steal\n",
			wantSub: "must stay on",
		},
		{
			name:    "empty path",
			yaml:    "plan:\n  - name: missing\n",
			wantSub: "must stay on",
		},
		{
			name:    "unsupported HTTP method",
			yaml:    "plan:\n  - path: /\n    method: TRACE\n",
			wantSub: "unsupported HTTP method",
		},
		{
			name:    "negative chill",
			yaml:    "plan:\n  - path: /\n    chill: -5s\n",
			wantSub: "must not be negative",
		},
		{
			name:    "unitless chill integer",
			yaml:    "plan:\n  - path: /\n    chill: 30\n",
			wantSub: "invalid chill duration",
		},
		{
			name:    "both name and key in with-cookies",
			yaml:    "plan:\n  - path: /\n    with-cookies:\n      - name: a\n        key: b\n        value: c\n",
			wantSub: "cannot set both",
		},
		{
			name:    "both key and name in with-headers",
			yaml:    "plan:\n  - path: /\n    with-headers:\n      - key: X-A\n        name: X-B\n        value: c\n",
			wantSub: "cannot set both",
		},
		{
			name:    "both key and name in with-body",
			yaml:    "plan:\n  - path: /\n    with-body:\n      - key: a\n        name: b\n        value: c\n",
			wantSub: "cannot set both",
		},
		{
			name:    "both key and name in want-headers",
			yaml:    "plan:\n  - path: /\n    want-headers:\n      - key: X-A\n        name: X-B\n",
			wantSub: "cannot set both",
		},
		{
			name:    "both name and key in want-cookies",
			yaml:    "plan:\n  - path: /\n    want-cookies:\n      - name: a\n        key: b\n",
			wantSub: "cannot set both",
		},
		{
			name:    "both value and is in want-cookies",
			yaml:    "plan:\n  - path: /\n    want-cookies:\n      - name: a\n        value: x\n        is: y\n",
			wantSub: "cannot set both",
		},
		{
			name:    "absent true with matcher in want-cookies",
			yaml:    "plan:\n  - path: /\n    want-cookies:\n      - name: a\n        absent: true\n        contains: x\n",
			wantSub: "absent: true",
		},
		{
			name:    "with-body and body mutually exclusive",
			yaml:    "plan:\n  - path: /\n    method: POST\n    with-body:\n      - key: a\n        value: 1\n    body: raw\n",
			wantSub: "mutually exclusive",
		},
		{
			name:    "Host header rejected",
			yaml:    "plan:\n  - path: /\n    with-headers:\n      - key: hOsT\n        value: evil.test\n",
			wantSub: "Host",
		},
		{
			name:    "CR/LF in header value",
			yaml:    "plan:\n  - path: /\n    with-headers:\n      - key: X-Test\n        value: \"a\\r\\nb\"\n",
			wantSub: "CR, LF, or NUL",
		},
		{
			name:    "CR/LF in header value via env expansion",
			yaml:    "plan:\n  - path: /\n    with-headers:\n      - key: X-Test\n        value: \"${BAD_CRLF_ENV}\"\n",
			wantSub: "CR, LF, or NUL",
		},
		{
			name:    "NUL in cookie name",
			yaml:    "plan:\n  - path: /\n    with-cookies:\n      - name: \"sid\\x00bad\"\n        value: ok\n",
			wantSub: "CR, LF, or NUL",
		},
		{
			name:    "empty cookie name",
			yaml:    "plan:\n  - path: /\n    with-cookies:\n      - name: \"\"\n        value: x\n",
			wantSub: "name must not be empty",
		},
		{
			name:    "empty header key",
			yaml:    "plan:\n  - path: /\n    with-headers:\n      - key: \"\"\n        value: x\n",
			wantSub: "key must not be empty",
		},
		{
			name:    "empty with-body key",
			yaml:    "plan:\n  - path: /\n    with-body:\n      - key: \"\"\n        value: x\n",
			wantSub: "key must not be empty",
		},
		{
			name:    "empty want-body entry",
			yaml:    "plan:\n  - path: /\n    want-body:\n      - {}\n",
			wantSub: "contains or not-contains",
		},
		{
			name:    "invalid selector",
			yaml:    "plan:\n  - path: /\n    want-selectors: [\"div > span\"]\n",
			wantSub: "must be a tag, #id or .class",
		},
		{
			name:    "unset env var fails closed naming var",
			yaml:    "plan:\n  - path: /\n    with-headers:\n      - key: Authorization\n        value: \"Bearer ${DEFINITELY_UNSET_LEMMINGS_VAR}\"\n",
			wantSub: "DEFINITELY_UNSET_LEMMINGS_VAR",
		},
		{
			name:    "duplicate plan names in bundle",
			yaml:    "plans:\n  - name: dup\n    plan:\n      - path: /\n  - name: dup\n    plan:\n      - path: /b\n",
			wantSub: "duplicate plan name",
		},
		{
			name:    "invalid status range min > max",
			yaml:    "plan:\n  - path: /\n    want-status: \"299-200\"\n",
			wantSub: "min 299 > max 200",
		},
		{
			name:    "status code out of range",
			yaml:    "plan:\n  - path: /\n    want-status: 600\n",
			wantSub: "out of range",
		},
		{
			name:    "empty want-status list",
			yaml:    "plan:\n  - path: /\n    want-status: []\n",
			wantSub: "must not be empty",
		},
		{
			name:    "non-scalar pair value",
			yaml:    "plan:\n  - path: /\n    with-body:\n      - key: a\n        value: [1, 2]\n",
			wantSub: "must be a scalar",
		},
		{
			name:    "empty is-one",
			yaml:    "plan:\n  - path: /\n    want-headers:\n      - key: X-Mode\n        is-one: []\n",
			wantSub: "must not be empty",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParsePlanYAML(strings.NewReader(tc.yaml), "test", testOrigin, DefaultMaxPlanItems)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestNameValueAndKeyValueDirectUnmarshal(t *testing.T) {
	var nv NameValue
	if err := yaml.Unmarshal([]byte("key: sid\nvalue: 123\n"), &nv); err != nil {
		t.Fatalf("NameValue alias unmarshal: %v", err)
	}
	if nv.Name != "sid" || nv.Value != "123" {
		t.Errorf("unexpected NameValue: %+v", nv)
	}
	if err := yaml.Unmarshal([]byte("name: a\nkey: b\nvalue: c\n"), &nv); err == nil {
		t.Error("expected NameValue with both name and key to fail")
	}

	var kv KeyValue
	if err := yaml.Unmarshal([]byte("name: X-Flag\nvalue: true\n"), &kv); err != nil {
		t.Fatalf("KeyValue alias unmarshal: %v", err)
	}
	if kv.Key != "X-Flag" || kv.Value != "true" {
		t.Errorf("unexpected KeyValue: %+v", kv)
	}
	if err := yaml.Unmarshal([]byte("key: a\nname: b\nvalue: c\n"), &kv); err == nil {
		t.Error("expected KeyValue with both key and name to fail")
	}

	// Unquoted null decodes to empty string; quoted "null" stays "null".
	var nvNull NameValue
	if err := yaml.Unmarshal([]byte("name: empty\nvalue: null\n"), &nvNull); err != nil {
		t.Fatalf("NameValue null: %v", err)
	}
	if nvNull.Value != "" {
		t.Errorf("expected empty string for null, got %q", nvNull.Value)
	}
	if err := yaml.Unmarshal([]byte("name: lit\nvalue: \"null\"\n"), &nvNull); err != nil {
		t.Fatalf("NameValue quoted null: %v", err)
	}
	if nvNull.Value != "null" {
		t.Errorf("expected literal \"null\", got %q", nvNull.Value)
	}
}

func TestStatusSpec_ParsingAndMethods(t *testing.T) {
	// Empty spec = 200..299
	var empty StatusSpec
	if !empty.IsEmpty() || !empty.Allows2xx() || empty.Exclusively3xx() {
		t.Fatalf("empty StatusSpec flags mismatch: empty=%v 2xx=%v 3xx=%v", empty.IsEmpty(), empty.Allows2xx(), empty.Exclusively3xx())
	}
	if !empty.Matches(200) || !empty.Matches(299) || empty.Matches(199) || empty.Matches(300) {
		t.Error("empty StatusSpec Matches mismatch")
	}

	// Scalar int, strings, ranges, classes, sequences
	cases := []struct {
		yaml    string
		match   []int
		noMatch []int
		allow2  bool
		only3   bool
	}{
		{"200", []int{200}, []int{201, 302}, true, false},
		{`"200, 201"`, []int{200, 201}, []int{202, 404}, true, false},
		{`"2xx"`, []int{200, 204, 299}, []int{199, 300}, true, false},
		{`"3xx"`, []int{301, 302, 307}, []int{200, 400}, false, true},
		{`"301, 302-308"`, []int{301, 302, 308}, []int{300, 309, 200}, false, true},
		{`"200, 302"`, []int{200, 302}, []int{201, 404}, true, false},
		{`[200, "404", "500-503"]`, []int{200, 404, 500, 503}, []int{201, 504}, true, false},
		{`["301", 302]`, []int{301, 302}, []int{200, 303}, false, true},
		{`"404"`, []int{404}, []int{200}, false, false},
	}

	for _, tc := range cases {
		var spec StatusSpec
		if err := yaml.Unmarshal([]byte(tc.yaml), &spec); err != nil {
			t.Fatalf("unmarshal %s: %v", tc.yaml, err)
		}
		if spec.IsEmpty() {
			t.Errorf("%s should not be empty", tc.yaml)
		}
		if spec.Allows2xx() != tc.allow2 {
			t.Errorf("%s Allows2xx() = %v, want %v", tc.yaml, spec.Allows2xx(), tc.allow2)
		}
		if spec.Exclusively3xx() != tc.only3 {
			t.Errorf("%s Exclusively3xx() = %v, want %v", tc.yaml, spec.Exclusively3xx(), tc.only3)
		}
		for _, c := range tc.match {
			if !spec.Matches(c) {
				t.Errorf("%s should match %d", tc.yaml, c)
			}
		}
		for _, c := range tc.noMatch {
			if spec.Matches(c) {
				t.Errorf("%s should not match %d", tc.yaml, c)
			}
		}
	}

	// ShouldFollowRedirects auto-defaults to false on exclusively 3xx.
	redirItem := PlanItem{Path: "/old", WantStatus: StatusSpec{{Min: 301, Max: 302}}}
	if redirItem.ShouldFollowRedirects() {
		t.Error("exclusively 3xx step should default ShouldFollowRedirects() to false")
	}
	forceTrue := true
	redirItem.FollowRedirects = &forceTrue
	if !redirItem.ShouldFollowRedirects() {
		t.Error("explicit follow-redirects: true should override 3xx default")
	}
	mixedItem := PlanItem{Path: "/maybe", WantStatus: StatusSpec{{Min: 200, Max: 200}, {Min: 302, Max: 302}}}
	if !mixedItem.ShouldFollowRedirects() {
		t.Error("mixed 200+302 step should default ShouldFollowRedirects() to true")
	}
}

func TestExpandEnvStrict(t *testing.T) {
	t.Setenv("FOO", "bar")
	t.Setenv("EMPTY_VAR", "")
	t.Setenv("DOLLAR_VAL", "$100$${FOO}")

	cases := []struct {
		in   string
		want string
	}{
		{"plain", "plain"},
		{"${FOO}", "bar"},
		{"prefix-${FOO}-suffix", "prefix-bar-suffix"},
		{"$${FOO}", "${FOO}"},
		{"$$${FOO}", "$bar"},
		{"$$$${FOO}", "$${FOO}"},
		{"price $$50", "price $50"},
		{"single $5", "single $5"},
		{"${EMPTY_VAR}", ""},
		{"${DOLLAR_VAL}", "$100$${FOO}"}, // substituted values are NOT re-expanded
		{"${123}", "${123}"},
		{"${bad-name}", "${bad-name}"},
		{"${unclosed", "${unclosed"},
	}
	for _, tc := range cases {
		got, err := expandEnvStrict(tc.in)
		if err != nil {
			t.Errorf("expandEnvStrict(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("expandEnvStrict(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if _, err := expandEnvStrict("Bearer ${MISSING_SECRET_XYZ}"); err == nil || !strings.Contains(err.Error(), "MISSING_SECRET_XYZ") {
		t.Errorf("expected error naming MISSING_SECRET_XYZ, got %v", err)
	}
}

func TestLoadSuite_FilesDirsWeightsLimits(t *testing.T) {
	dir := t.TempDir()
	plansDir := filepath.Join(dir, "personas")
	if err := os.MkdirAll(filepath.Join(plansDir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Lexicographically ordered YAML files plus ignored non-YAML and nested YAML.
	writeTestFile(t, filepath.Join(plansDir, "01-browse.yaml"), "weight: 3\nplan:\n  - path: /\n  - path: /games\n")
	writeTestFile(t, filepath.Join(plansDir, "02-buy.yml"), "name: buyer\nweight: 1\nplan:\n  - path: /buy\n    method: POST\n")
	writeTestFile(t, filepath.Join(plansDir, "README.md"), "# ignored")
	writeTestFile(t, filepath.Join(plansDir, "nested", "ignored.yaml"), "plan:\n  - path: /nested\n")

	extraFile := filepath.Join(dir, "extra.yaml")
	writeTestFile(t, extraFile, "name: extra\nweight: 2\nplan:\n  - path: /extra\n")

	suite, err := LoadSuite(plansDir+","+extraFile, testOrigin, DefaultMaxPlanItems)
	if err != nil {
		t.Fatalf("LoadSuite: %v", err)
	}
	if len(suite.Plans) != 3 {
		t.Fatalf("expected 3 plans, got %d (%v)", len(suite.Plans), suite.Names())
	}
	wantNames := []string{"01-browse", "buyer", "extra"}
	if !reflect.DeepEqual(suite.Names(), wantNames) {
		t.Errorf("suite.Names() = %v, want %v", suite.Names(), wantNames)
	}
	if suite.PrimaryName() != "01-browse" {
		t.Errorf("suite.PrimaryName() = %q, want 01-browse", suite.PrimaryName())
	}
	if suite.TotalWeight != 6 || suite.TotalSteps != 4 {
		t.Errorf("TotalWeight=%d TotalSteps=%d, want 6 and 4", suite.TotalWeight, suite.TotalSteps)
	}
	if !suite.HasNonGET() {
		t.Error("expected suite.HasNonGET() == true")
	}

	// Deterministic weight-proportional Pick across 12 cohort indices (weights 3, 1, 2 -> total 6).
	counts := map[string]int{}
	for i := int64(0); i < 12; i++ {
		picked := suite.Pick(i)
		if picked == nil {
			t.Fatalf("Pick(%d) returned nil", i)
		}
		counts[picked.Name]++
	}
	if counts["01-browse"] != 6 || counts["buyer"] != 2 || counts["extra"] != 4 {
		t.Errorf("weighted Pick counts = %v, want 01-browse:6 buyer:2 extra:4", counts)
	}
	if suite.Pick(-1) == nil {
		t.Error("Pick(-1) should wrap safely without panicking")
	}

	// Empty directory must fail.
	emptyDir := filepath.Join(dir, "empty")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSuite(emptyDir, testOrigin, DefaultMaxPlanItems); err == nil {
		t.Error("expected empty plan directory to fail")
	}

	// Max items error message exact format.
	_, err = LoadSuite(filepath.Join(plansDir, "01-browse.yaml"), testOrigin, 1)
	wantMsg := `cannot have more than 1 plan items in "01-browse" — have 2 (override with -max-plan-items)`
	if err == nil || !strings.Contains(err.Error(), wantMsg) {
		t.Errorf("max-items error = %v, want substring %q", err, wantMsg)
	}

	// Duplicate plan name across files must fail.
	dupFile := filepath.Join(dir, "dup.yaml")
	writeTestFile(t, dupFile, "name: buyer\nplan:\n  - path: /dup\n")
	if _, err := LoadSuite(plansDir+","+dupFile, testOrigin, DefaultMaxPlanItems); err == nil || !strings.Contains(err.Error(), "duplicate plan name") {
		t.Errorf("expected duplicate plan name error, got %v", err)
	}

	// MaxSuitePlans (> 100) must fail.
	var sb strings.Builder
	sb.WriteString("plans:\n")
	for i := range MaxSuitePlans + 1 {
		fmt.Fprintf(&sb, "  - name: p-%d\n    plan:\n      - path: /p/%d\n", i, i)
	}
	if _, err := ParsePlanYAML(strings.NewReader(sb.String()), "too-many", testOrigin, DefaultMaxPlanItems); err == nil {
		t.Error("expected > MaxSuitePlans to fail")
	}

	// planReadLimit scaling check.
	if got := planReadLimit(10); got != minPlanReadBytes {
		t.Errorf("planReadLimit(10) = %d, want %d", got, minPlanReadBytes)
	}
	if got := planReadLimit(1000); got != 1000*4096 {
		t.Errorf("planReadLimit(1000) = %d, want %d", got, 1000*4096)
	}
	if got := planReadLimit(1_000_000); got != maxPlanReadBytes {
		t.Errorf("planReadLimit(1_000_000) = %d, want %d", got, maxPlanReadBytes)
	}
}

func TestInspectResponse_HTMLHeadersCookiesAndRedaction(t *testing.T) {
	base := testOrigin
	htmlDoc := []byte(`<!doctype html><html><head><title>Neon Arcade</title></head>
		<body><nav><a href="/games">Games</a><a href="/logout">Sign out</a></nav>
		<main id="app" class="ready"><h1>Insert coin</h1></main></body></html>`)

	step := &PlanItem{
		Name:            "home",
		Path:            "/",
		Method:          http.MethodGet,
		WantStatus:      StatusSpec{{Min: 200, Max: 200}},
		WantContentType: "text/html",
		WantTitle:       "Neon",
		WantBody: []ExpectBody{
			{Contains: "Insert coin", NotContains: "Something went wrong"},
		},
		WantSelectors: []string{"nav", "#app", ".ready"},
		WantHeaders: []ExpectHeader{
			{Key: "x-request-id"},
			{Key: "Cache-Control", Contains: "private", NotContains: "public", BeginsWith: "private", EndsWith: "max-age=60"},
			{Key: "X-Mode", IsOne: StringList{"fast", "turbo"}},
			{Key: "X-Exact", Is: "ok"},
			{Key: "X-Absent-Safe", NotContains: "forbidden"},
			{Key: "Set-Cookie", Contains: "session="},
			{Key: "X-Custom-Token", BeginsWith: "tok_"},
		},
		WantCookies: []ExpectCookie{
			{Name: "session", BeginsWith: "s_", EndsWith: "_end", Contains: "mid", NotContains: "bad"},
			{Name: "theme", Value: "dark"},
			{Name: "tier", IsOne: StringList{"gold", "silver"}},
			{Name: "present_only"},
			{Name: "deleted_cookie", Absent: true},
		},
	}

	hdrs := http.Header{}
	hdrs.Add("X-Request-Id", "req-123")
	hdrs.Add("Cache-Control", "no-transform")
	hdrs.Add("Cache-Control", "private, max-age=60")
	hdrs.Add("X-Mode", "turbo")
	hdrs.Add("X-Exact", "ok")
	hdrs.Add("Set-Cookie", "session=s_mid_supersecret_end; HttpOnly")
	hdrs.Add("X-Custom-Token", "tok_verysecretvalue999")

	cookies := []*http.Cookie{
		{Name: "session", Value: "s_mid_supersecret_end"},
		{Name: "theme", Value: "dark"},
		{Name: "tier", Value: "gold"},
		{Name: "present_only", Value: "raw-present-secret"},
	}

	page, links := InspectResponse(ResponseInput{
		Method:      http.MethodGet,
		Body:        htmlDoc,
		ContentType: "text/html; charset=utf-8",
		Status:      200,
		Headers:     hdrs,
		Cookies:     cookies,
		Step:        step,
		Base:        base,
	})
	if page.FailedChecks() != 0 {
		t.Fatalf("expected all checks to pass, checks: %+v", page.Checks)
	}
	if page.Title != "Neon Arcade" {
		t.Errorf("unexpected title: %q", page.Title)
	}
	for _, link := range links {
		if strings.Contains(link, "logout") {
			t.Errorf("logout link should have been filtered: %q", link)
		}
	}

	// SEC-10: verify no sensitive header value or raw cookie value appears in any CheckResult.Detail.
	for _, c := range page.Checks {
		for _, leak := range []string{"s_mid_supersecret_end", "tok_verysecretvalue999", "raw-present-secret", "dark", "gold"} {
			if strings.Contains(c.Detail, leak) {
				t.Errorf("SEC-10 violation in check %q detail %q (leaked %q)", c.Name, c.Detail, leak)
			}
		}
	}

	// Also verify SEC-10 on FAILED sensitive header & cookie checks.
	failStep := &PlanItem{
		Name: "fail-sec",
		Path: "/",
		WantHeaders: []ExpectHeader{
			{Key: "Authorization", Is: "Bearer wrong"},
			{Key: "X-Api-Key", Contains: "wrong"},
			{Key: "PHPSESSID", Is: "wrong"},
			{Key: "X-User-Secret", Is: "wrong"},
			{Key: "X-DB-Password", Is: "wrong"},
			{Key: "X-Session-Id", Is: "wrong"},
			{Key: "X-Debug-Info", Is: "expected"},
		},
		WantCookies: []ExpectCookie{
			{Name: "session", Is: "different"},
			{Name: "theme", Absent: true},
		},
	}
	failHdrs := http.Header{
		"Authorization": {"Bearer topsecretjwtvalue123456"},
		"X-Api-Key":     {"apikey-top-secret-val"},
		"Phpsessid":     {"phpsess-secret-val"},
		"X-User-Secret": {"user-secret-val"},
		"X-Db-Password": {"db-password-val"},
		"X-Session-Id":  {"sess-id-val"},
		"X-Debug-Info":  {"Bearer eyJhbGciOiJIUzI1NiJ9.eyJ1IjoxfQ.sig1234567890"},
	}
	failPage, _ := InspectResponse(ResponseInput{
		Method:      http.MethodGet,
		Body:        htmlDoc,
		ContentType: "text/html",
		Status:      200,
		Headers:     failHdrs,
		Cookies:     cookies,
		Step:        failStep,
		Base:        base,
	})
	if failPage.FailedChecks() != 9 {
		t.Fatalf("expected 9 failed checks, got %d: %+v", failPage.FailedChecks(), failPage.Checks)
	}
	for _, c := range failPage.Checks {
		for _, leak := range []string{
			"topsecretjwtvalue123456",
			"apikey-top-secret-val",
			"phpsess-secret-val",
			"user-secret-val",
			"db-password-val",
			"sess-id-val",
			"eyJhbGciOiJIUzI1NiJ9",
			"s_mid_supersecret_end",
			"dark",
		} {
			if strings.Contains(c.Detail, leak) {
				t.Errorf("SEC-10 violation on failed check %q detail %q (leaked %q)", c.Name, c.Detail, leak)
			}
		}
	}

	// Header NotContains must fail if ANY multi-value contains the forbidden substring.
	multiHdr := http.Header{"Cache-Control": {"private", "public"}}
	multiStep := &PlanItem{
		WantHeaders: []ExpectHeader{{Key: "Cache-Control", Contains: "private", NotContains: "public"}},
	}
	multiPage, _ := InspectResponse(ResponseInput{
		Method:      http.MethodGet,
		Body:        []byte("ok"),
		ContentType: "text/plain",
		Status:      200,
		Headers:     multiHdr,
		Step:        multiStep,
		Base:        base,
	})
	if multiPage.FailedChecks() != 1 {
		t.Errorf("expected multi-value NotContains failure, got %+v", multiPage.Checks)
	}
}

func TestInspectResponse_NotBlankRules(t *testing.T) {
	blankHTML := []byte(`<html><body></body></html>`)

	// 1. Blank 200 GET HTML fails not-blank.
	p1, _ := InspectPage(blankHTML, "text/html", 200, nil, testOrigin)
	if p1.FailedChecks() == 0 {
		t.Fatalf("expected blank 200 GET HTML to fail not-blank: %+v", p1.Checks)
	}

	// 2. SPA with script is NOT blank.
	spa, _ := InspectPage([]byte(`<html><body><div id="root"></div><script src="/app.js"></script></body></html>`), "text/html", 200, nil, testOrigin)
	if spa.FailedChecks() != 0 {
		t.Fatalf("expected SPA with script to pass: %+v", spa.Checks)
	}

	// 3. HEAD skips not-blank.
	headPage, _ := InspectResponse(ResponseInput{
		Method:      http.MethodHead,
		Body:        nil,
		ContentType: "text/html",
		Status:      200,
		Base:        testOrigin,
	})
	if headPage.FailedChecks() != 0 {
		t.Fatalf("expected HEAD to skip not-blank: %+v", headPage.Checks)
	}

	// 4. 204 and 304 skip not-blank.
	p204, _ := InspectResponse(ResponseInput{
		Method:      http.MethodDelete,
		Body:        nil,
		ContentType: "text/html",
		Status:      http.StatusNoContent,
		Base:        testOrigin,
	})
	if p204.FailedChecks() != 0 {
		t.Fatalf("expected 204 to skip not-blank: %+v", p204.Checks)
	}

	step304 := &PlanItem{WantStatus: StatusSpec{{Min: 304, Max: 304}}}
	p304, _ := InspectResponse(ResponseInput{
		Method:      http.MethodGet,
		Body:        nil,
		ContentType: "text/html",
		Status:      http.StatusNotModified,
		Step:        step304,
		Base:        testOrigin,
	})
	if p304.FailedChecks() != 0 {
		t.Fatalf("expected 304 to skip not-blank: %+v", p304.Checks)
	}

	// 5. Exclusively non-2xx want-status (e.g. 404 or 302) skips not-blank.
	step404 := &PlanItem{WantStatus: StatusSpec{{Min: 404, Max: 404}}}
	p404, _ := InspectResponse(ResponseInput{
		Method:      http.MethodGet,
		Body:        blankHTML,
		ContentType: "text/html",
		Status:      404,
		Step:        step404,
		Base:        testOrigin,
	})
	if p404.FailedChecks() != 0 {
		t.Fatalf("expected exclusively non-2xx step to skip not-blank: %+v", p404.Checks)
	}
}

func FuzzParsePlan(f *testing.F) {
	f.Add([]byte("plan:\n  - path: /\n"))
	f.Add([]byte("name: test\nweight: 2\nplan:\n  - name: login\n    path: /login\n    method: POST\n    want-status: \"200, 302\"\n    with-body:\n      - key: a\n        value: 1\n"))
	f.Add([]byte("plans:\n  - name: a\n    plan:\n      - path: /\n  - name: b\n    plan:\n      - path: /b\n"))
	f.Add([]byte("plan:\n  - path: /\n    want-headers:\n      - key: Server\n        is-one: [a, b]\n    want-cookies:\n      - name: sid\n        absent: true\n"))
	f.Add([]byte("---\nplan:\n  - path: /\n---\nplan:\n  - path: /2\n"))
	f.Add([]byte("protocol: mcp\nplan:\n  - mcp-tool: list\n    extract:\n      - name: id\n        json: result.id\n    want-json:\n      - path: error\n        exists: false\n"))
	f.Add([]byte("plan:\n  - path: /items/{{id}}\n    ws-send: ping\n    ws-wait: 1s\n    sse-events: 2\n    sse-duration: 500ms\n"))
	f.Add([]byte("feeders:\n  - name: u\n    file: users.csv\nsetup:\n  - path: /init\nplan:\n  - path: /jobs/{{feed.u.id}}\n    if: 'exists {{token}}'\n    retry:\n      attempts: 3\n      backoff: 50ms\n    poll-until:\n      timeout: 5s\n      want-status: 200\n  - grpc-method: pkg.Svc/Call\n    want-grpc-code: OK\nteardown:\n  - path: /cleanup\n    method: DELETE\n"))

	f.Fuzz(func(t *testing.T, data []byte) {
		plans, err := ParsePlanYAML(bytes.NewReader(data), "fuzz", testOrigin, 64)
		if err != nil {
			return
		}
		if len(plans) == 0 || len(plans) > MaxSuitePlans {
			t.Fatalf("unexpected plan count %d", len(plans))
		}
		for _, p := range plans {
			if p.Weight < 1 {
				t.Fatalf("invalid weight %d", p.Weight)
			}
			if len(p.Items) == 0 || len(p.Items) > 64 {
				t.Fatalf("unexpected item count %d", len(p.Items))
			}
			for _, item := range p.Items {
				if item.Chill != nil && *item.Chill < 0 {
					t.Fatalf("negative chill accepted: %v", *item.Chill)
				}
				if item.WSWait != nil && *item.WSWait < 0 {
					t.Fatalf("negative ws-wait accepted: %v", *item.WSWait)
				}
				if item.SSEDuration != nil && *item.SSEDuration < 0 {
					t.Fatalf("negative sse-duration accepted: %v", *item.SSEDuration)
				}
				if item.SSEEvents < 0 {
					t.Fatalf("negative sse-events accepted: %d", item.SSEEvents)
				}
				if len(item.WithBody) > 0 && item.Body != "" {
					t.Fatalf("both with-body and body accepted")
				}
				for _, ex := range item.Extract {
					if ex.Regex != "" && ex.re == nil {
						t.Fatalf("uncompiled extract regex accepted: %q", ex.Regex)
					}
				}
			}
		}
	})
}

func TestExtractErrorBody_HTML_JSON_XML_Text_AndScrub(t *testing.T) {
	hdr := http.Header{
		"X-Request-Id":  {"req-42"},
		"Retry-After":   {"5"},
		"Set-Cookie":    {"session=supersecretcookie"},
		"Authorization": {"Bearer secret-token-123"},
	}

	// 1. JSON Problem Details (RFC 7807)
	jsonBody := []byte(`{"type":"about:blank","title":"Gateway Fault","code":"E_UPSTREAM","error":"upstream timeout","detail":"Bearer eyJhbGciOiJIUzI1NiJ9.eyJ1IjoxfQ.sig failed","request_id":"req-42"}`)
	exJSON := ExtractErrorBody(502, "application/problem+json", hdr, jsonBody)
	if exJSON.Format != "json" || exJSON.ErrorCode != "E_UPSTREAM" || exJSON.RequestID != "req-42" {
		t.Errorf("JSON extraction mismatch: %+v", exJSON)
	}
	if strings.Contains(exJSON.Summary+strings.Join(exJSON.Details, " ")+exJSON.BodyExcerpt, "eyJhbGciOiJIUzI1NiJ9") {
		t.Errorf("JSON extractor leaked bearer token: %+v", exJSON)
	}
	if _, leaked := exJSON.ResponseHeaders["Set-Cookie"]; leaked {
		t.Error("Set-Cookie must NOT appear in allowlisted ResponseHeaders")
	}
	if exJSON.ResponseHeaders["X-Request-Id"] != "req-42" {
		t.Errorf("expected allowlisted X-Request-Id header, got %v", exJSON.ResponseHeaders)
	}

	// 2. HTML error page with stack trace & script stripping
	htmlBody := []byte(`<!doctype html><html><head><title>500 Internal Error</title><script>var secret="x";</script></head>
		<body><h1>Database Pool Exhausted</h1><div class="alert">could not acquire pg connection</div>
		<pre>goroutine 1 [running]:
main.handleCheckout()
	/app/checkout.go:42</pre></body></html>`)
	exHTML := ExtractErrorBody(500, "text/html; charset=utf-8", hdr, htmlBody)
	if exHTML.Format != "html" || !strings.Contains(exHTML.Headline, "could not acquire pg connection") {
		t.Errorf("HTML extraction mismatch: %+v", exHTML)
	}
	if !strings.Contains(strings.Join(exHTML.Details, " "), "Database Pool Exhausted") {
		t.Errorf("expected h1 in HTML details, got %+v", exHTML.Details)
	}
	if !strings.Contains(exHTML.StackTrace, "goroutine 1") {
		t.Errorf("expected stack trace extraction, got %q", exHTML.StackTrace)
	}
	if strings.Contains(exHTML.BodyExcerpt, "var secret") {
		t.Errorf("script contents should be stripped from HTML excerpt: %q", exHTML.BodyExcerpt)
	}

	// 3. XML error body (S3/SOAP style)
	xmlBody := []byte(`<?xml version="1.0"?><Error><Code>AccessDenied</Code><Message>Access Denied</Message><RequestId>XML-99</RequestId></Error>`)
	exXML := ExtractErrorBody(403, "application/xml", nil, xmlBody)
	if exXML.Format != "xml" || exXML.ErrorCode != "AccessDenied" || exXML.RequestID != "XML-99" {
		t.Errorf("XML extraction mismatch: %+v", exXML)
	}

	// 4. Plain text
	exText := ExtractErrorBody(503, "text/plain", nil, []byte("503 Service Temporarily Unavailable\nTry again later"))
	if exText.Format != "text" || !strings.Contains(exText.Summary, "503 Service") {
		t.Errorf("text extraction mismatch: %+v", exText)
	}
}

func FuzzExtractErrorBody(f *testing.F) {
	f.Add(500, "text/html", []byte("<h1>Boom</h1><p>password=secret123</p>"))
	f.Add(502, "application/json", []byte(`{"error":"bad gateway","code":"E502"}`))
	f.Add(403, "application/xml", []byte(`<Error><Code>Denied</Code></Error>`))
	f.Add(503, "text/plain", []byte("overloaded"))
	f.Fuzz(func(t *testing.T, status int, ct string, body []byte) {
		ex := ExtractErrorBody(status, ct, nil, body)
		if len(ex.BodyExcerpt) > maxBodyExcerptBytes+16 {
			t.Fatalf("excerpt exceeded bound: %d", len(ex.BodyExcerpt))
		}
	})
}

func BenchmarkExtractErrorBody(b *testing.B) {
	hdr := http.Header{"X-Request-Id": {"req-bench-1"}, "Retry-After": {"2"}}
	htmlBody := []byte(`<!doctype html><html><head><title>500 Error</title></head><body><h1>Database Fault</h1><div class="alert">pool exhausted</div><pre>goroutine 1 [running]:\nmain.go:42</pre></body></html>`)
	jsonBody := []byte(`{"title":"Gateway Timeout","code":"E_TIMEOUT","error":"upstream timed out","request_id":"req-bench-1"}`)

	b.ResetTimer()
	for range b.N {
		_ = ExtractErrorBody(500, "text/html; charset=utf-8", hdr, htmlBody)
		_ = ExtractErrorBody(504, "application/problem+json", hdr, jsonBody)
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestParsePlanYAML_V21ProtocolsExtractWantJSONAndEnv(t *testing.T) {
	t.Setenv("TEST_MCP_GAME", "outrun")
	t.Setenv("TEST_MCP_TOKEN", "SENTINEL-mcp-env-secret-111")
	t.Setenv("TEST_RPC_PARAM", "SENTINEL-rpc-env-secret-222")
	t.Setenv("TEST_WS_SECRET", "SENTINEL-ws-env-secret-333")

	doc := `
name: v21-full
weight: 2
protocol: mcp
plan:
  - name: list-tools
    mcp-method: tools/list
    extract:
      - name: session_id
        header: Mcp-Session-Id
      - name: first_tool
        json: result.tools.0.name
      - name: opt_hint
        regex: 'hint=([a-z]+)'
        optional: true
    want-json:
      - path: result.tools.0.name
        begins-with: arcade_
        ends-with: _games
        contains: list
        not-contains: reset
        is-one: [arcade_list_games, arcade_query_scores]
      - path: error
        exists: false
      - path: result.count
        is: 4
      - path: result.ok
        is: true
  - name: call-tool
    path: /mcp
    mcp-tool: arcade_query_scores
    mcp-args:
      game: "${TEST_MCP_GAME}"
      auth: "${TEST_MCP_TOKEN}"
      nested:
        tool: "{{first_tool}}"
        list: ["${TEST_MCP_GAME}", "{{session_id}}", 10]
  - name: rpc-call
    path: /rpc
    rpc-method: arcade.echo
    rpc-params:
      token: "${TEST_RPC_PARAM}"
      id: "{{session_id}}"
  - name: ws-ping
    path: /ws
    ws-send: '{"auth":"${TEST_WS_SECRET}","id":"{{session_id}}"}'
    ws-expect: '"pong":true'
    ws-wait: 2s
    ws-close: true
  - name: sse-feed
    path: /events
    sse-events: 5
    sse-duration: 3s
    want-event: score
  - name: http-dynamic
    protocol: http
    path: /items/{{session_id}}?tab={{first_tool}}
    want-status: 200
`

	plans, err := ParsePlanYAML(strings.NewReader(doc), "ignored", testOrigin, DefaultMaxPlanItems)
	if err != nil {
		t.Fatalf("ParsePlanYAML v2.1 failed: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d", len(plans))
	}
	p := plans[0]
	if p.Protocol != "mcp" {
		t.Errorf("plan.Protocol = %q, want mcp", p.Protocol)
	}
	if !p.HasNonHTTP() {
		t.Error("expected HasNonHTTP() == true")
	}
	if !p.HasNonGET() {
		t.Error("expected HasNonGET() == true for plan with non-HTTP steps")
	}

	suite, err := NewSuite(plans)
	if err != nil {
		t.Fatalf("NewSuite: %v", err)
	}
	if !suite.HasNonHTTP() || !suite.HasNonGET() {
		t.Errorf("suite.HasNonHTTP=%v HasNonGET=%v, want true, true", suite.HasNonHTTP(), suite.HasNonGET())
	}

	// Step 0: MCP tools/list with empty path, extract, and want-json.
	s0 := p.Items[0]
	if s0.Path != "" {
		t.Errorf("non-HTTP step without path should default to empty, got %q", s0.Path)
	}
	if s0.EffectiveProtocol(p.Protocol, "http") != "mcp" {
		t.Errorf("step 0 EffectiveProtocol = %q, want mcp", s0.EffectiveProtocol(p.Protocol, "http"))
	}
	if len(s0.Extract) != 3 || s0.Extract[2].re == nil {
		t.Fatalf("step 0 Extract not compiled properly: %+v", s0.Extract)
	}
	if len(s0.WantJSON) != 4 || s0.WantJSON[1].Exists == nil || *s0.WantJSON[1].Exists != false {
		t.Fatalf("step 0 WantJSON mismatch: %+v", s0.WantJSON)
	}
	if s0.WantJSON[2].Is != "4" || s0.WantJSON[3].Is != "true" {
		t.Errorf("WantJSON scalar coercion mismatch: %q, %q", s0.WantJSON[2].Is, s0.WantJSON[3].Is)
	}

	// Step 1: MCPArgs env expanded while {{runtime_var}} preserved.
	s1 := p.Items[1]
	if s1.MCPArgs["game"] != "outrun" || s1.MCPArgs["auth"] != "SENTINEL-mcp-env-secret-111" {
		t.Errorf("step 1 MCPArgs env expansion mismatch: %+v", s1.MCPArgs)
	}
	nested := s1.MCPArgs["nested"].(map[string]any)
	if nested["tool"] != "{{first_tool}}" {
		t.Errorf("runtime {{var}} should not be altered at load time: %v", nested["tool"])
	}
	nestedList := nested["list"].([]any)
	if nestedList[0] != "outrun" || nestedList[1] != "{{session_id}}" || nestedList[2] != 10 {
		t.Errorf("nested MCPArgs list mismatch: %+v", nestedList)
	}

	// Step 2: JSON-RPC
	s2 := p.Items[2]
	if s2.EffectiveProtocol(p.Protocol, "http") != "jsonrpc" {
		t.Errorf("step 2 EffectiveProtocol = %q, want jsonrpc", s2.EffectiveProtocol(p.Protocol, "http"))
	}
	rpcMap := s2.RPCParams.(map[string]any)
	if rpcMap["token"] != "SENTINEL-rpc-env-secret-222" || rpcMap["id"] != "{{session_id}}" {
		t.Errorf("step 2 RPCParams mismatch: %+v", rpcMap)
	}

	// Step 3: WebSocket
	s3 := p.Items[3]
	if s3.EffectiveProtocol(p.Protocol, "http") != "ws" {
		t.Errorf("step 3 EffectiveProtocol = %q, want ws", s3.EffectiveProtocol(p.Protocol, "http"))
	}
	if s3.WSWait == nil || *s3.WSWait != 2*time.Second || !s3.WSClose {
		t.Errorf("step 3 WS fields mismatch: wait=%v close=%v", s3.WSWait, s3.WSClose)
	}
	if !strings.Contains(s3.WSSend, "SENTINEL-ws-env-secret-333") || !strings.Contains(s3.WSSend, "{{session_id}}") {
		t.Errorf("step 3 WSSend expansion mismatch: %q", s3.WSSend)
	}

	// Step 4: SSE
	s4 := p.Items[4]
	if s4.EffectiveProtocol(p.Protocol, "http") != "sse" {
		t.Errorf("step 4 EffectiveProtocol = %q, want sse", s4.EffectiveProtocol(p.Protocol, "http"))
	}
	if s4.SSEEvents != 5 || s4.SSEDuration == nil || *s4.SSEDuration != 3*time.Second || s4.WantEvent != "score" {
		t.Errorf("step 4 SSE fields mismatch: %+v", s4)
	}

	// Step 5: HTTP with dynamic relative path
	s5 := p.Items[5]
	if s5.EffectiveProtocol(p.Protocol, "http") != "http" {
		t.Errorf("step 5 EffectiveProtocol = %q, want http", s5.EffectiveProtocol(p.Protocol, "http"))
	}

	// SEC-10: JSON marshaling PlanItem must NEVER leak MCPArgs, RPCParams, or WSSend secrets.
	for idx, item := range []PlanItem{s1, s2, s3} {
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("json.Marshal(item %d): %v", idx, err)
		}
		for _, leak := range []string{
			"SENTINEL-mcp-env-secret-111",
			"SENTINEL-rpc-env-secret-222",
			"SENTINEL-ws-env-secret-333",
		} {
			if strings.Contains(string(raw), leak) {
				t.Errorf("SEC-10 violation: json.Marshal(PlanItem) leaked %q: %s", leak, raw)
			}
		}
	}
}

func TestParsePlanYAML_EffectiveProtocolPrecedence(t *testing.T) {
	dur := time.Second
	cases := []struct {
		name      string
		item      PlanItem
		planProto string
		defProto  string
		want      string
	}{
		{"infer mcp from tool", PlanItem{MCPTool: "t", Protocol: "http"}, "ws", "sse", "mcp"},
		{"infer mcp from method", PlanItem{MCPMethod: "ping"}, "http", "http", "mcp"},
		{"infer jsonrpc", PlanItem{RPCMethod: "arcade.ping"}, "http", "http", "jsonrpc"},
		{"infer ws from send", PlanItem{WSSend: "hi"}, "http", "http", "ws"},
		{"infer ws from expect", PlanItem{WSExpect: "pong"}, "http", "http", "ws"},
		{"infer ws from close", PlanItem{WSClose: true}, "http", "http", "ws"},
		{"infer sse from events", PlanItem{SSEEvents: 3}, "http", "http", "sse"},
		{"infer sse from duration", PlanItem{SSEDuration: &dur}, "http", "http", "sse"},
		{"infer sse from want-event", PlanItem{WantEvent: "tick"}, "http", "http", "sse"},
		{"fallback to item protocol", PlanItem{Protocol: "ws"}, "mcp", "http", "ws"},
		{"fallback to plan protocol", PlanItem{}, "jsonrpc", "http", "jsonrpc"},
		{"fallback to default protocol", PlanItem{}, "", "sse", "sse"},
		{"default http", PlanItem{}, "", "", "http"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.item.EffectiveProtocol(tc.planProto, tc.defProto); got != tc.want {
				t.Errorf("EffectiveProtocol = %q, want %q", got, tc.want)
			}
		})
	}

	// HTTP-only GET plan must still report HasNonHTTP=false and HasNonGET=false.
	httpPlans, err := ParsePlanYAML(strings.NewReader("plan:\n  - path: /items/{{id}}\n"), "http-only", testOrigin, DefaultMaxPlanItems)
	if err != nil {
		t.Fatalf("ParsePlanYAML http-only: %v", err)
	}
	if httpPlans[0].HasNonHTTP() || httpPlans[0].HasNonGET() {
		t.Errorf("GET-only HTTP plan: HasNonHTTP=%v HasNonGET=%v, want false, false", httpPlans[0].HasNonHTTP(), httpPlans[0].HasNonGET())
	}
	httpSuite, err := NewSuite(httpPlans)
	if err != nil {
		t.Fatal(err)
	}
	if httpSuite.HasNonHTTP() || httpSuite.HasNonGET() {
		t.Error("HTTP-only suite should report HasNonHTTP=false and HasNonGET=false")
	}
}

func TestParsePlanYAML_MultiTargetAndNonHTTPHitOrigins(t *testing.T) {
	// Comma-separated HTTP pool uses first target as origin.
	poolHit := "http://127.0.0.1:8081, http://127.0.0.1:8082"
	if _, err := ParsePlanYAML(strings.NewReader("plan:\n  - path: /items/{{id}}\n"), "pool", poolHit, DefaultMaxPlanItems); err != nil {
		t.Fatalf("multi-target HTTP pool should accept relative dynamic path: %v", err)
	}
	if _, err := ParsePlanYAML(strings.NewReader("plan:\n  - path: https://evil.com/{{id}}\n"), "pool-escape", poolHit, DefaultMaxPlanItems); err == nil {
		t.Error("multi-target HTTP pool should reject off-origin dynamic path")
	}
	// Mixed scheme family pool rejected by discovery.ParseTargets.
	if _, err := ParsePlanYAML(strings.NewReader("plan:\n  - path: /\n"), "mixed-pool", "http://127.0.0.1:8081,ws://127.0.0.1:8082/ws", DefaultMaxPlanItems); err == nil {
		t.Error("mixed scheme family pool should fail closed")
	}

	// ws:// and wss:// hit targets with optional or same-origin paths.
	wsDoc := "protocol: ws\nplan:\n  - ws-send: ping\n  - path: /rooms/{{room}}\n    ws-send: join\n"
	if _, err := ParsePlanYAML(strings.NewReader(wsDoc), "ws-plan", "ws://127.0.0.1:8080/ws", DefaultMaxPlanItems); err != nil {
		t.Fatalf("ws:// target plan failed: %v", err)
	}
	if _, err := ParsePlanYAML(strings.NewReader(wsDoc), "wss-plan", "wss://example.com/ws", DefaultMaxPlanItems); err != nil {
		t.Fatalf("wss:// target plan failed: %v", err)
	}
	if _, err := ParsePlanYAML(strings.NewReader("protocol: ws\nplan:\n  - path: wss://evil.com/{{room}}\n    ws-send: join\n"), "ws-escape", "wss://example.com/ws", DefaultMaxPlanItems); err == nil {
		t.Error("wss:// target should reject off-origin ws path")
	}

	// stdio:// hit target with MCP steps (empty path allowed, HTTP or non-empty URL path rejected).
	mcpDoc := "protocol: mcp\nplan:\n  - mcp-method: tools/list\n  - mcp-tool: list_projects\n"
	if _, err := ParsePlanYAML(strings.NewReader(mcpDoc), "stdio-mcp", "stdio://local", DefaultMaxPlanItems); err != nil {
		t.Fatalf("stdio:// MCP plan failed: %v", err)
	}
	if _, err := ParsePlanYAML(strings.NewReader("plan:\n  - path: /\n"), "stdio-http", "stdio://local", DefaultMaxPlanItems); err == nil {
		t.Error("HTTP step against stdio:// target should fail")
	}
	if _, err := ParsePlanYAML(strings.NewReader("protocol: mcp\nplan:\n  - path: /mcp\n    mcp-method: tools/list\n"), "stdio-path", "stdio://local", DefaultMaxPlanItems); err == nil {
		t.Error("non-empty URL path against stdio:// target should fail")
	}
}

func TestParsePlanYAML_V21ValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantSub string
	}{
		{
			name:    "unsupported plan protocol",
			yaml:    "protocol: telnet\nplan:\n  - path: /\n",
			wantSub: "unsupported protocol",
		},
		{
			name:    "unsupported step protocol",
			yaml:    "plan:\n  - path: /\n    protocol: ftp\n",
			wantSub: "unsupported protocol",
		},
		{
			name:    "top-level protocol with plans bundle",
			yaml:    "protocol: mcp\nplans:\n  - name: a\n    plan:\n      - mcp-method: ping\n",
			wantSub: "cannot be set alongside",
		},
		{
			name:    "dynamic path off-origin https://evil.com/{{id}}",
			yaml:    "plan:\n  - path: https://evil.com/{{id}}\n",
			wantSub: "must stay on",
		},
		{
			name:    "dynamic path protocol-relative //evil.com/{{id}}",
			yaml:    "plan:\n  - path: //evil.com/{{id}}\n",
			wantSub: "must stay on",
		},
		{
			name:    "dynamic path leading placeholder {{url}}",
			yaml:    "plan:\n  - path: '{{url}}/items'\n",
			wantSub: "must stay on",
		},
		{
			name:    "dynamic path placeholder in host",
			yaml:    "plan:\n  - path: 'http://{{host}}/items'\n",
			wantSub: "must stay on",
		},
		{
			name:    "dynamic path placeholder abutting host",
			yaml:    "plan:\n  - path: 'http://127.0.0.1:8080{{suffix}}'\n",
			wantSub: "must stay on",
		},
		{
			name:    "dynamic path backslash prefix",
			yaml:    "plan:\n  - path: '/\\evil.com/{{id}}'\n",
			wantSub: "must stay on",
		},
		{
			name:    "dynamic path javascript scheme",
			yaml:    "plan:\n  - path: 'javascript:{{code}}'\n",
			wantSub: "must stay on",
		},
		{
			name:    "extract invalid identifier",
			yaml:    "plan:\n  - path: /\n    extract:\n      - name: 1bad-name\n        header: X-Id\n",
			wantSub: "must match",
		},
		{
			name:    "extract zero sources",
			yaml:    "plan:\n  - path: /\n    extract:\n      - name: id\n",
			wantSub: "exactly one of header, json, or regex",
		},
		{
			name:    "extract multiple sources",
			yaml:    "plan:\n  - path: /\n    extract:\n      - name: id\n        header: X-Id\n        json: data.id\n",
			wantSub: "exactly one of header, json, or regex",
		},
		{
			name:    "extract header with CRLF",
			yaml:    "plan:\n  - path: /\n    extract:\n      - name: id\n        header: \"X-Bad\\r\\n\"\n",
			wantSub: "CR, LF, or NUL",
		},
		{
			name:    "extract invalid regex",
			yaml:    "plan:\n  - path: /\n    extract:\n      - name: id\n        regex: '[unclosed'\n",
			wantSub: "invalid regex",
		},
		{
			name:    "extract malformed json path",
			yaml:    "plan:\n  - path: /\n    extract:\n      - name: id\n        json: 'a..b'\n",
			wantSub: "invalid json path",
		},
		{
			name:    "extract unknown field rejected",
			yaml:    "plan:\n  - path: /\n    extract:\n      - name: id\n        header: X-Id\n        bogus: true\n",
			wantSub: "bogus",
		},
		{
			name:    "want-json empty path",
			yaml:    "plan:\n  - path: /\n    want-json:\n      - path: ''\n        is: ok\n",
			wantSub: "path must not be empty",
		},
		{
			name:    "want-json exists false with positive matcher",
			yaml:    "plan:\n  - path: /\n    want-json:\n      - path: error\n        exists: false\n        is: boom\n",
			wantSub: "exists: false",
		},
		{
			name:    "want-json non-bool exists",
			yaml:    "plan:\n  - path: /\n    want-json:\n      - path: error\n        exists: 'yes'\n",
			wantSub: "must be a boolean",
		},
		{
			name:    "want-json unknown field",
			yaml:    "plan:\n  - path: /\n    want-json:\n      - path: ok\n        bogus: 1\n",
			wantSub: "unknown field",
		},
		{
			name:    "negative ws-wait",
			yaml:    "plan:\n  - ws-send: hi\n    ws-wait: -1s\n",
			wantSub: "must not be negative",
		},
		{
			name:    "unitless ws-wait",
			yaml:    "plan:\n  - ws-send: hi\n    ws-wait: 5\n",
			wantSub: "invalid ws-wait duration",
		},
		{
			name:    "negative sse-events",
			yaml:    "plan:\n  - protocol: sse\n    sse-events: -2\n",
			wantSub: "sse-events must be >= 0",
		},
		{
			name:    "negative sse-duration",
			yaml:    "plan:\n  - protocol: sse\n    sse-duration: -500ms\n",
			wantSub: "must not be negative",
		},
		{
			name:    "unset env var in mcp-args fails closed",
			yaml:    "plan:\n  - mcp-tool: search\n    mcp-args:\n      nested:\n        key: '${DEFINITELY_UNSET_MCP_ENV}'\n",
			wantSub: "DEFINITELY_UNSET_MCP_ENV",
		},
		{
			name:    "unset env var in rpc-params fails closed",
			yaml:    "plan:\n  - rpc-method: test\n    rpc-params: ['${DEFINITELY_UNSET_RPC_ENV}']\n",
			wantSub: "DEFINITELY_UNSET_RPC_ENV",
		},
		{
			name:    "unset env var in ws-send fails closed",
			yaml:    "plan:\n  - ws-send: '${DEFINITELY_UNSET_WS_ENV}'\n",
			wantSub: "DEFINITELY_UNSET_WS_ENV",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParsePlanYAML(strings.NewReader(tc.yaml), "test-v21", testOrigin, DefaultMaxPlanItems)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestInspectResponse_V21ProtocolsWantJSONEventWSAndRedaction(t *testing.T) {
	// 1. Non-HTTP protocol with Status == 0 skips HTTP 2xx check when WantStatus is empty.
	existsTrue := true
	existsFalse := false
	mcpStep := &PlanItem{
		Name:    "mcp-call",
		MCPTool: "arcade_list_games",
		WantJSON: []ExpectJSON{
			{Path: "result.tools.0.name", Is: "arcade_list_games"},
			{Path: "result.tools.0.name", BeginsWith: "arcade_", EndsWith: "_games", Contains: "list", NotContains: "reset"},
			{Path: "result.count", IsOne: StringList{"3", "4"}},
			{Path: "result.ok", Exists: &existsTrue},
			{Path: "error", Exists: &existsFalse},
		},
	}
	mcpBody := []byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true,"count":4,"tools":[{"name":"arcade_list_games"}]}}`)
	ev, _ := InspectResponse(ResponseInput{
		Protocol: "mcp",
		Status:   0,
		Body:     mcpBody,
		Step:     mcpStep,
	})
	if ev.FailedChecks() != 0 {
		t.Fatalf("expected all MCP stdio checks to pass, got: %+v", ev.Checks)
	}
	for _, c := range ev.Checks {
		if c.Name == "status" {
			t.Errorf("status check should have been skipped for non-HTTP Status==0 without WantStatus: %+v", c)
		}
	}

	// 2. Non-HTTP protocol WITH explicit WantStatus still enforces status check when Status == 0.
	mcpWithStatus := &PlanItem{
		Name:       "mcp-status",
		MCPTool:    "arcade_list_games",
		WantStatus: StatusSpec{{Min: 200, Max: 200}},
	}
	evStatus, _ := InspectResponse(ResponseInput{
		Protocol: "mcp",
		Status:   0,
		Body:     mcpBody,
		Step:     mcpWithStatus,
	})
	if evStatus.FailedChecks() != 1 || evStatus.Checks[0].Name != "status" || evStatus.Checks[0].Passed {
		t.Fatalf("expected explicit WantStatus to fail when Status==0, got: %+v", evStatus.Checks)
	}

	// 3. HTTP protocol with Status == 0 STILL fails status check (backward compatibility).
	httpEv, _ := InspectResponse(ResponseInput{
		Protocol: "http",
		Status:   0,
		Body:     []byte("ok"),
	})
	if httpEv.FailedChecks() != 1 || httpEv.Checks[0].Name != "status" {
		t.Fatalf("HTTP Status==0 must fail status check, got: %+v", httpEv.Checks)
	}

	// 4. SSE WantEvent and WebSocket WSExpect checks.
	sseStep := &PlanItem{
		Name:      "sse-step",
		WantEvent: "score",
		WantJSON:  []ExpectJSON{{Path: "game", Is: "outrun"}},
	}
	ssePass, _ := InspectResponse(ResponseInput{
		Protocol:  "sse",
		Status:    0,
		EventName: "score",
		Body:      []byte(`{"game":"outrun","score":9001}`),
		Step:      sseStep,
	})
	if ssePass.FailedChecks() != 0 {
		t.Fatalf("SSE pass checks failed: %+v", ssePass.Checks)
	}
	sseFail, _ := InspectResponse(ResponseInput{
		Protocol:  "sse",
		Status:    0,
		EventName: "heartbeat",
		Body:      []byte(`{"game":"outrun"}`),
		Step:      sseStep,
	})
	if sseFail.FailedChecks() != 1 {
		t.Fatalf("expected 1 failed SSE event check, got: %+v", sseFail.Checks)
	}

	wsStep := &PlanItem{
		Name:     "ws-step",
		WSSend:   "ping",
		WSExpect: `"pong":true`,
	}
	wsPass, _ := InspectResponse(ResponseInput{
		Protocol: "ws",
		Status:   0,
		Body:     []byte(`{"pong":true,"node":"arcade-1"}`),
		Step:     wsStep,
	})
	if wsPass.FailedChecks() != 0 {
		t.Fatalf("WS pass checks failed: %+v", wsPass.Checks)
	}
	wsFail, _ := InspectResponse(ResponseInput{
		Protocol: "ws",
		Status:   0,
		Body:     []byte(`{"pong":false}`),
		Step:     wsStep,
	})
	if wsFail.FailedChecks() != 1 || wsFail.Checks[0].Name != "ws-expect" {
		t.Fatalf("expected ws-expect failure, got: %+v", wsFail.Checks)
	}

	// 5. WantJSON failure cases & SEC-10 scrubbing/redaction (never leak tokens or Bearer values).
	failJSONStep := &PlanItem{
		Name: "json-sec",
		WantJSON: []ExpectJSON{
			{Path: "auth.token", Is: "expected"},
			{Path: "detail", Is: "ok"},
			{Path: "error", Exists: &existsFalse},
			{Path: "missing_key", Exists: &existsTrue},
		},
	}
	tokSentinel := "fake-not-real-tok-" + t.Name()
	bearerSentinel := "fake-not-real-bearer-" + t.Name()
	payload := fmt.Appendf(nil, `{"auth":{"token":%q},"detail":"Bearer %s","error":"boom"}`, tokSentinel, bearerSentinel)
	secEv, _ := InspectResponse(ResponseInput{
		Protocol: "jsonrpc",
		Status:   0,
		Body:     payload,
		Step:     failJSONStep,
	})
	if secEv.FailedChecks() != 4 {
		t.Fatalf("expected 4 failed WantJSON checks, got %d: %+v", secEv.FailedChecks(), secEv.Checks)
	}
	for _, c := range secEv.Checks {
		for _, leak := range []string{tokSentinel, bearerSentinel} {
			if strings.Contains(c.Detail, leak) {
				t.Errorf("SEC-10 violation in check %q detail %q (leaked %q)", c.Name, c.Detail, leak)
			}
		}
	}

	// 6. Invalid JSON body must fail even for exists: false.
	nonJSONEv, _ := InspectResponse(ResponseInput{
		Protocol: "jsonrpc",
		Status:   200,
		Body:     []byte("<html>502 Bad Gateway</html>"),
		Step: &PlanItem{
			WantJSON: []ExpectJSON{{Path: "error", Exists: &existsFalse}},
		},
	})
	if nonJSONEv.FailedChecks() != 1 {
		t.Fatalf("invalid JSON body must fail WantJSON exists:false, got: %+v", nonJSONEv.Checks)
	}
}

func TestParsePlanYAML_V21ExpansionSchemaAndLoadSuite(t *testing.T) {
	t.Setenv("TEST_GRPC_AUTH", "SENTINEL-grpc-token-123")
	t.Setenv("TEST_MP_SECRET", "SENTINEL-multipart-secret-456")

	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dataDir, "users.csv"), "id,role\n1,admin\n2,member\n")
	writeTestFile(t, filepath.Join(dataDir, "avatar.bin"), "fake-png-bytes")

	planYAML := `
name: v21-expansion
feeders:
  - name: users
    file: data/users.csv
    mode: per-lemming
setup:
  - name: auth-init
    path: /auth/login
    method: POST
    body: '{"user":"setup"}'
    extract:
      - name: token
        json: token
plan:
  - name: upload-doc
    path: /users/{{feed.users.id}}/upload?q={{rand_int 1 10}}
    method: POST
    if: 'exists {{token}} && {{feed.users.role}} == "admin"'
    retry:
      attempts: 3
      backoff: 100ms
      max-backoff: 2s
      on-status: "429, 502-504"
    multipart:
      - name: meta
        value: "${TEST_MP_SECRET}"
      - name: file
        file: data/avatar.bin
        filename: pic.bin
        content-type: application/octet-stream
      - name: pad
        bytes: 1024
        filename: pad.bin
    want-status: 202
  - name: poll-job
    path: /jobs/{{feed.users.id}}
    poll-until:
      timeout: 30s
      want-status: 200
      want-json:
        - path: state
          is: done
      want-body:
        - contains: done
  - name: grpc-call
    grpc-method: arcade.v1.ScoreService/Submit
    grpc-body:
      auth: "${TEST_GRPC_AUTH}"
      user_id: "{{feed.users.id}}"
    grpc-metadata:
      - key: authorization
        value: "Bearer ${TEST_GRPC_AUTH}"
    want-grpc-code: NotFound
teardown:
  - name: logout
    path: /auth/logout
    method: DELETE
`
	planPath := filepath.Join(dir, "expansion.yaml")
	writeTestFile(t, planPath, planYAML)

	suite, err := LoadSuite(planPath, testOrigin, DefaultMaxPlanItems)
	if err != nil {
		t.Fatalf("LoadSuite v2.1 expansion failed: %v", err)
	}
	p := suite.Plans[0]
	if len(p.LoadedFeeders) != 1 || p.LoadedFeeders["users"] == nil || p.LoadedFeeders["users"].Len() != 2 {
		t.Fatalf("LoadedFeeders mismatch: %+v", p.LoadedFeeders)
	}
	if len(p.Setup) != 1 || p.Setup[0].Name != "auth-init" || len(p.Teardown) != 1 || p.Teardown[0].Name != "logout" {
		t.Fatalf("Setup/Teardown mismatch: setup=%+v teardown=%+v", p.Setup, p.Teardown)
	}
	if !p.HasNonHTTP() || !p.HasNonGET() {
		t.Errorf("expected HasNonHTTP=true and HasNonGET=true")
	}

	// Step 0: multipart, retry, if
	s0 := p.Items[0]
	if !s0.HasRequestBody() || len(s0.Multipart) != 3 {
		t.Fatalf("step 0 multipart mismatch: hasBody=%v len=%d", s0.HasRequestBody(), len(s0.Multipart))
	}
	if s0.Multipart[0].Value != "SENTINEL-multipart-secret-456" {
		t.Errorf("multipart env expansion failed")
	}
	if !filepath.IsAbs(s0.Multipart[1].File) || !strings.HasSuffix(s0.Multipart[1].File, filepath.Join("data", "avatar.bin")) {
		t.Errorf("multipart file path not resolved against planDir: %q", s0.Multipart[1].File)
	}
	if s0.Retry == nil || s0.Retry.Attempts != 3 || *s0.Retry.Backoff != 100*time.Millisecond || *s0.Retry.MaxBackoff != 2*time.Second {
		t.Fatalf("step 0 retry mismatch: %+v", s0.Retry)
	}

	// Step 1: poll-until default interval = 500ms
	s1 := p.Items[1]
	if s1.PollUntil == nil || s1.PollUntil.Timeout != 30*time.Second || s1.PollUntil.EffectiveInterval() != 500*time.Millisecond {
		t.Fatalf("step 1 poll-until mismatch: %+v", s1.PollUntil)
	}

	// Step 2: gRPC protocol inference & normalization
	s2 := p.Items[2]
	if s2.EffectiveProtocol(p.Protocol, "http") != "grpc" {
		t.Errorf("step 2 EffectiveProtocol = %q, want grpc", s2.EffectiveProtocol(p.Protocol, "http"))
	}
	if s2.WantGRPCCode != "NOT_FOUND" {
		t.Errorf("step 2 WantGRPCCode = %q, want NOT_FOUND", s2.WantGRPCCode)
	}

	// SEC-10: JSON marshaling PlanItem must never emit multipart, grpc-body, or grpc-metadata secrets.
	for _, item := range []PlanItem{s0, s2} {
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		for _, secret := range []string{"SENTINEL-grpc-token-123", "SENTINEL-multipart-secret-456"} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("SEC-10 violation: json.Marshal(PlanItem) leaked %q: %s", secret, raw)
			}
		}
	}

	// HasNonHTTP / HasNonGET inspect Setup & Teardown even when main Items are GET HTTP.
	setupOnlyNonGET, err := ParsePlanYAML(strings.NewReader("setup:\n  - path: /seed\n    method: POST\nplan:\n  - path: /\n"), "s", testOrigin, DefaultMaxPlanItems)
	if err != nil {
		t.Fatalf("setup POST parse: %v", err)
	}
	if !setupOnlyNonGET[0].HasNonGET() || setupOnlyNonGET[0].HasNonHTTP() {
		t.Errorf("setup POST: HasNonGET=%v HasNonHTTP=%v, want true, false", setupOnlyNonGET[0].HasNonGET(), setupOnlyNonGET[0].HasNonHTTP())
	}
	teardownGRPC, err := ParsePlanYAML(strings.NewReader("plan:\n  - path: /\nteardown:\n  - grpc-method: svc/Cleanup\n"), "td", testOrigin, DefaultMaxPlanItems)
	if err != nil {
		t.Fatalf("teardown grpc parse: %v", err)
	}
	if !teardownGRPC[0].HasNonHTTP() || !teardownGRPC[0].HasNonGET() {
		t.Errorf("teardown gRPC: HasNonHTTP=%v HasNonGET=%v, want true, true", teardownGRPC[0].HasNonHTTP(), teardownGRPC[0].HasNonGET())
	}
}

func TestParsePlanYAML_V21ExpansionValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantSub string
	}{
		{"invalid if expression", "plan:\n  - path: /\n    if: '{{a}} === 1'\n", "if:"},
		{"retry attempts 0", "plan:\n  - path: /\n    retry:\n      attempts: 0\n", "retry.attempts"},
		{"retry attempts > 20", "plan:\n  - path: /\n    retry:\n      attempts: 21\n", "retry.attempts"},
		{"retry max-backoff < backoff", "plan:\n  - path: /\n    retry:\n      attempts: 2\n      backoff: 2s\n      max-backoff: 1s\n", "retry.max-backoff"},
		{"retry unknown field", "plan:\n  - path: /\n    retry:\n      attempts: 2\n      bogus: 1\n", "bogus"},
		{"poll missing timeout", "plan:\n  - path: /\n    poll-until:\n      want-status: 200\n", "poll-until.timeout"},
		{"poll timeout zero", "plan:\n  - path: /\n    poll-until:\n      timeout: 0s\n", "poll-until.timeout"},
		{"poll timeout > 5m", "plan:\n  - path: /\n    poll-until:\n      timeout: 6m\n", "poll-until.timeout"},
		{"poll interval < 10ms", "plan:\n  - path: /\n    poll-until:\n      timeout: 5s\n      interval: 5ms\n", "poll-until.interval"},
		{"poll unknown field", "plan:\n  - path: /\n    poll-until:\n      timeout: 5s\n      bogus: true\n", "bogus"},
		{"multipart combined with body", "plan:\n  - path: /\n    method: POST\n    body: hi\n    multipart:\n      - name: a\n        value: b\n", "mutually exclusive"},
		{"multipart combined with with-body", "plan:\n  - path: /\n    method: POST\n    with-body:\n      - key: a\n        value: b\n    multipart:\n      - name: a\n        value: b\n", "mutually exclusive"},
		{"multipart empty list", "plan:\n  - path: /\n    multipart: []\n", "at least 1 field"},
		{"multipart zero sources", "plan:\n  - path: /\n    multipart:\n      - name: a\n", "exactly one of value, file, or bytes"},
		{"multipart two sources", "plan:\n  - path: /\n    multipart:\n      - name: a\n        value: x\n        bytes: 10\n", "exactly one of value, file, or bytes"},
		{"multipart bytes > 8MiB", "plan:\n  - path: /\n    multipart:\n      - name: a\n        bytes: 8388609\n", "exceeds maximum"},
		{"multipart file traversal", "plan:\n  - path: /\n    multipart:\n      - name: a\n        file: ../secret.txt\n", "escapes plan directory"},
		{"multipart CRLF filename", "plan:\n  - path: /\n    multipart:\n      - name: a\n        value: ok\n        filename: \"x\\r\\ny\"\n", "CR, LF, or NUL"},
		{"grpc-method missing slash", "plan:\n  - grpc-method: NoSlash\n", "Service/Method"},
		{"grpc-method empty service", "plan:\n  - grpc-method: /OnlyMethod\n", "Service/Method"},
		{"grpc-method empty method", "plan:\n  - grpc-method: OnlyService/\n", "Service/Method"},
		{"grpc-method extra slash", "plan:\n  - grpc-method: Svc/A/B\n", "Service/Method"},
		{"grpc-metadata CRLF", "plan:\n  - grpc-method: Svc/Call\n    grpc-metadata:\n      - key: x-tok\n        value: \"a\\r\\nb\"\n", "CR, LF, or NUL"},
		{"invalid want-grpc-code", "plan:\n  - grpc-method: Svc/Call\n    want-grpc-code: NOT_A_REAL_CODE\n", "want-grpc-code"},
		{"duplicate feeder name", "feeders:\n  - name: u\n    file: a.csv\n  - name: u\n    file: b.csv\nplan:\n  - path: /\n", "duplicate feeder name"},
		{"feeder traversal rejected", "feeders:\n  - name: u\n    file: ../outside.csv\nplan:\n  - path: /\n", "escapes plan directory"},
		{"top-level feeders with plans bundle", "feeders:\n  - name: u\n    file: a.csv\nplans:\n  - name: a\n    plan:\n      - path: /\n", "cannot be set alongside"},
		{"setup off-origin path rejected", "setup:\n  - path: https://evil.test/init\nplan:\n  - path: /\n", "must stay on"},
		{"teardown off-origin path rejected", "plan:\n  - path: /\nteardown:\n  - path: https://evil.test/end\n", "must stay on"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParsePlanYAML(strings.NewReader(tc.yaml), "test-exp", testOrigin, DefaultMaxPlanItems)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}

	// Too many feeders (> MaxFeedersPerPlan) rejected.
	var sb strings.Builder
	sb.WriteString("feeders:\n")
	for i := range MaxFeedersPerPlan + 1 {
		fmt.Fprintf(&sb, "  - name: f_%d\n    file: f_%d.csv\n", i, i)
	}
	sb.WriteString("plan:\n  - path: /\n")
	if _, err := ParsePlanYAML(strings.NewReader(sb.String()), "many-feeders", testOrigin, DefaultMaxPlanItems); err == nil {
		t.Error("expected > MaxFeedersPerPlan to fail")
	}

	// LoadSuite rejects multipart file exceeding 8 MiB or missing.
	dir := t.TempDir()
	missingPlan := filepath.Join(dir, "missing-mp.yaml")
	writeTestFile(t, missingPlan, "plan:\n  - path: /up\n    method: POST\n    multipart:\n      - name: f\n        file: nonexistent.bin\n")
	if _, err := LoadSuite(missingPlan, testOrigin, DefaultMaxPlanItems); err == nil {
		t.Error("LoadSuite should fail when multipart file does not exist")
	}
}

func TestInspectPollAndInspectGRPCCode(t *testing.T) {
	poll := &PlanPoll{
		Timeout:    10 * time.Second,
		WantStatus: StatusSpec{{Min: 200, Max: 200}},
		WantBody:   []ExpectBody{{Contains: "ready", NotContains: "error"}},
		WantJSON:   []ExpectJSON{{Path: "status", Is: "ready"}},
	}
	if !InspectPoll(poll, 200, nil, []byte(`{"status":"ready"}`)) {
		t.Error("InspectPoll expected true for matching response")
	}
	if InspectPoll(poll, 202, nil, []byte(`{"status":"ready"}`)) {
		t.Error("InspectPoll expected false for status 202")
	}
	if InspectPoll(poll, 200, nil, []byte(`{"status":"pending"}`)) {
		t.Error("InspectPoll expected false for non-matching JSON")
	}
	if InspectPoll(poll, 200, nil, []byte(`{"status":"ready","note":"error"}`)) {
		t.Error("InspectPoll expected false for WantBody NotContains violation")
	}
	if !InspectPoll(nil, 500, nil, nil) {
		t.Error("InspectPoll(nil) should return true")
	}
	// Empty WantStatus defaults to 2xx for HTTP status codes.
	poll2xx := &PlanPoll{Timeout: time.Second}
	if !InspectPoll(poll2xx, 204, nil, nil) || InspectPoll(poll2xx, 503, nil, nil) {
		t.Error("InspectPoll default 2xx status mismatch")
	}

	// InspectGRPCCode tests.
	if res := InspectGRPCCode("", "OK"); !res.Passed || res.Name != "grpc-code" {
		t.Errorf("InspectGRPCCode('', 'OK') = %+v, want pass", res)
	}
	if res := InspectGRPCCode("NOT_FOUND", "NotFound"); !res.Passed {
		t.Errorf("InspectGRPCCode('NOT_FOUND', 'NotFound') = %+v, want pass", res)
	}
	if res := InspectGRPCCode("CANCELLED", "Canceled"); !res.Passed {
		t.Errorf("InspectGRPCCode('CANCELLED', 'Canceled') = %+v, want pass", res)
	}
	if res := InspectGRPCCode("OK", "UNAVAILABLE"); res.Passed {
		t.Errorf("InspectGRPCCode('OK', 'UNAVAILABLE') = %+v, want fail", res)
	}
	if res := InspectGRPCCode("OK", ""); res.Passed {
		t.Errorf("InspectGRPCCode('OK', '') = %+v, want fail", res)
	}
}

func TestParsePlanYAML_MultipartCaps(t *testing.T) {
	// Exactly MaxMultipartFields (64) fields succeeds.
	buildFieldYAML := func(count int) string {
		var sb strings.Builder
		sb.WriteString("plan:\n  - name: upload\n    path: /up\n    method: POST\n    multipart:\n")
		for i := range count {
			fmt.Fprintf(&sb, "      - name: f_%d\n        value: ok\n", i)
		}
		return sb.String()
	}

	if _, err := ParsePlanYAML(strings.NewReader(buildFieldYAML(MaxMultipartFields)), "mp-exact", testOrigin, DefaultMaxPlanItems); err != nil {
		t.Fatalf("ParsePlanYAML(%d fields) unexpected error: %v", MaxMultipartFields, err)
	}
	if _, err := ParsePlanYAML(strings.NewReader(buildFieldYAML(MaxMultipartFields+1)), "mp-too-many", testOrigin, DefaultMaxPlanItems); err == nil || !strings.Contains(err.Error(), "fields") {
		t.Fatalf("ParsePlanYAML(%d fields) error = %v, want field count error", MaxMultipartFields+1, err)
	}

	// Synthetic bytes sum at exact MaxMultipartBodyBytes (4 * 8 MiB = 32 MiB) succeeds.
	exactBytesYAML := fmt.Sprintf(`plan:
  - name: exact-32m
    path: /up
    method: POST
    multipart:
      - name: p1
        bytes: %d
      - name: p2
        bytes: %d
      - name: p3
        bytes: %d
      - name: p4
        bytes: %d
`, MaxMultipartFileBytes, MaxMultipartFileBytes, MaxMultipartFileBytes, MaxMultipartFileBytes)
	if _, err := ParsePlanYAML(strings.NewReader(exactBytesYAML), "mp-exact-bytes", testOrigin, DefaultMaxPlanItems); err != nil {
		t.Fatalf("ParsePlanYAML(exact 32 MiB) unexpected error: %v", err)
	}

	// Exceeding MaxMultipartBodyBytes via synthetic bytes fails.
	overBytesYAML := exactBytesYAML + "      - name: p5\n        bytes: 1\n"
	if _, err := ParsePlanYAML(strings.NewReader(overBytesYAML), "mp-over-bytes", testOrigin, DefaultMaxPlanItems); err == nil || !strings.Contains(err.Error(), "total payload exceeds") {
		t.Fatalf("ParsePlanYAML(32 MiB + 1 byte) error = %v, want total payload error", err)
	}

	// Exceeding MaxMultipartBodyBytes via bytes + value fails.
	overValuePlusBytesYAML := exactBytesYAML + "      - name: note\n        value: x\n"
	if _, err := ParsePlanYAML(strings.NewReader(overValuePlusBytesYAML), "mp-over-val-bytes", testOrigin, DefaultMaxPlanItems); err == nil || !strings.Contains(err.Error(), "total payload exceeds") {
		t.Fatalf("ParsePlanYAML(32 MiB + 1 byte value) error = %v, want total payload error", err)
	}

	// Separate steps each under MaxMultipartBodyBytes succeed (cap is per step).
	twoStepYAML := fmt.Sprintf(`plan:
  - name: step-1
    path: /up1
    method: POST
    multipart:
      - name: a1
        bytes: %d
      - name: a2
        bytes: %d
      - name: a3
        bytes: %d
  - name: step-2
    path: /up2
    method: POST
    multipart:
      - name: b1
        bytes: %d
      - name: b2
        bytes: %d
      - name: b3
        bytes: %d
`, MaxMultipartFileBytes, MaxMultipartFileBytes, MaxMultipartFileBytes, MaxMultipartFileBytes, MaxMultipartFileBytes, MaxMultipartFileBytes)
	if _, err := ParsePlanYAML(strings.NewReader(twoStepYAML), "mp-two-steps", testOrigin, DefaultMaxPlanItems); err != nil {
		t.Fatalf("ParsePlanYAML(two 24 MiB steps) unexpected error: %v", err)
	}

	// LoadSuite / resolveMultipartFiles enforces aggregate cap across values + bytes + resolved file sizes.
	dir := t.TempDir()
	makeSizedFile := func(rel string, size int64) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		f, err := os.Create(full)
		if err != nil {
			t.Fatalf("Create %q: %v", full, err)
		}
		if err := f.Truncate(size); err != nil {
			_ = f.Close()
			t.Fatalf("Truncate %q: %v", full, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("Close %q: %v", full, err)
		}
	}
	makeSizedFile("f8m.bin", MaxMultipartFileBytes)
	makeSizedFile("f1b.bin", 1)

	exactFilesPlan := filepath.Join(dir, "exact-files.yaml")
	writeTestFile(t, exactFilesPlan, `plan:
  - name: four-files
    path: /up
    method: POST
    multipart:
      - name: f1
        file: f8m.bin
      - name: f2
        file: f8m.bin
      - name: f3
        file: f8m.bin
      - name: f4
        file: f8m.bin
`)
	if _, err := LoadSuite(exactFilesPlan, testOrigin, DefaultMaxPlanItems); err != nil {
		t.Fatalf("LoadSuite(4 x 8 MiB files) unexpected error: %v", err)
	}

	overFilesPlan := filepath.Join(dir, "over-files.yaml")
	writeTestFile(t, overFilesPlan, `plan:
  - name: five-files
    path: /up
    method: POST
    multipart:
      - name: f1
        file: f8m.bin
      - name: f2
        file: f8m.bin
      - name: f3
        file: f8m.bin
      - name: f4
        file: f8m.bin
      - name: f5
        file: f1b.bin
`)
	if _, err := LoadSuite(overFilesPlan, testOrigin, DefaultMaxPlanItems); err == nil || !strings.Contains(err.Error(), "total payload exceeds") {
		t.Fatalf("LoadSuite(4 x 8 MiB + 1 byte file) error = %v, want total payload error", err)
	}

	mixedOverPlan := filepath.Join(dir, "mixed-over.yaml")
	writeTestFile(t, mixedOverPlan, fmt.Sprintf(`plan:
  - name: mixed-over
    path: /up
    method: POST
    multipart:
      - name: f1
        file: f8m.bin
      - name: f2
        file: f8m.bin
      - name: b1
        bytes: %d
      - name: b2
        bytes: %d
      - name: v1
        value: x
`, MaxMultipartFileBytes, MaxMultipartFileBytes))
	if _, err := LoadSuite(mixedOverPlan, testOrigin, DefaultMaxPlanItems); err == nil || !strings.Contains(err.Error(), "total payload exceeds") {
		t.Fatalf("LoadSuite(files + bytes + value > 32 MiB) error = %v, want total payload error", err)
	}

	// Setup step aggregate file cap is also enforced by resolveMultipartFiles.
	setupOverPlan := filepath.Join(dir, "setup-over.yaml")
	writeTestFile(t, setupOverPlan, `setup:
  - name: seed-upload
    path: /up
    method: POST
    multipart:
      - name: f1
        file: f8m.bin
      - name: f2
        file: f8m.bin
      - name: f3
        file: f8m.bin
      - name: f4
        file: f8m.bin
      - name: f5
        file: f1b.bin
plan:
  - path: /
`)
	if _, err := LoadSuite(setupOverPlan, testOrigin, DefaultMaxPlanItems); err == nil || !strings.Contains(err.Error(), "total payload exceeds") {
		t.Fatalf("LoadSuite(setup multipart > 32 MiB) error = %v, want total payload error", err)
	}
}

func TestParsePlanYAML_GRPCMetadataKeyHardening(t *testing.T) {
	badCases := []struct {
		name    string
		keyYAML string
		wantSub string
	}{
		{"pseudo-header authority", `":authority"`, "must not start with ':'"},
		{"pseudo-header path", `":path"`, "must not start with ':'"},
		{"pseudo-header method", `":method"`, "must not start with ':'"},
		{"host lowercase", `"host"`, "Host"},
		{"host mixed case", `"Host"`, "Host"},
		{"host uppercase", `"HOST"`, "Host"},
		{"internal space", `"x bad"`, "whitespace"},
		{"leading space", `" x-key"`, "whitespace"},
		{"trailing space", `"x-key "`, "whitespace"},
		{"tab in key", `"x\tkey"`, "whitespace"},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			doc := fmt.Sprintf("plan:\n  - grpc-method: svc.v1.API/Call\n    grpc-metadata:\n      - key: %s\n        value: ok\n", tc.keyYAML)
			_, err := ParsePlanYAML(strings.NewReader(doc), "grpc-md", testOrigin, DefaultMaxPlanItems)
			if err == nil {
				t.Fatalf("ParsePlanYAML(%s) = nil, want error containing %q", tc.keyYAML, tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("ParsePlanYAML(%s) error = %q, want substring %q", tc.keyYAML, err.Error(), tc.wantSub)
			}
		})
	}

	// Valid gRPC metadata keys remain accepted.
	okDoc := `plan:
  - grpc-method: svc.v1.API/Call
    grpc-metadata:
      - key: authorization
        value: Bearer demo-token
      - key: x-request-id
        value: req-1
`
	if _, err := ParsePlanYAML(strings.NewReader(okDoc), "grpc-md-ok", testOrigin, DefaultMaxPlanItems); err != nil {
		t.Fatalf("ParsePlanYAML(valid grpc-metadata) unexpected error: %v", err)
	}
}
