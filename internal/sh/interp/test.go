// Copyright (c) 2017, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package interp

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/11ways/nib/internal/sh/expand"
	"mvdan.cc/sh/v3/syntax"
)

// non-empty string is true, empty string is false
func (r *Runner) bashTest(ctx context.Context, expr syntax.TestExpr, classic bool) string {
	switch x := expr.(type) {
	case *syntax.Word:
		if classic {
			// In the classic "test" mode, we already expanded and
			// split the list of words, so don't redo that work.
			return r.document(x)
		}
		return r.literal(x)
	case *syntax.ParenTest:
		return r.bashTest(ctx, x.X, classic)
	case *syntax.BinaryTest:
		switch x.Op {
		case syntax.TsMatchShort, syntax.TsMatch, syntax.TsNoMatch:
			str := r.literal(x.X.(*syntax.Word))
			yw := x.Y.(*syntax.Word)
			if classic { // test, [
				lit := r.literal(yw)
				if (str == lit) == (x.Op != syntax.TsNoMatch) {
					return "1"
				}
			} else { // [[
				pattern := r.pattern(yw)
				if r.match(pattern, str) == (x.Op != syntax.TsNoMatch) {
					return "1"
				}
			}
			return ""
		}
		if x.Op == syntax.TsReMatch {
			if r.matches(r.literal(x.X.(*syntax.Word)), x.Y.(*syntax.Word)) {
				return "1"
			}
			return ""
		}
		// && and ||, like -a and -o, stop at the first operand that decides them.
		if x.Op == syntax.AndTest && r.bashTest(ctx, x.X, classic) == "" || x.Op == syntax.OrTest && r.bashTest(ctx, x.X, classic) != "" {
			return map[bool]string{true: "1"}[x.Op == syntax.OrTest]
		}
		if x.Op == syntax.AndTest || x.Op == syntax.OrTest {
			return r.bashTest(ctx, x.Y, classic)
		}
		if number, ok := numberTests[x.Op]; ok {
			a, b, ok := r.testNumbers(r.bashTest(ctx, x.X, classic), r.bashTest(ctx, x.Y, classic), classic)
			if ok && number(a, b) {
				return "1"
			}
			return ""
		}
		if r.binTest(ctx, x.Op, r.bashTest(ctx, x.X, classic), r.bashTest(ctx, x.Y, classic)) {
			return "1"
		}
		return ""
	case *syntax.UnaryTest:
		if r.unTest(ctx, x.Op, r.bashTest(ctx, x.X, classic)) {
			return "1"
		}
		return ""
	}
	return ""
}

// numberTests are the operators that compare numbers.
var numberTests = map[syntax.BinTestOperator]func(a, b int) bool{
	syntax.TsEql: func(a, b int) bool { return a == b },
	syntax.TsNeq: func(a, b int) bool { return a != b },
	syntax.TsLeq: func(a, b int) bool { return a <= b },
	syntax.TsGeq: func(a, b int) bool { return a >= b },
	syntax.TsLss: func(a, b int) bool { return a < b },
	syntax.TsGtr: func(a, b int) bool { return a > b },
}

// testNumbers are the operands of a comparison of numbers: expressions inside [[ ]], and nothing but numbers for test.
func (r *Runner) testNumbers(x, y string, classic bool) (a, b int, ok bool) {
	for i, text := range []string{x, y} {
		n, err := 0, error(nil)
		if classic {
			var parsed int64
			parsed, err = strconv.ParseInt(strings.TrimSpace(text), 10, 64)
			if n = int(parsed); err != nil {
				r.errf("test: %s: integer expression expected\n", text)
				r.testFailed = true
				return 0, 0, false
			}
		} else {
			old := r.inArithmetic
			r.inArithmetic = true
			n, err = expand.ArithmString(r.ecfg, text)
			r.expandErr(err)
			r.inArithmetic = old
			if err != nil {
				return 0, 0, false
			}
		}
		if i == 0 {
			a = n
		} else {
			b = n
		}
	}
	return a, b, true
}

// matches is [[ str =~ word ]]: an extended regular expression in which quoted characters stand for themselves, leftmost and longest as
// POSIX has it, whose groups BASH_REMATCH gets.
func (r *Runner) matches(str string, word *syntax.Word) bool {
	expr, err := expand.Regexp(r.ecfg, word)
	r.expandErr(err)
	if r.opts[optNoCaseMatch] {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile("(?s)" + expr)
	if err != nil {
		r.errf("[[: invalid regular expression `%s'\n", expr)
		r.exit.code = 2
		return false
	}
	re.Longest()
	groups := re.FindStringSubmatch(str)
	if groups == nil {
		groups = []string{}
	}
	r.setVar("BASH_REMATCH", expand.Variable{Set: true, Kind: expand.Indexed, List: groups})
	return len(groups) > 0
}

func (r *Runner) binTest(ctx context.Context, op syntax.BinTestOperator, x, y string) bool {
	switch op {
	case syntax.TsNewer, syntax.TsOlder:
		info1, err1 := r.stat(ctx, x)
		info2, err2 := r.stat(ctx, y)
		// -ot is the mirror of -nt, so swap the operands and share the logic.
		if op == syntax.TsOlder {
			info1, info2, err1, err2 = info2, info1, err2, err1
		}
		// True if the first operand exists and the second does not,
		// or if both exist and the first is newer.
		if err1 != nil {
			return false
		}
		if err2 != nil {
			return true
		}
		return info1.ModTime().After(info2.ModTime())
	case syntax.TsDevIno:
		info1, err1 := r.stat(ctx, x)
		info2, err2 := r.stat(ctx, y)
		if err1 != nil || err2 != nil {
			return false
		}
		return os.SameFile(info1, info2)
	case syntax.TsBefore:
		return x < y
	case syntax.TsAfter:
		return x > y
	default:
		// Should only happen if we forgot a case above.
		panic(fmt.Sprintf("unexpected binary test operator: %q", op))
	}
}

func (r *Runner) statMode(ctx context.Context, name string, mode os.FileMode) bool {
	info, err := r.stat(ctx, name)
	return err == nil && info.Mode()&mode != 0
}

func (r *Runner) unTest(ctx context.Context, op syntax.UnTestOperator, x string) bool {
	switch op {
	case syntax.TsExists:
		_, err := r.stat(ctx, x)
		return err == nil
	case syntax.TsRegFile:
		info, err := r.stat(ctx, x)
		return err == nil && info.Mode().IsRegular()
	case syntax.TsDirect:
		return r.statMode(ctx, x, os.ModeDir)
	case syntax.TsCharSp:
		return r.statMode(ctx, x, os.ModeCharDevice)
	case syntax.TsBlckSp:
		info, err := r.stat(ctx, x)
		return err == nil && info.Mode()&os.ModeDevice != 0 &&
			info.Mode()&os.ModeCharDevice == 0
	case syntax.TsNmPipe:
		return r.statMode(ctx, x, os.ModeNamedPipe)
	case syntax.TsSocket:
		return r.statMode(ctx, x, os.ModeSocket)
	case syntax.TsSmbLink:
		info, err := r.lstat(ctx, x)
		return err == nil && info.Mode()&os.ModeSymlink != 0
	case syntax.TsSticky:
		return r.statMode(ctx, x, os.ModeSticky)
	case syntax.TsUIDSet:
		return r.statMode(ctx, x, os.ModeSetuid)
	case syntax.TsGIDSet:
		return r.statMode(ctx, x, os.ModeSetgid)
	case syntax.TsModif:
		info, err := r.stat(ctx, x)
		if err != nil {
			return false
		}
		return info.ModTime().After(getAtime(info))
	case syntax.TsRead:
		return r.access(ctx, x, AccessRead) == nil
	case syntax.TsWrite:
		return r.access(ctx, x, AccessWrite) == nil
	case syntax.TsExec:
		return r.access(ctx, x, AccessExec) == nil
	case syntax.TsNoEmpty:
		info, err := r.stat(ctx, x)
		return err == nil && info.Size() > 0
	case syntax.TsFdTerm:
		fd := atoi(x)
		f := r.file(int(fd))
		if f, ok := f.(interface{ Fd() uintptr }); ok {
			// Support [os.File.Fd] methods such as the one on [*os.File].
			return term.IsTerminal(int(f.Fd()))
		}
		// TODO: allow term.IsTerminal here too if running in the
		// "single process" mode.
		return false
	case syntax.TsEmpStr:
		return x == ""
	case syntax.TsNempStr:
		return x != ""
	case syntax.TsOptSet:
		if opt := r.posixOptByName(x); opt != nil {
			return *opt
		}
		return false
	case syntax.TsVarSet:
		if name, sub, ok := cutElemSubscript(x); ok {
			vr := r.lookupVar(name)
			if sub == "@" || sub == "*" {
				return len(vr.List)+len(vr.Map) > 0 || vr.Kind == expand.String
			}
			index, err := syntax.NewParser().Arithmetic(strings.NewReader(sub))
			if err != nil {
				return false
			}
			set, err := expand.IsElement(r.ecfg, vr, index)
			r.expandErr(err)
			return set
		}
		return syntax.ValidName(x) && r.lookupVar(x).IsSet()
	case syntax.TsRefVar:
		return r.lookupVar(x).Kind == expand.NameRef
	case syntax.TsNot:
		return x == ""
	case syntax.TsUsrOwn, syntax.TsGrpOwn:
		return r.unTestOwnOrGrp(ctx, op, x)
	default:
		// Should only happen if we forgot a case above.
		panic(fmt.Sprintf("unexpected unary test op: %v", op))
	}
}
