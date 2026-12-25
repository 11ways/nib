package nibash

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/11ways/nib/internal/sh/expand"
	"github.com/11ways/nib/internal/sh/interp"
	"mvdan.cc/sh/v3/syntax"

	"github.com/11ways/nib/internal/fallback"
	"github.com/11ways/nib/internal/platform"
)

const (
	// killDelay is how long a process group gets between SIGTERM and SIGKILL.
	killDelay = 3 * time.Second
	// drainDelay bounds the wait for output a daemonised child keeps open after the program itself exited.
	drainDelay = 2 * time.Second
)

// execMiddleware runs nib commands and nibash's own builtins, and every other command as a real program in its own process group.
func (sess *session) execMiddleware(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	return func(ctx context.Context, args []string) (err error) {
		c := callOf(ctx)
		if c == nil {
			return next(ctx, args)
		}
		// Pipeline stages run on the interpreter's own goroutines, beyond the server's guard, so a panic here ends only this command.
		defer func() {
			if r := recover(); r != nil {
				fmt.Fprintf(os.Stderr, "nib: internal error in nibash: %v\n%s", r, debug.Stack())
				fmt.Fprintf(interp.HandlerCtx(ctx).Stderr, "nibash: internal error (%v); please report the command\n", r)
				err = interp.ExitStatus(2)
			}
		}()
		// A watched command's failure is recorded for the notes that close the call, with the first line of a standard error that went to
		// /dev/null.
		ctx, kept := c.keepDiscarded(ctx, args)
		defer func() {
			name := args[0]
			if _, marked, ok := parseMarker(name); ok {
				name = marked
			}
			c.recordStep(interp.HandlerCtx(ctx).Env, name, err, kept.line())
		}()
		c.run.reachIn(interp.HandlerCtx(ctx).Dir, args[1:])
		name := args[0]
		mode, marked, ok := parseMarker(args[0])
		if ok {
			switch marked {
			case internalKill:
				return c.kill(ctx, args[1:])
			case internalJobs:
				return c.listJobs(ctx, args[1:])
			case internalWait:
				return c.wait(ctx, args[1:])
			case internalTrap:
				return c.trap(ctx, args[1:])
			case internalDisown:
				return c.disown(ctx, args[1:])
			case internalFg, internalBg, internalSuspend:
				return noJobControl(ctx, marked)
			case internalStop:
				return c.stop(ctx, args[1:])
			case internalHash:
				return c.hash(ctx, args[2:])
			}
			name = marked
		}
		if note := c.ruled(ctx, name, args[1:]); note != "" {
			// A job's note goes where its output does, its call's included, rather than to its log alone.
			if c.origin != nil {
				fmt.Fprintln(interp.HandlerCtx(ctx).Stderr, note)
			}
			c.haltWith(&stopped{note: note, status: 126, quiet: c.origin != nil})
			return c.exitHere(ctx, 126)
		}
		// What a command deletes goes to the trash, wherever its output goes.
		if handled, err := c.trashing(ctx, mode, name, args); handled {
			return err
		}
		if handled, err := c.editsInPlace(ctx, name, args); handled {
			return err
		}
		if handled, err := c.worktreeAdd(ctx, name, args); handled {
			return err
		}
		// git-each and busy are nib's wherever their output goes; where it reaches neither the model nor a nib command, nothing is shaped.
		if !ok && (name == gitEach || name == busyName) {
			if handled, err := c.asProgram(ctx, args); handled {
				return err
			}
		}
		if ok {
			return c.runNib(ctx, mode, name, args)
		}
		return c.runReal(ctx, args)
	}
}

// callHandler sends the builtins nibash runs itself to it (jobBuiltins), also through builtin or command, and hash -d's named directory
// forms, and refuses a cd out of the sandbox with the reason, which the builtin would report as a missing directory. In the shell it runs the
// traps of signals it took before the command (withTraps), and its exit runs them and its EXIT trap (startShell).
func (sess *session) callHandler(ctx context.Context, args []string) ([]string, error) {
	if c := callOf(ctx); c != nil {
		shell := c.inShell(ctx)
		status := interp.HandlerCtx(ctx).LastExitStatus
		switch args[0] {
		case marker + internalStart:
			return []string{"trap", "--", marker + internalEnd, "EXIT"}, nil
		case marker + internalEnd:
			return c.exiting(ctx), nil
		case marker + internalLeave:
			return c.exitWithTrap(ctx, []string{"exit", strconv.Itoa(status)}, status), nil
		case marker + internalWaited:
			return c.saveWaited(ctx, args), nil
		}
		// A halted call runs nothing more where its halt reaches, wherever the shell would go on.
		if h := c.haltReaching(ctx); h != nil {
			exit := []string{"exit", strconv.Itoa(h.status)}
			if shell {
				c.markExited()
			} else if h.trap {
				exit = c.exitWithTrap(ctx, exit, h.status)
			}
			return exit, nil
		}
		if args[0] == marker+internalJob {
			// Started here, where the output is the statement's, and $! set as the assignment the & became would.
			spec, err := c.startJob(ctx, args[1:])
			if err != nil {
				return []string{"false"}, nil
			}
			return []string{"eval", jobVariable + "=" + spec}, nil
		}
		if shell {
			if wrapped := c.withTraps(args); wrapped != nil {
				return wrapped, nil
			}
		} else if args[0] == "exit" && len(args) <= 2 {
			// A subshell's exit runs the EXIT trap it set first.
			if len(args) == 2 {
				n, ok := legalNumber(args[1])
				if !ok {
					return args, nil
				}
				status = int(uint8(n))
			}
			return c.exitWithTrap(ctx, []string{"exit", strconv.Itoa(status)}, status), nil
		}
	}
	if namedHash(args) {
		return append([]string{marker + internalHash}, args[1:]...), nil
	}
	if change := directoryChange(args); change != nil {
		if c := callOf(ctx); c != nil {
			c.mu.Lock()
			c.change = change
			c.mu.Unlock()
		}
	}
	if at := jobBuiltin(args); at >= 0 {
		renamed := append([]string{marker + args[at]}, args[at+1:]...)
		if args[at] == internalWait {
			if withVariable := waitWithVariable(renamed); withVariable != nil {
				return withVariable, nil
			}
		}
		return renamed, nil
	}
	if words := bashsOwn(args); words != nil {
		return words, nil
	}
	if args[0] == "ulimit" {
		return ulimitCall(ctx, args[1:]), nil
	}
	if at := printfAt(args); at >= 0 {
		return printfCall(ctx, args[at+1:]), nil
	}
	switch args[0] {
	case "cd":
		c := callOf(ctx)
		if c == nil || len(args) < 2 || args[1] == "-" {
			return args, nil
		}
		if args[1] == cdKeep {
			return c.keepDirectory(ctx, args[2:]), nil
		}
		hc := interp.HandlerCtx(ctx)
		target := absolute(hc.Dir, args[len(args)-1])
		if c.tools.Sandbox {
			if refused, err := c.tools.Refused(target); err == nil && refused != "" {
				fmt.Fprintf(hc.Stderr, "cd: %s\n", refused)
				return []string{"false"}, nil
			}
		}
		if view, ok := c.tools.Names.(namer); ok {
			view.Worked(target)
			view.Observe(target)
		}
	}
	return args, nil
}

// ranAsSystem notes once per call that a row command ran as the system program, so its lines reached the model as plain text without anchors.
// A command that only reshapes output (git, find, ls) gets no note, as its plain output tells the model nothing it would act on; nor does a
// form nib's own never handles, or one whose own lines would have had no rows either: wc's, or those of a command naming no file or
// directory, which reads only standard input.
func (c *call) ranAsSystem(name string, err error, dir string, args []string) {
	if errors.Is(err, errForeign) || !commands[name].rows || !namesPath(dir, args) {
		return
	}
	why := "nib's own does not implement this form of it"
	switch {
	case errors.Is(err, errUntranslatable):
		why = "its pattern needs a feature nib's own cannot run exactly"
	case errors.Is(err, errUncounted):
		why = "nib could not tell how it counts characters"
	}
	c.closingNote(fmt.Sprintf("[%s ran as the system program: %s, so its lines are plain output, not edit anchors]", name, why))
}

// closingNote adds a note of nib's after the call's output, once.
func (c *call) closingNote(note string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Contains(c.system, note) {
		c.system = append(c.system, note)
	}
}

// namesPath says whether any of a command's arguments, or the value of a --name=value one, is a file or directory that exists.
func namesPath(dir string, args []string) bool {
	for _, arg := range args {
		if _, value, found := strings.Cut(arg, "="); found && strings.HasPrefix(arg, "--") {
			arg = value
		}
		if arg == "" || arg == "-" {
			continue
		}
		if _, err := os.Stat(absolute(dir, arg)); err == nil {
			return true
		}
	}
	return false
}

// pipedNote tells an agent once that rows it piped into a real program reached it as plain text.
func (c *call) pipedNote() string {
	if len(c.piped) == 0 || !c.engine.Store.Teach(c.tools.Session, "rows-piped") {
		return ""
	}
	return pipedText(c.piped[0])
}

// pipedText is what pipedNote says of p.
func pipedText(p pipe) string {
	return fmt.Sprintf("[%s's rows lost their line numbers in %s; read path:A-B,C-D keeps them]", p.command, p.program)
}

// standIn is a plan that checks, once it knows the shell's environment, that it does what the system program would; an error makes the
// system program run instead, as for an option nib's own lacks.
type standIn interface {
	standIn(c *call, hc interp.HandlerContext) error
}

// runNib runs one of nibash's own commands with the input and output its classification set up; a mode with bandFlag sends its rows in band
// to a nib reader of its pipe's bytes, and one ending in modelFlag writes for the model through nib's own head, tail or cat.
func (c *call) runNib(ctx context.Context, mode string, name string, args []string) error {
	mode, model := strings.CutSuffix(mode, modelFlag)
	mode, band := strings.CutSuffix(mode, bandFlag)
	hc := interp.HandlerCtx(ctx)
	args = append([]string{name}, args[1:]...)
	prepare := commands[name].prepare
	p, err := prepare(name, args[1:])
	if s, ok := p.(standIn); err == nil && ok {
		err = s.standIn(c, hc)
	}
	if err != nil {
		if !errors.Is(err, errForeign) {
			kind := fallback.Missing
			if errors.Is(err, errUncounted) {
				kind = fallback.Machine
			}
			c.fellBack(name, kind, fallbackReason(err), fallbackForm(name, args[1:]))
		}
		return c.standsIn(ctx, mode == fromLink, band, args, func() { c.ranAsSystem(name, err, hc.Dir, args[1:]) })
	}
	inv := &invocation{ctx: ctx, call: c, name: name, dir: hc.Dir, stderr: stderrOf(ctx)}
	inv.out = &output{ctx: ctx, model: model}
	inv.in = &input{}
	if file, ok := hc.Stdin.(*os.File); ok && file != nil {
		if mode == fromLink {
			inv.in.link = c.links.reads(file)
			inv.inLink = inv.in.link
		} else {
			inv.in.reader = bufio.NewReaderSize(flushingReader{inv.out, file}, 1<<16)
			inv.in.file = file
			if mode == fromBand {
				inv.in.rows = c.band()
			}
		}
	}
	switch out := hc.Stdout.(type) {
	case *sink:
		inv.out.sink = out
	case *os.File:
		if band {
			inv.out.rows = c.band()
		} else if l := c.links.writes(out); l != nil {
			inv.out.link = l
			inv.outLink = l
		}
		if inv.out.link == nil {
			inv.out.buffer = bufio.NewWriterSize(out, pipeCapacity)
			inv.out.writer = inv.out.buffer
			inv.stderr = flushedWriter{inv.out, inv.stderr}
		}
	default:
		inv.out.writer = hc.Stdout
		if band {
			inv.out.rows = c.band()
		}
	}
	defer inv.out.close()
	defer func() {
		if inv.in.link != nil {
			inv.in.stop()
		}
	}()
	if !commands[name].renders {
		ranOwn(ctx, name)
	}
	status := p.run(inv)
	if inv.in.tooLong {
		inv.fail("its input has a line longer than %s, more than nibash's own %s holds", megabytes(lineBytes), name)
		status = 2
	}
	// A command whose reader stopped, as head does, fails as the system program would on SIGPIPE.
	if !inv.out.flush() {
		inv.out.stopped = true
	}
	if status != 0 && inv.out.stopped {
		status = sigpipe
	}
	if status != 0 {
		return interp.ExitStatus(status)
	}
	return nil
}

// standsIn runs the system program for a nib command that an option or an expansion gave it asks more of than nib's own does. Joined to
// other nib commands, which pass records past the pipe, it reads theirs as the bytes they stand for, and what it prints becomes records; bytes
// a nib reader takes in band (band) are such a program's to write.
func (c *call) standsIn(ctx context.Context, linked, band bool, args []string, printed func()) error {
	hc := interp.HandlerCtx(ctx)
	stdout, stderr := hc.Stdout, stderrOf(ctx)
	if in, ok := hc.Stdin.(*os.File); ok && linked {
		if l := c.links.reads(in); l != nil {
			reader, err := bytesOf(l)
			if err != nil {
				return err
			}
			defer reader.Close()
			ctx = context.WithValue(ctx, stdinKey{}, reader)
		}
	}
	if out, ok := stdout.(*os.File); ok && !band {
		if l := c.links.writes(out); l != nil {
			writer, ended, err := linkWriter(ctx, l)
			if err != nil {
				return err
			}
			defer ended()
			if stderr == stdout {
				stderr = writer
			}
			stdout = writer
		}
	}
	return c.runProgramTo(ctx, args, stdout, stderr, printed)
}

// stdinKey is the context key of a program's standard input when it is not the shell's.
type stdinKey struct{}

// band is the call's in-band carrier of rows, made when a command first needs it.
func (c *call) band() *rowBand {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rows == nil {
		c.rows = newRowBand()
	}
	return c.rows
}

// environ is the variables a child process gets: the shell's exported ones, without nibash's own, as the step of a command it watches.
func environ(env expand.Environ) []string {
	var pairs []string
	env.Each(func(name string, vr expand.Variable) bool {
		if vr.Exported && vr.IsSet() && !strings.Contains(name, " ") && !strings.HasPrefix(name, ownVariables) {
			pairs = append(pairs, name+"="+vr.String())
		}
		return true
	})
	return pairs
}

// runReal runs a real program: its own process group, killed on timeout or cancellation; output meant for the model is drained into the
// sink before the handler returns, so it keeps its place among the commands around it.
func (c *call) runReal(ctx context.Context, args []string) error {
	return c.runProgram(ctx, args, nil)
}

// runProgram is runReal calling printed, when not nil, once the program's standard output brings the sink anything.
func (c *call) runProgram(ctx context.Context, args []string, printed func()) error {
	return c.runProgramTo(ctx, args, interp.HandlerCtx(ctx).Stdout, stderrOf(ctx), printed)
}

// runProgramTo is runProgram with its standard output and error going to stdout and stderr, which a nib command that renders a real program's
// output passes; the same writer for both gives the program one descriptor for both, as 2>&1 does.
func (c *call) runProgramTo(ctx context.Context, args []string, stdout, stderr io.Writer, printed func()) error {
	return c.runProgramWith(ctx, args, nil, stdout, stderr, printed)
}

// runProgramWith is runProgramTo with env added to the shell's environment.
func (c *call) runProgramWith(ctx context.Context, args, env []string, stdout, stderr io.Writer, printed func()) (err error) {
	hc := interp.HandlerCtx(ctx)
	// A shell knows no named directories, so a script it gets with -c has them expanded as nibash would expand them there.
	args = namedScripts(hc.Env, args)
	path, err := interp.LookPathDir(hc.Dir, hc.Env, args[0])
	if err != nil {
		why, status := notRun(hc.Dir, args[0])
		fmt.Fprintf(stderrOf(ctx), "nibash: %s: %s\n", args[0], why)
		return interp.ExitStatus(status)
	}
	// A new process cannot start in a directory that is gone, where bash's child would inherit it; say so rather than a bare ENOENT.
	if info, err := os.Stat(hc.Dir); err != nil || !info.IsDir() {
		fmt.Fprintf(stderrOf(ctx), "nibash: %s: not run, since the working directory %s no longer exists; cd to one that does\n", args[0], hc.Dir)
		return interp.ExitStatus(126)
	}
	argv, name, prepared := append([]string{path}, args[1:]...), args[0], false
	if first := programSetup(hc); first != "" {
		// Go cannot give a child another mask or limits, which survive an exec, so bash sets them and becomes the program.
		bash, err := interp.LookPathDir(hc.Dir, hc.Env, "bash")
		if err != nil {
			fmt.Fprintf(stderrOf(ctx), "nibash: %s: not run, since the umask and ulimit of the shell take bash to set, which is not on PATH\n", args[0])
			return interp.ExitStatus(126)
		}
		argv, name, prepared = append([]string{bash, "-c", first + `exec -a "$0" "$@"`, args[0]}, argv...), "bash", true
	}
	// The program starts with the signals the shell ignores ignored, as bash's inherit them, through nib's own binary.
	argv, ignoring := ignoringArgv(argv, name, c.ignoredHere(ctx))
	if c.tools.Sandbox {
		wrapped, err := c.sandboxed(hc.Dir, argv, ignoring)
		if err != nil {
			fmt.Fprintf(stderrOf(ctx), "%s: %v\n", args[0], err)
			return interp.ExitStatus(126)
		}
		argv = wrapped
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if !c.tools.Sandbox && !ignoring && !prepared {
		// The program sees the name it was called by, as under bash.
		cmd.Args[0] = args[0]
	}
	cmd.Env = append(append(environ(hc.Env), exportedFunctions(hc.Functions)...), env...)
	if ignoring {
		cmd.Env = append(cmd.Env, ignoringEnv+"=1")
	}
	cmd.Dir = hc.Dir
	platform.Prepare(cmd)
	limited := c.watch(cmd, hc.Dir, args[0])
	if stdin, ok := ctx.Value(stdinKey{}).(*os.File); ok {
		cmd.Stdin = stdin
	} else if hc.Stdin != nil {
		cmd.Stdin = hc.Stdin
	}
	// kept counts the reading of a kept standard error, whose first line only a failure needs, so a success does not wait for it.
	var drains, kept sync.WaitGroup
	var pipes []*os.File
	var held *boundedWriter
	// A sink, or a kept standard error, is read through a pipe the program holds as a file, so a daemon it leaves holding it keeps writing
	// without the wait waiting for it.
	attach := func(w io.Writer, printed func()) (io.Writer, error) {
		switch w.(type) {
		case *sink, *keptStderr, *jobOutput:
		case *strings.Builder:
			// A command substitution's text, which the interpreter holds in memory.
			held = &boundedWriter{w: w}
			return held, nil
		default:
			return w, nil
		}
		reader, writer, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		pipes = append(pipes, writer)
		group := &drains
		if _, ok := w.(*keptStderr); ok {
			group = &kept
		}
		release := func() {}
		if job := c.ownJob(); job != nil {
			release = job.reading(reader)
		}
		group.Add(1)
		go func() {
			defer group.Done()
			defer reader.Close()
			defer release()
			buffer := make([]byte, 64*1024)
			for {
				n, err := reader.Read(buffer)
				if n > 0 {
					if printed != nil {
						printed()
						printed = nil
					}
					w.Write(buffer[:n])
				}
				if err != nil {
					return
				}
			}
		}()
		return writer, nil
	}
	out, err := attach(stdout, printed)
	if err != nil {
		return err
	}
	cmd.Stdout = out
	if stderr == stdout {
		cmd.Stderr = out
	} else if cmd.Stderr, err = attach(stderr, nil); err != nil {
		return err
	}
	if cmd.ExtraFiles, err = inheritedFiles(hc.Files, func(w io.Writer) (*os.File, error) {
		attached, err := attach(w, nil)
		file, _ := attached.(*os.File)
		return file, err
	}); err != nil {
		return err
	}
	cmd.WaitDelay = drainDelay
	inPlace := c.watchInPlace(ctx, args)
	if err := cmd.Start(); err != nil {
		for _, p := range pipes {
			p.Close()
		}
		fmt.Fprintf(stderrOf(ctx), "%s: %v\n", args[0], unwrapStart(err))
		return interp.ExitStatus(126)
	}
	// The child holds its own ends now; closing ours lets the drains end when it does.
	for _, p := range pipes {
		p.Close()
	}
	pgid := cmd.Process.Pid
	limited.started(pgid)
	// A program the OS cannot hold as a group could leave what it starts running past a kill, so it is not run at all.
	if err := platform.Join(cmd); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		fmt.Fprintf(stderrOf(ctx), "%s: %v\n", args[0], err)
		return interp.ExitStatus(126)
	}
	defer platform.Release(pgid)
	defer func() { inPlace(err) }()
	c.started(pgid)
	defer func() { c.ended(pgid, exitStatusOf(err)) }()
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-waited:
	case <-ctx.Done():
		waitErr = terminate(pgid, waited)
	}

	finished := make(chan struct{})
	go func() {
		drains.Wait()
		if waitErr != nil {
			kept.Wait()
		}
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(drainDelay):
	}
	if state := cmd.ProcessState; state != nil {
		c.wroteToDisk(args, state)
	}
	if held != nil && held.over && ctx.Err() == nil {
		fmt.Fprintf(stderrOf(ctx), "nibash: %s was ended: a command substitution holds at most %s of a program's output\n", args[0], megabytes(logLimit))
		return interp.ExitStatus(sigpipe)
	}
	if state := cmd.ProcessState; state != nil {
		ranProgram(ctx, state.UserTime(), state.SystemTime())
	}
	var exit *exec.ExitError
	switch {
	case errors.As(waitErr, &exit):
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if status.Signal() == syscall.SIGKILL {
				limited.killed()
			}
			return interp.ExitStatus(128 + int(status.Signal()))
		}
		return interp.ExitStatus(exit.ExitCode())
	case waitErr != nil && !errors.Is(waitErr, exec.ErrWaitDelay):
		return waitErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

// notRun is why no program starts by name, in bash's words and with its status: 127 for one that is not there, 126 for one that cannot run.
func notRun(dir, name string) (why string, status uint8) {
	if !strings.Contains(name, "/") {
		return "command not found", 127
	}
	info, err := os.Stat(absolute(dir, name))
	switch {
	case err != nil:
		return "No such file or directory", 127
	case info.IsDir():
		return "Is a directory", 126
	}
	return "Permission denied", 126
}

// limitsVariable holds the ulimit commands the shell ran that set something, as shell code, for the programs it starts.
const limitsVariable = ownVariables + "LIMITS"

// programSetup is the shell code that gives a program the umask and limits its shell set, "" when it set none.
func programSetup(hc interp.HandlerContext) string {
	code := hc.Env.Get(limitsVariable).String()
	if hc.Umask >= 0 && hc.Umask != platform.Umask {
		code += fmt.Sprintf("umask %03o; ", hc.Umask)
	}
	return code
}

// ulimitCall is ulimit's words as code real bash runs: what it prints is so, under the limits set before too, and one that sets a limit joins
// them for the programs started after it, as nib itself keeps its own.
func ulimitCall(ctx context.Context, args []string) []string {
	quoted, sets := "ulimit", false
	for _, arg := range args {
		quoted += " " + singleQuote(arg)
		sets = sets || !strings.HasPrefix(arg, "-")
	}
	before := interp.HandlerCtx(ctx).Env.Get(limitsVariable).String()
	code := "bash -c " + singleQuote(quoted)
	if sets {
		code += " && " + limitsVariable + "=" + singleQuote(before+quoted+"; ")
	}
	return []string{"eval", code}
}

// exportedFunctions are functions as the environment variables bash imports them from.
func exportedFunctions(functions map[string]string) []string {
	var pairs []string
	for _, name := range slices.Sorted(maps.Keys(functions)) {
		body := functions[name]
		if !strings.HasPrefix(body, "{") {
			body = "{ " + body + "\n}"
		}
		pairs = append(pairs, "BASH_FUNC_"+name+"%%=() "+body)
	}
	return pairs
}

// inheritedFiles are the shell's descriptors past 2 as a program gets them, 3 first; attach gives a writer that is no file one.
func inheritedFiles(files map[int]any, attach func(io.Writer) (*os.File, error)) ([]*os.File, error) {
	if len(files) == 0 {
		return nil, nil
	}
	extra := make([]*os.File, slices.Max(slices.Collect(maps.Keys(files)))-2)
	for _, n := range slices.Sorted(maps.Keys(files)) {
		file, ok := files[n].(*os.File)
		if w, isWriter := files[n].(io.Writer); !ok && isWriter {
			var err error
			if file, err = attach(w); err != nil {
				return nil, err
			}
		}
		if file != nil {
			extra[n-3] = file
		}
	}
	return extra, nil
}

func unwrapStart(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}

// terminate stops a process group: SIGTERM, then SIGKILL if it has not ended after killDelay; it returns the program's wait result.
func terminate(pgid int, waited <-chan error) error {
	_ = platform.SignalGroup(pgid, syscall.SIGTERM)
	select {
	case err := <-waited:
		return err
	case <-time.After(killDelay):
		_ = platform.SignalGroup(pgid, syscall.SIGKILL)
		return <-waited
	}
}

// killAll ends every process group the call started that is still there, as its time ran out or the client cancelled.
func (c *call) killAll() {
	c.mu.Lock()
	groups := make([]int, 0, len(c.groups))
	for pgid := range c.groups {
		groups = append(groups, pgid)
	}
	c.mu.Unlock()
	for _, pgid := range groups {
		_ = platform.SignalGroup(pgid, syscall.SIGTERM)
	}
	if len(groups) == 0 {
		return
	}
	time.Sleep(100 * time.Millisecond)
	for _, pgid := range groups {
		_ = platform.SignalGroup(pgid, syscall.SIGKILL)
	}
}

// absolute is a path the shell names, made absolute against its directory.
func absolute(dir, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(dir, path)
}

// allowedPath checks a path the shell touches against the sandbox; device files and process substitution's FIFOs pass.
func (c *call) allowedPath(path string) error {
	if !c.tools.Sandbox || isDevice(path) {
		return nil
	}
	refused, err := c.tools.Refused(path)
	if err != nil {
		return err
	}
	if refused != "" {
		return &fs.PathError{Op: "open", Path: path, Err: errors.New("outside the sandbox")}
	}
	return nil
}

// openHandler confines redirects, source and $(<file) to the sandbox and notes files opened for writing.
func (sess *session) openHandler(ctx context.Context, path string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
	c := callOf(ctx)
	if c != nil {
		// A redirect alone runs no command, so a halted call refuses the file itself, which ends the interpreter.
		if err := c.refusesFile(ctx); err != nil {
			return nil, err
		}
		full := absolute(interp.HandlerCtx(ctx).Dir, path)
		if err := c.allowedPath(full); err != nil {
			return nil, err
		}
		if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
			_, err := os.Lstat(full)
			c.run.wrote(full, err == nil)
		}
		if info, err := os.Stat(full); err == nil && info.Mode()&fs.ModeNamedPipe != 0 && flag&os.O_RDWR == 0 {
			return c.openFIFO(ctx, full, flag, perm)
		}
	}
	return interp.DefaultOpenHandler()(ctx, path, flag, perm)
}

// refusesFile is the halt that ends the interpreter ctx's file is opened in, nil when none does.
func (c *call) refusesFile(ctx context.Context) error {
	h := c.haltReaching(ctx)
	if h == nil {
		return nil
	}
	if c.inShell(ctx) {
		c.markExited()
	}
	return h
}

// openFIFO opens an end of a named pipe, which waits until something opens the other, but no longer than the call or job runs: one that ends
// first opens the other end itself for a moment, which lets the open go.
func (c *call) openFIFO(ctx context.Context, path string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
	type opened struct {
		file *os.File
		err  error
	}
	done := make(chan opened, 1)
	go func() {
		file, err := os.OpenFile(path, flag, perm)
		done <- opened{file, err}
	}()
	var err error
	select {
	case o := <-done:
		if o.err != nil {
			return nil, o.err
		}
		return o.file, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-c.stopping():
		if err = c.refusesFile(ctx); err == nil {
			err = errHalted
		}
	}
	if both, err := os.OpenFile(path, os.O_RDWR|platform.NonBlock, 0); err == nil {
		defer both.Close()
		if o := <-done; o.file != nil {
			o.file.Close()
		}
	}
	return nil, err
}

func (sess *session) statHandler(ctx context.Context, name string, followSymlinks bool) (fs.FileInfo, error) {
	if c := callOf(ctx); c != nil {
		if err := c.allowedPath(absolute(interp.HandlerCtx(ctx).Dir, name)); err != nil {
			return nil, err
		}
	}
	return interp.DefaultStatHandler()(ctx, name, followSymlinks)
}

func (sess *session) readDirHandler(ctx context.Context, path string) ([]fs.DirEntry, error) {
	if c := callOf(ctx); c != nil {
		if err := c.allowedPath(absolute(interp.HandlerCtx(ctx).Dir, path)); err != nil {
			return nil, err
		}
	}
	return interp.DefaultReadDirHandler2()(ctx, path)
}

// jobBuiltin is where args names one of jobBuiltins as the command it runs, after any builtin or command before it; -1 for another command,
// and for command's options, as in command -v kill.
func jobBuiltin(args []string) int {
	for i, arg := range args {
		switch {
		case arg == "builtin" || arg == "command":
			continue
		case jobBuiltins[arg]:
			return i
		}
		return -1
	}
	return -1
}

// startShell is the statement nibash puts before a shell's command line, a call's or a job's: it makes nibash's end command mvdan's EXIT
// trap, which mvdan runs as the shell exits, at the end of its command line or at an exit, so that command (exiting) knows the shell exits
// and runs what bash runs then.
func startShell() *syntax.Stmt {
	return &syntax.Stmt{Cmd: &syntax.CallExpr{Args: []*syntax.Word{literal(marker + internalStart)}}}
}

// exitStatusOf is the exit status a handler's error stands for, as $? would hold it.
func exitStatusOf(err error) int {
	var exit interp.ExitStatus
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return int(exit)
	}
	return 1
}
