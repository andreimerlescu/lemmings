package plan

import (
	"strings"
	"testing"
)

func TestEvalExpr_OperatorsPrecedenceAndMissingVars(t *testing.T) {
	vs := NewVarStore()
	_ = vs.Set("role", "admin")
	_ = vs.Set("path", "/api/v2/users.json")
	_ = vs.Set("tags", "beta,vip,early")
	_ = vs.Set("enabled", "true")
	_ = vs.Set("disabled", "false")
	_ = vs.Set("zero", "0")
	_ = vs.Set("empty_var", "")
	_ = vs.Set("secret_tok", "SENTINEL-EXPR-SECRET-88")

	ctx := fixedEvalContext(1)

	cases := []struct {
		name string
		expr string
		want bool
	}{
		{"eq double quote true", `{{role}} == "admin"`, true},
		{"eq single quote true", `{{role}} == 'admin'`, true},
		{"eq bare token true", `{{role}} == admin`, true},
		{"eq false", `{{role}} == "guest"`, false},
		{"neq true", `{{role}} != "guest"`, true},
		{"neq false", `{{role}} != "admin"`, false},
		{"no spaces around eq", `{{role}}=="admin"`, true},
		{"no spaces around neq", `{{role}}!="guest"`, true},
		{"contains true", `{{tags}} contains "vip"`, true},
		{"contains false", `{{tags}} contains "staff"`, false},
		{"starts-with true", `{{path}} starts-with "/api/"`, true},
		{"starts-with false", `{{path}} starts-with "/v1/"`, false},
		{"ends-with true", `{{path}} ends-with ".json"`, true},
		{"ends-with false", `{{path}} ends-with ".xml"`, false},
		{"exists template present", `exists {{role}}`, true},
		{"exists template present empty value", `exists {{empty_var}}`, true},
		{"exists template missing", `exists {{missing_var}}`, false},
		{"exists bare var present", `exists role`, true},
		{"exists bare var missing", `exists missing_var`, false},
		{"exists feeder present", `exists {{feed.users.email}}`, true},
		{"exists feeder missing col", `exists {{feed.users.nope}}`, false},
		{"exists feeder missing feed", `exists {{feed.nope.email}}`, false},
		{"exists bare feeder present", `exists feed.users.email`, true},
		{"exists bare feeder missing", `exists feed.users.nope`, false},
		{"negated exists", `!exists {{missing_var}}`, true},
		{"negated parens exists", `!(exists {{role}})`, false},
		{"double negation", `!!({{role}} == "admin")`, true},
		{"missing var comparison eq empty", `{{missing_var}} == ""`, true},
		{"missing var comparison eq non-empty", `{{missing_var}} == "admin"`, false},
		{"missing var comparison neq", `{{missing_var}} != "admin"`, true},
		{"missing var contains empty", `{{missing_var}} contains ""`, true},
		{"missing var truthy is false", `{{missing_var}}`, false},
		{"bare truthy true var", `{{enabled}}`, true},
		{"bare truthy false var", `{{disabled}}`, false},
		{"bare truthy zero var", `{{zero}}`, false},
		{"bare truthy empty var", `{{empty_var}}`, false},
		{"bare literal true", `true`, true},
		{"bare literal false", `false`, false},
		{"negated bare literal", `!false`, true},
		{"and precedence over or (true || false && false)", `true || false && false`, true},
		{"parens override precedence", `(true || false) && false`, false},
		{"complex grouping", `(exists {{role}} && {{role}} == "admin") && ({{path}} starts-with "/api/" || {{tags}} contains "none")`, true},
		{"feeder value comparison", `{{feed.users.role}} == "admin" && {{lemming_num}} == "7"`, true},
		{"quoted string with template literal not re-expanded", `"{{role}}" == "{{role}}"`, true},
		{"escaped quotes in string", `"a\"b" == 'a"b'`, true},
		{"short-circuit OR skips RHS error", `true || {{rand_int 10 5}} == "1"`, true},
		{"short-circuit AND skips RHS error", `false && {{rand_int 10 5}} == "1"`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateExpr(tc.expr); err != nil {
				t.Fatalf("ValidateExpr(%q) unexpected error: %v", tc.expr, err)
			}
			got, err := EvalExpr(tc.expr, vs, ctx)
			if err != nil {
				t.Fatalf("EvalExpr(%q) unexpected error: %v", tc.expr, err)
			}
			if got != tc.want {
				t.Errorf("EvalExpr(%q) = %v, want %v", tc.expr, got, tc.want)
			}
		})
	}

	// Nil VarStore and nil EvalContext evaluate safely without panicking.
	if got, err := EvalExpr(`!exists {{anything}} && {{missing}} == ""`, nil, nil); err != nil || !got {
		t.Errorf("EvalExpr with nil vs/ctx = (%v, %v), want (true, nil)", got, err)
	}
}

func TestValidateExpr_RejectsMalformedAndBoundedInputs(t *testing.T) {
	bad := []struct {
		name string
		expr string
	}{
		{"empty", ""},
		{"whitespace only", "   \t  "},
		{"NUL byte", "true\x00"},
		{"exceeds maxExprLen", strings.Repeat("a", maxExprLen+1)},
		{"exceeds maxExprDepth parens", strings.Repeat("(", maxExprDepth+1) + "true" + strings.Repeat(")", maxExprDepth+1)},
		{"exceeds maxExprDepth not", strings.Repeat("!", maxExprDepth+1) + "true"},
		{"single pipe", "true | false"},
		{"single amp", "true & false"},
		{"single eq", "{{a}} = 1"},
		{"triple eq", "{{a}} === 1"},
		{"unclosed paren", "(true && false"},
		{"extra rparen", "true)"},
		{"unclosed double quote", `{{a}} == "unclosed`},
		{"unclosed single quote", `{{a}} == 'unclosed`},
		{"unclosed template", `{{a == "1"`},
		{"empty template", `{{}} == "1"`},
		{"stray open brace", `{a} == 1`},
		{"stray close brace", `a} == 1`},
		{"dangling exists", `exists`},
		{"exists non-operand", `exists && true`},
		{"dangling and", `true &&`},
		{"dangling or", `|| false`},
		{"dangling compare", `{{a}} ==`},
		{"trailing junk", `true false`},
		{"unknown generator in template", `{{bogus_gen 1 2}} == "x"`},
		{"malformed feed ref in template", `{{feed.onlyname}} == "x"`},
		{"malformed bare feed ref in exists", `exists feed.onlyname`},
	}

	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateExpr(tc.expr); err == nil {
				t.Errorf("ValidateExpr(%q) expected error, got nil", tc.expr)
			}
			if _, err := EvalExpr(tc.expr, NewVarStore(), fixedEvalContext(1)); err == nil {
				t.Errorf("EvalExpr(%q) expected error, got nil", tc.expr)
			}
		})
	}
}

func FuzzEvalExpr(f *testing.F) {
	f.Add(`{{role}} == "admin"`)
	f.Add(`exists {{token}} && !({{status}} == "disabled")`)
	f.Add(`{{path}} starts-with "/api/" || {{path}} ends-with ".json"`)
	f.Add(`{{tags}} contains "vip" && {{feed.users.role}} != "guest"`)
	f.Add(`((((true))))`)
	f.Add(`invalid === expr`)

	f.Fuzz(func(t *testing.T, raw string) {
		const canary = "SENTINEL-EXPR-FUZZ-CANARY"
		vs := NewVarStore()
		_ = vs.Set("role", "admin")
		_ = vs.Set("token", canary)
		_ = vs.Set("path", "/api/items.json")
		_ = vs.Set("tags", "vip")
		ctx := fixedEvalContext(1)

		vErr := ValidateExpr(raw)
		res, eErr := EvalExpr(raw, vs, ctx)
		if vErr != nil && eErr == nil {
			t.Fatalf("ValidateExpr failed (%v) but EvalExpr succeeded (%v) for %q", vErr, res, raw)
		}
		if eErr != nil && strings.Contains(eErr.Error(), canary) {
			t.Fatalf("S5 violation: EvalExpr error leaked canary: %q", eErr.Error())
		}
		if len(raw) > maxExprLen && vErr == nil {
			t.Fatalf("ValidateExpr accepted oversized expr of len %d", len(raw))
		}
	})
}
