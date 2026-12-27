// Copyright (c) 2017, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package interp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"maps"
	"math"
	mathrand "math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/11ways/nib/internal/sh/expand"
	"github.com/11ways/nib/internal/sh/internal"
	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

const (
	// shellReplyPS3Var, or PS3, is a special variable in Bash used by the select command,
	// while the shell is awaiting for input. the default value is [shellDefaultPS3]
	shellReplyPS3Var = "PS3"
	// shellDefaultPS3, or #?, is PS3's default value
	shellDefaultPS3 = "#? "
	// shellReplyVar, or REPLY, is a special variable in Bash that is used to store the result of
	// the select command or of the read command, when no variable name is specified
	shellReplyVar = "REPLY"

	// FIFONamePrefix starts the name of each FIFO the interpreter makes in $TMPDIR for a process substitution.
	FIFONamePrefix = "sh-interp-"
)

func (r *Runner) fillExpandConfig(ctx context.Context) {
	r.ectx = ctx
	r.ecfg = &expand.Config{
		Env: expandEnv{r},
		CmdSubst: func(w io.Writer, cs *syntax.CmdSubst) error {
			ctx := r.ectx // the statement's, as a time command gives it one of its own
			switch len(cs.Stmts) {
			case 0: // nothing to do
				return nil
			case 1: // $(<file)
				word := catShortcutArg(cs.Stmts[0])
				if word == nil {
					break
				}
				path := r.literal(word)
				f, err := r.open(ctx, path, os.O_RDONLY, 0, true)
				if err != nil {
					return err
				}
				_, err = io.Copy(w, f)
				f.Close()
				return err
			}
			r2 := r.subshell(false)
			r2.stdout = w
			if !r.opts[optInheritErrExit] {
				r2.opts[optErrExit] = false
			}
			r2.stmts(ctx, cs.Stmts)
			r2.leave(ctx)
			r2.closeKept()
			r2.waitProcs(ctx)
			r2.exit.exiting = false // subshells don't exit the parent shell
			r.lastExpandExit = r2.exit
			if r2.exit.fatalExit {
				return fatalExpansion{r2.exit.err} // surface fatal errors immediately
			}
			return nil
		},
		ProcSubst: func(ps *syntax.ProcSubst) (string, error) {
			ctx := r.ectx
			if ps.Op == syntax.CmdInTemp { // zsh's =(...)
				return "", fmt.Errorf("unsupported")
			}
			if runtime.GOOS == "windows" {
				return "", fmt.Errorf("TODO: support process substitution on Windows")
			}
			if len(ps.Stmts) == 0 { // nothing to do
				return os.DevNull, nil
			}

			// We can't atomically create a random unused temporary FIFO.
			// Similar to [os.CreateTemp],
			// keep trying new random paths until one does not exist.
			// We use a uint64 because a uint32 easily runs into retries.
			var path string
			try := 0
			for {
				path = filepath.Join(r.tempDir, FIFONamePrefix+strconv.FormatUint(mathrand.Uint64(), 16))
				err := mkfifo(path, 0o666)
				if err == nil {
					break
				}
				if !os.IsExist(err) {
					return "", fmt.Errorf("cannot create fifo: %v", err)
				}
				if try++; try > 100 {
					return "", fmt.Errorf("giving up at creating fifo: %v", err)
				}
			}

			r2 := r.subshell(true)
			// Bash expands a command's words before it redirects, so what is printed here goes where the command line's output goes.
			if r.outerStdout != nil {
				r2.stdout, r2.stderr = r.outerStdout, r.outerStderr
			}
			p := &procSubst{path: path, reads: ps.Op == syntax.CmdOut, opened: make(chan struct{}), done: make(chan struct{})}
			r.procs = append(r.procs, p)
			go func() {
				defer close(p.done)
				flag := os.O_WRONLY
				if p.reads {
					flag = os.O_RDONLY
				}
				f, err := os.OpenFile(path, flag, 0)
				close(p.opened)
				if err != nil {
					r2.errf("cannot open fifo: %v\n", err)
					return
				}
				defer p.closeFIFO(f)
				if p.reads {
					r2.stdin = f
				} else {
					r2.stdout = f
				}
				r2.stmts(ctx, ps.Stmts)
				r2.leave(ctx)
				r2.closeKept()
				r2.waitProcs(ctx)
			}()
			return path, nil
		},
	}
	r.updateExpandOpts()
}

// catShortcutArg checks if a statement is of the form "$(<file)". The redirect
// word is returned if there's a match, and nil otherwise.
func catShortcutArg(stmt *syntax.Stmt) *syntax.Word {
	if stmt.Cmd != nil || stmt.Negated || stmt.Background || stmt.Coprocess || stmt.Disown {
		return nil
	}
	if len(stmt.Redirs) != 1 {
		return nil
	}
	redir := stmt.Redirs[0]
	if redir.Op != syntax.RdrIn {
		return nil
	}
	return redir.Word
}

func (r *Runner) updateExpandOpts() {
	if r.opts[optNoGlob] {
		r.ecfg.ReadDir2 = nil
	} else {
		r.ecfg.ReadDir2 = func(s string) ([]fs.DirEntry, error) {
			return r.readDirHandler(r.handlerCtx(r.ectx, handlerKindReadDir, todoPos), s)
		}
	}
	r.ecfg.GlobStar = r.opts[optGlobStar]
	r.ecfg.DotGlob = r.opts[optDotGlob]
	r.ecfg.NoCaseGlob = r.opts[optNoCaseGlob]
	r.ecfg.NullGlob = r.opts[optNullGlob]
	r.ecfg.FailGlob = r.opts[optFailGlob]
	r.ecfg.NoUnset = r.opts[optNoUnset]
	r.ecfg.ExtGlob = r.opts[optExtGlob]
}

// fatalExpansion is a fatal error a command substitution met, which ends the shell around it too.
type fatalExpansion struct{ error }

func (r *Runner) expandErr(err error) {
	if err == nil {
		return
	}
	errMsg := err.Error()
	fmt.Fprintln(r.stderr, errMsg)
	_, unsetParam := errors.AsType[expand.UnsetParameterError](err)
	_, arithmetic := errors.AsType[expand.ArithmError](err)
	_, noMatch := errors.AsType[expand.NoMatchError](err)
	if fatal, ok := errors.AsType[fatalExpansion](err); ok {
		r.exit.fatal(fatal.error)
		return
	}
	r.exit.code = 1
	switch {
	case unsetParam, errMsg == "invalid indirect expansion":
		// Bash's own status for it, where it reads no terminal.
		r.exit.code = 127
		r.exit.exiting = true
	case arithmetic && !r.inArithmetic, noMatch:
		// Bash abandons the command line, which for a -c string is all of it.
		r.exit.exiting = true
	case errors.Is(err, errReadOnly):
		// Assigning to a read-only variable in an expansion fails the command at hand.
	}
}

// evaluate is an expression of (( )), let, a for (( )) or [[ ]], where an error is a failure of the command alone; ok is false for one.
func (r *Runner) evaluate(expr syntax.ArithmExpr) (n int, ok bool) {
	old := r.inArithmetic
	r.inArithmetic = true
	defer func() { r.inArithmetic = old }()
	n, err := expand.Arithm(r.ecfg, expr)
	r.expandErr(err)
	return n, err == nil
}

func (r *Runner) arithm(expr syntax.ArithmExpr) int {
	n, err := expand.Arithm(r.ecfg, expr)
	r.expandErr(err)
	return n
}

func (r *Runner) fields(words ...*syntax.Word) []string {
	strs, err := expand.Fields(r.ecfg, words...)
	r.expandErr(err)
	return strs
}

func (r *Runner) literal(word *syntax.Word) string {
	str, err := expand.Literal(r.ecfg, word)
	r.expandErr(err)
	return str
}

// assigned is the value of an assignment.
func (r *Runner) assigned(word *syntax.Word) string {
	str, err := expand.Assigned(r.ecfg, word)
	r.expandErr(err)
	return str
}

func (r *Runner) document(word *syntax.Word) string {
	str, err := expand.Document(r.ecfg, word)
	r.expandErr(err)
	return str
}

func (r *Runner) pattern(word *syntax.Word) string {
	str, err := expand.Pattern(r.ecfg, word)
	r.expandErr(err)
	return str
}

// expandEnviron exposes [Runner]'s variables to the expand package.
type expandEnv struct {
	r *Runner
}

var _ expand.WriteEnviron = expandEnv{}

func (e expandEnv) Get(name string) expand.Variable {
	return e.r.lookupVar(name)
}

func (e expandEnv) Set(name string, vr expand.Variable) error {
	return e.r.setVarErr(name, vr)
}

func (e expandEnv) Each(fn func(name string, vr expand.Variable) bool) {
	e.r.writeEnv.Each(fn)
}

var todoPos syntax.Pos // for handlerCtx callers where we don't yet have a position

func (r *Runner) handlerCtx(ctx context.Context, kind handlerKind, pos syntax.Pos) context.Context {
	hc := HandlerContext{
		runner:         r,
		kind:           kind,
		Env:            &overlayEnviron{parent: r.writeEnv},
		Dir:            r.Dir,
		Pos:            pos,
		Stdout:         r.stdout,
		Stderr:         r.stderr,
		LastExitStatus: int(r.lastExit.code),
		Files:          r.files,
		Umask:          r.umask,
	}
	if kind == handlerKindExec && len(r.exported) > 0 {
		hc.Functions = map[string]string{}
		for name := range r.exported {
			if body := r.Funcs[name]; body != nil {
				hc.Functions[name] = r.functionText(body)
			}
		}
	}
	if r.stdin != nil { // do not leave hc.Stdin as a typed nil
		hc.Stdin = r.stdin
	}
	return context.WithValue(ctx, handlerCtxKey{}, hc)
}

func (r *Runner) out(s string) {
	io.WriteString(r.stdout, s)
}

func (r *Runner) outf(format string, a ...any) {
	fmt.Fprintf(r.stdout, format, a...)
}

func (r *Runner) errf(format string, a ...any) {
	fmt.Fprintf(r.stderr, format, a...)
}

func (r *Runner) stop(ctx context.Context) bool {
	// Some traps trigger on exit, so we do want those to run.
	if !r.handlingTrap && (r.exit.returning || r.exit.exiting) {
		return true
	}
	if err := ctx.Err(); err != nil {
		r.exit.fatal(err)
		return true
	}
	if r.opts[optNoExec] {
		return true
	}
	return false
}

func (r *Runner) stmt(ctx context.Context, st *syntax.Stmt) {
	if r.stop(ctx) {
		return
	}
	r.exit = exitStatus{}
	if st.Background || st.Disown {
		r2 := r.subshell(true)
		st2 := *st
		st2.Background = false
		st2.Disown = false
		bg := bgProc{
			done: make(chan struct{}),
			exit: new(exitStatus),
		}
		r.bgProcs = append(r.bgProcs, bg)
		go func() {
			r2.Run(ctx, &st2)
			r2.exit.exiting = false // subshells don't exit the parent shell
			*bg.exit = r2.exit
			close(bg.done)
		}()
	} else {
		r.stmtSync(ctx, st)
	}
	r.lastExit = r.exit
}

func (r *Runner) stmtSync(ctx context.Context, st *syntax.Stmt) {
	oldIn, oldOut, oldErr, oldFiles := r.stdin, r.stdout, r.stderr, r.files
	procs, pipeStatus := len(r.procs), r.pipeStatus
	statementOut, statementErr := r.outerStdout, r.outerStderr
	r.outerStdout, r.outerStderr = nil, nil // a redirect's own words see the ones before it
	kept := false
	var closers []io.Closer
	for _, rd := range st.Redirs {
		cls, err := r.redir(ctx, rd)
		if err != nil {
			if !r.exit.fatalExit {
				// A fatal error from a handler is reported by [Runner.Run].
				r.errf("%v\n", err)
			}
			r.exit.code = 1
			break
		}
		if rd.N != nil && strings.HasPrefix(rd.N.Value, "{") {
			// {name}>file stays open for the rest of the shell.
			kept = true
			if cls != nil {
				r.kept = append(r.kept, cls)
			}
			continue
		}
		if cls != nil {
			closers = append(closers, cls)
		}
	}
	r.outerStdout, r.outerStderr = oldOut, oldErr
	if r.exit.ok() && st.Cmd != nil {
		r.cmd(ctx, st.Cmd)
	}
	r.outerStdout, r.outerStderr = statementOut, statementErr
	switch {
	case r.unseen(st.Cmd):
		r.pipeStatus = pipeStatus
	case setsPipeStatus(st.Cmd):
		r.pipeStatus = []int{int(r.exit.code)}
	}
	if st.Negated {
		if r.exit.ok() {
			r.exit.code = 1
		} else {
			r.exit.clear()
		}
	} else if b, ok := st.Cmd.(*syntax.BinaryCmd); ok && (b.Op == syntax.AndStmt || b.Op == syntax.OrStmt) {
	} else if !r.exit.ok() && !r.noErrExit {
		r.trapCallback(ctx, r.callbackErr, "error")
		// If the "errexit" option is set and a command failed, exit the shell. Exceptions:
		//
		//   conditions (if <cond>, while <cond>, etc)
		//   part of && or || lists; excluded via "else" above
		//   preceded by !; excluded via "else" above
		if r.opts[optErrExit] {
			r.exit.exiting = true
		}
	}
	for _, p := range r.procs[min(procs, len(r.procs)):] {
		p.release()
	}
	if r.keepRedirs {
		// The exec builtin made this statement's redirections apply to the
		// shell itself, so don't undo them and keep their files open.
		r.keepRedirs = false
		r.kept = append(r.kept, closers...)
	} else if len(st.Redirs) > 0 {
		r.stdin, r.stdout, r.stderr = oldIn, oldOut, oldErr
		if !kept {
			r.files = oldFiles
		}
		for _, cls := range closers {
			cls.Close()
		}
	}
}

// setsPipeStatus says whether Bash sets PIPESTATUS to the one status of cm: after a simple command, (...), [[ ]], (( )) or a declaration, and
// not after a loop, an if, a case or a function's declaration. A pipeline sets its own.
func setsPipeStatus(cm syntax.Command) bool {
	switch cm.(type) {
	case nil, *syntax.CallExpr, *syntax.Subshell, *syntax.TestClause, *syntax.ArithmCmd, *syntax.LetClause, *syntax.DeclClause:
		return true
	}
	return false
}

// unseen says whether cm is a command that is none of the command line's own, as [TraceName] tells.
func (r *Runner) unseen(cm syntax.Command) bool {
	call, ok := cm.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 || r.traceName == nil {
		return false
	}
	name := call.Args[0].Lit()
	return name != "" && r.traceName(name) == ""
}

// leave runs the command each subshell runs as its statements end, with $? theirs; one that exited ran it before.
func (r *Runner) leave(ctx context.Context) {
	if len(r.subshellEnd) == 0 || r.exit.exiting || r.exit.returning {
		return
	}
	r.lastExit = r.exit
	r.call(ctx, todoPos, r.subshellEnd)
}

// closeKept closes the files exec and {name}> opened for the rest of a shell, as its exit does.
func (r *Runner) closeKept() {
	for _, file := range r.kept {
		file.Close()
	}
	r.kept = nil
}

// functionText is a function's body as it is written.
func (r *Runner) functionText(body *syntax.Stmt) string {
	if r.funcSource != nil {
		if written := r.funcSource(body); written != nil {
			body = written
		}
	}
	printer := syntax.NewPrinter(syntax.Indent(4))
	var text strings.Builder
	block, ok := body.Cmd.(*syntax.Block)
	if !ok || len(body.Redirs) > 0 {
		printer.Print(&text, body)
		return text.String()
	}
	// Laid out like Bash's: each statement on lines of its own.
	text.WriteString("{ \n")
	for i, st := range block.Stmts {
		var one strings.Builder
		printer.Print(&one, st)
		for j, line := range strings.Split(strings.TrimSuffix(one.String(), "\n"), "\n") {
			if j == 0 || !strings.Contains(one.String(), "<<") {
				line = "    " + line
			}
			text.WriteString(line)
			if j == strings.Count(strings.TrimSuffix(one.String(), "\n"), "\n") && i < len(block.Stmts)-1 && !strings.HasSuffix(line, "&") && !strings.Contains(one.String(), "<<") {
				text.WriteByte(';')
			}
			text.WriteByte('\n')
		}
	}
	text.WriteByte('}')
	return text.String()
}

func (r *Runner) cmd(ctx context.Context, cm syntax.Command) {
	if r.stop(ctx) {
		return
	}

	tracingEnabled := r.opts[optXTrace]
	trace := r.tracer()

	switch cm := cm.(type) {
	case *syntax.Block:
		r.stmts(ctx, cm.Stmts)
	case *syntax.Subshell:
		r2 := r.subshell(false)
		r2.inLoop = false
		r2.stmts(ctx, cm.Stmts)
		r2.leave(ctx)
		r2.closeKept()
		r.procs = append(r.procs, r2.procs...)
		r2.exit.exiting = false // subshells don't exit the parent shell
		r.exit = r2.exit
	case *syntax.CallExpr:
		// Build new slices, to not modify the caller's AST
		// nor the slices in the alias map.
		args := cm.Args
		for i := 0; i < len(args); {
			if !r.opts[optExpandAliases] {
				break
			}
			als, ok := r.alias[args[i].Lit()]
			if !ok {
				break
			}
			args = slices.Concat(args[:i], als.args, args[i+1:])
			if !als.blank {
				break
			}
			i += len(als.args)
		}
		r.lastExpandExit = exitStatus{}
		fields := r.fields(args...)
		if r.exit.exiting || !r.exit.ok() {
			return // a failed expansion runs no command, and may have ended the shell
		}
		if len(fields) == 0 {
			r.readOnlyExit = false
			for _, as := range cm.Assigns {
				name := as.Name.Value

				prev := r.lookupVar(name)
				// Here we have a naked "foo=bar", so if we inherited a local var from a parent
				// function we want to signal that we are modifying the parent var rather than
				// creating a new local var via "local foo=bar".
				// TODO: there is likely a better way to do this.
				prev.Local = false

				name, vr := r.assignVal(name, prev, as, "")
				r.setVarWithIndex(prev, name, as.Index, vr)

				if !tracingEnabled {
					continue
				}

				// Strangely enough, it seems like Bash prints original
				// source for arrays, but the expanded value otherwise.
				// Note that, unlike bash, we print neither the subscript
				// in `x[i]=y` nor just the appended value in `x+=y`.
				if as.Array != nil {
					trace.expr(as)
				} else if as.Value != nil {
					trace.stringf("%s=%s", name, quoteBash(vr.String()))
				}
				trace.newLineFlush()
			}
			// If interpreting the last expansion like $(foo) failed,
			// and the expansion and assignments otherwise succeeded,
			// we need to surface that last exit code.
			if r.exit.ok() {
				r.exit = r.lastExpandExit
			}
			// Assigning to a read-only variable ends the shell, as in Bash.
			if r.readOnlyExit {
				r.exit.exiting = true
			}
			break
		}

		type restoreVar struct {
			name string
			vr   expand.Variable
		}
		var restores []restoreVar

		for _, as := range cm.Assigns {
			name := as.Name.Value
			prev := r.lookupVar(name)
			// Resolve any nameref so we can restore the original final value later on.
			if n, v := prev.Resolve(r.writeEnv); n != "" {
				name, prev = n, v
			}

			name, vr := r.assignVal(name, prev, as, "")
			// Inline command vars are always exported.
			vr.Exported = true

			restores = append(restores, restoreVar{name, prev})

			r.setVar(name, vr)
		}

		trace.call(fields[0], fields[1:]...)
		trace.newLineFlush()

		r.call(ctx, cm.Args[0].Pos(), fields)
		for _, restore := range restores {
			r.setVar(restore.name, restore.vr)
		}
	case *syntax.BinaryCmd:
		switch cm.Op {
		case syntax.AndStmt, syntax.OrStmt:
			oldNoErrExit := r.noErrExit
			r.noErrExit = true
			r.stmt(ctx, cm.X)
			r.noErrExit = oldNoErrExit
			if r.exit.ok() == (cm.Op == syntax.AndStmt) {
				r.stmt(ctx, cm.Y)
			}
		case syntax.Pipe, syntax.PipeAll:
			pr, pw, err := newPipe()
			if err != nil {
				r.exit.fatal(err) // not being able to create a pipe is rare but critical
				return
			}
			if r.pipeStart != nil {
				r.pipeStart(ctx, pr, pw)
			}
			r2 := r.subshell(true)
			r2.inLoop = false
			r2.stdout = pw
			if cm.Op == syntax.PipeAll {
				r2.stderr = pw
			} else {
				r2.stderr = r.stderr
			}
			oldIn := r.stdin
			r.stdin = pr
			var wg sync.WaitGroup
			wg.Go(func() {
				r2.stmt(ctx, cm.X)
				r2.leave(ctx)
				r2.closeKept()
				r2.exit.exiting = false // subshells don't exit the parent shell
				if r.pipeEnd != nil {
					r.pipeEnd(ctx, pw, true)
				}
				pw.Close()
			})
			r.stmt(ctx, cm.Y)
			if r.pipeEnd != nil {
				r.pipeEnd(ctx, pr, false)
			}
			pr.Close()
			wg.Wait()
			r.stdin = oldIn
			r.procs = append(r.procs, r2.procs...)
			statuses := []int{int(r2.exit.code)}
			if inner, ok := cm.X.Cmd.(*syntax.BinaryCmd); ok && (inner.Op == syntax.Pipe || inner.Op == syntax.PipeAll) && len(cm.X.Redirs) == 0 && !cm.X.Negated {
				statuses = r2.pipeStatus
			}
			r.pipeStatus = append(slices.Clone(statuses), int(r.exit.code))
			if r.opts[optPipeFail] && !r2.exit.ok() && r.exit.ok() {
				r.exit = r2.exit
			}
			if r2.exit.fatalExit {
				r.exit.fatal(r2.exit.err) // surface fatal errors immediately
			}
		}
	case *syntax.IfClause:
		oldNoErrExit := r.noErrExit
		r.noErrExit = true
		r.stmts(ctx, cm.Cond)
		r.noErrExit = oldNoErrExit

		if r.exit.ok() {
			r.stmts(ctx, cm.Then)
			break
		}
		r.exit.clear()
		if cm.Else != nil {
			r.cmd(ctx, cm.Else)
		}
	case *syntax.WhileClause:
		var last exitStatus // the loop's is its last body's
		for !r.stop(ctx) {
			oldNoErrExit := r.noErrExit
			r.noErrExit = true
			r.stmts(ctx, cm.Cond)
			r.noErrExit = oldNoErrExit

			stop := r.exit.ok() == cm.Until
			r.exit.clear()
			if stop {
				r.keepStatus(last)
				break
			}
			broken := r.loopStmtsBroken(ctx, cm.Do)
			last = r.exit
			if broken {
				break
			}
		}
	case *syntax.ForClause:
		switch y := cm.Loop.(type) {
		case *syntax.WordIter:
			name := y.Name.Value
			items := r.Params // for i; do ...

			inToken := y.InPos.IsValid()
			if inToken {
				items = r.fields(y.Items...) // for i in ...; do ...
			}

			if cm.Select {
				ps3 := cmp.Or(r.envGet(shellReplyPS3Var), shellDefaultPS3)

				for menu := true; ; {
					if menu {
						// display menu
						for i, word := range items {
							r.errf("%d) %v\n", i+1, word)
						}
						menu = false
					}
					r.errf("%s", ps3)

					line, err := r.readLine(ctx, true)
					if err != nil {
						r.errf("\n")
						r.exit.code = 1
						break
					}
					if len(line) == 0 {
						menu = true // no reply; show the menu again
						continue
					}

					reply := string(line)
					r.setVarString(shellReplyVar, reply)

					if c, _ := strconv.Atoi(reply); c > 0 && c <= len(items) {
						r.setVarString(name, items[c-1])
					} else {
						r.setVarString(name, "")
					}

					// execute commands until break or return is encountered
					if r.loopStmtsBroken(ctx, cm.Do) {
						break
					}
				}
				break
			}

			for _, field := range items {
				r.setVarString(name, field)
				trace.stringf("for %s in", y.Name.Value)
				if inToken {
					for _, item := range y.Items {
						trace.string(" ")
						trace.expr(item)
					}
				} else {
					trace.string(` "$@"`)
				}
				trace.newLineFlush()
				if r.loopStmtsBroken(ctx, cm.Do) {
					break
				}
			}
		case *syntax.CStyleLoop:
			ok, broken := true, false
			if y.Init != nil {
				_, ok = r.evaluate(y.Init)
			}
			var last exitStatus // the loop's is its last body's
			for ok && !broken && !r.stop(ctx) {
				if y.Cond != nil {
					n := 0
					r.exit.clear()
					if n, ok = r.evaluate(y.Cond); !ok || n == 0 {
						break
					}
				}
				broken = r.loopStmtsBroken(ctx, cm.Do)
				last = r.exit
				if y.Post != nil && !broken && !r.exit.exiting && !r.exit.returning {
					_, ok = r.evaluate(y.Post)
				}
			}
			if ok {
				r.keepStatus(last)
			}
		}
	case *syntax.FuncDecl:
		if cm.Name == nil { // e.g. zsh's anonymous or multi-name functions
			r.errf("unsupported\n")
			r.exit.code = 1
			break
		}
		r.setFunc(cm.Name.Value, cm.Body)
	case *syntax.ArithmCmd:
		n, ok := r.evaluate(cm.X)
		r.exit.oneIf(!ok || n == 0)
	case *syntax.LetClause:
		if tracingEnabled {
			trace.string("let")
			for _, expr := range cm.Exprs {
				trace.stringf(" %s", r.letArgString(trace.printer, expr))
			}
			trace.newLineFlush()
		}
		val, ok := 0, true
		for _, expr := range cm.Exprs {
			if val, ok = r.evaluate(expr); !ok {
				break
			}
		}
		r.exit.oneIf(!ok || val == 0)
	case *syntax.CaseClause:
		trace.string("case ")
		trace.expr(cm.Word)
		trace.string(" in")
		trace.newLineFlush()
		str := r.literal(cm.Word)
		runNext := false // whether the previous item ended with ";&"
		for _, ci := range cm.Items {
			if !runNext && !slices.ContainsFunc(ci.Patterns, func(word *syntax.Word) bool {
				return r.match(r.pattern(word), str)
			}) {
				continue
			}
			r.stmts(ctx, ci.Stmts)
			switch ci.Op {
			case syntax.Fallthrough: // ";&" runs the next item unconditionally
				runNext = true
			case syntax.Resume, syntax.ResumeKorn: // ";;&" and ";|" resume matching
				runNext = false
			default: // ";;" or the last item stop
				return
			}
		}
	case *syntax.TestClause:
		if r.bashTest(ctx, cm.X, false) == "" && r.exit.ok() {
			// to preserve exit status code 2 for regex errors, etc
			r.exit.code = 1
		}
	case *syntax.DeclClause:
		r.declare(cm)
	case *syntax.TimeClause:
		if r.timeHandler != nil {
			timed, stop := r.timeHandler(r.handlerCtx(ctx, handlerKindCall, cm.Pos()), cm.PosixFormat)
			old := r.ectx
			r.ectx = timed
			if cm.Stmt != nil {
				r.stmt(timed, cm.Stmt)
			}
			r.ectx = old
			stop(r.handlerCtx(ctx, handlerKindCall, cm.Pos()))
			break
		}
		start := time.Now()
		if cm.Stmt != nil {
			r.stmt(ctx, cm.Stmt)
		}
		format := "%s\t%s\n"
		if cm.PosixFormat {
			format = "%s %s\n"
		} else {
			r.outf("\n")
		}
		real := time.Since(start)
		r.outf(format, "real", elapsedString(real, cm.PosixFormat))
		// TODO: can we do these?
		r.outf(format, "user", elapsedString(0, cm.PosixFormat))
		r.outf(format, "sys", elapsedString(0, cm.PosixFormat))
	default:
		// Should only happen if we forgot a case above.
		r.errf("unhandled command node: %T\n", cm)
		r.exit.code = 1
	}
}

func (r *Runner) trapCallback(ctx context.Context, callback, name string) {
	if callback == "" {
		return // nothing to do
	}
	if r.handlingTrap {
		return // don't recurse, as that could lead to cycles
	}
	r.handlingTrap = true
	defer func() { r.handlingTrap = false }()

	p := syntax.NewParser()
	// TODO: do this parsing when "trap" is called?
	file, err := p.Parse(strings.NewReader(callback), name+" trap")
	if err != nil {
		r.errf(name+"trap: %v\n", err)
		// ignore errors in the callback
		return
	}
	oldExit, oldLastExit := r.exit, r.lastExit
	r.lastExit = r.exit
	r.stmts(ctx, file.Stmts)
	r.exit, r.lastExit = oldExit, oldLastExit // traps on EXIT or ERR should not modify the result
}

func (r *Runner) flattenAssigns(args []*syntax.Assign) iter.Seq[*syntax.Assign] {
	return func(yield func(*syntax.Assign) bool) {
		for _, as := range args {
			// Convert "declare $x" into "declare value".
			// Don't use syntax.Parser here, as we only want the basic
			// splitting by '='.
			if as.Name != nil {
				if !yield(as) {
					return
				}
				continue
			}
			for _, field := range r.fields(as.Value) {
				as := &syntax.Assign{}
				name, val, ok := strings.Cut(field, "=")
				as.Name = &syntax.Lit{Value: name}
				if !ok {
					as.Naked = true
				} else {
					as.Value = &syntax.Word{Parts: []syntax.WordPart{
						&syntax.Lit{Value: val},
					}}
				}
				if !yield(as) {
					return
				}
			}
		}
	}
}

// letArgString reproduces one expression of a let clause as bash would print it
// when tracing, that is, as the single quoted word that bash's let receives.
func (r *Runner) letArgString(printer *syntax.Printer, expr syntax.ArithmExpr) string {
	if word, ok := expr.(*syntax.Word); ok {
		return quoteBash(r.literal(word))
	}
	// The printer only prints an arithmetic expression as part of a parent node,
	// so print a let clause holding just this expression and drop the keyword.
	// The keyword borrows the expression's position to stay on the same line.
	// TODO: drop this workaround if [syntax.Printer.Print] learns to print
	// an arithmetic expression on its own.
	var sb strings.Builder
	if err := printer.Print(&sb, &syntax.LetClause{
		Let:   expr.Pos(),
		Exprs: []syntax.ArithmExpr{expr},
	}); err != nil { // should never happen
		panic(err)
	}
	return strings.TrimPrefix(sb.String(), "let ")
}

func (r *Runner) match(pat, name string) bool {
	mode := pattern.EntireString | pattern.ExtendedOperators
	if r.opts[optNoCaseMatch] {
		mode |= pattern.NoGlobCase
	}
	matcher, err := internal.ExtendedPatternMatcher(pat, mode)
	if err != nil {
		// A malformed pattern simply does not match, like in bash.
		// Any other error, such as an unsupported extended pattern, is reported.
		if _, ok := errors.AsType[*pattern.SyntaxError](err); !ok {
			r.expandErr(err)
		}
		return false
	}
	return matcher(name)
}

func elapsedString(d time.Duration, posix bool) string {
	if posix {
		return fmt.Sprintf("%.2f", d.Seconds())
	}
	mins := int(d.Minutes())
	sec := math.Mod(d.Seconds(), 60.0)
	return fmt.Sprintf("%dm%.3fs", mins, sec)
}

func (r *Runner) stmts(ctx context.Context, stmts []*syntax.Stmt) {
	for _, stmt := range stmts {
		r.stmt(ctx, stmt)
	}
}

func (r *Runner) hdocReader(rd *syntax.Redirect) (stdinFile, error) {
	pr, pw, err := newPipe()
	if err != nil {
		return nil, err
	}
	hdoc := r.hdocString(rd)
	// We write to the pipe in a new goroutine,
	// as pipe writes may block once the buffer gets full.
	// We still construct and buffer the entire heredoc first,
	// as doing it concurrently would lead to different semantics and be racy.
	go func() {
		io.WriteString(pw, hdoc)
		pw.Close()
	}()
	return pr, nil
}

// hdocQuotedDelim reports whether a here-document delimiter word is quoted,
// as in "<<'EOF'" or "<<\EOF", which makes its body literal.
func hdocQuotedDelim(word *syntax.Word) bool {
	for _, wp := range word.Parts {
		switch wp := wp.(type) {
		case *syntax.Lit:
			if strings.Contains(wp.Value, "\\") {
				return true
			}
		case *syntax.SglQuoted, *syntax.DblQuoted:
			return true
		}
	}
	return false
}

// hdocWord returns a here-document body, or one of its lines, as a string.
// A quoted delimiter, as in "<<'EOF'", makes the body literal,
// in which case the parser only gives us literal parts.
// Note that a partly quoted delimiter, such as "<<'A'B",
// is not spotted by the parser either, so we still expand its body.
func (r *Runner) hdocWord(word *syntax.Word, quoted bool) string {
	if quoted {
		if lit := word.Lit(); lit != "" {
			return lit
		}
	}
	return r.document(word)
}

// hdocString returns the body of a here-document as a string.
func (r *Runner) hdocString(rd *syntax.Redirect) string {
	if rd.Hdoc == nil {
		return "" // an empty here-document
	}
	quoted := hdocQuotedDelim(rd.Word)
	if rd.Op != syntax.DashHdoc {
		return r.hdocWord(rd.Hdoc, quoted)
	}
	// Strip the leading tabs from each line.
	var buf strings.Builder
	var cur []syntax.WordPart
	flushLine := func() {
		if buf.Len() > 0 {
			buf.WriteByte('\n')
		}
		buf.WriteString(r.hdocWord(&syntax.Word{Parts: cur}, quoted))
		cur = cur[:0]
	}
	for _, wp := range rd.Hdoc.Parts {
		lit, ok := wp.(*syntax.Lit)
		if !ok {
			cur = append(cur, wp)
			continue
		}
		first := true
		for part := range strings.SplitSeq(lit.Value, "\n") {
			if !first {
				flushLine()
			}
			first = false
			part = strings.TrimLeft(part, "\t")
			cur = append(cur, &syntax.Lit{Value: part})
		}
	}
	flushLine()
	return buf.String()
}

func (r *Runner) redir(ctx context.Context, rd *syntax.Redirect) (io.Closer, error) {
	// Note that Hdoc is nil for an empty here-document.
	if rd.Op == syntax.Hdoc || rd.Op == syntax.DashHdoc {
		n := 0
		if rd.N != nil {
			var err error
			if n, err = r.redirected(rd); err != nil {
				return nil, err
			}
		}
		pr, err := r.hdocReader(rd)
		if err != nil {
			return nil, err
		}
		return pr, r.setFile(n, pr)
	}

	n, err := r.redirected(rd)
	if err != nil {
		return nil, err
	}
	arg := r.literal(rd.Word)
	op := rd.Op
	if op == syntax.DplOut && rd.N == nil && !isDescriptor(arg) {
		op = syntax.RdrAll // >&file is &>file
	}
	mode := 0
	switch op {
	case syntax.WordHdoc:
		pr, pw, err := newPipe()
		if err != nil {
			return nil, err
		}
		// We write to the pipe in a new goroutine,
		// as pipe writes may block once the buffer gets full.
		go func() {
			io.WriteString(pw, arg)
			io.WriteString(pw, "\n")
			pw.Close()
		}()
		return pr, r.setFile(n, pr)
	case syntax.DplOut, syntax.DplIn:
		if arg == "-" {
			return nil, r.setFile(n, nil)
		}
		from, move := strings.CutSuffix(arg, "-")
		at, err := strconv.Atoi(from)
		if err != nil {
			return nil, fmt.Errorf("%s: ambiguous redirect", arg)
		}
		file := r.file(at)
		if file == nil {
			return nil, fmt.Errorf("%s: Bad file descriptor", from)
		}
		if err := r.setFile(n, file); err != nil {
			return nil, err
		}
		if move && at != n {
			return nil, r.setFile(at, nil)
		}
		return nil, nil
	case syntax.RdrIn:
		mode = os.O_RDONLY
	case syntax.RdrInOut:
		mode = os.O_RDWR | os.O_CREATE
	case syntax.AppOut, syntax.AppAll, syntax.AppClob:
		mode = os.O_WRONLY | os.O_CREATE | os.O_APPEND
	case syntax.RdrOut, syntax.RdrAll, syntax.RdrClob:
		mode = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	default:
		return nil, fmt.Errorf("unhandled redirect op: %v", rd.Op)
	}
	var f any
	var closer io.Closer
	if at, ok := deviceDescriptor(arg); ok {
		if f = r.file(at); f == nil {
			return nil, fmt.Errorf("%s: No such device or address", arg)
		}
	} else {
		if r.opts[optNoClobber] && (op == syntax.RdrOut || op == syntax.RdrAll) {
			if info, err := r.stat(ctx, arg); err == nil && info.Mode().IsRegular() {
				return nil, fmt.Errorf("%s: cannot overwrite existing file", arg)
			}
		}
		opened, err := r.open(ctx, arg, mode, 0o666, false)
		if err != nil {
			return nil, err
		}
		f, closer = opened, opened
	}
	if op == syntax.RdrAll || op == syntax.AppAll {
		if err := r.setFile(1, f); err != nil {
			return closer, err
		}
		return closer, r.setFile(2, f)
	}
	return closer, r.setFile(n, f)
}

// redirected is the descriptor a redirect changes: the one it names, 0 for one that reads and 1 for one that writes; {name}> takes the first
// free one from 10 on and puts its number in the variable.
func (r *Runner) redirected(rd *syntax.Redirect) (int, error) {
	if rd.N == nil {
		switch rd.Op {
		case syntax.RdrIn, syntax.RdrInOut, syntax.DplIn, syntax.WordHdoc:
			return 0, nil
		}
		return 1, nil
	}
	if name, ok := strings.CutPrefix(rd.N.Value, "{"); ok {
		name = strings.TrimSuffix(name, "}")
		if rd.Word.Lit() == "-" {
			n, err := strconv.Atoi(r.envGet(name))
			if err != nil {
				return 0, fmt.Errorf("%s: ambiguous redirect", name)
			}
			return n, nil
		}
		n := 10
		for r.files[n] != nil {
			n++
		}
		r.setVarString(name, strconv.Itoa(n))
		return n, nil
	}
	n, err := strconv.Atoi(rd.N.Value)
	if err != nil {
		return 0, fmt.Errorf("%s: Bad file descriptor", rd.N.Value)
	}
	return n, nil
}

// isDescriptor says whether the word after >& names a descriptor, one to move, or - to close.
func isDescriptor(arg string) bool {
	_, err := strconv.Atoi(strings.TrimSuffix(arg, "-"))
	return arg == "-" || err == nil
}

// deviceDescriptor is the descriptor of the shell a path under /dev stands for, which another process could not open by it.
func deviceDescriptor(path string) (int, bool) {
	switch path {
	case "/dev/stdin":
		return 0, true
	case "/dev/stdout":
		return 1, true
	case "/dev/stderr":
		return 2, true
	}
	for _, prefix := range []string{"/dev/fd/", "/proc/self/fd/"} {
		if rest, ok := strings.CutPrefix(path, prefix); ok {
			n, err := strconv.Atoi(rest)
			return n, err == nil && n >= 0
		}
	}
	return 0, false
}

// file is what descriptor n of the shell is, nil when it is closed.
func (r *Runner) file(n int) any {
	switch n {
	case 0:
		if r.stdin == nil {
			return nil
		}
		return r.stdin
	case 1:
		return r.stdout
	case 2:
		return r.stderr
	}
	return r.files[n]
}

// setFile makes descriptor n of the shell f, a file or a writer, or closes it for nil.
func (r *Runner) setFile(n int, f any) error {
	switch n {
	case 0:
		if f == nil {
			r.stdin = nil
			return nil
		}
		reader, ok := f.(io.Reader)
		if !ok {
			return fmt.Errorf("%d: Bad file descriptor", n)
		}
		stdin, err := newStdinFile(reader)
		if err != nil {
			return err
		}
		r.stdin = stdin
		return nil
	case 1, 2:
		w, ok := f.(io.Writer)
		if f == nil {
			w, ok = io.Discard, true
		}
		if !ok {
			return fmt.Errorf("%d: Bad file descriptor", n)
		}
		if n == 1 {
			r.stdout = w
		} else {
			r.stderr = w
		}
		return nil
	}
	files := maps.Clone(r.files)
	if files == nil {
		files = map[int]any{}
	}
	if f == nil {
		delete(files, n)
	} else {
		files[n] = f
	}
	r.files = files
	return nil
}

// keepStatus makes a loop's exit status its last body's, unless the shell is on its way out.
func (r *Runner) keepStatus(last exitStatus) {
	if !r.exit.exiting && !r.exit.returning && !r.exit.fatalExit {
		r.exit.code, r.exit.err = last.code, last.err
	}
}

func (r *Runner) loopStmtsBroken(ctx context.Context, stmts []*syntax.Stmt) bool {
	oldInLoop := r.inLoop
	r.inLoop = true
	defer func() { r.inLoop = oldInLoop }()
	for _, stmt := range stmts {
		r.stmt(ctx, stmt)
		if r.contnEnclosing > 0 {
			r.contnEnclosing--
			return r.contnEnclosing > 0
		}
		if r.breakEnclosing > 0 {
			r.breakEnclosing--
			return true
		}
	}
	return false
}

func (r *Runner) call(ctx context.Context, pos syntax.Pos, args []string) {
	if r.stop(ctx) {
		return
	}
	if r.callHandler != nil {
		var err error
		args, err = r.callHandler(r.handlerCtx(ctx, handlerKindCall, pos), args)
		if err != nil {
			// handler's custom fatal error
			r.exit.fatal(err)
			return
		}
	}
	name := args[0]
	if body := r.Funcs[name]; body != nil {
		// stack them to support nested func calls
		oldParams := r.Params
		r.Params = args[1:]
		oldInFunc := r.inFunc
		r.inFunc = true
		source := "environment"
		if len(r.frames) > 0 {
			source = r.frames[len(r.frames)-1].source
		}
		r.frames = append(r.frames, frame{name, source, pos.Line()})
		// A function does not inherit the ERR trap, unless set -E.
		oldErr := r.callbackErr
		if !r.opts[optErrTrace] {
			r.callbackErr = ""
		}

		// Functions run in a nested scope.
		// Note that [Runner.exec] below does something similar.
		origEnv := r.writeEnv
		r.writeEnv = &overlayEnviron{parent: r.writeEnv, funcScope: true}

		r.stmt(ctx, body)

		r.writeEnv = origEnv

		r.Params = oldParams
		r.inFunc = oldInFunc
		r.frames = r.frames[:len(r.frames)-1]
		if r.callbackErr == "" {
			r.callbackErr = oldErr
		}
		r.exit.returning = false
		return
	}
	if IsBuiltin(name) {
		r.exit = r.builtin(ctx, pos, name, args[1:])
		return
	}
	r.exec(ctx, pos, args)
}

func (r *Runner) exec(ctx context.Context, pos syntax.Pos, args []string) {
	r.exit.fromHandlerError(r.execHandler(r.handlerCtx(ctx, handlerKindExec, pos), args))
}

func (r *Runner) open(ctx context.Context, path string, flags int, mode os.FileMode, print bool) (io.ReadWriteCloser, error) {
	// If we are opening a FIFO temporary file created by the interpreter itself,
	// don't pass this along to the open handler as it will not work at all
	// unless [os.OpenFile] is used directly with it.
	// Matching by directory and basename prefix isn't perfect, but works.
	//
	// If we want FIFOs to use a handler in the future, they probably
	// need their own separate handler API matching Unix-like semantics.
	dir, name := filepath.Split(path)
	dir = strings.TrimSuffix(dir, "/")
	if dir == r.tempDir && strings.HasPrefix(name, FIFONamePrefix) {
		return os.OpenFile(path, flags, mode)
	}

	if at, ok := deviceDescriptor(path); ok {
		if file := r.file(at); file != nil {
			return shared{file}, nil
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
	}
	// The process's own mask applies to every file it creates, so one the shell made wider is given back after.
	created := false
	if r.umask >= 0 && flags&os.O_CREATE != 0 {
		_, err := r.lstat(ctx, path)
		created = err != nil
	}
	f, err := r.openHandler(r.handlerCtx(ctx, handlerKindOpen, todoPos), path, flags, mode)
	if file, ok := f.(*os.File); ok && err == nil && created {
		file.Chmod(mode &^ os.FileMode(r.umask))
	}
	// TODO: support wrapped PathError returned from openHandler.
	switch err.(type) {
	case nil:
		return f, nil
	case *os.PathError:
		if print {
			r.errf("%v\n", err)
		}
	default: // handler's custom fatal error
		r.exit.fatal(err)
	}
	return nil, err
}

// shared is a descriptor of the shell opened by its path under /dev, which closing leaves open.
type shared struct{ file any }

func (s shared) Read(p []byte) (int, error) {
	if reader, ok := s.file.(io.Reader); ok {
		return reader.Read(p)
	}
	return 0, os.ErrInvalid
}

func (s shared) Write(p []byte) (int, error) {
	if writer, ok := s.file.(io.Writer); ok {
		return writer.Write(p)
	}
	return 0, os.ErrInvalid
}

func (s shared) Close() error { return nil }

func (r *Runner) stat(ctx context.Context, name string) (fs.FileInfo, error) {
	path := absPath(r.Dir, name)
	return r.statHandler(r.handlerCtx(ctx, handlerKindStat, todoPos), path, true)
}

func (r *Runner) lstat(ctx context.Context, name string) (fs.FileInfo, error) {
	path := absPath(r.Dir, name)
	return r.statHandler(r.handlerCtx(ctx, handlerKindStat, todoPos), path, false)
}

func (r *Runner) access(ctx context.Context, name string, mode AccessMode) error {
	path := absPath(r.Dir, name)
	return r.accessHandler(r.handlerCtx(ctx, handlerKindAccess, todoPos), path, mode)
}
