// Copyright (c) 2017, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package expand

import (
	"fmt"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// TODO(v4): the arithmetic APIs should return int64 for portability with 32-bit systems,
// even if Bash only supports native int sizes.

func Arithm(cfg *Config, expr syntax.ArithmExpr) (int, error) {
	switch expr := expr.(type) {
	case *syntax.Word:
		str, err := Literal(cfg, expr)
		if err != nil {
			return 0, err
		}
		n, err := cfg.arithmString(str)
		return int(n), err
	case *syntax.ParenArithm:
		return Arithm(cfg, expr.X)
	case *syntax.UnaryArithm:
		switch expr.Op {
		case syntax.Inc, syntax.Dec:
			step := int64(1)
			if expr.Op == syntax.Dec {
				step = -1
			}
			ref, err := cfg.arithRef(expr.X)
			if err != nil {
				if expr.Post {
					return 0, err
				}
				// --5 is -(-5), and ++5 is 5.
				return Arithm(cfg, expr.X)
			}
			old, err := cfg.arithGet(ref)
			if err != nil {
				return 0, err
			}
			if err := cfg.arithSet(ref, old+step); err != nil {
				return 0, err
			}
			if expr.Post {
				return int(old), nil
			}
			return int(old + step), nil
		}
		val, err := Arithm(cfg, expr.X)
		if err != nil {
			return 0, err
		}
		switch expr.Op {
		case syntax.Not:
			return oneIf(val == 0), nil
		case syntax.BitNegation:
			return ^val, nil
		case syntax.Plus:
			return val, nil
		case syntax.Minus:
			return -val, nil
		default:
			return 0, fmt.Errorf("unsupported unary arithmetic operator: %q", expr.Op)
		}
	case *syntax.BinaryArithm:
		switch expr.Op {
		case syntax.Assgn, syntax.AddAssgn, syntax.SubAssgn,
			syntax.MulAssgn, syntax.QuoAssgn, syntax.RemAssgn,
			syntax.AndAssgn, syntax.OrAssgn, syntax.XorAssgn,
			syntax.ShlAssgn, syntax.ShrAssgn:
			return cfg.assgnArit(expr)
		case syntax.TernQuest: // TernColon can't happen here
			cond, err := Arithm(cfg, expr.X)
			if err != nil {
				return 0, err
			}
			b2 := expr.Y.(*syntax.BinaryArithm) // must have Op==TernColon
			if cond != 0 {
				return Arithm(cfg, b2.X)
			}
			return Arithm(cfg, b2.Y)
		case syntax.AndArit, syntax.OrArit:
			// Like Bash, short-circuit the right operand.
			left, err := Arithm(cfg, expr.X)
			if err != nil {
				return 0, err
			}
			if expr.Op == syntax.AndArit && left == 0 {
				return 0, nil
			}
			if expr.Op == syntax.OrArit && left != 0 {
				return 1, nil
			}
			right, err := Arithm(cfg, expr.Y)
			if err != nil {
				return 0, err
			}
			return oneIf(right != 0), nil
		}
		left, err := Arithm(cfg, expr.X)
		if err != nil {
			return 0, err
		}
		right, err := Arithm(cfg, expr.Y)
		if err != nil {
			return 0, err
		}
		return binArit(expr.Op, left, right)
	case *syntax.FlagsArithm: // e.g. zsh's ${a[(r)b]}
		return 0, fmt.Errorf("unsupported")
	default:
		panic(fmt.Sprintf("unexpected arithm expr: %T", expr))
	}
}

func oneIf(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ArithmError is an arithmetic expression that cannot be evaluated, which ends the command it is in, and its shell, as in Bash.
type ArithmError struct{ Message string }

func (e ArithmError) Error() string { return e.Message }

// maxArithDepth is how deep a variable's value may name another expression, as Bash's own limit.
const maxArithDepth = 1024

// ArithmString evaluates a string as an arithmetic expression, as [[ a -eq b ]], let and an integer variable's value do.
func ArithmString(cfg *Config, str string) (int, error) {
	n, err := prepareConfig(cfg).arithmString(str)
	return int(n), err
}

// arithmString is the value of a word's text in an arithmetic expression: a number, a variable's value as an expression of its own, or any
// other expression, as in let "a[0]+=1"; the empty string is 0.
func (cfg *Config) arithmString(str string) (int64, error) {
	str = strings.TrimSpace(str)
	if str == "" {
		return 0, nil
	}
	if n, ok, err := parseNumber(str); ok {
		return n, err
	}
	if cfg.arithDepth++; cfg.arithDepth > maxArithDepth {
		cfg.arithDepth = 0
		return 0, ArithmError{str + ": expression recursion level exceeded"}
	}
	defer func() { cfg.arithDepth = max(0, cfg.arithDepth-1) }()
	if syntax.ValidName(str) {
		vr := cfg.Env.Get(str)
		if cfg.NoUnset && !vr.IsSet() {
			return 0, UnsetParameterError{Node: &syntax.ParamExp{Param: &syntax.Lit{Value: str}}, Message: "unbound variable"}
		}
		if n, v := vr.Resolve(cfg.Env); n != "" {
			vr = v
		}
		return cfg.arithmString(vr.String())
	}
	expr, err := syntax.NewParser().Arithmetic(strings.NewReader(str))
	if err != nil || expr == nil {
		return 0, ArithmError{str + ": arithmetic syntax error in expression"}
	}
	if word, ok := expr.(*syntax.Word); ok && word.Lit() == str {
		return 0, ArithmError{str + ": arithmetic syntax error in expression"}
	}
	n, err := Arithm(cfg, expr)
	return int64(n), err
}

// arithRef is what an arithmetic assignment changes: a variable, or an element of an array.
type arithRef struct {
	name  string
	index syntax.ArithmExpr
}

func (cfg *Config) arithRef(expr syntax.ArithmExpr) (arithRef, error) {
	word, ok := expr.(*syntax.Word)
	if ok {
		if lit := word.Lit(); syntax.ValidName(lit) {
			return arithRef{name: lit}, nil
		}
		if len(word.Parts) == 1 {
			if pe, ok := word.Parts[0].(*syntax.ParamExp); ok && pe.Short && !pe.Dollar.IsValid() && pe.Param != nil {
				return arithRef{pe.Param.Value, pe.Index}, nil
			}
		}
		// $x++ changes the variable x names.
		str, err := Literal(cfg, word)
		if err != nil {
			return arithRef{}, err
		}
		if syntax.ValidName(str) {
			return arithRef{name: str}, nil
		}
	}
	return arithRef{}, ArithmError{"attempted assignment to non-variable"}
}

func (cfg *Config) arithGet(ref arithRef) (int64, error) {
	vr := cfg.Env.Get(ref.name)
	if n, v := vr.Resolve(cfg.Env); n != "" {
		vr = v
	}
	str, _, err := cfg.varInd(vr, ref.index)
	if err != nil {
		return 0, err
	}
	return cfg.arithmString(str)
}

func (cfg *Config) arithSet(ref arithRef, val int64) error {
	name, vr := ref.name, cfg.Env.Get(ref.name)
	if n, v := vr.Resolve(cfg.Env); n != "" {
		name, vr = n, v
	}
	return cfg.assignElem(name, vr, ref.index, strconv.FormatInt(val, 10))
}

// keyString is an associative array's subscript as the text it is, which the parser read as an arithmetic expression.
func (cfg *Config) keyString(expr syntax.ArithmExpr) (string, error) {
	switch expr := expr.(type) {
	case *syntax.Word:
		return Literal(cfg, expr)
	case *syntax.ParenArithm:
		inner, err := cfg.keyString(expr.X)
		return "(" + inner + ")", err
	case *syntax.UnaryArithm:
		inner, err := cfg.keyString(expr.X)
		if expr.Post {
			return inner + expr.Op.String(), err
		}
		return expr.Op.String() + inner, err
	case *syntax.BinaryArithm:
		left, err := cfg.keyString(expr.X)
		if err != nil {
			return "", err
		}
		right, err := cfg.keyString(expr.Y)
		return left + expr.Op.String() + right, err
	}
	return "", ArithmError{"bad array subscript"}
}

// parseNumber reads an integer constant in Bash's forms: decimal, 0x hexadecimal, 0 octal and BASE#digits, signed; ok is false for text that
// is no number. Digits past 64 bits wrap around, as Bash's do.
func parseNumber(s string) (n int64, ok bool, err error) {
	digits, neg := s, false
	switch s[0] {
	case '+':
		digits = s[1:]
	case '-':
		neg, digits = true, s[1:]
	}
	if digits == "" || digits[0] < '0' || digits[0] > '9' {
		return 0, false, nil
	}
	tooGreat := ArithmError{s + ": value too great for base (error token is \"" + digits + "\")"}
	base := uint64(10)
	switch {
	case strings.HasPrefix(digits, "0x") || strings.HasPrefix(digits, "0X"):
		base, digits = 16, digits[2:]
	case len(digits) > 1 && digits[0] == '0':
		base, digits = 8, digits[1:]
	default:
		if prefix, rest, found := strings.Cut(digits, "#"); found {
			b, err := strconv.ParseUint(prefix, 10, 8)
			if err != nil || b < 2 || b > 64 || rest == "" {
				return 0, true, ArithmError{s + ": invalid arithmetic base"}
			}
			base, digits = b, rest
		}
	}
	var value uint64
	for i := range len(digits) {
		d := uint64(64)
		switch c := digits[i]; {
		case c >= '0' && c <= '9':
			d = uint64(c - '0')
		case c >= 'a' && c <= 'z':
			d = uint64(c-'a') + 10
		case c >= 'A' && c <= 'Z' && base <= 36:
			d = uint64(c-'A') + 10
		case c >= 'A' && c <= 'Z':
			d = uint64(c-'A') + 36
		case c == '@':
			d = 62
		case c == '_':
			d = 63
		default:
			// 5+3 begins as a number and is an expression.
			return 0, false, nil
		}
		if d >= base {
			if base == 10 {
				return 0, false, nil
			}
			return 0, true, tooGreat
		}
		value = value*base + d
	}
	if neg {
		value = -value
	}
	return int64(value), true, nil
}

func (cfg *Config) assgnArit(b *syntax.BinaryArithm) (int, error) {
	ref, err := cfg.arithRef(b.X)
	if err != nil {
		return 0, err
	}
	var val int64
	if b.Op != syntax.Assgn {
		if val, err = cfg.arithGet(ref); err != nil {
			return 0, err
		}
	}
	arg_, err := Arithm(cfg, b.Y)
	if err != nil {
		return 0, err
	}
	arg := int64(arg_)
	switch b.Op {
	case syntax.Assgn:
		val = arg
	case syntax.AddAssgn:
		val += arg
	case syntax.SubAssgn:
		val -= arg
	case syntax.MulAssgn:
		val *= arg
	case syntax.QuoAssgn:
		if arg == 0 {
			return 0, ArithmError{"division by 0"}
		}
		val /= arg
	case syntax.RemAssgn:
		if arg == 0 {
			return 0, ArithmError{"division by 0"}
		}
		val %= arg
	case syntax.AndAssgn:
		val &= arg
	case syntax.OrAssgn:
		val |= arg
	case syntax.XorAssgn:
		val ^= arg
	case syntax.ShlAssgn:
		val <<= uint(arg)
	case syntax.ShrAssgn:
		val >>= uint(arg)
	}
	if err := cfg.arithSet(ref, val); err != nil {
		return 0, err
	}
	return int(val), nil
}

func intPow(a, b int) int {
	p := 1
	for b > 0 {
		if b&1 != 0 {
			p *= a
		}
		b >>= 1
		a *= a
	}
	return p
}

func binArit(op syntax.BinAritOperator, x, y int) (int, error) {
	switch op {
	case syntax.Add:
		return x + y, nil
	case syntax.Sub:
		return x - y, nil
	case syntax.Mul:
		return x * y, nil
	case syntax.Quo:
		if y == 0 {
			return 0, ArithmError{"division by 0"}
		}
		return x / y, nil
	case syntax.Rem:
		if y == 0 {
			return 0, ArithmError{"division by 0"}
		}
		return x % y, nil
	case syntax.Pow:
		if y < 0 {
			return 0, ArithmError{"exponent less than 0"}
		}
		return intPow(x, y), nil
	case syntax.Eql:
		return oneIf(x == y), nil
	case syntax.Gtr:
		return oneIf(x > y), nil
	case syntax.Lss:
		return oneIf(x < y), nil
	case syntax.Neq:
		return oneIf(x != y), nil
	case syntax.Leq:
		return oneIf(x <= y), nil
	case syntax.Geq:
		return oneIf(x >= y), nil
	case syntax.And:
		return x & y, nil
	case syntax.Or:
		return x | y, nil
	case syntax.Xor:
		return x ^ y, nil
	case syntax.Shr:
		return x >> uint(y), nil
	case syntax.Shl:
		return x << uint(y), nil
	case syntax.Comma:
		// x is executed but its result discarded
		return y, nil
	default:
		return 0, fmt.Errorf("unsupported binary arithmetic operator: %q", op)
	}
}
