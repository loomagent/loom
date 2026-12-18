// Package calc provides zero-dependency exact rational arithmetic, unit
// conversion, and real-calendar date math designed for LLM tool execution.
package calc

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// Resource bounds enforced by [Evaluate] and [Convert].
const (
	MaxInputBytes      = 4096
	MaxDepth           = 64
	MaxLiteralExponent = 10000
	MaxPowerExponent   = 100000
	MaxBitLen          = 1_000_000
	MaxFactorial       = 5000
	DefaultPlaces      = 20
	MaxPlaces          = 1000
)

// Sentinel errors returned for well-known failure modes.
var (
	ErrDivisionByZero = errors.New("division by zero")
	ErrLimitExceeded  = errors.New("limit exceeded")
	ErrSyntax         = errors.New("syntax error")
)

// EvalResult is the formatted output of an exact rational evaluation.
type EvalResult struct {
	Expression string `json:"expression"`
	Exact      string `json:"exact"`
	Decimal    string `json:"decimal"`
	Rounded    bool   `json:"rounded,omitempty"`
}

// FormattedRat holds the exact fraction and decimal representation of a rational.
type FormattedRat struct {
	Exact   string
	Decimal string
	Rounded bool
}

// Evaluate parses and evaluates an arithmetic expression exactly in Q,
// formatting the decimal representation to places fractional digits.
func Evaluate(ctx context.Context, expression string, places int) (EvalResult, error) {
	trimmed := strings.TrimSpace(expression)
	if err := validatePlaces(places); err != nil {
		return EvalResult{Expression: trimmed, Exact: "", Decimal: "", Rounded: false}, err
	}
	rat, err := EvaluateRat(ctx, trimmed)
	if err != nil {
		return EvalResult{Expression: trimmed, Exact: "", Decimal: "", Rounded: false}, err
	}
	formatted, err := FormatRat(ctx, rat, places)
	if err != nil {
		return EvalResult{Expression: trimmed, Exact: "", Decimal: "", Rounded: false}, err
	}
	return EvalResult{
		Expression: trimmed,
		Exact:      formatted.Exact,
		Decimal:    formatted.Decimal,
		Rounded:    formatted.Rounded,
	}, nil
}

// EvaluateRat parses and evaluates an arithmetic expression to an exact *[big.Rat].
func EvaluateRat(ctx context.Context, expression string) (*big.Rat, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(expression)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty expression", ErrSyntax)
	}
	if len(trimmed) > MaxInputBytes {
		return nil, fmt.Errorf("%w: expression exceeds %d bytes", ErrLimitExceeded, MaxInputBytes)
	}
	toks, err := lex(trimmed)
	if err != nil {
		return nil, err
	}
	p := parser{ctx: ctx, tokens: toks, pos: 0, depth: 0}
	val, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokEOF {
		return nil, fmt.Errorf("%w: unexpected token %q", ErrSyntax, p.peek().text)
	}
	return val, nil
}

// FormatRat renders r as an exact integer or reduced fraction ("n" or "n/d")
// and as a decimal string rounded half away from zero to places digits.
func FormatRat(ctx context.Context, r *big.Rat, places int) (FormattedRat, error) {
	if err := checkContext(ctx); err != nil {
		return FormattedRat{Exact: "", Decimal: "", Rounded: false}, err
	}
	if err := validatePlaces(places); err != nil {
		return FormattedRat{Exact: "", Decimal: "", Rounded: false}, err
	}
	if r == nil {
		return FormattedRat{Exact: "", Decimal: "", Rounded: false}, fmt.Errorf("%w: nil rational", ErrSyntax)
	}
	exact := formatExact(r)
	dec, rounded, err := formatDecimal(ctx, r, places)
	if err != nil {
		return FormattedRat{Exact: "", Decimal: "", Rounded: false}, err
	}
	return FormattedRat{Exact: exact, Decimal: dec, Rounded: rounded}, nil
}

func validatePlaces(places int) error {
	if places < 0 || places > MaxPlaces {
		return fmt.Errorf("%w: places must be between 0 and %d, got %d", ErrLimitExceeded, MaxPlaces, places)
	}
	return nil
}

func checkContext(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return nil
}

func checkRatBitLen(r *big.Rat) error {
	if r.Num().BitLen() > MaxBitLen || r.Denom().BitLen() > MaxBitLen {
		return fmt.Errorf("%w: intermediate value exceeds %d bits", ErrLimitExceeded, MaxBitLen)
	}
	return nil
}

func formatExact(r *big.Rat) string {
	if r.IsInt() {
		return r.Num().String()
	}
	return r.Num().String() + "/" + r.Denom().String()
}

func formatDecimal(ctx context.Context, r *big.Rat, places int) (string, bool, error) {
	if err := checkContext(ctx); err != nil {
		return "", false, err
	}
	neg := r.Sign() < 0
	num := new(big.Int).Abs(r.Num())
	den := new(big.Int).Set(r.Denom())

	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(places)), nil)
	scaled := new(big.Int).Mul(num, scale)
	q, rem := new(big.Int).QuoRem(scaled, den, new(big.Int))

	rounded := rem.Sign() != 0
	if rounded {
		twice := new(big.Int).Lsh(rem, 1)
		if twice.Cmp(den) >= 0 {
			q.Add(q, big.NewInt(1))
		}
	}

	digits := q.String()
	var text string
	if places == 0 {
		text = digits
	} else {
		if len(digits) <= places {
			digits = strings.Repeat("0", places+1-len(digits)) + digits
		}
		split := len(digits) - places
		whole := digits[:split]
		frac := strings.TrimRight(digits[split:], "0")
		if frac != "" {
			text = whole + "." + frac
		} else {
			text = whole
		}
	}
	if neg && q.Sign() != 0 {
		text = "-" + text
	}
	return text, rounded, nil
}

// ---- lexer ------------------------------------------------------------------

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokNumber
	tokIdent
	tokPlus
	tokMinus
	tokStar
	tokSlash
	tokPercent
	tokPower
	tokLParen
	tokRParen
	tokComma
)

type token struct {
	kind tokenKind
	text string
}

func lex(src string) ([]token, error) {
	var out []token
	i := 0
	for i < len(src) {
		ch := src[i]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			i++
			continue
		}
		if isDigit(ch) || (ch == '.' && i+1 < len(src) && isDigit(src[i+1])) {
			lit, next, err := scanNumber(src, i)
			if err != nil {
				return nil, err
			}
			out = append(out, token{kind: tokNumber, text: lit})
			i = next
			continue
		}
		if isIdentStart(ch) {
			start := i
			for i < len(src) && isIdentCont(src[i]) {
				i++
			}
			out = append(out, token{kind: tokIdent, text: src[start:i]})
			continue
		}
		tok, next, err := scanOperator(src, i)
		if err != nil {
			return nil, err
		}
		out = append(out, tok)
		i = next
	}
	out = append(out, token{kind: tokEOF, text: ""})
	return out, nil
}

func scanOperator(src string, i int) (token, int, error) {
	switch src[i] {
	case '+':
		return token{kind: tokPlus, text: "+"}, i + 1, nil
	case '-':
		return token{kind: tokMinus, text: "-"}, i + 1, nil
	case '*':
		if i+1 < len(src) && src[i+1] == '*' {
			return token{kind: tokPower, text: "**"}, i + 2, nil
		}
		return token{kind: tokStar, text: "*"}, i + 1, nil
	case '/':
		return token{kind: tokSlash, text: "/"}, i + 1, nil
	case '%':
		return token{kind: tokPercent, text: "%"}, i + 1, nil
	case '^':
		return token{kind: tokPower, text: "^"}, i + 1, nil
	case '(':
		return token{kind: tokLParen, text: "("}, i + 1, nil
	case ')':
		return token{kind: tokRParen, text: ")"}, i + 1, nil
	case ',':
		return token{kind: tokComma, text: ","}, i + 1, nil
	default:
		return token{kind: tokEOF, text: ""}, i, fmt.Errorf("%w: unexpected character %q", ErrSyntax, src[i])
	}
}

func scanNumber(src string, start int) (string, int, error) {
	if lit, end, ok, err := scanPrefixedNumber(src, start); ok || err != nil {
		return lit, end, err
	}
	i := scanDecimalDigits(src, start)
	if i < len(src) && src[i] == '.' {
		i = scanDecimalDigits(src, i+1)
	}
	if i < len(src) && (src[i] == 'e' || src[i] == 'E') {
		next, err := scanExponent(src, start, i)
		if err != nil {
			return "", next, err
		}
		i = next
	}
	return src[start:i], i, nil
}

func scanPrefixedNumber(src string, start int) (string, int, bool, error) {
	if src[start] != '0' || start+1 >= len(src) {
		return "", start, false, nil
	}
	var match func(byte) bool
	var label string
	switch src[start+1] {
	case 'x', 'X':
		match, label = isHexDigit, "hex"
	case 'b', 'B':
		match, label = isBinDigit, "binary"
	case 'o', 'O':
		match, label = isOctDigit, "octal"
	default:
		return "", start, false, nil
	}
	i := start + 2
	end := scanBaseDigits(src, i, match)
	if end == i {
		return "", i, true, fmt.Errorf("%w: invalid %s literal", ErrSyntax, label)
	}
	return src[start:end], end, true, nil
}

func scanDecimalDigits(src string, i int) int {
	for i < len(src) && (isDigit(src[i]) || src[i] == '_') {
		i++
	}
	return i
}

func scanExponent(src string, start, i int) (int, error) {
	i++ // skip 'e'/'E'
	if i < len(src) && (src[i] == '+' || src[i] == '-') {
		i++
	}
	expStart := i
	i = scanDecimalDigits(src, i)
	if i == expStart {
		return i, fmt.Errorf("%w: missing exponent digits in %q", ErrSyntax, src[start:i])
	}
	return i, nil
}

func scanBaseDigits(src string, i int, match func(byte) bool) int {
	for i < len(src) && (match(src[i]) || src[i] == '_') {
		i++
	}
	return i
}

func isDigit(b byte) bool      { return b >= '0' && b <= '9' }
func isBinDigit(b byte) bool   { return b == '0' || b == '1' }
func isOctDigit(b byte) bool   { return b >= '0' && b <= '7' }
func isHexDigit(b byte) bool   { return isDigit(b) || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') }
func isIdentStart(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' }
func isIdentCont(b byte) bool  { return isIdentStart(b) || isDigit(b) }

// parseNumberLiteral converts a scanned numeric literal into an exact *[big.Rat].
func parseNumberLiteral(lit string) (*big.Rat, error) {
	clean := strings.ReplaceAll(lit, "_", "")
	if len(clean) > 2 && clean[0] == '0' {
		switch clean[1] {
		case 'x', 'X':
			return parseBaseInt(clean[2:], 16, lit)
		case 'b', 'B':
			return parseBaseInt(clean[2:], 2, lit)
		case 'o', 'O':
			return parseBaseInt(clean[2:], 8, lit)
		}
	}
	mantissa := clean
	expVal := 0
	if idx := strings.IndexAny(clean, "eE"); idx >= 0 {
		mantissa = clean[:idx]
		parsed, err := strconv.Atoi(clean[idx+1:])
		if err != nil || parsed < -MaxLiteralExponent || parsed > MaxLiteralExponent {
			return nil, fmt.Errorf("%w: exponent out of range in %q", ErrLimitExceeded, lit)
		}
		expVal = parsed
	}
	whole := mantissa
	frac := ""
	if dot := strings.IndexByte(mantissa, '.'); dot >= 0 {
		whole = mantissa[:dot]
		frac = mantissa[dot+1:]
	}
	digits := whole + frac
	if digits == "" {
		return nil, fmt.Errorf("%w: invalid number %q", ErrSyntax, lit)
	}
	num, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return nil, fmt.Errorf("%w: invalid number %q", ErrSyntax, lit)
	}
	den := big.NewInt(1)
	netExp := expVal - len(frac)
	if netExp > MaxLiteralExponent || netExp < -MaxLiteralExponent {
		return nil, fmt.Errorf("%w: exponent out of range in %q", ErrLimitExceeded, lit)
	}
	if netExp > 0 {
		scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(netExp)), nil)
		num.Mul(num, scale)
	} else if netExp < 0 {
		den.Exp(big.NewInt(10), big.NewInt(int64(-netExp)), nil)
	}
	r := new(big.Rat).SetFrac(num, den)
	if err := checkRatBitLen(r); err != nil {
		return nil, err
	}
	return r, nil
}

func parseBaseInt(digits string, base int, raw string) (*big.Rat, error) {
	if digits == "" {
		return nil, fmt.Errorf("%w: invalid number %q", ErrSyntax, raw)
	}
	n, ok := new(big.Int).SetString(digits, base)
	if !ok {
		return nil, fmt.Errorf("%w: invalid number %q", ErrSyntax, raw)
	}
	r := new(big.Rat).SetInt(n)
	if err := checkRatBitLen(r); err != nil {
		return nil, err
	}
	return r, nil
}

// ---- parser & evaluator -----------------------------------------------------

type parser struct {
	ctx    context.Context
	tokens []token
	pos    int
	depth  int
}

func (p *parser) peek() token {
	return p.tokens[p.pos]
}

func (p *parser) next() token {
	tok := p.tokens[p.pos]
	if p.pos < len(p.tokens)-1 {
		p.pos++
	}
	return tok
}

func (p *parser) enter() error {
	if err := checkContext(p.ctx); err != nil {
		return err
	}
	p.depth++
	if p.depth > MaxDepth {
		return fmt.Errorf("%w: expression nesting exceeds %d", ErrLimitExceeded, MaxDepth)
	}
	return nil
}

func (p *parser) leave() {
	p.depth--
}

func (p *parser) parseExpr() (*big.Rat, error) {
	return p.parseAdd()
}

func (p *parser) parseAdd() (*big.Rat, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()

	left, err := p.parseMul()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokPlus || p.peek().kind == tokMinus {
		op := p.next().kind
		right, rhsErr := p.parseMul()
		if rhsErr != nil {
			return nil, rhsErr
		}
		if op == tokPlus {
			left = new(big.Rat).Add(left, right)
		} else {
			left = new(big.Rat).Sub(left, right)
		}
		if bitErr := checkRatBitLen(left); bitErr != nil {
			return nil, bitErr
		}
	}
	return left, nil
}

func (p *parser) parseMul() (*big.Rat, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()

	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokStar || p.peek().kind == tokSlash || p.peek().kind == tokPercent {
		op := p.next().kind
		right, rhsErr := p.parseUnary()
		if rhsErr != nil {
			return nil, rhsErr
		}
		left, err = applyMulOp(op, left, right)
		if err != nil {
			return nil, err
		}
		if bitErr := checkRatBitLen(left); bitErr != nil {
			return nil, bitErr
		}
	}
	return left, nil
}

func applyMulOp(op tokenKind, left, right *big.Rat) (*big.Rat, error) {
	if op == tokStar {
		return new(big.Rat).Mul(left, right), nil
	}
	if op == tokSlash {
		if right.Sign() == 0 {
			return nil, ErrDivisionByZero
		}
		return new(big.Rat).Quo(left, right), nil
	}
	if op == tokPercent {
		if right.Sign() == 0 {
			return nil, ErrDivisionByZero
		}
		q := new(big.Rat).Quo(left, right)
		trunc := truncRat(q)
		prod := new(big.Rat).Mul(right, trunc)
		return new(big.Rat).Sub(left, prod), nil
	}
	return nil, fmt.Errorf("%w: unexpected operator", ErrSyntax)
}

func (p *parser) parseUnary() (*big.Rat, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()

	if p.peek().kind == tokPlus {
		p.next()
		return p.parseUnary()
	}
	if p.peek().kind == tokMinus {
		p.next()
		val, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return new(big.Rat).Neg(val), nil
	}
	return p.parsePower()
}

func (p *parser) parsePower() (*big.Rat, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()

	base, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	if p.peek().kind == tokPower {
		p.next()
		exp, expErr := p.parseUnary()
		if expErr != nil {
			return nil, expErr
		}
		return powRat(p.ctx, base, exp)
	}
	return base, nil
}

func (p *parser) parsePrimary() (*big.Rat, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()

	tok := p.peek()
	if tok.kind == tokNumber {
		p.next()
		return parseNumberLiteral(tok.text)
	}
	if tok.kind == tokLParen {
		p.next()
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != tokRParen {
			return nil, fmt.Errorf("%w: expected ')'", ErrSyntax)
		}
		p.next()
		return val, nil
	}
	if tok.kind == tokIdent {
		p.next()
		if p.peek().kind != tokLParen {
			return nil, fmt.Errorf("%w: unknown identifier %q (exact rational arithmetic only; no variables or constants)", ErrSyntax, tok.text)
		}
		return p.parseCall(tok.text)
	}
	return nil, fmt.Errorf("%w: unexpected token %q", ErrSyntax, tok.text)
}

func (p *parser) parseCall(name string) (*big.Rat, error) {
	p.next() // consume '('
	var args []*big.Rat
	if p.peek().kind != tokRParen {
		for {
			arg, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
			if p.peek().kind != tokComma {
				break
			}
			p.next()
		}
	}
	if p.peek().kind != tokRParen {
		return nil, fmt.Errorf("%w: expected ')' after arguments to %s", ErrSyntax, name)
	}
	p.next()
	return evalFunc(p.ctx, name, args)
}

// ---- rational helpers & functions -------------------------------------------

func powRat(ctx context.Context, base, exp *big.Rat) (*big.Rat, error) {
	if !exp.IsInt() {
		return nil, fmt.Errorf("%w: exponent must be an integer (exact rational arithmetic only)", ErrSyntax)
	}
	if !exp.Num().IsInt64() {
		return nil, fmt.Errorf("%w: exponent exceeds %d", ErrLimitExceeded, MaxPowerExponent)
	}
	e := exp.Num().Int64()
	if e < -MaxPowerExponent || e > MaxPowerExponent {
		return nil, fmt.Errorf("%w: exponent magnitude exceeds %d", ErrLimitExceeded, MaxPowerExponent)
	}
	if e == 0 {
		return big.NewRat(1, 1), nil
	}
	negExp := e < 0
	if negExp {
		if base.Sign() == 0 {
			return nil, ErrDivisionByZero
		}
		e = -e
	}
	if base.Sign() == 0 {
		return big.NewRat(0, 1), nil
	}
	numBits := int64(base.Num().BitLen())
	denBits := int64(base.Denom().BitLen())
	if (numBits > 1 && numBits*e > MaxBitLen) || (denBits > 1 && denBits*e > MaxBitLen) {
		return nil, fmt.Errorf("%w: power result exceeds %d bits", ErrLimitExceeded, MaxBitLen)
	}
	resNum, err := powInt(ctx, base.Num(), e)
	if err != nil {
		return nil, err
	}
	resDen, err := powInt(ctx, base.Denom(), e)
	if err != nil {
		return nil, err
	}
	if negExp {
		resNum, resDen = resDen, resNum
	}
	out := new(big.Rat).SetFrac(resNum, resDen)
	if bitErr := checkRatBitLen(out); bitErr != nil {
		return nil, bitErr
	}
	return out, nil
}

func powInt(ctx context.Context, base *big.Int, exp int64) (*big.Int, error) {
	result := big.NewInt(1)
	factor := new(big.Int).Set(base)
	for exp > 0 {
		if err := checkContext(ctx); err != nil {
			return nil, err
		}
		if exp&1 == 1 {
			result.Mul(result, factor)
			if result.BitLen() > MaxBitLen {
				return nil, fmt.Errorf("%w: power result exceeds %d bits", ErrLimitExceeded, MaxBitLen)
			}
		}
		exp >>= 1
		if exp > 0 {
			factor.Mul(factor, factor)
			if factor.BitLen() > MaxBitLen {
				return nil, fmt.Errorf("%w: power result exceeds %d bits", ErrLimitExceeded, MaxBitLen)
			}
		}
	}
	return result, nil
}

const tokenMin = "min"

func evalFunc(ctx context.Context, name string, args []*big.Rat) (*big.Rat, error) {
	switch name {
	case "abs":
		if err := requireUnary(name, args); err != nil {
			return nil, err
		}
		return new(big.Rat).Abs(args[0]), nil
	case "floor":
		if err := requireUnary(name, args); err != nil {
			return nil, err
		}
		return floorRat(args[0]), nil
	case "ceil":
		if err := requireUnary(name, args); err != nil {
			return nil, err
		}
		return ceilRat(args[0]), nil
	case "round":
		if err := requireUnary(name, args); err != nil {
			return nil, err
		}
		return roundRat(args[0]), nil
	case "trunc":
		if err := requireUnary(name, args); err != nil {
			return nil, err
		}
		return truncRat(args[0]), nil
	case "fact":
		if err := requireUnary(name, args); err != nil {
			return nil, err
		}
		return factRat(ctx, args[0])
	case tokenMin:
		return minMaxRat(name, args, true)
	case "max":
		return minMaxRat(name, args, false)
	case "gcd":
		return gcdRat(args)
	case "lcm":
		return lcmRat(args)
	default:
		return nil, fmt.Errorf("%w: unknown function %q (supported: abs, floor, ceil, round, trunc, min, max, gcd, lcm, fact)", ErrSyntax, name)
	}
}

func requireUnary(name string, args []*big.Rat) error {
	if len(args) != 1 {
		return fmt.Errorf("%w: %s expects 1 argument, got %d", ErrSyntax, name, len(args))
	}
	return nil
}

func truncRat(r *big.Rat) *big.Rat {
	q := new(big.Int).Quo(r.Num(), r.Denom())
	return new(big.Rat).SetInt(q)
}

func floorRat(r *big.Rat) *big.Rat {
	q, rem := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if r.Sign() < 0 && rem.Sign() != 0 {
		q.Sub(q, big.NewInt(1))
	}
	return new(big.Rat).SetInt(q)
}

func ceilRat(r *big.Rat) *big.Rat {
	q, rem := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if r.Sign() > 0 && rem.Sign() != 0 {
		q.Add(q, big.NewInt(1))
	}
	return new(big.Rat).SetInt(q)
}

func roundRat(r *big.Rat) *big.Rat {
	half := big.NewRat(1, 2)
	if r.Sign() < 0 {
		pos := new(big.Rat).Neg(r)
		pos.Add(pos, half)
		fl := floorRat(pos)
		return fl.Neg(fl)
	}
	shifted := new(big.Rat).Add(r, half)
	return floorRat(shifted)
}

func factRat(ctx context.Context, r *big.Rat) (*big.Rat, error) {
	if !r.IsInt() || r.Sign() < 0 || !r.Num().IsInt64() {
		return nil, fmt.Errorf("%w: fact expects an integer from 0 to %d", ErrSyntax, MaxFactorial)
	}
	n := r.Num().Int64()
	if n > MaxFactorial {
		return nil, fmt.Errorf("%w: fact argument %d exceeds %d", ErrLimitExceeded, n, MaxFactorial)
	}
	res := big.NewInt(1)
	for i := int64(2); i <= n; i++ {
		if err := checkContext(ctx); err != nil {
			return nil, err
		}
		res.Mul(res, big.NewInt(i))
	}
	return new(big.Rat).SetInt(res), nil
}

func minMaxRat(name string, args []*big.Rat, wantMin bool) (*big.Rat, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("%w: %s expects at least 1 argument", ErrSyntax, name)
	}
	best := args[0]
	for _, v := range args[1:] {
		cmp := v.Cmp(best)
		if (wantMin && cmp < 0) || (!wantMin && cmp > 0) {
			best = v
		}
	}
	return new(big.Rat).Set(best), nil
}

func gcdRat(args []*big.Rat) (*big.Rat, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("%w: gcd expects at least 1 argument", ErrSyntax)
	}
	acc := big.NewInt(0)
	for _, a := range args {
		if !a.IsInt() {
			return nil, fmt.Errorf("%w: gcd expects integer arguments", ErrSyntax)
		}
		absVal := new(big.Int).Abs(a.Num())
		acc.GCD(nil, nil, acc, absVal)
	}
	return new(big.Rat).SetInt(acc), nil
}

func lcmRat(args []*big.Rat) (*big.Rat, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("%w: lcm expects at least 1 argument", ErrSyntax)
	}
	acc := big.NewInt(1)
	for _, a := range args {
		if !a.IsInt() {
			return nil, fmt.Errorf("%w: lcm expects integer arguments", ErrSyntax)
		}
		absVal := new(big.Int).Abs(a.Num())
		if acc.Sign() == 0 || absVal.Sign() == 0 {
			acc.SetInt64(0)
			continue
		}
		g := new(big.Int).GCD(nil, nil, acc, absVal)
		acc.Quo(acc, g)
		acc.Mul(acc, absVal)
		if acc.BitLen() > MaxBitLen {
			return nil, fmt.Errorf("%w: lcm result exceeds %d bits", ErrLimitExceeded, MaxBitLen)
		}
	}
	return new(big.Rat).SetInt(acc), nil
}
