package plan

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/rand"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func fixedEvalContext(seed int64) *EvalContext {
	fixedTime := time.Date(2026, 6, 15, 12, 30, 45, 500_000_000, time.UTC)
	return &EvalContext{
		LemmingNumber: 7,
		LemmingID:     "abc123def456",
		StepNumber:    3,
		IterNumber:    2,
		RNG:           rand.New(rand.NewSource(seed)),
		Now:           func() time.Time { return fixedTime },
		Feeds: map[string]map[string]string{
			"users": {
				"id":    "u-42",
				"email": "alice@example.test",
				"role":  "admin",
			},
		},
	}
}

func TestListGenerators_ExactCountAndSorted(t *testing.T) {
	names := ListGenerators()
	if len(names) != 46 {
		t.Fatalf("ListGenerators() returned %d generators, want 46: %v", len(names), names)
	}
	if !slices.IsSorted(names) {
		t.Errorf("ListGenerators() is not sorted: %v", names)
	}
	// Defensive copy check.
	names[0] = "MUTATED"
	if ListGenerators()[0] == "MUTATED" {
		t.Fatal("ListGenerators() aliased internal slice")
	}

	required := []string{
		// Identity/Counters (10)
		"uuid", "ulid", "nanoid", "hex", "base64", "seq", "lemming_num", "lemming_id", "step_num", "iter_num",
		// Numbers/Selection (6)
		"rand_int", "rand_float", "rand_bool", "pick", "weighted", "range_seq",
		// Timestamps (6)
		"now_unix", "now_ms", "now_rfc3339", "now_iso_date", "past_rfc3339", "future_rfc3339",
		// Entities (14)
		"email", "username", "first_name", "last_name", "full_name", "company", "slug", "word", "sentence",
		"ipv4", "ipv6", "user_agent", "country", "city",
		// Commerce & Transforms (10)
		"locale", "currency", "price", "phone", "semver", "sha256", "url_encode", "json_escape", "lower", "upper",
	}
	for _, name := range required {
		if !slices.Contains(ListGenerators(), name) {
			t.Errorf("missing required generator %q", name)
		}
	}
}

func TestEvalGenerator_All46BuiltIns(t *testing.T) {
	uuidRe := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	ulidRe := regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
	nanoidRe := regexp.MustCompile(`^[0-9A-Za-z_-]+$`)
	semverRe := regexp.MustCompile(`^\d+\.\d+\.\d+$`)

	ctx := fixedEvalContext(12345)

	// Identity/Counters
	if got, err := EvalGenerator("uuid", nil, ctx); err != nil || !uuidRe.MatchString(got) {
		t.Errorf("uuid = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("ulid", nil, ctx); err != nil || !ulidRe.MatchString(got) {
		t.Errorf("ulid = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("nanoid", nil, ctx); err != nil || len(got) != 21 || !nanoidRe.MatchString(got) {
		t.Errorf("nanoid default = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("nanoid", []string{"12"}, ctx); err != nil || len(got) != 12 || !nanoidRe.MatchString(got) {
		t.Errorf("nanoid(12) = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("hex", []string{"8"}, ctx); err != nil || len(got) != 16 {
		t.Errorf("hex(8) = (%q, %v)", got, err)
	} else if _, decErr := hex.DecodeString(got); decErr != nil {
		t.Errorf("hex invalid: %v", decErr)
	}
	if got, err := EvalGenerator("base64", []string{"12"}, ctx); err != nil {
		t.Errorf("base64(12) err = %v", err)
	} else if raw, decErr := base64.StdEncoding.DecodeString(got); decErr != nil || len(raw) != 12 {
		t.Errorf("base64(12) decoded len=%d err=%v", len(raw), decErr)
	}
	if got, err := EvalGenerator("lemming_num", nil, ctx); err != nil || got != "7" {
		t.Errorf("lemming_num = (%q, %v), want 7", got, err)
	}
	if got, err := EvalGenerator("lemming_id", nil, ctx); err != nil || got != "abc123def456" {
		t.Errorf("lemming_id = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("step_num", nil, ctx); err != nil || got != "3" {
		t.Errorf("step_num = (%q, %v), want 3", got, err)
	}
	if got, err := EvalGenerator("iter_num", nil, ctx); err != nil || got != "2" {
		t.Errorf("iter_num = (%q, %v), want 2", got, err)
	}

	// seq monotonic + concurrent safety
	seqKey := "test_seq_unique_key_" + t.Name()
	const workers, perWorker = 8, 25
	seenSeq := make(map[int64]bool, workers*perWorker)
	var mu sync.Mutex
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			<-start
			for range perWorker {
				s, err := EvalGenerator("seq", []string{seqKey}, nil)
				if err != nil {
					t.Errorf("seq err: %v", err)
					return
				}
				v, err := strconv.ParseInt(s, 10, 64)
				if err != nil || v < 1 {
					t.Errorf("seq invalid: %q", s)
					return
				}
				mu.Lock()
				seenSeq[v] = true
				mu.Unlock()
			}
		})
	}
	close(start)
	wg.Wait()
	if len(seenSeq) != workers*perWorker {
		t.Fatalf("seq produced %d unique values, want %d", len(seenSeq), workers*perWorker)
	}

	// Numbers & Selection
	for range 20 {
		got, err := EvalGenerator("rand_int", []string{"-5", "5"}, ctx)
		if err != nil {
			t.Fatalf("rand_int: %v", err)
		}
		v, err := strconv.ParseInt(got, 10, 64)
		if err != nil || v < -5 || v > 5 {
			t.Fatalf("rand_int(-5,5) out of bounds: %q", got)
		}
	}
	if got, err := EvalGenerator("rand_float", []string{"1.5", "2.5", "3"}, ctx); err != nil {
		t.Errorf("rand_float: %v", err)
	} else {
		f, err := strconv.ParseFloat(got, 64)
		if err != nil || f < 1.5 || f > 2.5 || len(strings.Split(got, ".")[1]) != 3 {
			t.Errorf("rand_float(1.5,2.5,3) unexpected: %q", got)
		}
	}
	if got, err := EvalGenerator("rand_bool", []string{"0"}, ctx); err != nil || got != "false" {
		t.Errorf("rand_bool(0) = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("rand_bool", []string{"1"}, ctx); err != nil || got != "true" {
		t.Errorf("rand_bool(1) = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("pick", []string{"red, green, blue"}, ctx); err != nil || !slices.Contains([]string{"red", "green", "blue"}, got) {
		t.Errorf("pick csv = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("pick", []string{"x", "y", "z"}, ctx); err != nil || !slices.Contains([]string{"x", "y", "z"}, got) {
		t.Errorf("pick args = (%q, %v)", got, err)
	}
	// weighted distribution sanity check
	wCounts := map[string]int{}
	wCtx := fixedEvalContext(99)
	for range 500 {
		got, err := EvalGenerator("weighted", []string{"a:80,b:15,c:5"}, wCtx)
		if err != nil {
			t.Fatalf("weighted: %v", err)
		}
		wCounts[got]++
	}
	if wCounts["a"] <= wCounts["b"] || wCounts["b"] <= wCounts["c"] {
		t.Errorf("weighted distribution unexpected: %v", wCounts)
	}
	// range_seq wraps cleanly across the inclusive range [1001, 1003] regardless
	// of prior counter state (safe under go test -count=N).
	var seqOut []int
	for range 5 {
		got, err := EvalGenerator("range_seq", []string{"1001", "1003"}, ctx)
		if err != nil {
			t.Fatalf("range_seq: %v", err)
		}
		v, err := strconv.Atoi(got)
		if err != nil || v < 1001 || v > 1003 {
			t.Fatalf("range_seq out of [1001,1003]: %q", got)
		}
		seqOut = append(seqOut, v)
	}
	for i := 1; i < len(seqOut); i++ {
		want := 1001 + (seqOut[i-1]-1001+1)%3
		if seqOut[i] != want {
			t.Errorf("range_seq[%d] = %d, want %d (full sequence: %v)", i, seqOut[i], want, seqOut)
		}
	}

	// Timestamps
	baseTime := ctx.Now()
	if got, err := EvalGenerator("now_unix", nil, ctx); err != nil || got != strconv.FormatInt(baseTime.Unix(), 10) {
		t.Errorf("now_unix = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("now_ms", nil, ctx); err != nil || got != strconv.FormatInt(baseTime.UnixMilli(), 10) {
		t.Errorf("now_ms = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("now_rfc3339", nil, ctx); err != nil || got != "2026-06-15T12:30:45Z" {
		t.Errorf("now_rfc3339 = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("now_iso_date", nil, ctx); err != nil || got != "2026-06-15" {
		t.Errorf("now_iso_date = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("past_rfc3339", []string{"2h"}, ctx); err != nil {
		t.Errorf("past_rfc3339: %v", err)
	} else if parsed, pErr := time.Parse(time.RFC3339, got); pErr != nil || parsed.After(baseTime) || parsed.Before(baseTime.Add(-2*time.Hour)) {
		t.Errorf("past_rfc3339 out of range: %q", got)
	}
	if got, err := EvalGenerator("future_rfc3339", []string{"3d"}, ctx); err != nil {
		t.Errorf("future_rfc3339: %v", err)
	} else if parsed, pErr := time.Parse(time.RFC3339, got); pErr != nil || parsed.Before(baseTime.Truncate(time.Second)) || parsed.After(baseTime.Add(72*time.Hour)) {
		t.Errorf("future_rfc3339 out of range: %q", got)
	}

	// Entities
	if got, err := EvalGenerator("email", nil, ctx); err != nil || !strings.HasSuffix(got, "@example.test") {
		t.Errorf("email default = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("email", []string{"acme.invalid"}, ctx); err != nil || !strings.HasSuffix(got, "@acme.invalid") {
		t.Errorf("email custom = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("username", nil, ctx); err != nil || strings.Count(got, "_") != 2 {
		t.Errorf("username = (%q, %v)", got, err)
	}
	for _, simple := range []string{"first_name", "last_name", "full_name", "company", "word", "user_agent", "country", "city", "locale", "currency"} {
		if got, err := EvalGenerator(simple, nil, ctx); err != nil || got == "" {
			t.Errorf("%s = (%q, %v)", simple, got, err)
		}
	}
	if got, err := EvalGenerator("slug", []string{"4"}, ctx); err != nil || len(strings.Split(got, "-")) != 4 {
		t.Errorf("slug(4) = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("sentence", []string{"5"}, ctx); err != nil || !strings.HasSuffix(got, ".") || len(strings.Fields(got)) != 5 {
		t.Errorf("sentence(5) = (%q, %v)", got, err)
	}
	// RFC 5737 safe IPv4 check
	for range 30 {
		got, err := EvalGenerator("ipv4", nil, ctx)
		if err != nil {
			t.Fatalf("ipv4: %v", err)
		}
		addr, err := netip.ParseAddr(got)
		if err != nil || !addr.Is4() {
			t.Fatalf("invalid ipv4: %q", got)
		}
		okPrefix := strings.HasPrefix(got, "192.0.2.") || strings.HasPrefix(got, "198.51.100.") || strings.HasPrefix(got, "203.0.113.")
		if !okPrefix {
			t.Fatalf("ipv4 %q outside RFC 5737 TEST-NET ranges", got)
		}
	}
	// RFC 3849 safe IPv6 check
	docPrefix := netip.MustParsePrefix("2001:db8::/32")
	for range 10 {
		got, err := EvalGenerator("ipv6", nil, ctx)
		if err != nil {
			t.Fatalf("ipv6: %v", err)
		}
		addr, err := netip.ParseAddr(got)
		if err != nil || !addr.Is6() || !docPrefix.Contains(addr) {
			t.Fatalf("ipv6 %q outside RFC 3849 2001:db8::/32", got)
		}
	}

	// Commerce & Transforms
	if got, err := EvalGenerator("price", []string{"10.00", "20.00"}, ctx); err != nil {
		t.Errorf("price: %v", err)
	} else if f, err := strconv.ParseFloat(got, 64); err != nil || f < 10 || f > 20 || len(strings.Split(got, ".")[1]) != 2 {
		t.Errorf("price(10,20) = %q", got)
	}
	if got, err := EvalGenerator("phone", nil, ctx); err != nil || !strings.HasPrefix(got, "+1-555-") {
		t.Errorf("phone = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("semver", nil, ctx); err != nil || !semverRe.MatchString(got) {
		t.Errorf("semver = (%q, %v)", got, err)
	}
	wantSum := sha256.Sum256([]byte("hello"))
	if got, err := EvalGenerator("sha256", []string{"hello"}, ctx); err != nil || got != hex.EncodeToString(wantSum[:]) {
		t.Errorf("sha256 = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("url_encode", []string{"a b&c=d"}, ctx); err != nil || got != url.QueryEscape("a b&c=d") {
		t.Errorf("url_encode = (%q, %v)", got, err)
	}
	rawStr := "line1\n\"quoted\"\\<tag>"
	if got, err := EvalGenerator("json_escape", []string{rawStr}, ctx); err != nil {
		t.Errorf("json_escape: %v", err)
	} else {
		var roundTrip string
		if err := json.Unmarshal([]byte(`"`+got+`"`), &roundTrip); err != nil || roundTrip != rawStr {
			t.Errorf("json_escape roundtrip failed: escaped=%q roundTrip=%q err=%v", got, roundTrip, err)
		}
	}
	if got, err := EvalGenerator("lower", []string{"HeLLo"}, ctx); err != nil || got != "hello" {
		t.Errorf("lower = (%q, %v)", got, err)
	}
	if got, err := EvalGenerator("upper", []string{"HeLLo"}, ctx); err != nil || got != "HELLO" {
		t.Errorf("upper = (%q, %v)", got, err)
	}
}

func TestEvalGenerator_DeterminismAndValidation(t *testing.T) {
	// Same seed + same clock produces identical outputs across all RNG/clock generators.
	deterministic := []struct {
		name string
		args []string
	}{
		{"uuid", nil}, {"ulid", nil}, {"nanoid", []string{"16"}}, {"hex", []string{"8"}}, {"base64", []string{"8"}},
		{"rand_int", []string{"1", "1000"}}, {"rand_float", []string{"0", "100", "4"}}, {"rand_bool", []string{"0.3"}},
		{"pick", []string{"a,b,c,d"}}, {"weighted", []string{"x:10,y:90"}},
		{"now_unix", nil}, {"now_ms", nil}, {"now_rfc3339", nil}, {"now_iso_date", nil},
		{"past_rfc3339", []string{"48h"}}, {"future_rfc3339", []string{"48h"}},
		{"email", nil}, {"username", nil}, {"first_name", nil}, {"last_name", nil}, {"full_name", nil},
		{"company", nil}, {"slug", nil}, {"word", nil}, {"sentence", nil},
		{"ipv4", nil}, {"ipv6", nil}, {"user_agent", nil}, {"country", nil}, {"city", nil},
		{"locale", nil}, {"currency", nil}, {"price", nil}, {"phone", nil}, {"semver", nil},
	}
	ctxA := fixedEvalContext(777)
	ctxB := fixedEvalContext(777)
	for _, tc := range deterministic {
		a, errA := EvalGenerator(tc.name, tc.args, ctxA)
		b, errB := EvalGenerator(tc.name, tc.args, ctxB)
		if errA != nil || errB != nil || a != b {
			t.Errorf("%s determinism failed: (%q,%v) vs (%q,%v)", tc.name, a, errA, b, errB)
		}
	}

	// Error paths fail closed cleanly.
	badCases := []struct {
		name string
		args []string
	}{
		{"nonexistent", nil},
		{"uuid", []string{"extra"}},
		{"nanoid", []string{"0"}},
		{"nanoid", []string{"129"}},
		{"hex", []string{"257"}},
		{"base64", []string{"-1"}},
		{"rand_int", []string{"10", "5"}},
		{"rand_int", []string{"1"}},
		{"rand_float", []string{"NaN", "1"}},
		{"rand_float", []string{"1", "2", "11"}},
		{"rand_bool", []string{"1.5"}},
		{"pick", nil},
		{"weighted", []string{"a:0"}},
		{"weighted", []string{"missingweight"}},
		{"range_seq", []string{"5", "1"}},
		{"past_rfc3339", []string{"-1h"}},
		{"email", []string{"bad@domain"}},
		{"slug", []string{"0"}},
		{"sentence", []string{"101"}},
		{"price", []string{"10"}},
		{"price", []string{"20", "10"}},
		{"sha256", nil},
		{"url_encode", nil},
		{"json_escape", nil},
		{"lower", nil},
		{"upper", nil},
	}
	for _, tc := range badCases {
		if got, err := EvalGenerator(tc.name, tc.args, fixedEvalContext(1)); err == nil {
			t.Errorf("EvalGenerator(%q, %v) succeeded with %q, want error", tc.name, tc.args, got)
		}
	}
}

func TestVarStore_RenderAndRenderAny(t *testing.T) {
	vs := NewVarStore()
	if err := vs.Set("email", "extracted@example.test"); err != nil {
		t.Fatal(err)
	}
	if err := vs.Set("injection", "{{uuid}}-{{feed.users.role}}"); err != nil {
		t.Fatal(err)
	}
	if err := vs.Set("secret_tok", "SENTINEL-RENDER-SECRET-77"); err != nil {
		t.Fatal(err)
	}
	ctx := fixedEvalContext(42)

	// 1. Bare name checks VarStore FIRST (backwards compatible with extracted vars shadowing generator names).
	got, err := vs.Render("{{email}}", ctx)
	if err != nil || got != "extracted@example.test" {
		t.Fatalf("Render({{email}}) = (%q, %v), want extracted@example.test", got, err)
	}
	// 2. gen.<name> ALWAYS invokes generator even when VarStore has a var with the same name.
	gotGen, err := vs.Render("{{gen.email}}", ctx)
	if err != nil || gotGen == "extracted@example.test" || !strings.HasSuffix(gotGen, "@example.test") {
		t.Fatalf("Render({{gen.email}}) = (%q, %v)", gotGen, err)
	}
	// 3. Feeder lookup + generator with args + whitespace trimming + \{{ escape + ${ENV} untouched + JSON triple braces.
	tpl := `{"u":"{{ feed.users.id }}","role":"{{feed.users.role}}","lit":"\{{uuid}}","env":"${KEEP_ME}","num":{{{lemming_num}}},"up":"{{upper "hello"}}","pick":"{{pick "only"}}"}`
	rendered, err := vs.Render(tpl, ctx)
	if err != nil {
		t.Fatalf("Render complex template: %v", err)
	}
	want := `{"u":"u-42","role":"admin","lit":"{{uuid}}","env":"${KEEP_ME}","num":{7},"up":"HELLO","pick":"only"}`
	if rendered != want {
		t.Errorf("Render complex:\ngot:  %s\nwant: %s", rendered, want)
	}

	// 4. Single-pass anti-re-expansion injection guarantee (S9):
	// Substituted values containing {{...}} MUST NOT be re-expanded!
	injOut, err := vs.Render("val={{injection}}", ctx)
	if err != nil || injOut != "val={{uuid}}-{{feed.users.role}}" {
		t.Fatalf("re-expansion injection check failed: got (%q, %v)", injOut, err)
	}
	// Same for feeder cells containing {{...}}!
	ctx.Feeds["untrusted"] = map[string]string{"payload": "{{secret_tok}}"}
	feedInjOut, err := vs.Render("{{feed.untrusted.payload}}", ctx)
	if err != nil || feedInjOut != "{{secret_tok}}" {
		t.Fatalf("feeder re-expansion check failed: got (%q, %v)", feedInjOut, err)
	}

	// 5. Missing var / missing feeder / missing column fail closed WITHOUT echoing prior secret values.
	for _, badTpl := range []string{
		"{{secret_tok}}-{{missing_var}}",
		"{{secret_tok}}-{{feed.missing_feed.col}}",
		"{{secret_tok}}-{{feed.users.missing_col}}",
		"{{secret_tok}}-{{gen.unknown_gen}}",
		"{{secret_tok}}-{{}}",
		"{{secret_tok}}-{{unclosed",
	} {
		_, err := vs.Render(badTpl, ctx)
		if err == nil {
			t.Errorf("Render(%q) expected error, got nil", badTpl)
			continue
		}
		if strings.Contains(err.Error(), "SENTINEL-RENDER-SECRET-77") {
			t.Errorf("S5 violation: Render(%q) error leaked secret: %q", badTpl, err.Error())
		}
	}

	// 6. RenderAny deep-copies without mutating shared template (R1).
	template := map[string]any{
		"user": "{{feed.users.email}}",
		"num":  "{{lemming_num}}",
		"nested": map[string]any{
			"arr": []any{"{{upper \"ok\"}}", 42},
		},
		"tags": []string{"{{feed.users.role}}"},
	}
	resAny, err := vs.RenderAny(template, ctx)
	if err != nil {
		t.Fatalf("RenderAny: %v", err)
	}
	res := resAny.(map[string]any)
	if res["user"] != "alice@example.test" || res["num"] != "7" {
		t.Fatalf("RenderAny mismatch: %+v", res)
	}
	res["user"] = "MUTATED"
	res["nested"].(map[string]any)["arr"].([]any)[0] = "MUTATED"
	res["tags"].([]string)[0] = "MUTATED"
	if template["user"] != "{{feed.users.email}}" ||
		template["nested"].(map[string]any)["arr"].([]any)[0] != "{{upper \"ok\"}}" ||
		template["tags"].([]string)[0] != "{{feed.users.role}}" {
		t.Fatalf("RenderAny mutated shared template: %+v", template)
	}
}

func FuzzEvalTemplate(f *testing.F) {
	f.Add("hello {{uuid}} {{feed.users.email}}")
	f.Add(`{"id":{{{lemming_num}}},"name":"{{lower "ABC"}}"}`)
	f.Add(`\{{escaped}} ${ENV} {{gen.rand_int 1 10}}`)
	f.Add(`{{unclosed`)
	f.Add(`{{pick "a,b,c"}} {{weighted "x:1,y:2"}}`)
	f.Add(`{{json_escape "a\"b\nc"}}`)

	f.Fuzz(func(t *testing.T, tpl string) {
		if len(tpl) > 8192 {
			return
		}
		const canary = "SENTINEL-FUZZ-CANARY-999"
		vs := NewVarStore()
		_ = vs.Set("known", "val")
		_ = vs.Set("secret_canary", canary)
		ctx := fixedEvalContext(1)
		out, err := vs.Render(tpl, ctx)
		if err != nil {
			if strings.Contains(err.Error(), canary) {
				t.Fatalf("Render error leaked canary: %q", err.Error())
			}
			return
		}
		if len(out) > maxInterpolatedBytes {
			t.Fatalf("Render exceeded maxInterpolatedBytes: %d", len(out))
		}
	})
}
