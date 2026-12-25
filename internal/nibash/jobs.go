package nibash

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/11ways/nib/internal/sh/interp"
	"mvdan.cc/sh/v3/syntax"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/platform"
)

// job is work running detached from the calls: a whole command run with background: true, a statement run with &, or a call still running
// at its timeout.
type job struct {
	id      int
	command string
	log     string
	cancel  context.CancelFunc
	done    chan struct{}
	mu      sync.Mutex
	// groups are the process groups of the job's programs, true while the program that leads one runs; one whose leader ended stays as long
	// as what the program left behind may run.
	groups map[int]bool
	exit   int
	// reported is whether the job's end was told, by a call's report, a wait or a push; waiters counts the waits on it now. The table's
	// lock guards both.
	reported bool
	waiters  int
	// push tells the agent that started the job its end on its own, nil when nothing reaches that agent; purpose is the call's description,
	// and shown how many lines of the log the call that went on as the job already showed.
	push    func(content string, meta map[string]string) error
	purpose string
	shown   int
	// started and ended are when the job began and, once done is closed, when it ended.
	started, ended time.Time
	// wrote is what the job's programs sent to disk, in bytes, once done is closed.
	wrote int64
	// killed is the last signal kill sent that ends a process; a process the job starts after it gets it at once.
	killed syscall.Signal
	// ending is set once kill sent one of the job's programs, by its pid, a signal that ends a process, after which the job may end at once.
	ending bool
	// call is the call that runs the job's command, a statement's own or the call that went on as the job, until the job ends: the table keeps
	// every job, and a call holds its output. from is the run of the call that started the job, nil for one of its own.
	call *call
	from *run
	// programs are the programs the job started, in order, the last programsKept of them, for wait PID and jobs -l.
	programs []*child
	// disowned is set once disown took the job from its shell's table, which no longer names, reports or ends it; kept is set by disown -h,
	// which leaves it in the table but running past the session's end, as bash's sends it no SIGHUP when it exits. The table's lock guards
	// both.
	disowned, kept bool
	// readers are the pipes nib reads the output of the job's running programs from, for what goes on reading them past nib's own end.
	readers map[*os.File]bool
}

// reading notes a pipe nib reads a program of the job through, until what it returns is called.
func (j *job) reading(pipe *os.File) (done func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.readers == nil {
		j.readers = map[*os.File]bool{}
	}
	j.readers[pipe] = true
	return func() {
		j.mu.Lock()
		defer j.mu.Unlock()
		delete(j.readers, pipe)
	}
}

// handOver has cat go on writing what the job's programs print to its log once nib is gone, whose end would otherwise end a program at its
// next line with SIGPIPE; without cat, on Windows, nothing does.
func (j *job) handOver() {
	j.mu.Lock()
	defer j.mu.Unlock()
	cat, err := exec.LookPath("cat")
	if err != nil || len(j.readers) == 0 {
		return
	}
	log, err := os.OpenFile(j.log, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return
	}
	defer log.Close()
	for reader := range j.readers {
		cmd := exec.Command(cat)
		cmd.Stdin, cmd.Stdout = reader, log
		platform.Prepare(cmd)
		if cmd.Start() == nil {
			go func() { _ = cmd.Wait() }()
		}
	}
}

// child is a program a job started: its process group, which its pid leads, and once done is closed its exit status.
type child struct {
	pgid   int
	done   chan struct{}
	status int
}

// programsKept is how many of a job's programs it remembers for wait PID, as bash remembers its children's statuses.
const programsKept = 256

func (j *job) add(pgid int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.groups[pgid] = true
	j.programs = append(j.programs, &child{pgid: pgid, done: make(chan struct{})})
	if len(j.programs) > programsKept {
		j.programs = slices.Delete(j.programs, 0, len(j.programs)-programsKept)
	}
	if j.killed != 0 {
		_ = platform.SignalGroup(pgid, j.killed)
	}
}

// childEnded notes the end of the job's program that leads pgid, with its exit status.
func (j *job) childEnded(pgid, status int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, p := range j.programs {
		if p.pgid == pgid && !isClosed(p.done) {
			p.status = status
			close(p.done)
		}
	}
	j.groups[pgid] = false
	j.dropGone()
}

// dropGone forgets the groups nothing runs in any more, whose numbers the system may give to processes that are none of nib's; mu is held.
func (j *job) dropGone() {
	for pgid, led := range j.groups {
		if !led && !platform.GroupLeft(pgid) {
			delete(j.groups, pgid)
		}
	}
}

// child is the program of the job whose process group pid leads, nil when the job started none.
func (j *job) child(pid int) *child {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i := len(j.programs) - 1; i >= 0; i-- {
		if j.programs[i].pgid == pid {
			return j.programs[i]
		}
	}
	return nil
}

// runningPrograms are the process groups of the job's programs that still run, in the order they started.
func (j *job) runningPrograms() []int {
	j.mu.Lock()
	defer j.mu.Unlock()
	var groups []int
	for _, p := range j.programs {
		if !isClosed(p.done) {
			groups = append(groups, p.pgid)
		}
	}
	return groups
}

// stopped says whether every program the job still runs is stopped, as bash's jobs calls a job Stopped; false where the OS does not tell.
func (j *job) stopped() bool {
	groups := j.runningPrograms()
	for _, pgid := range groups {
		if stopped, known := platform.Stopped(pgid); !stopped || !known {
			return false
		}
	}
	return len(groups) > 0
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// attach makes c the call that runs j's command; a kill that came first halts it at once.
func (j *job) attach(c *call) {
	j.mu.Lock()
	j.call, j.from = c, c.run.origin
	killed := j.killed
	j.mu.Unlock()
	if killed != 0 {
		c.deliver(killed, sending{group: true, quiet: true, target: "the job"})
	}
}

// release lets go of the call that ran j's command, once it ended.
func (j *job) release() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.call = nil
}

// startedBy says whether a command of r's call started j.
func (j *job) startedBy(r *run) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.from == r
}

// runner is the call that runs j's command, nil until it has one and once the job ended.
func (j *job) runner() *call {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.call
}

func (j *job) running() bool {
	select {
	case <-j.done:
		return false
	default:
		return true
	}
}

// signal is a kill of the job: sig goes to every process group the job started (sendGroups), and the job's shell meets it as its traps say
// (deliver), by default ending on one that ends a process, as bash's subshell would, but leaving its program running to take the signal as
// it will: one that handles it, as a server reloading on SIGHUP does, goes on.
func (j *job) signal(sig syscall.Signal) {
	j.sendGroups(sig)
	if shell := j.runner(); shell != nil {
		shell.deliver(sig, sending{group: true, quiet: true, target: "the job"})
	}
}

// sendGroups sends sig to every process group the job started, and after SIGTERM or SIGHUP SIGCONT to a stopped one, as bash sends it, since a
// stopped program holds the signal until it continues; where the OS does not tell what is stopped, to each, which a running one ignores.
func (j *job) sendGroups(sig syscall.Signal) {
	j.mu.Lock()
	j.dropGone()
	groups := make([]int, 0, len(j.groups))
	for pgid := range j.groups {
		groups = append(groups, pgid)
	}
	if platform.Ends(sig) {
		j.killed = sig
	}
	j.mu.Unlock()
	for _, pgid := range groups {
		_ = platform.SignalGroup(pgid, sig)
		if stopped, known := platform.Stopped(pgid); (sig == syscall.SIGTERM || sig == syscall.SIGHUP) && (stopped || !known) {
			platform.ContinueGroup(pgid)
		}
	}
}

type jobTable struct {
	mu   sync.Mutex
	jobs []*job
	next int
}

func newJobTable() *jobTable { return &jobTable{next: 1} }

// find is the job spec names among every job of the table, as findAmong reads it.
func (t *jobTable) find(spec string) (*job, string) { return t.findAmong(spec, t.all()) }

// findAmong is the job spec names among known, a shell's jobs: %N, %%, %+ or % for the current job, %- for the one before it, %STRING for
// the one whose command starts with STRING and %?STRING for the one whose command holds it, else problem says why none, as bash words it.
// The current and previous jobs and those a string names are among the jobs bash would still hold, those running or whose end was not told
// yet; %N names any. A spec without % is a job's number, as nibash's wait took one before it took pids.
func (t *jobTable) findAmong(spec string, known []*job) (j *job, problem string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	missing := spec + ": no such job"
	var held []*job
	for _, j := range known {
		if j.running() || !j.reported {
			held = append(held, j)
		}
	}
	name, ok := strings.CutPrefix(spec, "%")
	switch {
	case !ok || name != "" && name[0] >= '0' && name[0] <= '9':
		id, err := strconv.Atoi(name)
		if !ok {
			id, err = strconv.Atoi(spec)
		}
		if err == nil {
			for _, j := range known {
				if j.id == id {
					return j, ""
				}
			}
		}
		return nil, missing
	case name == "" || name == "%" || name == "+":
		if len(held) == 0 {
			return nil, missing
		}
		return held[len(held)-1], ""
	case name == "-":
		if len(held) == 0 {
			return nil, missing
		}
		return held[max(len(held)-2, 0)], ""
	}
	text, contains := strings.CutPrefix(name, "?")
	var found *job
	for _, j := range held {
		command := strings.TrimSuffix(j.command, " &")
		if contains && strings.Contains(command, text) || !contains && strings.HasPrefix(command, text) {
			if found != nil {
				return nil, text + ": ambiguous job spec"
			}
			found = j
		}
	}
	if found == nil {
		return nil, missing
	}
	return found, ""
}

// marks are the job markers bash's jobs prints among known: '+' for the current job, '-' for the one before it.
func (t *jobTable) marks(known []*job) map[*job]byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	var held []*job
	for _, j := range known {
		if j.running() || !j.reported {
			held = append(held, j)
		}
	}
	marks := map[*job]byte{}
	if len(held) > 1 {
		marks[held[len(held)-2]] = '-'
	}
	if len(held) > 0 {
		marks[held[len(held)-1]] = '+'
	}
	return marks
}

func (t *jobTable) all() []*job {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.jobs)
}

// finished reports, once each, the jobs that ended since the last call, with what w tells of the writes of each.
func (t *jobTable) finished(w *writes) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var lines []string
	for _, j := range t.jobs {
		if j.running() || j.reported {
			continue
		}
		j.reported = true
		lines = append(lines, fmt.Sprintf("[job %%%d finished, exit %d; output: %s]", j.id, j.exit, j.log))
		if note := w.note(j.spec(), j.wrote); note != "" {
			lines = append(lines, note)
		}
	}
	return lines
}

// claim takes the telling of j's end for a push: not when it was told already, nor while a wait on it will tell it.
func (t *jobTable) claim(j *job) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if j.reported || j.waiters > 0 {
		return false
	}
	j.reported = true
	return true
}

// unclaim gives a push's telling back when the push failed, so the next call reports the end.
func (t *jobTable) unclaim(j *job) {
	t.mu.Lock()
	j.reported = false
	t.mu.Unlock()
}

// await waits for j within ctx, or until stop or signalled is closed; the wait tells its end, so it is neither pushed while the wait runs
// nor reported again after.
func (t *jobTable) await(ctx context.Context, j *job, stop, signalled <-chan struct{}) error {
	t.mu.Lock()
	j.waiters++
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		j.waiters--
		t.mu.Unlock()
	}()
	select {
	case <-j.done:
		t.tell(j)
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-signalled:
		return errSignalled
	case <-stop:
		return errHalted
	}
}

// tell marks j's end told, as a wait that saw it tells it.
func (t *jobTable) tell(j *job) {
	t.mu.Lock()
	j.reported = true
	t.mu.Unlock()
}

// errHalted is the error of a wait its call's halt stopped.
var errHalted = errors.New("halted")

// killAll ends every running job and its shell, as the connection ends, but those disown let run past it, whose output goes on to their logs.
func (t *jobTable) killAll() {
	for _, j := range t.all() {
		t.mu.Lock()
		spared := j.disowned || j.kept
		t.mu.Unlock()
		switch {
		case !j.running():
		case spared:
			j.handOver()
		default:
			j.signal(syscall.SIGKILL)
			j.cancel()
		}
	}
}

// logTail is how much of the end of an output longer than logLimit its log keeps after the start.
const logTail = 256 << 10

// cappedWriter writes to a log until it holds logLimit bytes, then says so there and keeps the last logTail bytes of the rest, which close
// adds with how much is left out before them; without a file it drops everything.
type cappedWriter struct {
	mu      sync.Mutex
	file    *os.File
	written int
	// dropped counts the bytes past logLimit, and tail holds the last of them, up to twice logTail.
	dropped int
	tail    []byte
	// newlines counts the line breaks written, and open is true while what was written does not end in one.
	newlines int
	open     bool
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return len(p), nil
	}
	kept := min(len(p), max(logLimit-w.written, 0))
	if n, err := w.put(p[:kept]); err != nil {
		return n, err
	}
	if rest := p[kept:]; len(rest) > 0 {
		if w.dropped == 0 {
			if _, err := w.put(fmt.Appendf(w.fresh(), "[nibash: the log is full at %s; the output's last lines follow once it ends]\n", megabytes(logLimit))); err != nil {
				return 0, err
			}
		}
		w.dropped += len(rest)
		w.tail = append(w.tail, rest[max(len(rest)-logTail, 0):]...)
		if len(w.tail) > 2*logTail {
			w.tail = append(w.tail[:0], w.tail[len(w.tail)-logTail:]...)
		}
	}
	return len(p), nil
}

// put writes p to the file whatever it holds.
func (w *cappedWriter) put(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := w.file.Write(p)
	w.written += n
	w.newlines += bytes.Count(p[:n], []byte("\n"))
	w.open = n > 0 && p[n-1] != '\n' || n == 0 && w.open
	return n, err
}

// fresh is the line break a line of nib's own needs before it.
func (w *cappedWriter) fresh() []byte {
	if w.open {
		return []byte("\n")
	}
	return nil
}

// lines counts the lines written, a last one without its line break included.
func (w *cappedWriter) lines() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.open {
		return w.newlines + 1
	}
	return w.newlines
}

func (w *cappedWriter) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return
	}
	if w.dropped > 0 {
		tail := w.tail[max(len(w.tail)-logTail, 0):]
		if left := w.dropped - len(tail); left > 0 {
			// From a whole line on, when there is one.
			if at := bytes.IndexByte(tail, '\n'); at >= 0 && at < len(tail)-1 {
				left, tail = left+at+1, tail[at+1:]
			}
			_, _ = w.put(fmt.Appendf(nil, "[nibash: %s bytes left out here]\n", thousands(left)))
		}
		_, _ = w.put(tail)
	}
	w.file.Close()
}

// open adds a new job that began at started, ended through cancel, with a new log for its output; finish ends it.
func (t *jobTable) open(logs *logDirectory, command string, cancel context.CancelFunc, started time.Time) (*job, *cappedWriter, error) {
	path, err := logs.file(jobKind)
	if err != nil {
		return nil, nil, err
	}
	logFile, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	j := &job{id: t.next, command: command, log: path, cancel: cancel, done: make(chan struct{}), groups: map[int]bool{}, started: started}
	t.next++
	t.jobs = append(t.jobs, j)
	return j, &cappedWriter{file: logFile}, nil
}

// finish records how the job's run ended, closes its log and marks it done.
func (j *job) finish(err error, out *cappedWriter) {
	j.mu.Lock()
	killed := j.killed
	j.mu.Unlock()
	var exit interp.ExitStatus
	switch {
	case errors.As(err, &exit):
		j.exit = int(exit)
	case err != nil && killed != 0:
		// A shell killAll cancelled ends with the context's error.
		j.exit = 128 + int(killed)
	case err != nil:
		fmt.Fprintf(out, "nibash: %v\n", err)
		j.exit = 1
	}
	out.close()
	j.ended = time.Now()
	close(j.done)
}

// launch runs node in runner as a new job, with its output in a log and its processes in groups the job can signal; push, when set, tells the
// agent its end, with purpose as what the call was for. jobs are the statements the command line's & started (startJobs), which the job's own
// & starts from; origin is the call whose statement node is, nil for a command run with background: true. stdout and stderr, when set, get
// the job's output too while origin runs, as a bash job shares its shell's.
func (sess *session) launch(runner *interp.Runner, node syntax.Node, command string, tools *engine.Context, names namer, push func(string, map[string]string) error, purpose string, origin *call, limit *budget, jobs map[int]background, stdout, stderr io.Writer) (*job, error) {
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		return nil, err
	}
	base, cancel := context.WithCancel(context.Background())
	j, out, err := sess.jobs.open(sess.shell.logs, command, cancel, time.Now())
	if err == nil {
		j.push, j.purpose = push, purpose
	}
	jobStdout, jobStderr := &jobOutput{log: out, mirror: stdout, origin: origin}, &jobOutput{log: out, mirror: stderr, origin: origin}
	if err != nil {
		cancel()
		devnull.Close()
		jobStdout.close()
		jobStderr.close()
		return nil, err
	}
	if err := interp.StdIO(devnull, jobStdout, jobStderr)(runner); err != nil {
		cancel()
		devnull.Close()
		jobStdout.close()
		jobStderr.close()
		j.finish(err, out)
		return nil, err
	}
	jobTools := *tools
	c := &call{engine: sess.shell.engine, tools: &jobTools, session: sess, runner: runner, names: names, links: &links{}, logs: sess.shell.logs, job: j, groups: map[int]bool{}, run: newRun(origin), origin: origin, jobs: jobs, subshell: true, budget: limit}
	if origin != nil {
		c.inherit(origin)
	}
	sess.shell.register(c)
	limit.join(c)
	j.attach(c)
	ctx := context.WithValue(base, callKey{}, c)
	jobTools.Ctx = ctx
	// The job is a shell of its own, whose exit runs the traps it set.
	stmts, ok := []*syntax.Stmt{}, false
	if file, isFile := node.(*syntax.File); isFile {
		stmts, ok = file.Stmts, true
	}
	if !ok {
		stmts = []*syntax.Stmt{node.(*syntax.Stmt)}
	}
	file := &syntax.File{Stmts: append([]*syntax.Stmt{startShell()}, stmts...)}
	go func() {
		defer devnull.Close()
		err := c.jobError(runner.Run(ctx, file), out)
		j.wrote = c.written.Load()
		jobStdout.close()
		jobStderr.close()
		j.finish(err, out)
		c.end()
		j.release()
		sess.shell.pushEnd(sess, j)
	}()
	return j, nil
}

// startJob starts the statement an & put away as a job, in a copy of the interpreter the & ran in as it is now, as bash forks, and returns
// the job's spec for $!; it runs from the call handler, whose output is the statement's, which the job prints to while the call runs.
func (c *call) startJob(ctx context.Context, args []string) (string, error) {
	hc := interp.HandlerCtx(ctx)
	key, err := strconv.Atoi(args[0])
	job := c.jobs[key]
	if err != nil || job.stmt == nil {
		return "", interp.ExitStatus(1)
	}
	here := runnerOf(ctx)
	if here == nil {
		here = c.runner
	}
	runner := here.Subshell()
	if err := interp.Dir(hc.Dir)(runner); err != nil {
		return "", err
	}
	j, err := c.session.launch(runner, job.stmt, job.command, c.tools, c.names, nil, "", c, c.budget, c.jobs, mirrored(hc.Stdout), mirrored(hc.Stderr))
	if err != nil {
		fmt.Fprintf(hc.Stderr, "nibash: %v\n", err)
		return "", interp.ExitStatus(1)
	}
	return fmt.Sprintf("%%%d", j.id), nil
}

// pendingBytes is how much of an unfinished line a jobOutput holds back.
const pendingBytes = 1 << 20

// jobOutput is where a job started with & prints: its log, and what the statement printed to, in whole lines, as a program's write of a line
// is one there while the interpreter's echo writes the newline apart. A call's output gets them while the call runs; a file or pipe, which
// the job holds a copy of as bash's does, until the job ends.
type jobOutput struct {
	log    io.Writer
	mirror io.Writer
	origin *call
	mu     sync.Mutex
	// pending is the start of a line not mirrored yet.
	pending []byte
}

func (o *jobOutput) Write(p []byte) (int, error) {
	_, _ = o.log.Write(p)
	if o.mirror == nil {
		return len(p), nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pending = append(o.pending, p...)
	if end := bytes.LastIndexByte(o.pending, '\n'); end >= 0 {
		o.send(o.pending[:end+1])
		o.pending = append(o.pending[:0], o.pending[end+1:]...)
	} else if len(o.pending) > pendingBytes {
		// A program that never ends its line is not held for it.
		o.send(o.pending)
		o.pending = nil
	}
	return len(p), nil
}

// close mirrors the last line the job left without a newline, as it ends, and lets go of the file it holds.
func (o *jobOutput) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.pending) > 0 {
		o.send(o.pending)
		o.pending = nil
	}
	if file, ok := o.mirror.(*os.File); ok {
		file.Close()
	}
}

func (o *jobOutput) send(p []byte) {
	if o.mirror == nil {
		return
	}
	if _, held := o.mirror.(*os.File); held || (!o.origin.answered.Load() && o.origin.running()) {
		_, _ = o.mirror.Write(p)
	}
}

// mirrored is what a job prints to besides its log, for w its statement printed to: a call's own output or another job's, which take writes
// from any goroutine; a copy of a file or pipe; nil for a command substitution's buffer, which the interpreter reads once the substitution
// ends.
func mirrored(w io.Writer) io.Writer {
	switch file := w.(type) {
	case *sink, *jobOutput:
		return w
	case *os.File:
		if held, err := platform.Duplicate(file); err == nil {
			return held
		}
	}
	return nil
}

// jobsRunningOn are the notes on the jobs the call started that still run as it answers, whose later output only their logs get; a disowned
// job is no longer the shell's to name.
func (c *call) jobsRunningOn() []string {
	var notes []string
	patience, cancel := context.WithTimeout(context.Background(), settling)
	defer cancel()
	table := c.session.jobs
	for _, j := range table.all() {
		table.mu.Lock()
		disowned := j.disowned
		table.mu.Unlock()
		if disowned || !j.startedBy(c.run) {
			continue
		}
		if j.settle(patience); j.running() {
			notes = append(notes, fmt.Sprintf("[job %%%d runs on; its output from now on goes only to %s]", j.id, j.log))
		}
	}
	return notes
}

// settling is how long a call waits at most, as it answers, for its jobs to settle: a busy machine takes its time over it.
const settling = time.Second

// settle waits for j to be what a call can say of it, done or running a program: one whose last program is gone is done in a moment, as is
// one that a kill or a want of memory is ending, and one that has only started runs its program in as short a time.
func (j *job) settle(patience context.Context) {
	for j.running() && patience.Err() == nil {
		j.mu.Lock()
		ending := j.killed != 0 || j.ending
		j.mu.Unlock()
		if shell := j.runner(); !ending && shell != nil && shell.halt() == nil && shell.runsPrograms() {
			return
		}
		select {
		case <-j.done:
		case <-patience.Done():
		case <-time.After(time.Millisecond):
		}
	}
}

func errorText(err error) string {
	text := err.Error()
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// waitlessCommand is how many characters of another call's command line the note of a wait with nothing to wait for shows.
const waitlessCommand = 60

// noteWaitless tells, once a call, that wait found nothing to wait for while other calls of the agent still run in their requests: such a
// call is no job, so wait cannot reach it, and its result comes back to that call.
func (c *call) noteWaitless(what string) {
	commands := c.session.otherCalls(c)
	if len(commands) == 0 {
		return
	}
	quoted := make([]string, len(commands))
	for i, command := range commands {
		shown := []rune(strings.Join(strings.Fields(command), " "))
		if len(shown) > waitlessCommand {
			shown = append(shown[:waitlessCommand], []rune("...")...)
		}
		quoted[i] = `"` + string(shown) + `"`
	}
	note := fmt.Sprintf("[%s to wait for: the call %s still runs as a call, not a job, and its result comes back to that call]", what, quoted[0])
	if len(quoted) > 1 {
		named := strings.Join(quoted[:len(quoted)-1], ", ") + " and " + quoted[len(quoted)-1]
		note = fmt.Sprintf("[%s to wait for: the calls %s still run as calls, not jobs, and their results come back to those calls]", what, named)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waitless == "" {
		c.waitless = note
	}
}

var _ io.Writer = (*cappedWriter)(nil)
