// Package nibash is nib's shell: a bash interpreter (mvdan.cc/sh) whose calls each start afresh and whose own commands (ownCommands) pass
// file lines on with their origin, so what reaches the model can carry edit anchors, while every other command is a real program.
package nibash

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"github.com/11ways/nib/internal/sh/expand"
	"github.com/11ways/nib/internal/sh/interp"
	"mvdan.cc/sh/v3/syntax"

	"github.com/11ways/nib/internal/decider"
	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/platform"
	"github.com/11ways/nib/internal/server"
)

const (
	defaultTimeout = 120 * time.Second
	maxTimeout     = 600 * time.Second
)

// description is the nibash tool's description, with %s for busy where nib has it, for nib's own commands, for how long output is cut and for
// what a call's programs may hold in memory; a test holds every variant under 2048 characters.
const description = `Run a command in nibash, nib's shell: a bash interpreter. Calls start afresh in the project directory, or the one cd --keep DIR set for your nib tools and subagents (no other cd, variable or function persists), in parallel. Programs are real processes, stdin empty.%s
%s are nib's own when their output reaches you or another of them and they know each option: file lines print as [PATH#TAG] and N:TEXT rows to edit from, a log's as plain text. Otherwise the system program runs, noted if it printed (not as /usr/bin/grep); type and command -v name it.
Output is shaped: colors stripped, repeats collapsed, git/find/ls folders named once, java's options and secrets left out of ps, git diffs as file rows (+N: added), one-line commits, no git hints, %s, with the whole kept in a log to read. Changed files list new tags.
Unlike bash: %sdeletes go to the trash (final on a RAM disk and in disposable folders); a failed cd outside if/&&/|| ends the call; no program starts in a deleted folder; past its timeout a call becomes a job; $! and jobs -p give a job's %%N; the next call reports its end; a job in $(...) prints only to its log; kill never signals nib's client; no coproc, no DEBUG or RETURN traps. ~name/ paths expand only unquoted (in sh -c too); hash -d name=dir adds one for later calls and subagents; hash -d and ${!HOME*} list them. A pipeline's last stage runs in the shell (... | read v sets v).`

// Shell is nibash for an MCP server: one session of jobs per key the server passes, one per agent of each client.
type Shell struct {
	engine     *engine.Engine
	sandbox    bool
	decider    decider.Decider
	summarizer decider.Summarizer
	logs       *logDirectory
	// fallbacks is the log of the forms nib's own commands hand to a real program; "" keeps none.
	fallbacks string
	// recall is what each agent was shown in its latest calls, which output shown again folds against.
	recall   *recall
	mu       sync.Mutex
	sessions map[any]*session
	// summariesOff is set when a client turned summaries off; models are the model calls running now, for Status.
	summariesOff atomic.Bool
	modelMu      sync.Mutex
	models       map[int]server.ModelCall
	modelNext    int
	// shaped is what nib shape requests showed of each log, by canonical path, which a later skim by any agent folds.
	shapeMu sync.Mutex
	shaped  map[string]logMark
	// writers are the runs of every session's calls going on now, a job's included, and those that ended while one of them ran; mu guards it.
	writers map[*run]bool
	// identify names the processes kill must not reach as programs; tests stand others in for them.
	identify func() identities
	// printed, when a test sets it, gets the text each call printed, as its commands wrote it.
	printed func(text string)
	// memory is what the programs of one call may hold together unless the call asks for another amount, 0 when nib limits none; limits is
	// whether this system lets nib limit them, nil when it was not asked.
	memory int64
	limits *limiting
	// writes counts what the programs of the calls send to disk; nil counts nothing.
	writes *writes
	// overload tells agents when the machine can hardly do anything more; nil tells nothing.
	overload *overload
	// promised is set once the tool was offered with that limit, which a call that has none then says.
	promised atomic.Bool
}

// $PPID is nib's client, as $$ is nib, also where a relay is nib's parent.
func init() { interp.ParentPid = platform.Client }

// New makes the shell with the fixed cut; its commands read files through e, the server's engine, so what they show counts for edits, and
// expand the named directories of the caller's view that each call's tools carry.
func New(e *engine.Engine, sandbox bool) *Shell {
	return &Shell{engine: e, sandbox: sandbox, logs: newLogDirectory(), recall: newRecall(), sessions: map[any]*session{}, identify: currentIdentities}
}

// Deciding sets the decider that chooses what long output shows; nil is the fixed cut. Call it before serving.
func (s *Shell) Deciding(d decider.Decider) *Shell {
	s.decider = d
	if o, ok := d.(decider.Observable); ok {
		o.Observe(s.observe)
	}
	return s
}

// Summarizing sets the summarizer whose checked summary leads long output; nil is none. Call it before serving.
func (s *Shell) Summarizing(summarizer decider.Summarizer) *Shell {
	s.summarizer = summarizer
	if o, ok := summarizer.(decider.Observable); ok {
		o.Observe(s.observe)
	}
	return s
}

// observe notes a model call running until the function it returns is called, for Status.
func (s *Shell) observe(kind, model string) func() {
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	if s.models == nil {
		s.models = map[int]server.ModelCall{}
	}
	s.modelNext++
	id := s.modelNext
	s.models[id] = server.ModelCall{Kind: kind, Model: model, Started: time.Now().UnixMilli()}
	return func() {
		s.modelMu.Lock()
		delete(s.models, id)
		s.modelMu.Unlock()
	}
}

// SetSummaries turns the summary of long output on or off; with no summarizer it changes nothing.
func (s *Shell) SetSummaries(on bool) { s.summariesOff.Store(!on) }

// activeSummarizer is the summarizer a call uses: none while summaries are off.
func (s *Shell) activeSummarizer() decider.Summarizer {
	if s.summariesOff.Load() {
		return nil
	}
	return s.summarizer
}

// Description is the tool description, which says how the configured decider cuts long output.
func (s *Shell) Description() string {
	kind := decider.Fixed
	if s.decider != nil {
		kind = s.decider.Kind()
	}
	cut := kind.Cut()
	if s.summarizer != nil {
		cut += fmt.Sprintf(", or past %d lines or %d KB to a <summary> of it and the log lines that summary points at, and a failed call's last %d", summaryLines, summaryBytes/1024, failedTail)
	}
	held := ""
	if memory := s.Memory(); memory != "" {
		held = fmt.Sprintf("a call whose programs together need over %s of memory is stopped (memory gives more); ", memory)
	}
	busy := ""
	if platform.SeesProcesses && !s.sandbox {
		busy = " " + busyName + " shows what uses the machine now, by folder; " + busyName + " DIR its processes."
	}
	return fmt.Sprintf(description, busy, ownNames(), cut, held)
}

// Expects says whether a model reads a call's expectation: a decision model or a summarizer.
func (s *Shell) Expects() bool {
	return s.summarizer != nil || s.decider != nil && s.decider.Kind() == decider.OpenRouter
}

// eachHint tells an agent whose server directory holds several repositories of git-each.
const eachHint = "nibash's " + gitEach + " ARGS runs git ARGS in every repository below the shell's directory and prints only those with output, " +
	"a single line beside its repository's name (git-each status -sb: a row per clean repository with its branch, ahead and behind; " +
	"git-each log --oneline --branches --not --remotes: commits on no remote; git-each " + eachPending + ": a short status of only those with " +
	"changed files or a branch not level with its upstream, and before other ARGS git in only those); " +
	eachBase + " is each one's integration branch (\"base\" in its nib.json, else an upstream of another name, else origin/HEAD)."

// Hint is the line on git-each where directory holds two repositories or more. The server waits for it to start, so a slow look tells
// nothing.
func (s *Shell) Hint(directory string) string {
	root, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if several, err := engine.SeveralRepositories(ctx, root); err != nil || !several {
		return ""
	}
	return eachHint
}

// session is one agent's jobs, which outlive the calls that start them, and the calls running now; nothing else of a shell carries over from
// one call to the next.
type session struct {
	jobs  *jobTable
	shell *Shell
	mu    sync.Mutex
	// active are the calls still running in their request, for Status; a call that goes on as a job leaves them.
	active map[*call]running
	// busy are the held files a call's start found changing without the agent, which count as changing until they rest for busyFor.
	busy map[string]bool
	// unchecked are the rule files and reasons the agent was told its vague rules went unchecked for.
	unchecked map[string]bool
	// marks are how far the agent read each file with skim, by canonical path.
	marks map[string]logMark
}

// busyFor is how long after its last change a file once found changing without the agent still counts as changing, as a log a build
// writes in bursts does.
const busyFor = 10 * time.Second

// changing says whether path is changing without the agent: found so now, or found so at an earlier call's start and modified less than
// busyFor ago; it remembers the answer for the next call.
func (sess *session) changing(path string, now bool, modified time.Time) bool {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	now = now || sess.busy[path] && time.Since(modified) < busyFor
	if now {
		sess.busy[path] = true
	} else {
		delete(sess.busy, path)
	}
	return now
}

// running is what Status tells of a call in flight.
type running struct {
	command, description string
	started              time.Time
}

func (s *Shell) session(key any) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	if found := s.sessions[key]; found != nil {
		return found
	}
	sess := &session{jobs: newJobTable(), shell: s, active: map[*call]running{}, busy: map[string]bool{}}
	s.sessions[key] = sess
	return sess
}

// track lists c as running until untrack.
func (sess *session) track(c *call, request server.ShellCall) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.active[c] = running{request.Command, request.Description, time.Now()}
}

// untrack ends what track began, and says what it was.
func (sess *session) untrack(c *call) (running, bool) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	was, ok := sess.active[c]
	delete(sess.active, c)
	return was, ok
}

// runningCommands are the command lines of the session's calls still in their request and of its running jobs.
func (sess *session) runningCommands() []string {
	var commands []string
	sess.mu.Lock()
	for _, r := range sess.active {
		commands = append(commands, r.command)
	}
	sess.mu.Unlock()
	for _, j := range sess.jobs.all() {
		if j.running() {
			commands = append(commands, j.command)
		}
	}
	return commands
}

// otherCalls are the command lines of the session's calls other than c still in their request, the earliest started first.
func (sess *session) otherCalls(c *call) []string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	var others []running
	for other, r := range sess.active {
		if other != c {
			others = append(others, r)
		}
	}
	slices.SortFunc(others, func(a, b running) int { return a.started.Compare(b.started) })
	commands := make([]string, len(others))
	for i, r := range others {
		commands[i] = r.command
	}
	return commands
}

// Close kills a session's jobs and forgets it.
func (s *Shell) Close(key any) {
	s.mu.Lock()
	sess := s.sessions[key]
	delete(s.sessions, key)
	s.mu.Unlock()
	if sess != nil {
		sess.jobs.killAll()
	}
}

// environment is the process environment with the settings that keep programs from waiting on a terminal the model does not have and git
// from printing advice for a person, and without nib's own OpenRouter key and the launcher's word that this session names nib's channel, which a Claude Code started
// inside it must not take for its own.
func environment(pairs []string) []string {
	quiet := map[string]string{"GIT_TERMINAL_PROMPT": "0", "GIT_PAGER": "cat", "GIT_ADVICE": "0", "PAGER": "cat", "TERM": "dumb"}
	var env []string
	for _, pair := range decider.ProgramEnv(pairs) {
		name, _, _ := strings.Cut(pair, "=")
		if _, replaced := quiet[name]; !replaced && name != server.ChannelEnv {
			env = append(env, pair)
		}
	}
	for name, value := range quiet {
		env = append(env, name+"="+value)
	}
	slices.Sort(env)
	return env
}

// newRunner makes a call's interpreter, in directory with the process environment and the caller's named directories.
func (sess *session) newRunner(directory string, names namer, functions map[*syntax.Stmt]*syntax.Stmt) (*interp.Runner, error) {
	return interp.New(
		interp.Env(named{expand.ListEnviron(environment(os.Environ())...), names}),
		interp.Dir(directory),
		interp.ExecHandlers(sess.execMiddleware),
		interp.CallHandler(sess.callHandler),
		interp.OpenHandler(sess.openHandler),
		interp.StatHandler(sess.statHandler),
		interp.ReadDirHandler2(sess.readDirHandler),
		interp.TimeHandler(sess.timed),
		interp.TraceName(tracedName),
		interp.FuncSource(func(body *syntax.Stmt) *syntax.Stmt { return functions[body] }),
		// The EXIT trap a subshell set runs as it ends (exitWithTrap).
		interp.SubshellEnd(marker+internalLeave),
		interp.PipeStart(func(ctx context.Context, reader, writer *os.File) {
			if c := callOf(ctx); c != nil {
				c.links.join(reader, writer)
			}
		}),
		interp.PipeEnd(func(ctx context.Context, end *os.File, writes bool) {
			if c := callOf(ctx); c != nil {
				c.links.closing(end, writes)
			}
		}),
	)
}

// call is one nibash call's state, reached from the handlers through the context.
type call struct {
	engine  *engine.Engine
	tools   *engine.Context
	session *session
	runner  *interp.Runner
	// names are the caller's named directories; nil when the server passes none.
	names namer
	sink  *sink
	links *links
	logs  *logDirectory
	jobs  map[int]background
	// run is what crediting the changes of files needs of the call.
	run *run
	// mu guards job, groups, system, waitless, waited and change, which a call's stages and a job it turned into share.
	mu sync.Mutex
	// job is set for calls that run a job's statement, and for a call that went on as a job; their processes join it.
	job *job
	// rules are the rule files in force in the directories the call ran commands in, nil for those with none; mu guards them.
	rules map[string]*ruleFile
	// groups are the process groups this call started, for killing them when it ends or the client cancels.
	groups map[int]bool
	// system are the notes on nib commands that ran as the system program with output to the model, in the order they first ran.
	system []string
	// trashed are the absolute paths the call's deleting commands moved to the trash, in order, deleted those they deleted instead as a memory
	// filesystem held them, and disposed those a nib.json calls disposable.
	trashed, deleted, disposed []string
	// judged is what speaks against each disposable folder the call deleted in, "" for nothing, and keptFor the first path of each that went to
	// the trash all the same; mu guards both.
	judged  map[string]string
	keptFor map[string]kept
	// rewritten are the files the call's own sed -i edited, by absolute path, with the tag of the version it read first; mu guards it.
	rewritten map[string]string
	// gone is whether a program ran the system's rm, whose files are in no trash.
	gone bool
	// rows carries the rows nib's own writers send in band through a pipe a nib command reads as bytes.
	rows *rowBand
	// piped are the row commands whose output went through a real program to the model, which an agent is told of once.
	piped []pipe
	// savedPatch is whether the command wrote a git diff to a file, which read's PATH@REV makes needless; an agent is told so once.
	savedPatch bool
	// waitless is the note of a wait that found nothing to wait for while other calls of the agent were running.
	waitless string
	// waited are the jobs the call's waits waited for, which a call that only waits names when its timeout ends it.
	waited []*job
	// origin is the call whose command started this one's, a job's statement; nil for a call of its own.
	origin *call
	// change is the words of the last cd, pushd or popd the call ran, which a failed one's note names.
	change []string
	// halted is set once something ended the call's shell (see stopped), and halting is closed then; exited is set once the shell runs its
	// exit, after which what runs in it is its EXIT trap. mu guards the three.
	halted  *stopped
	halting chan struct{}
	exited  bool
	// traps are what each interpreter of the call does on a signal (see trap.go), by runnerOf; pending are the signals the shell took with a
	// trap that has not run yet, and attention is closed when one comes. mu guards the three.
	traps     map[*interp.Runner]trapTable
	pending   []syscall.Signal
	attention chan struct{}
	// subshell is set for a call that is a shell of its own, a job's statement or a command run with background: true, whose jobs are only
	// those it started; a call of the session's shell knows every job of the session.
	subshell bool
	// waitedIDs are the ids the last wait in each interpreter returned the status of, for wait -p (saveWaited). mu guards it.
	waitedIDs map[*interp.Runner]string
	// steps are the commands the call watches for failing, and failures those that failed, in order; mu guards failures.
	steps    []step
	failures []failedStep
	// commands counts the command line's simple commands, which decides whether its closing line names the one that failed.
	commands int
	// answered is set as the call's answer is made: the jobs it started print to their logs alone from then on.
	answered atomic.Bool
	// fallbacks counts the forms the call handed to a real program, for the log its end writes; mu guards it.
	fallbacks map[fallbackKey]int
	// budget is the memory its programs share with those of the jobs it starts, nil when nothing limits them; unlimitedNote says why a call
	// that has one ran without, and mu guards it.
	budget        *budget
	unlimitedNote string
	// overloadNote is what the call returns with before its end, as the machine is overloaded; only Run's goroutine uses it.
	overloadNote string
	// written is what its ended programs sent to disk, in bytes.
	written atomic.Int64
}

// held is a file the session held a version of before a call: its facts then, and the tag of that version. foreign marks one something
// else was changing as the call began: it already differed from that version, or another running command or job of the session names it.
type held struct {
	facts   engine.Facts
	tag     string
	foreign bool
}

type callKey struct{}

func callOf(ctx context.Context) *call {
	c, _ := ctx.Value(callKey{}).(*call)
	return c
}

func (c *call) started(pgid int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.groups[pgid] = true
	if c.job != nil {
		c.job.add(pgid)
	}
}

// ended notes the end of the program that leads pgid, with its exit status, which its job keeps for wait PID.
func (c *call) ended(pgid, status int) {
	c.mu.Lock()
	delete(c.groups, pgid)
	j := c.job
	c.mu.Unlock()
	if j != nil {
		j.childEnded(pgid, status)
	}
}

// observePaths counts the absolute paths a command line spells toward the directories nib names for the agent: a path given to a real
// program is never printed by nib, yet costs the agent the same characters each time it is typed. Paths the sandbox refuses are left out,
// and so are cd's, which the cd itself counts once it knows where it goes.
func observePaths(file *syntax.File, view namer, refused func(string) bool) {
	if view == nil {
		return
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok && len(call.Args) > 0 && call.Args[0].Lit() == "cd" {
			return false
		}
		if word, ok := node.(*syntax.Word); ok {
			for _, path := range wordPaths(word) {
				if refused == nil || !refused(path) {
					view.Observe(path)
				}
			}
		}
		return true
	})
}

// unknown stands in a word's text for an expansion, whose value is not known before the command runs.
const unknown = 0

// wordPaths are the absolute paths in a word's literal text: runs of characters a path holds as written that start with a slash, at the
// word's start or after a character that ends one, so a path inside code for another program (python -c) counts up to its closing quote,
// while a run that touches an expansion ($HOME/x, /a/$b) is not a path anyone typed.
func wordPaths(word *syntax.Word) []string {
	var text strings.Builder
	var literal func(parts []syntax.WordPart)
	literal = func(parts []syntax.WordPart) {
		for _, part := range parts {
			switch part := part.(type) {
			case *syntax.Lit:
				text.WriteString(part.Value)
			case *syntax.SglQuoted:
				text.WriteString(part.Value)
			case *syntax.DblQuoted:
				literal(part.Parts)
			default:
				text.WriteByte(unknown)
			}
		}
	}
	literal(word.Parts)
	var paths []string
	for _, run := range strings.FieldsFunc(text.String(), func(r rune) bool { return !pathRune(r) }) {
		if strings.HasPrefix(run, "/") && len(run) > 1 && !strings.ContainsAny(run, "$\x00") {
			paths = append(paths, run)
		}
	}
	return paths
}

// pathRune is true for a character a path holds as written in a command; $, ~ and unknown belong to a run so that it is seen whole and refused.
func pathRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("/._-+@%$~", r) || r == unknown
}

// Run runs one nibash call in a fresh interpreter; a command still running at the call's timeout goes on as a job, but a call that only waits
// stops waiting.
func (s *Shell) Run(ctx context.Context, key any, request server.ShellCall, tools *engine.Context) (engine.Result, error) {
	sess := s.session(key)
	view, _ := tools.Names.(namer)
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(request.Command), "")
	if err != nil {
		return engine.Result{Text: fmt.Sprintf("nibash: %v\n[exit 2]", err)}, nil
	}
	if refusal := unrunnable(file, request.Command); refusal != "" {
		return engine.Result{Text: refusal + "\n[exit 2]"}, nil
	}
	written, functions := writtenJobs(file), writtenFunctions(file, request.Command)
	waits := onlyWaits(file)
	timeout := callTimeout(request, waits)
	check := s.checkRules(ctx, sess, file, request, tools, view)
	if check.refusal != "" {
		return engine.Result{Text: check.refusal + "\n[exit 126]"}, nil
	}
	budget, unlimited, err := s.budgetOf(request)
	if err != nil {
		return engine.Result{Text: fmt.Sprintf("nibash: %v\n[exit 2]", err)}, nil
	}
	var refused func(string) bool
	if tools.Sandbox {
		refused = func(path string) bool {
			why, err := tools.Refused(path)
			return err != nil || why != ""
		}
	}
	observePaths(file, view, refused)
	// After the rules judged the command as written, and before it runs in the foreground or as a job.
	guardDirectoryChanges(file)
	reports := append(sess.jobs.finished(s.writes), check.notes...)
	if unlimited != "" {
		reports = append(reports, unlimited)
	}
	runner, err := sess.newRunner(tools.Directory, view, functions)
	if err != nil {
		return engine.Result{}, err
	}
	if request.Background {
		jobs := startJobs(file, written)
		j, err := sess.launch(runner, file, request.Command, tools, view, request.Push, request.Description, nil, budget, jobs, nil, nil)
		if err != nil {
			return engine.Result{}, err
		}
		started := fmt.Sprintf("[job %%%d started; output: %s]", j.id, j.log)
		if request.Push != nil {
			started = fmt.Sprintf("[job %%%d started; output: %s; its end comes to you as a message]", j.id, j.log)
		}
		return engine.Result{Text: strings.Join(append(reports, started), "\n")}, nil
	}
	// Before classify, which renames nib's own commands.
	savedPatch := savesGitPatch(file)
	watched := watchFailures(file)
	jobs, piped := classify(file, written)
	file.Stmts = append([]*syntax.Stmt{startShell()}, file.Stmts...)
	watched.mark()
	bodies := heredocs(file)
	before := map[string]held{}
	others := sess.runningCommands()
	for _, path := range s.engine.Held(tools) {
		if facts, ok := engine.Stat(path); ok {
			if latest := s.engine.Latest(tools, path); latest != nil {
				base := filepath.Base(path)
				foreign := slices.ContainsFunc(others, func(command string) bool { return strings.Contains(command, base) }) ||
					s.engine.Drifted(tools, path, facts)
				foreign = sess.changing(path, foreign, time.Unix(0, facts.MTime))
				before[path] = held{facts, latest.Tag, foreign}
			}
		}
	}
	// The call's own copy of the tools, as the run may outlive the request when it goes on as a job.
	callTools := *tools
	c := &call{engine: s.engine, tools: &callTools, session: sess, runner: runner, names: view, sink: &sink{logs: s.logs, printed: s.printed}, links: &links{}, logs: s.logs, jobs: jobs, groups: map[int]bool{}, run: newRun(nil), piped: piped, savedPatch: savedPatch, steps: watched.steps, commands: watched.commands, budget: budget}
	s.register(c)
	budget.join(c)
	// A call that goes on as a job ends with it.
	defer func() {
		c.mu.Lock()
		detached := c.job != nil
		c.mu.Unlock()
		if !detached {
			c.end()
		}
		c.sink.drop()
	}()
	sess.track(c, request)
	defer func() { sess.untrack(c) }()
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		return engine.Result{}, err
	}
	if err := interp.StdIO(devnull, c.sink, c.sink)(runner); err != nil {
		devnull.Close()
		return engine.Result{}, err
	}
	// The run is not tied to the request: the client cancelling stops it only while the call still waits for it.
	runCtx, cancel := context.WithCancel(context.WithValue(context.WithoutCancel(ctx), callKey{}, c))
	callTools.Ctx = runCtx
	done := make(chan error, 1)
	go func() {
		defer devnull.Close()
		defer func() {
			if r := recover(); r != nil {
				fmt.Fprintf(os.Stderr, "nib: internal error in nibash: %v\n%s", r, debug.Stack())
				done <- fmt.Errorf("internal error (%v); please report the command", r)
			}
		}()
		done <- runner.Run(runCtx, file)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	stop := c.stopping()
	began := time.Now()
	looks, breaks, unwatch := s.overload.watch(tools.Session)
	defer unwatch()
wait:
	for {
		select {
		case err = <-done:
			break wait
		case <-ctx.Done():
			if errors.Is(context.Cause(ctx), server.ErrEnding) {
				// Whoever ends nib may not wait for a program that ignores SIGTERM as a cancelled call does.
				go c.killAll()
			}
			cancel()
			err = <-done
			break wait
		case <-timer.C:
			if waits {
				return s.stopWaiting(ctx, c, request, timeout, cancel, done, before, bodies, reports)
			}
			return s.detach(ctx, c, request, fmt.Sprintf("nibash: still running after %s; it goes on as job", timeout), cancel, done, before, bodies, reports)
		case <-looks:
			note, ok := breaks()
			if !ok {
				continue
			}
			c.overloadNote = note
			// Measuring took a moment, in which the call may have ended.
			select {
			case err = <-done:
				break wait
			default:
			}
			ran := time.Since(began).Round(time.Second)
			if waits {
				return s.stopWaiting(ctx, c, request, ran, cancel, done, before, bodies, reports)
			}
			return s.detach(ctx, c, request, fmt.Sprintf("nibash: still running after %s on an overloaded machine; it goes on as job", ran), cancel, done, before, bodies, reports)
		case <-stop:
			stop = nil
			// A kill from elsewhere ended the shell while its programs run: bash's would be gone, and them orphaned, so the call returns now.
			if h := c.halt(); h != nil && h.elsewhere && c.runsPrograms() {
				return s.detach(ctx, c, request, h.reason+", so nothing after it ran; what it still runs goes on as job", cancel, done, before, bodies, reports, c.exitLabel(h.status))
			}
		}
	}
	cancel()
	c.killAll()
	status := 0
	var tail []string
	note, err := c.haltNote(err)
	if note != "" {
		tail = append(tail, note)
	}
	var exit interp.ExitStatus
	switch {
	case errors.As(err, &exit):
		status = int(exit)
	case err != nil && ctx.Err() == nil:
		fmt.Fprintf(c.sink, "nibash: %v\n", err)
		status = 1
	}
	c.answered.Store(true)
	tail = append(tail, c.jobsRunningOn()...)
	callTools.Ctx = ctx
	failed := c.failureNote(status)
	text := c.sink.render(s.engine, &callTools, s.logs, decision{decider: s.decider, summarizer: s.activeSummarizer(), recall: s.recall, command: request.Command, purpose: purpose(request.Description), expect: purpose(request.Expect), exit: status, failed: failed != ""})
	if failed != "" {
		tail = append(tail, failed)
	}
	if status != 0 {
		tail = append(tail, c.exitLabel(status))
	}
	return c.result(reports, text, tail, before, bodies), nil
}

// callTimeout is how long a call runs before its timeout: what it asked for, up to maxTimeout, else defaultTimeout, or maxTimeout for a call
// that only waits, which a shorter one would only end early.
func callTimeout(request server.ShellCall, waits bool) time.Duration {
	switch {
	case request.Timeout != nil:
		return min(time.Duration(*request.Timeout)*time.Millisecond, maxTimeout)
	case waits:
		return maxTimeout
	}
	return defaultTimeout
}

// onlyWaits says whether every statement of file is a plain wait.
func onlyWaits(file *syntax.File) bool {
	if len(file.Stmts) == 0 {
		return false
	}
	for _, s := range file.Stmts {
		call, ok := s.Cmd.(*syntax.CallExpr)
		if !ok || s.Background || s.Coprocess || s.Negated || len(call.Assigns) > 0 || len(call.Args) == 0 {
			return false
		}
		if name, ok := wordLiteral(call.Args[0]); !ok || name != "wait" {
			return false
		}
	}
	return true
}

// stopWaiting ends a call that only waits at its timeout instead of turning it into a job, which would only wait for other jobs: the call
// returns what it printed and names the jobs it waited for that still run, which go on.
func (s *Shell) stopWaiting(ctx context.Context, c *call, request server.ShellCall, timeout time.Duration, cancel context.CancelFunc, done <-chan error, before map[string]held, bodies []string, reports []string) (engine.Result, error) {
	cancel()
	<-done
	c.killAll()
	c.tools.Ctx = ctx
	text := c.sink.render(s.engine, c.tools, s.logs, decision{decider: s.decider, summarizer: s.activeSummarizer(), recall: s.recall, command: request.Command, purpose: purpose(request.Description), expect: purpose(request.Expect), timedOut: true})
	c.mu.Lock()
	waited := slices.Clone(c.waited)
	c.mu.Unlock()
	var specs []string
	for _, j := range waited {
		if spec := fmt.Sprintf("%%%d", j.id); j.running() && !slices.Contains(specs, spec) {
			specs = append(specs, spec)
		}
	}
	var tail []string
	switch len(specs) {
	case 0:
	case 1:
		tail = append(tail, fmt.Sprintf("[job %s still running after %s; wait %s again]", specs[0], timeout, specs[0]))
	default:
		tail = append(tail, fmt.Sprintf("[jobs %s still running after %s; wait %s again]", strings.Join(specs, ", "), timeout, strings.Join(specs, " ")))
	}
	return c.result(reports, text, tail, before, bodies), nil
}

// detach turns a call still running into a job, at its timeout or when a kill ended its shell while its programs ran: the call returns the
// output so far, and the job's log gets all of it, that output included, while the run goes on; with a way to reach the agent, the job's end
// is pushed to it. lead begins the closing line, which goes on with the job's spec, and closing lines follow it.
func (s *Shell) detach(ctx context.Context, c *call, request server.ShellCall, lead string, cancel context.CancelFunc, done <-chan error, before map[string]held, bodies []string, reports []string, closing ...string) (engine.Result, error) {
	// The job carries on the call's command, so it keeps the call's start.
	started := time.Now()
	if was, ok := c.session.untrack(c); ok {
		started = was.started
	}
	j, out, err := c.session.jobs.open(s.logs, request.Command, cancel, started)
	if err != nil {
		// Without a log the run cannot go on unseen, so it ends as a call would on cancellation.
		cancel()
		<-done
		c.killAll()
		return engine.Result{}, err
	}
	c.adopt(j)
	j.attach(c)
	j.push, j.purpose = request.Push, request.Description
	j.shown = c.sink.detach(out)
	go func() {
		err := <-done
		cancel()
		c.killAll()
		j.wrote = c.written.Load()
		j.finish(c.jobError(err, out), out)
		c.end()
		j.release()
		s.pushEnd(c.session, j)
	}()
	// The output so far renders under the request's context; what runs on must not see it cancelled when the request ends.
	rendering := *c.tools
	rendering.Ctx = ctx
	text := c.sink.render(s.engine, &rendering, s.logs, decision{decider: s.decider, summarizer: s.activeSummarizer(), recall: s.recall, command: request.Command, purpose: purpose(request.Description), expect: purpose(request.Expect), timedOut: true})
	next := fmt.Sprintf("wait %%%d or kill %%%d", j.id, j.id)
	if request.Push != nil {
		next = fmt.Sprintf("its end comes to you as a message; kill %%%d stops it", j.id)
	}
	tail := append([]string{fmt.Sprintf("[%s %%%d, output: %s; %s]", lead, j.id, j.log, next)}, closing...)
	return c.result(reports, text, tail, before, bodies), nil
}

// result joins the finished jobs' reports, the output and the closing lines with the files the command changed so far.
func (c *call) result(reports []string, text string, tail []string, before map[string]held, bodies []string) engine.Result {
	if changed := c.changed(before, bodies); changed != "" {
		tail = append(tail, changed)
	}
	parts := reports
	if text != "" {
		parts = append(parts, text)
	}
	if c.sink != nil && c.sink.nul {
		parts = append(parts, nulNote)
	}
	c.mu.Lock()
	parts = append(parts, c.system...)
	if c.unlimitedNote != "" {
		parts = append(parts, c.unlimitedNote)
	}
	if c.waitless != "" {
		parts = append(parts, c.waitless)
	}
	c.mu.Unlock()
	if note := c.pipedNote(); note != "" {
		parts = append(parts, note)
	}
	if c.savedPatch && c.engine.Store.Teach(c.tools.Session, "path-at-rev") {
		parts = append(parts, revisionLesson)
	}
	if note := c.trashNote(); note != "" {
		parts = append(parts, note)
	}
	parts = append(parts, c.writesNotes()...)
	if note := cmp.Or(c.overloadNote, c.session.shell.overload.note(c.tools.Session)); note != "" {
		parts = append(parts, note)
	}
	parts = append(parts, tail...)
	if len(parts) == 0 {
		return engine.Result{Text: "(no output)"}
	}
	return engine.Result{Text: strings.Join(parts, "\n")}
}

// adopt makes j the job of this call's processes, those it started already included.
func (c *call) adopt(j *job) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.job = j
	for pgid := range c.groups {
		j.add(pgid)
	}
}

const (
	// changedLines is the most lines a program may change in a file the agent saw for the change to show as rows; past it only counts show.
	changedLines = 10
	// changedRows caps the rows of all changed files one command shows; a file past it shows its counts.
	changedRows = 30
	// changedNamed is how many changed files the agent never saw a line of a call names; it counts the rest.
	changedNamed = 10
)

// changed lists the files the command created or changed: those the session held versions of, and those it wrote through a redirect.
// A held file something else was already changing is left out unless the command redirected to it, since its change need not be the
// command's. A change nib cannot credit to the command (see own) is listed apart, with its counts and no rows, as one that happened while
// it ran. Files in the temp folder the agent never read or wrote a line of are counted, not named. A file holding exactly a
// here-document's text is recorded with every line known, since the model typed it.
func (c *call) changed(before map[string]held, bodies []string) string {
	type candidate struct {
		created bool
		was     string
	}
	paths := map[string]candidate{}
	for path, h := range before {
		if now, ok := engine.Stat(path); !h.foreign && (!ok || now != h.facts) {
			paths[path] = candidate{was: h.tag}
		}
	}
	c.mu.Lock()
	inPlace := maps.Clone(c.rewritten)
	c.mu.Unlock()
	written := c.run.wrotes()
	// rewritten are the files of inPlace by their canonical paths.
	rewritten := map[string]string{}
	for path, existed := range written {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		found := paths[real]
		if h, ok := before[real]; ok {
			found.was = h.tag
		}
		if was, ok := inPlace[path]; ok {
			rewritten[real] = was
			if found.was == "" {
				found.was = was
			}
		}
		found.created = found.created || !existed
		paths[real] = found
	}
	sorted := make([]string, 0, len(paths))
	for path := range paths {
		sorted = append(sorted, path)
	}
	slices.Sort(sorted)
	var listed, while, blocks []string
	var tempNew, tempChanged int
	temp := tempFolder()
	budget := changedRows
	// more are the changed files beyond those the call names, of which the agent never saw a line.
	named, more := 0, engine.Change{}
	unnamed := 0
	for _, path := range sorted {
		if strings.HasPrefix(path, "/dev/") || strings.HasPrefix(path, "/proc/") {
			continue
		}
		found := paths[path]
		edited := rewritten[path]
		mine := c.own(path)
		data, err := os.ReadFile(path)
		if err != nil {
			if found.was != "" {
				gone := " (deleted)"
				if c.wasTrashed(path) {
					gone = " (in the trash)"
				}
				if mine {
					listed = append(listed, c.tools.Display(path)+gone)
				} else {
					while = append(while, c.tools.Display(path)+gone)
				}
			}
			continue
		}
		typed := mine && slices.Contains(bodies, string(data))
		view, ok := c.engine.Snapshot(c.tools, path, typed)
		if !ok {
			continue
		}
		entry := fmt.Sprintf("%s#%s", c.tools.Display(path), view.Tag)
		if !mine {
			if found.was != "" && found.was != view.Tag {
				if change := c.engine.Changed(c.tools, path, found.was, view, -1, 0, nil, false); change.Counted {
					entry += fmt.Sprintf(" (was #%s, +%d -%d)", found.was, change.Added, change.Removed)
				} else {
					entry += fmt.Sprintf(" (was #%s)", found.was)
				}
			} else if found.was == "" {
				entry += " (written)"
			} else {
				continue
			}
			while = append(while, entry)
			continue
		}
		if c.scratch(path, temp) && !c.shown(path) && (found.created || found.was != view.Tag) {
			if found.created {
				tempNew++
			} else {
				tempChanged++
			}
			continue
		}
		if found.was != "" && found.was != view.Tag && !found.created && !c.shown(path) {
			if named++; named > changedNamed {
				change := c.engine.Changed(c.tools, path, found.was, view, -1, 0, nil, false)
				unnamed++
				more.Added, more.Removed = more.Added+change.Added, more.Removed+change.Removed
				continue
			}
		}
		switch {
		case found.created:
			entry += " (new)"
		case found.was != "" && found.was != view.Tag:
			change := c.engine.Changed(c.tools, path, found.was, view, changedLines, budget, bodies, edited != "")
			if !change.Counted {
				entry += fmt.Sprintf(" (was #%s)", found.was)
				break
			}
			entry += fmt.Sprintf(" (was #%s, +%d -%d)", found.was, change.Added, change.Removed)
			if len(change.Rows) > 0 {
				budget -= len(change.Rows)
				blocks = append(blocks, fmt.Sprintf("[%s#%s]", c.tools.Display(path), view.Tag), strings.Join(change.Rows, "\n"))
			}
		case found.was == "":
			entry += " (written)"
		default:
			continue
		}
		listed = append(listed, entry)
	}
	var notes []string
	if tempNew > 0 {
		listed = append(listed, countOf(tempNew, "new file")+" in the temp folder")
	}
	if tempChanged > 0 {
		listed = append(listed, countOf(tempChanged, "changed file")+" in the temp folder")
	}
	if unnamed > 0 {
		listed = append(listed, fmt.Sprintf("%s more (+%d -%d in all)", countOf(unnamed, "file"), more.Added, more.Removed))
	}
	if len(listed) > 0 {
		notes = append(notes, "[changed by this command: "+strings.Join(listed, ", ")+"]")
		notes = append(notes, blocks...)
	}
	if len(while) > 0 {
		notes = append(notes, "[changed while this command ran, by it or another writer: "+strings.Join(while, ", ")+"]")
	}
	return strings.Join(notes, "\n")
}

// tempFolder is the system's temp folder, canonical, or "" when it cannot be resolved.
func tempFolder() string {
	folder, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return ""
	}
	return folder
}

// scratch reports whether path lies in the temp folder but outside the server's directory, which a project in the temp folder still is.
func (c *call) scratch(path, temp string) bool {
	if temp == "" || !strings.HasPrefix(path, temp+string(filepath.Separator)) {
		return false
	}
	project, err := filepath.EvalSymlinks(c.tools.Directory)
	return err != nil || !strings.HasPrefix(path, project+string(filepath.Separator))
}

// shown reports whether the agent was shown or wrote any line of any version of path this session holds.
func (c *call) shown(path string) bool {
	for _, version := range c.engine.Store.Versions(c.tools.Session, path) {
		if len(version.Seen) > 0 || len(version.Known) > 0 {
			return true
		}
	}
	return false
}

// countOf is n of thing, plural when n is not one.
func countOf(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}
