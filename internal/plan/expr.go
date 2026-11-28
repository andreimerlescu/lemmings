package plan

import (
	"errors"
	"fmt"
	"strings"
)

// Expression parser safety bounds (R3, S9).
const (
	maxExprLen   = 1024
	maxExprDepth = 16
)

type exprTokKind int

const (
	exprTokEOF exprTokKind = iota
	exprTokLParen
	exprTokRParen
	exprTokOr
	exprTokAnd
	exprTokNot
	exprTokEq
	exprTokNeq
	exprTokString
	exprTokTemplate
	exprTokBare
)

type exprToken struct {
	kind exprTokKind
	val  string
	pos  int
}

func lexExpr(raw string) ([]exprToken, error) {
	var toks []exprToken
	n := len(raw)
	for i := 0; i < n; {
		c := raw[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		switch c {
		case '(':
			toks = append(toks, exprToken{kind: exprTokLParen, val: "(", pos: i})
			i++
		case ')':
			toks = append(toks, exprToken{kind: exprTokRParen, val: ")", pos: i})
			i++
		case '|':
			if i+1 < n && raw[i+1] == '|' {
				toks = append(toks, exprToken{kind: exprTokOr, val: "||", pos: i})
				i += 2
			} else {
				return nil, fmt.Errorf("unexpected '|' at position %d (expected '||')", i)
			}
		case '&':
			if i+1 < n && raw[i+1] == '&' {
				toks = append(toks, exprToken{kind: exprTokAnd, val: "&&", pos: i})
				i += 2
			} else {
				return nil, fmt.Errorf("unexpected '&' at position %d (expected '&&')", i)
			}
		case '!':
			if i+1 < n && raw[i+1] == '=' {
				toks = append(toks, exprToken{kind: exprTokNeq, val: "!=", pos: i})
				i += 2
			} else {
				toks = append(toks, exprToken{kind: exprTokNot, val: "!", pos: i})
				i++
			}
		case '=':
			if i+1 < n && raw[i+1] == '=' {
				toks = append(toks, exprToken{kind: exprTokEq, val: "==", pos: i})
				i += 2
			} else {
				return nil, fmt.Errorf("unexpected '=' at position %d (expected '==')", i)
			}
		case '"', '\'':
			start := i
			q := c
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				ch := raw[i]
				if ch == '\\' && i+1 < n {
					next := raw[i+1]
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
				if ch == q {
					i++
					closed = true
					break
				}
				sb.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unclosed string literal at position %d", start)
			}
			toks = append(toks, exprToken{kind: exprTokString, val: sb.String(), pos: start})
		case '{':
			if i+1 >= n || raw[i+1] != '{' {
				return nil, fmt.Errorf("unexpected '{' at position %d", i)
			}
			closeIdx, ok := findTemplateClose(raw, i+2)
			if !ok {
				return nil, fmt.Errorf("unclosed template token at position %d", i)
			}
			inner := raw[i+2 : closeIdx]
			if err := validateTemplateExprSyntax(inner); err != nil {
				return nil, fmt.Errorf("invalid template token at position %d: %w", i, err)
			}
			toks = append(toks, exprToken{kind: exprTokTemplate, val: inner, pos: i})
			i = closeIdx + 2
		case '}':
			return nil, fmt.Errorf("unexpected '}' at position %d", i)
		default:
			start := i
			for i < n {
				ch := raw[i]
				if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' ||
					ch == '(' || ch == ')' || ch == '|' || ch == '&' ||
					ch == '!' || ch == '=' || ch == '"' || ch == '\'' ||
					ch == '{' || ch == '}' {
					break
				}
				i++
			}
			toks = append(toks, exprToken{kind: exprTokBare, val: raw[start:i], pos: start})
		}
	}
	toks = append(toks, exprToken{kind: exprTokEOF, pos: n})
	return toks, nil
}

type exprNode interface {
	eval(vs *VarStore, ctx *EvalContext) (bool, error)
}

type exprOrNode struct {
	left, right exprNode
}

func (n *exprOrNode) eval(vs *VarStore, ctx *EvalContext) (bool, error) {
	l, err := n.left.eval(vs, ctx)
	if err != nil || l {
		return l, err
	}
	return n.right.eval(vs, ctx)
}

type exprAndNode struct {
	left, right exprNode
}

func (n *exprAndNode) eval(vs *VarStore, ctx *EvalContext) (bool, error) {
	l, err := n.left.eval(vs, ctx)
	if err != nil || !l {
		return l, err
	}
	return n.right.eval(vs, ctx)
}

type exprNotNode struct {
	inner exprNode
}

func (n *exprNotNode) eval(vs *VarStore, ctx *EvalContext) (bool, error) {
	v, err := n.inner.eval(vs, ctx)
	if err != nil {
		return false, err
	}
	return !v, nil
}

type exprOperand struct {
	kind exprTokKind // exprTokString, exprTokTemplate, or exprTokBare
	val  string
}

func (op exprOperand) eval(vs *VarStore, ctx *EvalContext) (string, bool, error) {
	switch op.kind {
	case exprTokString, exprTokBare:
		return op.val, true, nil
	case exprTokTemplate:
		return evalTemplateExpr(op.val, vs, ctx, true)
	default:
		return "", false, errors.New("invalid expression operand")
	}
}

type exprExistsNode struct {
	operand exprOperand
}

func (n *exprExistsNode) eval(vs *VarStore, ctx *EvalContext) (bool, error) {
	switch n.operand.kind {
	case exprTokTemplate:
		_, present, err := evalTemplateExpr(n.operand.val, vs, ctx, true)
		return present, err
	case exprTokBare:
		if strings.HasPrefix(n.operand.val, "feed.") {
			feedName, col, err := parseFeedRef(n.operand.val)
			if err != nil {
				return false, err
			}
			if ctx == nil || ctx.Feeds == nil {
				return false, nil
			}
			row, ok := ctx.Feeds[feedName]
			if !ok {
				return false, nil
			}
			_, ok = row[col]
			return ok, nil
		}
		_, ok := vs.Get(n.operand.val)
		return ok, nil
	case exprTokString:
		return n.operand.val != "", nil
	default:
		return false, errors.New("invalid exists operand")
	}
}

type exprBinOp int

const (
	binOpEq exprBinOp = iota
	binOpNeq
	binOpContains
	binOpStartsWith
	binOpEndsWith
)

type exprCompareNode struct {
	left  exprOperand
	op    exprBinOp
	right exprOperand
}

func (n *exprCompareNode) eval(vs *VarStore, ctx *EvalContext) (bool, error) {
	lv, _, err := n.left.eval(vs, ctx)
	if err != nil {
		return false, err
	}
	rv, _, err := n.right.eval(vs, ctx)
	if err != nil {
		return false, err
	}
	switch n.op {
	case binOpEq:
		return lv == rv, nil
	case binOpNeq:
		return lv != rv, nil
	case binOpContains:
		return strings.Contains(lv, rv), nil
	case binOpStartsWith:
		return strings.HasPrefix(lv, rv), nil
	case binOpEndsWith:
		return strings.HasSuffix(lv, rv), nil
	default:
		return false, errors.New("unknown comparison operator")
	}
}

type exprTruthyNode struct {
	operand exprOperand
}

func (n *exprTruthyNode) eval(vs *VarStore, ctx *EvalContext) (bool, error) {
	val, present, err := n.operand.eval(vs, ctx)
	if err != nil {
		return false, err
	}
	if !present {
		return false, nil
	}
	return isExprTruthy(val), nil
}

func isExprTruthy(s string) bool {
	if s == "" || s == "0" || strings.EqualFold(s, "false") {
		return false
	}
	return true
}

type exprParser struct {
	toks []exprToken
	pos  int
}

func (p *exprParser) peek() exprToken {
	if p.pos >= len(p.toks) {
		return exprToken{kind: exprTokEOF}
	}
	return p.toks[p.pos]
}

func (p *exprParser) next() exprToken {
	tok := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return tok
}

func parseExpr(raw string) (exprNode, error) {
	if len(raw) > maxExprLen {
		return nil, fmt.Errorf("expression exceeds maximum length of %d bytes", maxExprLen)
	}
	if strings.ContainsRune(raw, '\x00') {
		return nil, errors.New("expression must not contain NUL bytes")
	}
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("expression must not be empty")
	}
	toks, err := lexExpr(raw)
	if err != nil {
		return nil, err
	}
	p := &exprParser{toks: toks}
	node, err := p.parseOr(0)
	if err != nil {
		return nil, err
	}
	if tok := p.peek(); tok.kind != exprTokEOF {
		return nil, fmt.Errorf("unexpected token %q at position %d", tok.val, tok.pos)
	}
	return node, nil
}

func (p *exprParser) parseOr(depth int) (exprNode, error) {
	if depth > maxExprDepth {
		return nil, fmt.Errorf("expression exceeds maximum nesting depth of %d", maxExprDepth)
	}
	left, err := p.parseAnd(depth)
	if err != nil {
		return nil, err
	}
	for p.peek().kind == exprTokOr {
		p.next()
		right, err := p.parseAnd(depth)
		if err != nil {
			return nil, err
		}
		left = &exprOrNode{left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseAnd(depth int) (exprNode, error) {
	left, err := p.parseUnary(depth)
	if err != nil {
		return nil, err
	}
	for p.peek().kind == exprTokAnd {
		p.next()
		right, err := p.parseUnary(depth)
		if err != nil {
			return nil, err
		}
		left = &exprAndNode{left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseUnary(depth int) (exprNode, error) {
	if depth > maxExprDepth {
		return nil, fmt.Errorf("expression exceeds maximum nesting depth of %d", maxExprDepth)
	}
	tok := p.peek()
	if tok.kind == exprTokNot {
		p.next()
		inner, err := p.parseUnary(depth + 1)
		if err != nil {
			return nil, err
		}
		return &exprNotNode{inner: inner}, nil
	}
	if tok.kind == exprTokBare && tok.val == "exists" {
		p.next()
		op, err := p.parseOperand()
		if err != nil {
			return nil, fmt.Errorf("after exists: %w", err)
		}
		if op.kind == exprTokBare && strings.HasPrefix(op.val, "feed.") {
			if _, _, err := parseFeedRef(op.val); err != nil {
				return nil, err
			}
		}
		return &exprExistsNode{operand: op}, nil
	}
	return p.parsePrimary(depth)
}

func (p *exprParser) parsePrimary(depth int) (exprNode, error) {
	tok := p.peek()
	if tok.kind == exprTokLParen {
		if depth+1 > maxExprDepth {
			return nil, fmt.Errorf("expression exceeds maximum nesting depth of %d", maxExprDepth)
		}
		p.next()
		inner, err := p.parseOr(depth + 1)
		if err != nil {
			return nil, err
		}
		if p.peek().kind != exprTokRParen {
			return nil, fmt.Errorf("expected ')' at position %d", p.peek().pos)
		}
		p.next()
		return inner, nil
	}
	left, err := p.parseOperand()
	if err != nil {
		return nil, err
	}
	if op, ok := p.consumeBinOp(); ok {
		right, err := p.parseOperand()
		if err != nil {
			return nil, fmt.Errorf("expected right-hand operand: %w", err)
		}
		return &exprCompareNode{left: left, op: op, right: right}, nil
	}
	return &exprTruthyNode{operand: left}, nil
}

func (p *exprParser) consumeBinOp() (exprBinOp, bool) {
	tok := p.peek()
	switch tok.kind {
	case exprTokEq:
		p.next()
		return binOpEq, true
	case exprTokNeq:
		p.next()
		return binOpNeq, true
	case exprTokBare:
		switch tok.val {
		case "contains":
			p.next()
			return binOpContains, true
		case "starts-with":
			p.next()
			return binOpStartsWith, true
		case "ends-with":
			p.next()
			return binOpEndsWith, true
		}
	}
	return 0, false
}

func (p *exprParser) parseOperand() (exprOperand, error) {
	tok := p.peek()
	switch tok.kind {
	case exprTokString, exprTokTemplate, exprTokBare:
		p.next()
		return exprOperand{kind: tok.kind, val: tok.val}, nil
	case exprTokEOF:
		return exprOperand{}, errors.New("unexpected end of expression")
	default:
		return exprOperand{}, fmt.Errorf("unexpected token %q at position %d", tok.val, tok.pos)
	}
}

// ValidateExpr parses and validates a conditional step `if:` expression
// without evaluating it, enforcing maxExprLen, maxExprDepth, and valid
// operator/operand/template syntax (R3, S9).
func ValidateExpr(raw string) error {
	_, err := parseExpr(raw)
	return err
}

// EvalExpr parses and evaluates a conditional step `if:` expression against vs
// and ctx. Missing variables and missing feeder columns inside `exists` or
// comparisons resolve safely as absent/empty instead of failing, and returned
// errors never echo variable or feeder values (S5).
func EvalExpr(raw string, vs *VarStore, ctx *EvalContext) (bool, error) {
	node, err := parseExpr(raw)
	if err != nil {
		return false, err
	}
	return node.eval(vs, ctx)
}
