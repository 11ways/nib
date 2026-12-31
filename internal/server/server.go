// Package server exposes nib's engine and nibash as MCP tools over stdio.
package server

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/hookstate"
	"github.com/11ways/nib/internal/names"
	"github.com/11ways/nib/internal/opencode"
	"github.com/11ways/nib/internal/providers"
)

// Options configure a server. ConfirmOutsideRoots asks the user through elicitation before writing outside the client's roots; Sandbox refuses
// every path outside them; Shell offers nibash.
type Options struct {
	Directory           string
	Session             string
	ConfirmOutsideRoots bool
	Sandbox             bool
	Shell               Shell
	Names               *names.Table
	Version             string
	// Engine is shared with the shell, whose own commands record what they show; nil makes a new one.
	Engine *engine.Engine
	// Agent is the Claude Code subagent making a call, from the call's tool_use id and the record nib's hook filed under it; the zero Agent is
	// the main agent. Nil, or no id, keeps one agent per client unless the client names its sessions itself.
	Agent func(toolUse string) hookstate.Agent
	// Origin is where an OpenCode session comes from, a fork or a subagent's child session, asked once per session, on the first call nib
	// sees from it; nil, or ok false, starts every session on its own.
	Origin func(session string) (origin opencode.Origin, ok bool)
	// Dropped is what nib's hook filed for a Claude Code call: the latest moment the calling agent's context was compacted or cleared, zero
	// for never, and the Claude Code session it belongs to; known is false when the hook could not tell. Nil, or not known, never shows held
	// markers and keeps nothing an agent saw past the server.
	Dropped func(toolUse string) (dropped time.Time, known bool, session string)
	// Compacted is the latest moment OpenCode compacted a session, zero for never; ok is false when it cannot be told. Nil never shows held
	// markers to OpenCode sessions.
	Compacted func(session string) (compacted time.Time, ok bool)
	// Providers are the programs whose tools nib offers as its own, as NAME_TOOL.
	Providers []*providers.Provider
	// Channel is whether the session was started naming this server in a Claude Code channel option (ChannelOn), which lets nibash tell the
	// main agent a job's end on its own.
	Channel bool
	// NamesFile, when set, turns on naming the directories an agent's paths keep running through, and keeps the names agents get there
	// for the next server of Names.Base.
	NamesFile string
	// Alerts are what went wrong as this server started, such as a provider that did not.
	Alerts []Alert
	// Restarted says what became of the server this one took the place of, and what was lost with it; "" for a session's first.
	Restarted string
	// Hooked is whether nib's hook should be telling this server of the session's tool calls, as it is under Claude Code with the session's
	// socket listening.
	Hooked bool
	// RefusalLog is the file each refused call of nib's own tools is logged in, for nib stats tools; "" logs none.
	RefusalLog string
	// NamesKept, when set, is the private folder where the names each agent with a lasting key got are kept across server restarts.
	NamesKept string
	// Excludes gives the globs of the CLAUDE.md files the user keeps from the agent, which no answer adds or names; nil for none.
	Excludes func() []string
}

// Shell is the nibash side of the server; nil offers no shell.
type Shell interface {
	// Description is the nibash tool's description.
	Description() string
	// Expects says whether a model reads a call's expect argument, which is offered only then.
	Expects() bool
	// Memory is what the programs of a call may hold together unless the call asks for another amount, as its memory argument writes it; ""
	// where nothing limits them, and the argument is not offered.
	Memory() string
	// Hint is a line for the server instructions of a server in directory, "" when none applies.
	Hint(directory string) string
	// Run executes one nibash call for the agent under key, one per agent of a client; jobs it starts stay with that key.
	Run(ctx context.Context, key any, call ShellCall, tools *engine.Context) (engine.Result, error)
	// ReadLog reads files for what the agent under key expects of them, as plain lines shaped the way long output is.
	ReadLog(ctx context.Context, key any, paths []string, expect string, tools *engine.Context) (engine.Result, error)
	// Close kills the jobs under key and forgets it.
	Close(key any)
	// Status is what runs under the keys owns names an agent for, with the last tail lines of each one's output.
	Status(owns func(key any) (agent string, ok bool), tail int) ShellStatus
	// SetSummaries turns the summaries of long output on or off for this server.
	SetSummaries(on bool)
	// Shape is what nibash shows of the log at path, another tool's run of command with description, ended with exit; the path is judged as
	// a read's is, and the lines it shows count as every agent's skim of the log.
	Shape(ctx context.Context, path, command, description string, exit int, tools *engine.Context) (string, error)
	// ShapeFind selects or summarizes a complete file listing within limit; empty means use the engine's compact listing.
	ShapeFind(ctx context.Context, lines []string, expect string, limit int) string
}

// ShellStatus is what nibash runs for one client: the commands still in their call and the jobs, oldest first.
type ShellStatus struct {
	Commands []RunningCommand `json:"commands"`
	Jobs     []ShellJob       `json:"jobs"`
	// Restore answers the restore asked for, and the views the lists asked for; the rest is left out.
	Restore *Restored   `json:"restore,omitempty"`
	Trash   *TrashView  `json:"trash,omitempty"`
	Tokens  *TokensView `json:"tokens,omitempty"`
	Names   *NamesView  `json:"names,omitempty"`
	Seen    *SeenView   `json:"seen,omitempty"`
	// Models are the decision and summary models being asked now, and the nib shape requests being shaped; Summaries whether summaries are
	// on.
	Models    []ModelCall   `json:"models,omitempty"`
	Summaries *SummaryState `json:"summaries,omitempty"`
	// Calls are the hosted providers' tool calls running now, which a program outside nib may take long to answer.
	Calls []Flight `json:"calls,omitempty"`
	// Alerts are what the user should know is wrong with nib itself, which agents only ever see a part of.
	Alerts []Alert `json:"alerts,omitempty"`
}

// AlertModel begins the ids of alerts about a model that is refused.
const AlertModel = "model:"

// RunningCommand is a nibash call still running; times are Unix milliseconds.
type RunningCommand struct {
	Agent       string   `json:"agent"`
	Command     string   `json:"command"`
	Description string   `json:"description,omitempty"`
	Started     int64    `json:"started"`
	Tail        []string `json:"tail,omitempty"`
}

// ShellJob is a job, running or ended; Exit and Ended are set once it ended.
type ShellJob struct {
	ID      int      `json:"id"`
	Agent   string   `json:"agent"`
	Command string   `json:"command"`
	Started int64    `json:"started"`
	Ended   int64    `json:"ended,omitempty"`
	Running bool     `json:"running"`
	Exit    *int     `json:"exit,omitempty"`
	Log     string   `json:"log"`
	Tail    []string `json:"tail,omitempty"`
}

// ShellCall is one nibash call's arguments.
type ShellCall struct {
	Command     string
	Description string
	Expect      string
	Timeout     *int
	Background  bool
	// Memory is what the call's programs may hold together, a size like 8G; "" leaves it to the shell.
	Memory string
	// Push, when set, puts a message in the calling agent's conversation on its own, waking it; nil when nothing reaches that agent.
	Push func(content string, meta map[string]string) error
}

// session is per-client state: its roots, cached until the client says they changed, the directories the user approved writing to, the
// calls paused to ask the client, under the request state it sends back, and the agents that called nibash.
type session struct {
	mu         sync.Mutex
	roots      []string
	known      bool
	generation int
	approved   map[string]bool
	paused     map[string]paused
	order      []string
	// shells are the subagents that called nibash, whose jobs end with the connection; the main agent's are not among them.
	shells []string
	// usage is what this client's calls returned and which of them run.
	usage usageLog
}

// paused is a paused call's answers so far and the agent making it, with its worktree, whose record the first round took.
type paused struct {
	answers  mcp.InputResponseMap
	agent    string
	worktree string
	markers  bool
	hooked   bool
	told     []string
}

// pausedLimit bounds the paused calls a session remembers; a client that never sends one again leaves it to be dropped.
const pausedLimit = 16

// shellKey is the nibash shell of one agent of one client; agent "" is the main agent.
type shellKey struct {
	session *mcp.ServerSession
	agent   string
}

// An agent is named by how its client tells it apart, and that name is also its engine session; "" is the client's main agent.
const (
	// claudeAgent names a Claude Code subagent by the agent id nib's hook filed for its call.
	claudeAgent = "agent:"
	// openCodeSession names an OpenCode session, a subagent's child session included, by the session id OpenCode sends in _meta.
	openCodeSession = "opencode:"
	// claudeSession names a Claude Code session's main agent across server restarts, by the session id nib's hook files with each call.
	claudeSession = "claude:"
)

// Server is nib's MCP server.
type Server struct {
	*mcp.Server
	options  Options
	program  executable
	engine   *engine.Engine
	mu       sync.Mutex
	sessions map[*mcp.ServerSession]*session
	// leaving are the clients being forgotten, which Close waits for: the process ends after it, and what is not killed by then runs on.
	leaving sync.WaitGroup
	// seeding is held while an agent starts, a fork being given its parent's state, so none of its calls runs before that is done.
	seeding sync.Mutex
	// started are the agents started already, which happens once, on the first call nib sees from each.
	started map[string]bool
	// children are the agents started from a known parent; greeted are the subagents told their directory and names on their first call.
	children, greeted map[string]bool
	// last is each agent's latest call, its tool and arguments, by engine session: the same call sent again at once prints held rows whole.
	last map[string]string
	// toldRestart are the agents that were told of Options.Restarted.
	toldRestart map[string]bool
	// defined are the named directories agents defined with nibash's hash -d.
	defined *names.Defined
	// shapes is what the nib shape requests this server answered returned.
	shapes usageLog
	// channel is where channel messages go out, nil without Options.Channel.
	channel *channel
	// activity is what the server knows of the session's work, which the timers wait on.
	activity *activity
	// memory gives back what calls worked with, some time after they end.
	memory *givingBack
	// refusals logs the refused calls.
	refusals refusals
	// takes are the arguments each of nib's own tools takes, by tool; a hosted provider judges its own.
	takes map[string][]string
	// ending is done once Run was told to end, which end does.
	ending context.Context
	end    context.CancelFunc
}

// originDepth bounds how far up a chain of OpenCode sessions that never called nib a session's start goes to start them first.
const originDepth = 8

// origin is where a subagent starts from: its parent agent, whether it is a fork, which starts with the parent's conversation, and the first
// moment the parent's work may be missing from what it was given, zero when that is not known.
type origin struct {
	parent string
	fork   bool
	at     time.Time
}

// Instructions are the server instructions for these options: the tool guidance, then the named directories that fit.
func Instructions(options Options) string {
	text := toolInstructions
	if options.Shell != nil {
		text = shellInstructions
	}
	text += "\n" + folderLine
	if len(options.Providers) > 0 {
		var names []string
		for _, p := range options.Providers {
			names = append(names, p.Name+"_*")
		}
		text += "\n" + fmt.Sprintf(providersLine, strings.Join(names, ", "))
	}
	if options.Shell != nil {
		if hint := options.Shell.Hint(options.Directory); hint != "" {
			text += "\n" + hint
		}
	}
	shell := options.Shell != nil
	if options.Names == nil || len(options.Names.Entries) == 0 {
		return text + named(nil, shell)
	}
	lines := options.Names.Lines(instructionLimit - len(text) - len(named([]string{""}, shell)))
	options.Names.Keep(lines)
	return text + named(lines, shell)
}

// named is what an agent is told of its named directories after its other guidance: one line each, and with nibash how to add one.
func named(lines []string, shell bool) string {
	text := ""
	if len(lines) > 0 {
		text = "\n" + namedHeader + "\n" + strings.Join(lines, "\n")
	}
	if shell {
		text += "\n" + namedHint
	}
	return text
}

// New builds the server.
func New(options Options) *Server {
	e := options.Engine
	if e == nil {
		e = engine.New()
	}
	s := &Server{options: options, program: runningProgram(), engine: e, sessions: map[*mcp.ServerSession]*session{}, started: map[string]bool{}, children: map[string]bool{}, greeted: map[string]bool{}, last: map[string]string{}, toldRestart: map[string]bool{}, defined: names.NewDefined(), activity: newActivity(), memory: newGivingBack(), refusals: refusals{log: options.RefusalLog}}
	s.ending, s.end = context.WithCancel(context.Background())
	if options.NamesFile != "" && options.Names != nil {
		s.defined.Automatic(options.NamesFile, options.Names.Base)
		s.defined.Ignored = engine.Ignored
	}
	if options.NamesKept != "" {
		s.defined.Keep(options.NamesKept)
	}
	instructions := Instructions(options)
	capabilities := &mcp.ServerCapabilities{}
	var versions []string
	if options.Channel {
		s.channel = &channel{}
		capabilities.Experimental = map[string]any{channelCapability: map[string]any{}}
		versions = channelVersions()
	}
	s.Server = mcp.NewServer(&mcp.Implementation{Name: "nib", Version: options.Version}, &mcp.ServerOptions{
		Instructions:              instructions,
		Capabilities:              capabilities,
		SupportedProtocolVersions: versions,
		RootsListChangedHandler: func(ctx context.Context, request *mcp.RootsListChangedRequest) {
			state := s.state(request.Session)
			state.mu.Lock()
			state.known = false
			state.generation++
			state.mu.Unlock()
		},
	})
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	destructive := true
	writes := &mcp.ToolAnnotations{DestructiveHint: &destructive}
	// Claude Code loads these into each session and finds the others, a provider's and nibash_status, when a search asks for them; the same
	// key on the whole server would load them all.
	always := mcp.Meta{"anthropic/alwaysLoad": true}
	s.takes = map[string][]string{}
	own := func(tool *mcp.Tool, schema string, run action, writes bool) {
		tool.InputSchema = json.RawMessage(schema)
		s.takes[tool.Name] = taken(schema)
		s.AddTool(tool, s.handle(run, writes))
	}
	own(&mcp.Tool{Name: "read", Description: readDescription, Annotations: readOnly, Meta: always}, readSchema, s.read, false)
	own(&mcp.Tool{Name: "grep", Description: grepDescription, Annotations: readOnly, Meta: always}, grepSchema, s.grep, false)
	own(&mcp.Tool{Name: "find", Description: findDescription, Annotations: readOnly, Meta: always}, findSchema(options.Shell != nil && options.Shell.Expects()), s.find, false)
	own(&mcp.Tool{Name: "edit", Description: EditDescription, Annotations: writes, Meta: always}, editSchema, s.edit, true)
	own(&mcp.Tool{Name: "write", Description: writeDescription, Annotations: writes, Meta: always}, writeSchema, s.write, true)
	if options.Shell != nil {
		own(&mcp.Tool{Name: "nibash", Description: options.Shell.Description(), Annotations: writes, Meta: always}, nibashSchema(options.Shell.Expects(), options.Shell.Memory()), s.nibash, false)
		own(&mcp.Tool{Name: "nibash_status", Description: statusDescription, Annotations: readOnly}, statusSchema, s.nibashStatus, false)
		own(&mcp.Tool{Name: engine.Skim, Description: skimDescription, Annotations: readOnly, Meta: always}, skimSchema, s.skim, false)
	}
	if options.Channel {
		own(&mcp.Tool{Name: timerTool, Description: timerDescription, Meta: always}, timerSchema, s.timer, false)
	}
	for _, p := range options.Providers {
		for _, tool := range p.Tools {
			s.AddTool(&mcp.Tool{Name: p.Name + "_" + tool.Name, Title: tool.Title, Description: tool.Description, InputSchema: tool.InputSchema, Annotations: tool.Annotations}, s.handle(s.hosted(p, tool.Name), false))
		}
	}
	return s
}

// Close ends every session's shells and writes what agents saw that is kept past the server.
func (s *Server) Close() {
	s.mu.Lock()
	keys := slices.Collect(maps.Keys(s.sessions))
	s.mu.Unlock()
	for _, key := range keys {
		s.forget(key)
	}
	s.leaving.Wait()
	s.activity.close()
	s.refusals.close()
	s.engine.Store.Flush()
}

// forget ends a client's shells, its subagents' too, and drops its state.
func (s *Server) forget(key *mcp.ServerSession) {
	s.mu.Lock()
	state := s.sessions[key]
	delete(s.sessions, key)
	if state != nil {
		s.leaving.Add(1)
		defer s.leaving.Done()
	}
	s.mu.Unlock()
	if state == nil || s.options.Shell == nil {
		return
	}
	state.mu.Lock()
	agents := append([]string{""}, state.shells...)
	state.mu.Unlock()
	for _, agent := range agents {
		s.options.Shell.Close(shellKey{key, agent})
	}
}

// state is a client's state, made on first use; it is forgotten when the client's connection ends.
func (s *Server) state(key *mcp.ServerSession) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.sessions[key]
	if state == nil {
		state = &session{approved: map[string]bool{}, paused: map[string]paused{}}
		s.sessions[key] = state
		go func() {
			_ = key.Wait()
			s.forget(key)
		}()
	}
	return state
}

// shell is the key of the calling agent's nibash jobs. Making the client's state here also makes sure its jobs end with its connection; they
// never end sooner, however many subagents come and go.
func (s *Server) shell(c *call) shellKey {
	state := s.state(c.key)
	if c.agent == "" {
		return shellKey{c.key, ""}
	}
	state.mu.Lock()
	if !slices.Contains(state.shells, c.agent) {
		state.shells = append(state.shells, c.agent)
	}
	state.mu.Unlock()
	return shellKey{c.key, c.agent}
}

// call is one tool call's exchange with its client: the agent making it, the worktree it works in ("" for the server's directory), whether
// this is its first call as a subagent, whether rows it already holds may print as held markers, whether nib's hook filed the call, and
// the answers it carries, from this round and the earlier rounds of the same call.
type call struct {
	key      *mcp.ServerSession
	agent    string
	worktree string
	first    bool
	markers  bool
	hooked   bool
	answers  mcp.InputResponseMap
	// told is what the call tells the agent once, which an earlier round of it had for its answer.
	told []string
}

// question is what a paused call asks the client, under an id its answer comes back with.
type question struct {
	id      string
	request mcp.InputRequest
}

// open starts a call with the agent making it and the answers it brings: those of its earlier rounds, kept under its request state with the
// agent the first round found, and this round's. An agent's first call starts it first.
func (s *Server) open(request *mcp.CallToolRequest) *call {
	c := &call{key: request.Session, answers: mcp.InputResponseMap{}}
	resumed := false
	if token := request.Params.RequestState; token != "" {
		state := s.state(request.Session)
		state.mu.Lock()
		if earlier, ok := state.paused[token]; ok {
			maps.Copy(c.answers, earlier.answers)
			c.agent, c.worktree, c.markers, c.hooked, c.told, resumed = earlier.agent, earlier.worktree, earlier.markers, earlier.hooked, earlier.told, true
			delete(state.paused, token)
			state.order = slices.DeleteFunc(state.order, func(t string) bool { return t == token })
		}
		state.mu.Unlock()
	}
	if !resumed {
		var from *origin
		c.agent, from, c.worktree = s.identify(request)
		known, dropped, lasting := s.dropped(request, c.agent)
		if lasting != "" {
			s.engine.Store.Persist(s.engineSession(c.agent), lasting)
			s.defined.Persist(s.engineSession(c.agent), lasting)
		}
		s.seeding.Lock()
		s.start(c.key, c.agent, from, originDepth)
		// After the start, so a fork drops what its parent had been shown before a compaction it inherited too. A subagent is greeted again,
		// as its first call's greeting went with the rest.
		forgot := !dropped.IsZero() && s.engine.Store.Forget(s.engineSession(c.agent), dropped)
		if forgot {
			s.defined.Forget(s.engineSession(c.agent), dropped)
		}
		greets := c.agent != "" && (strings.HasPrefix(c.agent, claudeAgent) || s.children[c.agent])
		if greets && (!s.greeted[c.agent] || forgot) {
			s.greeted[c.agent], c.first = true, true
		}
		s.seeding.Unlock()
		c.markers = known && !s.repeated(c.agent, request)
		c.hooked = known
	}
	maps.Copy(c.answers, request.Params.InputResponses)
	return c
}

// greeting starts a subagent's first call: subagents are not given the server instructions, so this is where one learns where it works and
// which named directories it has.
func (s *Server) greeting(c *call) string {
	var text string
	switch pinned := s.pinned(c); {
	case pinned != "":
		text = fmt.Sprintf("You work in %s, where the agent that started you keeps its calls (cd --keep): relative paths in every nib tool mean it, and nibash calls start there.", pinned)
	case c.worktree != "":
		text = fmt.Sprintf("You work in your worktree %s: relative paths in every nib tool mean it, and nibash calls start there.", c.worktree)
	}
	view := s.options.Names.For(s.defined, s.engineSession(c.agent)).In(c.worktree)
	table := &names.Table{Base: s.directory(c), Entries: view.Entries()}
	if base, err := filepath.EvalSymlinks(table.Base); err == nil {
		table.Base = base
	}
	shell := s.options.Shell != nil
	lines := table.Lines(instructionLimit - len(text) - len(named([]string{""}, shell)))
	s.defined.Told(s.engineSession(c.agent), lines)
	text += named(lines, shell)
	return strings.TrimPrefix(text, "\n")
}

// pinned is the directory the agent making a call keeps its calls in with nibash's cd --keep, its own or the one it started with; "" for none.
func (s *Server) pinned(c *call) string {
	return s.options.Names.For(s.defined, s.engineSession(c.agent)).Workdir()
}

// directory is where the agent making a call works: the directory it keeps its calls in, else its worktree, else the server's directory.
func (s *Server) directory(c *call) string {
	if pinned := s.pinned(c); pinned != "" {
		return pinned
	}
	if c.worktree != "" {
		return c.worktree
	}
	return s.options.Directory
}

// settle tells the agent, as a call of tool starts and again as it ends (tool ""), what became of the directory it keeps its calls in: that
// its context was dropped since it heard of it, or that it is gone and calls start where they do without it. A call that acts is then
// refused, once, as its relative paths and its command would mean another place than the agent wrote them for.
func (s *Server) settle(c *call, tool string, notes *[]string) error {
	// The mod polls this one, and no agent reads what it is told there.
	if tool == "nibash_status" {
		return nil
	}
	gone, untold := s.options.Names.For(s.defined, s.engineSession(c.agent)).Settle()
	switch {
	case gone != "" && acts[tool] != "" && tool != timerTool:
		return fmt.Errorf("%s, where cd --keep kept your calls and relative paths, is gone, so %s. Both start in %s from now on: send the call again if it means that, or first cd --keep another directory", gone, acts[tool], s.directory(c))
	case gone != "":
		*notes = append(*notes, fmt.Sprintf("[%s, where cd --keep kept your calls and relative paths, is gone; both start in %s from now on]", gone, s.directory(c)))
	case untold != "" && !c.first:
		*notes = append(*notes, fmt.Sprintf("[your nibash calls start in %s and relative paths in every nib tool mean it, since a cd --keep from before your context was compacted or cleared; cd --keep DIR moves both]", untold))
	}
	return nil
}

// identify names the agent making a first round: an OpenCode session by the id OpenCode sends in the call's _meta, a Claude Code subagent by
// the record nib's hook filed under the tool_use id Claude Code sends there, else the main agent. from is set for a Claude Code subagent
// whose parent is known, and worktree for one Claude Code spawned in a worktree; an OpenCode session's origin is looked up when it starts.
func (s *Server) identify(request *mcp.CallToolRequest) (agent string, from *origin, worktree string) {
	meta := request.Params.Meta
	// An OpenCode session id has the shape of Claude Code's; a call with anything else counts as the main agent's.
	if id, _ := meta["ai.opencode/sessionID"].(string); hookstate.IsID(id) {
		return openCodeSession + id, nil, ""
	}
	toolUse, _ := meta["claudecode/toolUseId"].(string)
	if s.options.Agent == nil || toolUse == "" {
		return "", nil, ""
	}
	found := s.options.Agent(toolUse)
	if found.ID == "" {
		return "", nil, ""
	}
	if found.Spawned {
		from = &origin{fork: found.Forked, at: found.At}
		if found.Parent != "" {
			from.parent = claudeAgent + found.Parent
		}
	}
	return claudeAgent + found.ID, from, found.Worktree
}

// dropped is the latest moment the context of the agent making a first round was compacted or cleared, zero for never; known is false when
// nib cannot tell, from its hook for a Claude Code agent or from OpenCode's database for an OpenCode session. lasting names the agent across
// server restarts where nib can tell its drops, as what it saw may only outlive the server where a later drop can take it again: an OpenCode
// session and a Claude Code subagent by their own ids, the main agent by its Claude Code session's.
func (s *Server) dropped(request *mcp.CallToolRequest, agent string) (known bool, dropped time.Time, lasting string) {
	if session, ok := strings.CutPrefix(agent, openCodeSession); ok {
		if s.options.Compacted == nil {
			return false, time.Time{}, ""
		}
		compacted, ok := s.options.Compacted(session)
		if !ok {
			return false, compacted, ""
		}
		return true, compacted, agent
	}
	toolUse, _ := request.Params.Meta["claudecode/toolUseId"].(string)
	if s.options.Dropped == nil || toolUse == "" {
		return false, time.Time{}, ""
	}
	dropped, known, session := s.options.Dropped(toolUse)
	switch {
	case !known:
	case agent != "":
		lasting = agent
	case session != "":
		lasting = claudeSession + session
	}
	return known, dropped, lasting
}

// restarted is what an agent is told on its first call of a server that took another's place, "" on any other. A subagent is not, as this
// server cannot tell one the last server knew from one that is new and lost nothing.
func (s *Server) restarted(c *call, tool string) string {
	if s.options.Restarted == "" || tool == "nibash_status" || strings.HasPrefix(c.agent, claudeAgent) {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.toldRestart[c.agent] {
		return ""
	}
	s.toldRestart[c.agent] = true
	return "[" + s.options.Restarted + "]"
}

// repeated is true when request is the same call, tool and arguments, as the agent's latest, and notes it as the latest.
func (s *Server) repeated(agent string, request *mcp.CallToolRequest) bool {
	call := request.Params.Name + "\x00" + string(request.Params.Arguments)
	session := s.engineSession(agent)
	s.mu.Lock()
	defer s.mu.Unlock()
	same := s.last[session] == call
	s.last[session] = call
	return same
}

// start gives a subagent, on the first call nib sees from it, what it inherits from its parent: every subagent the named directories its
// parent saw before the subagent's moment, and a fork, which starts with its parent's conversation up to then, a copy of the lines its parent
// had seen before it. An OpenCode session's origin is asked of OpenCode only here, and a parent session that never called nib is started
// first. A copy, not a share: neither sees what the other reads or defines later. REAPPLY tokens and jobs stay the parent's, as each applies
// once. Without a moment, the parent's lines and names are taken as they are at this call, which may be later than the subagent's start. The
// caller holds seeding.
func (s *Server) start(key *mcp.ServerSession, agent string, from *origin, depth int) {
	if s.started[agent] || (from == nil && !strings.HasPrefix(agent, openCodeSession)) {
		return
	}
	s.started[agent] = true
	if from == nil {
		if s.options.Origin == nil {
			return
		}
		found, ok := s.options.Origin(strings.TrimPrefix(agent, openCodeSession))
		if !ok || !hookstate.IsID(found.Parent) {
			return
		}
		from = &origin{openCodeSession + found.Parent, found.Fork, found.At}
		if depth > 0 {
			s.start(key, from.parent, nil, depth-1)
		}
	}
	s.children[agent] = true
	s.defined.Inherit(s.engineSession(agent), s.engineSession(from.parent), from.at)
	if !from.fork {
		return
	}
	s.engine.Store.Copy(s.engineSession(from.parent), s.engineSession(agent), from.at)
}

// engineSession is the engine session of agent: its name, or for the main agent the server's session.
func (s *Server) engineSession(agent string) string {
	if agent != "" {
		return agent
	}
	if s.options.Session != "" {
		return s.options.Session
	}
	return "main"
}

// pause ends a call with its question; its answers so far and its agent stay with the session under the request state the client sends back.
func (s *Server) pause(c *call, q question) *mcp.CallToolResult {
	token := rand.Text()
	state := s.state(c.key)
	state.mu.Lock()
	defer state.mu.Unlock()
	state.paused[token] = paused{c.answers, c.agent, c.worktree, c.markers, c.hooked, c.told}
	state.order = append(state.order, token)
	for len(state.order) > pausedLimit {
		delete(state.paused, state.order[0])
		state.order = state.order[1:]
	}
	return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{q.id: q.request}, RequestState: token}
}

// multiRound is protocol 2026-07-28 and later, where a server sends no requests of its own: a call that needs the client's input ends with
// input requests, and the client sends it again with the answers.
func multiRound(key *mcp.ServerSession) bool {
	params := key.InitializeParams()
	return params != nil && params.ProtocolVersion >= "2026-07-28"
}

// ask is the client's answer to request: one the call carries, else a request of its own on older protocols; on newer ones the call pauses.
// The SDK could also ask older clients for a paused call, but only once per call, and one edit can need several answers.
func (s *Server) ask(ctx context.Context, c *call, id string, request mcp.InputRequest) (mcp.InputResponse, error) {
	if answer, ok := c.answers[id]; ok {
		return answer, nil
	}
	if multiRound(c.key) {
		return nil, &engine.Paused{Request: question{id, request}}
	}
	switch request := request.(type) {
	case *mcp.ListRootsParams:
		result, err := c.key.ListRoots(ctx, request)
		if err != nil {
			return nil, err
		}
		return result, nil
	case *mcp.ElicitParams:
		result, err := c.key.Elicit(ctx, request)
		if err != nil {
			return nil, err
		}
		return result, nil
	}
	return nil, fmt.Errorf("nib cannot ask a client for %T", request)
}

// roots are the client's roots, or the server's directory when the client has none. When listing them fails, the last listing that worked
// stays in force; with none yet, the sandbox refuses rather than falling back to the server's directory, which may be wider.
func (s *Server) roots(ctx context.Context, c *call) ([]string, error) {
	params := c.key.InitializeParams()
	if params == nil || params.Capabilities == nil || params.Capabilities.RootsV2 == nil {
		return []string{s.options.Directory}, nil
	}
	state := s.state(c.key)
	state.mu.Lock()
	known, last, generation := state.known, state.roots, state.generation
	state.mu.Unlock()
	if known {
		return last, nil
	}
	answer, err := s.ask(ctx, c, "roots", &mcp.ListRootsParams{})
	var paused *engine.Paused
	if errors.As(err, &paused) {
		return nil, err
	}
	listed, _ := answer.(*mcp.ListRootsResult)
	if err == nil && listed == nil {
		err = fmt.Errorf("the client answered with %T", answer)
	}
	if err != nil {
		if last != nil {
			return last, nil
		}
		if s.options.Sandbox {
			return nil, fmt.Errorf("the client's roots could not be listed (%v), so the sandbox allows nothing yet", err)
		}
		return []string{s.options.Directory}, nil
	}
	var paths []string
	for _, root := range listed.Roots {
		if parsed, err := url.Parse(root.URI); err == nil && parsed.Scheme == "file" {
			paths = append(paths, filepath.FromSlash(parsed.Path))
		}
	}
	if len(paths) == 0 {
		paths = []string{s.options.Directory}
	}
	state.mu.Lock()
	// Roots that changed while they were being listed are used for this call and listed again for the next.
	state.roots, state.known = paths, state.generation == generation
	state.mu.Unlock()
	return paths, nil
}

// authorize asks the user before writing outside the roots; approval of a directory lasts for the session.
func (s *Server) authorize(c *call) func(context.Context, string, string) error {
	return func(ctx context.Context, canonical, action string) error {
		state := s.state(c.key)
		state.mu.Lock()
		for directory := filepath.Dir(canonical); ; directory = filepath.Dir(directory) {
			if state.approved[directory] {
				state.mu.Unlock()
				return nil
			}
			if filepath.Dir(directory) == directory {
				break
			}
		}
		state.mu.Unlock()
		params := c.key.InitializeParams()
		if params == nil || params.Capabilities == nil || params.Capabilities.Elicitation == nil {
			return fmt.Errorf("%s is outside the workspace roots and this client cannot confirm it; refusing to %s it", canonical, action)
		}
		everything := fmt.Sprintf("everything under %s this session", filepath.Dir(canonical))
		answer, err := s.ask(ctx, c, "allow "+action+" "+canonical, &mcp.ElicitParams{
			Mode:    "form",
			Message: fmt.Sprintf("nib wants to %s %s, which is outside the workspace. Allow it?", action, canonical),
			RequestedSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"scope": map[string]any{"type": "string", "title": "Allow", "enum": []string{"this file once", everything}}},
				"required":   []string{"scope"},
			},
		})
		if err != nil {
			return err
		}
		result, _ := answer.(*mcp.ElicitResult)
		if result == nil || result.Action != "accept" {
			return fmt.Errorf("The user declined to let nib %s %s", action, canonical)
		}
		if scope, _ := result.Content["scope"].(string); strings.HasPrefix(scope, "everything") {
			state.mu.Lock()
			state.approved[filepath.Dir(canonical)] = true
			state.mu.Unlock()
		}
		return nil
	}
}

// context is the engine context for one call; roots, when listed for it, stay the same for the whole call. Each agent has its own snapshot
// session, so lines one agent saw never let another edit them, and its own view of the named directories.
func (s *Server) context(ctx context.Context, c *call, roots []string) *engine.Context {
	e := &engine.Context{
		Ctx:       ctx,
		Directory: s.directory(c),
		Session:   s.engineSession(c.agent),
		Sandbox:   s.options.Sandbox,
		Markers:   c.markers,
		// A subagent in a worktree was given the instructions of the project it is a worktree of, which its folder holds too.
		Project:  cmp.Or(c.worktree, s.options.Directory),
		Touched:  &engine.Touched{},
		Excludes: s.options.Excludes,
	}
	if roots != nil {
		e.Roots = func(context.Context) ([]string, error) { return roots, nil }
	}
	if s.options.ConfirmOutsideRoots {
		e.Authorize = s.authorize(c)
	} else {
		e.Authorize = func(context.Context, string, string) error { return nil }
	}
	e.Names = s.options.Names.For(s.defined, s.engineSession(c.agent)).In(c.worktree)
	return e
}

type action func(ctx *engine.Context, args arguments, notes *[]string, c *call) (engine.Result, error)

// Claude Code shows a tool's text of up to answerChars characters and saves a longer one to a file; of an error over some 11,000 it cuts out
// the middle, which errorChars stays clear of.
const (
	answerChars = 50_000
	errorChars  = 10_000
)

// handle runs an action; notes say what nib read differently than sent and lead the response, a failed one too, so the next call can be sent right.
// The roots a call depends on, those of the sandbox and of a write that may need confirming, are listed before any work, so a call that pauses
// to ask for them has recorded nothing as seen; a confirmation pauses before an edit is staged.
func (s *Server) handle(run action, writes bool) mcp.ToolHandler {
	return func(ctx context.Context, request *mcp.CallToolRequest) (res *mcp.CallToolResult, _ error) {
		var notes []string
		args := arguments{}
		var malformed error
		if len(request.Params.Arguments) > 0 && json.Unmarshal(request.Params.Arguments, &args) != nil {
			malformed = errors.New("arguments must be a JSON object")
		}
		ctx, done := s.untilEnding(ctx)
		defer done()
		c := s.open(request)
		counted := true
		end := s.state(c.key).usage.begin(c.agent, request.Params.Name, s.isHosted(request.Params.Name), request.Params.Arguments)
		// The mod's own polls of the status are no work of the session's.
		if request.Params.Name != "nibash_status" {
			defer s.activity.begin(c.agent == "")()
			defer s.memory.soon()
		}
		defer func() {
			if counted {
				end(res)
			} else {
				end(nil)
			}
		}()
		settled := s.settle(c, request.Params.Name, &c.told)
		if c.first {
			if greeting := s.greeting(c); greeting != "" {
				c.told = append(c.told, greeting)
			}
		}
		if note := s.restarted(c, request.Params.Name); note != "" {
			c.told = append(c.told, note)
		}
		notes = append(notes, c.told...)
		judged := func(error, bool) {}
		if s.takes[request.Params.Name] != nil && request.Params.Name != "nibash_status" {
			judged = s.refusals.begin(c.agent, request.Params.Name, s.directory(c), request.Params.Arguments)
		}
		var roots []string
		var tools *engine.Context
		result, err := protect(func() (engine.Result, error) {
			if err := cmp.Or(malformed, settled); err != nil {
				return engine.Result{}, err
			}
			if takes := s.takes[request.Params.Name]; takes != nil {
				if err := fit(request.Params.Name, takes, args, &notes); err != nil {
					return engine.Result{}, err
				}
			}
			if s.options.Sandbox || (s.options.ConfirmOutsideRoots && writes) {
				listed, err := s.roots(ctx, c)
				if err != nil {
					return engine.Result{}, err
				}
				roots = listed
			}
			tools = s.context(ctx, c, roots)
			return run(tools, args, &notes, c)
		})
		var paused *engine.Paused
		if errors.As(err, &paused) {
			if q, ok := paused.Request.(question); ok {
				counted = false
				judged(nil, false)
				return s.pause(c, q), nil
			}
		}
		judged(err, ctx.Err() == nil)
		// What this call has to tell prints before the response, whose paths already use the names it made; an answer for a program, which
		// carries no notes, leaves both to the agent's next call.
		if !result.Verbatim {
			s.settle(c, "", &notes)
			notes = append(notes, s.defined.Announced(s.engineSession(c.agent))...)
		}
		// The instructions of the folders the call touched come after its answer, a refusal's too: the edit sent again then follows them.
		added := ""
		if tools != nil && !result.Verbatim {
			room := answerChars - len(result.Text)
			if err != nil {
				room = errorChars - len(err.Error())
			}
			room -= len(strings.Join(notes, "\n"))
			found, _ := protect(func() (engine.Result, error) { return engine.Result{Text: s.engine.FolderNotes(tools, room)}, nil })
			if found.Text != "" {
				added = "\n\n" + found.Text
			}
		}
		if err != nil {
			return failure(notes, err, added), nil
		}
		text := result.Text + added
		if len(notes) > 0 && !result.Verbatim {
			text = strings.Join(notes, "\n") + "\n\n" + text
		}
		content := []mcp.Content{&mcp.TextContent{Text: text}}
		for _, image := range result.Images {
			content = append(content, &mcp.ImageContent{Data: image.Data, MIMEType: image.MimeType})
		}
		return &mcp.CallToolResult{Content: content}, nil
	}
}

// protect turns a panic in one call into that call's error, logged with its stack, so one bad input never ends the server and its other sessions.
func protect(run func() (engine.Result, error)) (result engine.Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "nib: internal error: %v\n%s", r, debug.Stack())
			err = fmt.Errorf("nib hit an internal error (%v); nothing more was done. Please report it with the call that caused it", r)
		}
	}()
	return run()
}

// failure is a refused call's answer: what nib has to say first, the error, then what is added to it.
func failure(notes []string, err error, added string) *mcp.CallToolResult {
	text := err.Error() + added
	if len(notes) > 0 {
		text = strings.Join(notes, "\n") + "\n\n" + text
	}
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// arguments are a call's raw arguments.
type arguments map[string]json.RawMessage

func (a arguments) has(name string) bool {
	value, ok := a[name]
	return ok && string(value) != "null"
}

// text is a string argument; ok is false when it is absent.
func (a arguments) text(name string) (string, bool, error) {
	if !a.has(name) {
		return "", false, nil
	}
	var value string
	if err := json.Unmarshal(a[name], &value); err != nil {
		return "", false, fmt.Errorf("%s must be a string", name)
	}
	return value, true, nil
}

// number is a whole number of at least min; numbers sent as strings are read as numbers.
func (a arguments) number(name string, least int) (*int, error) {
	if !a.has(name) {
		return nil, nil
	}
	raw := strings.TrimSpace(string(a[name]))
	if strings.HasPrefix(raw, `"`) {
		var s string
		if err := json.Unmarshal(a[name], &s); err != nil {
			return nil, fmt.Errorf("%s must be a whole number", name)
		}
		raw = strings.TrimSpace(s)
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value != math.Trunc(value) || math.IsInf(value, 0) {
		return nil, fmt.Errorf("%s must be a whole number", name)
	}
	if value < float64(least) {
		return nil, fmt.Errorf("%s must be at least %d", name, least)
	}
	n := int(math.Min(value, math.MaxInt32))
	return &n, nil
}

// flag is a boolean; "true" and "false" sent as strings are read as booleans, with a note.
func (a arguments) flag(name string, notes *[]string) (bool, bool, error) {
	if !a.has(name) {
		return false, false, nil
	}
	var value bool
	if err := json.Unmarshal(a[name], &value); err == nil {
		return value, true, nil
	}
	var s string
	if err := json.Unmarshal(a[name], &s); err == nil && (s == "true" || s == "false") {
		*notes = append(*notes, fmt.Sprintf("[%s was the string %q; it was read as the boolean %s, so send true or false without quotes]", name, s, s))
		return s == "true", true, nil
	}
	return false, false, fmt.Errorf("%s must be true or false", name)
}

// list is a string or a list of strings; a string holding a JSON list, as small models send, is read as the list it spells, with a note, also
// with the end of their tool call's markup after it. Any other text after the list leaves it one path.
func (a arguments) list(name string, notes *[]string) ([]string, error) {
	if !a.has(name) {
		return nil, nil
	}
	var items []string
	if err := json.Unmarshal(a[name], &items); err == nil {
		return items, nil
	}
	var value string
	if err := json.Unmarshal(a[name], &value); err != nil {
		return nil, fmt.Errorf("%s must be a string or a list of strings", name)
	}
	return listOf(name, value, notes), nil
}

// globs is the glob argument as a list; a string of globs separated by commas outside braces and brackets, which a glob takes as part of a
// name, is read as the list it spells, with a note.
func (a arguments) globs(notes *[]string) ([]string, error) {
	globs, err := a.list("glob", notes)
	if err != nil || len(globs) != 1 {
		return globs, err
	}
	var parts []string
	depth, start := 0, 0
	for i, r := range globs[0] {
		switch r {
		case '{', '[':
			depth++
		case '}', ']':
			depth = max(0, depth-1)
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(globs[0][start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(globs[0][start:]))
	parts = slices.DeleteFunc(parts, func(part string) bool { return part == "" })
	if len(parts) < 2 {
		return globs, nil
	}
	quoted, _ := json.Marshal(globs[0])
	*notes = append(*notes, fmt.Sprintf("[glob %s was read as the list %s; a comma in a name matches as [,]]", unescapeHTML(string(quoted)), quoteList(parts)))
	return parts, nil
}

func parsedList(text string) []string {
	var items []any
	if json.Unmarshal([]byte(text), &items) != nil || len(items) == 0 {
		return nil
	}
	list := make([]string, len(items))
	for i, item := range items {
		s, ok := item.(string)
		if !ok || s == "" {
			return nil
		}
		list[i] = s
	}
	return list
}

func listOf(name, value string, notes *[]string) []string {
	if strings.HasPrefix(strings.TrimLeft(value, " \t\n\r"), "[") {
		if whole := parsedList(value); whole != nil {
			*notes = append(*notes, fmt.Sprintf("[%s was a string holding a JSON list; it was read as the list %s, so send the list itself]", name, quoteList(whole)))
			return whole
		}
		for end := strings.Index(value, "]"); end >= 0; {
			rest := value[end+1:]
			if strings.HasPrefix(strings.TrimLeft(rest, " \t\n\r"), ">") {
				if parsed := parsedList(value[:end+1]); parsed != nil {
					shown := rest
					if len([]rune(rest)) > 40 {
						shown = string([]rune(rest)[:40]) + "..."
					}
					quoted, _ := json.Marshal(shown)
					*notes = append(*notes, fmt.Sprintf("[%s was a string holding a JSON list; it was read as the list %s, and the tool-call markup after it (%s) was dropped, so send the list itself]", name, quoteList(parsed), unescapeHTML(string(quoted))))
					return parsed
				}
			}
			next := strings.Index(value[end+1:], "]")
			if next < 0 {
				break
			}
			end += next + 1
		}
	}
	return []string{value}
}

// unescapeHTML undoes encoding/json's escaping of <, > and &, which JSON.stringify leaves alone.
func unescapeHTML(s string) string {
	return strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&").Replace(s)
}

func quoteList(items []string) string {
	data, _ := json.Marshal(items)
	return unescapeHTML(string(data))
}

// readPaths are tool's paths, read's or skim's.
func readPaths(tool string, args arguments, notes *[]string) ([]string, error) {
	paths, err := args.list("paths", notes)
	if err == nil && len(paths) == 0 {
		err = fmt.Errorf(`%s needs paths, a list like ["src/a.ts", "src/b.ts:120-180"]`, tool)
	}
	return paths, err
}

// patchText is a patch, also when it arrives as one line of JSON escapes; one line can never be a patch, so that is decoded, with a note.
func patchText(input string, notes *[]string) string {
	if strings.Contains(input, "\n") || !strings.Contains(input, `\n`) || reapplyLine(input) {
		return input
	}
	quoted := input
	if !(len(input) > 1 && strings.HasPrefix(input, `"`) && strings.HasSuffix(input, `"`)) {
		quoted = `"` + input + `"`
	}
	var decoded string
	if json.Unmarshal([]byte(quoted), &decoded) != nil {
		return input
	}
	*notes = append(*notes, `[the patch came as one line with escaped line breaks (\n); it was read with real line breaks, so send those]`)
	return decoded
}

func reapplyLine(input string) bool {
	return strings.HasPrefix(strings.TrimLeft(input, " \t\r\n"), "REAPPLY ")
}

// modeAliases are Claude Code's Grep names for grep's modes.
var modeAliases = map[string]string{"content": "matches", "files_with_matches": "files"}

func grepMode(value string, notes *[]string) (string, error) {
	switch value {
	case "", "matches", "files", "count":
		return value, nil
	}
	mode, ok := modeAliases[value]
	if !ok {
		quoted, _ := json.Marshal(value)
		return "", fmt.Errorf("mode %s is not one of matches, files or count", quoted)
	}
	*notes = append(*notes, fmt.Sprintf("[mode %s was read as %s, nib's name for it]", value, mode))
	return mode, nil
}

func (s *Server) read(ctx *engine.Context, args arguments, notes *[]string, _ *call) (engine.Result, error) {
	paths, err := readPaths("read", args, notes)
	if err != nil {
		return engine.Result{}, err
	}
	maxLineLength, err := args.number("maxLineLength", 1)
	if err != nil {
		return engine.Result{}, err
	}
	plain, _, err := args.flag("plain", notes)
	if err != nil {
		return engine.Result{}, err
	}
	collapse, hasCollapse, err := args.flag("collapse", notes)
	if err != nil {
		return engine.Result{}, err
	}
	info, _, err := args.flag("info", notes)
	if err != nil {
		return engine.Result{}, err
	}
	full, _, err := args.flag("full", notes)
	if err != nil {
		return engine.Result{}, err
	}
	readArgs := engine.ReadArgs{Paths: paths, MaxLineLength: maxLineLength, Plain: plain, Info: info, Full: full}
	if hasCollapse {
		readArgs.Collapse = &collapse
	}
	return s.engine.Read(ctx, readArgs)
}

func (s *Server) skim(ctx *engine.Context, args arguments, notes *[]string, c *call) (engine.Result, error) {
	paths, err := readPaths(engine.Skim, args, notes)
	if err != nil {
		return engine.Result{}, err
	}
	expect, _, err := args.text("expect")
	if err != nil {
		return engine.Result{}, err
	}
	if expect = strings.TrimSpace(expect); expect == "" {
		return engine.Result{}, fmt.Errorf("%s needs expect: what you need to learn from the file, which decides the lines it returns", engine.Skim)
	}
	return s.options.Shell.ReadLog(ctx.Ctx, s.shell(c), paths, expect, ctx)
}

func (s *Server) grep(ctx *engine.Context, args arguments, notes *[]string, _ *call) (engine.Result, error) {
	pattern, ok, err := args.text("pattern")
	if err != nil {
		return engine.Result{}, err
	}
	if !ok || pattern == "" {
		return engine.Result{}, errors.New("grep needs a pattern")
	}
	paths, err := args.list("paths", notes)
	if err != nil {
		return engine.Result{}, err
	}
	glob, err := args.globs(notes)
	if err != nil {
		return engine.Result{}, err
	}
	grepArgs := engine.GrepArgs{Pattern: pattern, Paths: paths, Glob: glob}
	if grepArgs.IgnoreCase, _, err = args.flag("ignoreCase", notes); err != nil {
		return engine.Result{}, err
	}
	if grepArgs.Literal, _, err = args.flag("literal", notes); err != nil {
		return engine.Result{}, err
	}
	if grepArgs.NoIgnore, _, err = args.flag("noIgnore", notes); err != nil {
		return engine.Result{}, err
	}
	for name, target := range map[string]**int{"before": &grepArgs.Before, "after": &grepArgs.After, "skip": &grepArgs.Skip} {
		if *target, err = args.number(name, 0); err != nil {
			return engine.Result{}, err
		}
	}
	if grepArgs.MaxLineLength, err = args.number("maxLineLength", 1); err != nil {
		return engine.Result{}, err
	}
	mode, _, err := args.text("mode")
	if err != nil {
		return engine.Result{}, err
	}
	if grepArgs.Mode, err = grepMode(mode, notes); err != nil {
		return engine.Result{}, err
	}
	if replace, ok, err := args.text("replace"); err != nil {
		return engine.Result{}, err
	} else if ok {
		grepArgs.Replace = &replace
	}
	return s.engine.Grep(ctx, grepArgs)
}

func (s *Server) find(ctx *engine.Context, args arguments, notes *[]string, _ *call) (engine.Result, error) {
	paths, err := args.list("paths", notes)
	if err != nil {
		return engine.Result{}, err
	}
	glob, err := args.globs(notes)
	if err != nil {
		return engine.Result{}, err
	}
	findArgs := engine.FindArgs{Paths: paths, Glob: glob}
	if findArgs.NoIgnore, _, err = args.flag("noIgnore", notes); err != nil {
		return engine.Result{}, err
	}
	for name, target := range map[string]**string{"minSize": &findArgs.MinSize, "newer": &findArgs.Newer} {
		if value, ok, err := args.text(name); err != nil {
			return engine.Result{}, err
		} else if ok {
			*target = &value
		}
	}
	sortBy, _, err := args.text("sort")
	if err != nil {
		return engine.Result{}, err
	}
	if sortBy != "" && !slices.Contains([]string{"path", "size", "modified"}, sortBy) {
		return engine.Result{}, fmt.Errorf("sort %q is not one of path, size or modified", sortBy)
	}
	findArgs.Sort = sortBy
	if findArgs.Skip, err = args.number("skip", 0); err != nil {
		return engine.Result{}, err
	}
	if findArgs.Limit, err = args.number("limit", 1); err != nil {
		return engine.Result{}, err
	}
	expect, _, err := args.text("expect")
	if err != nil {
		return engine.Result{}, err
	}
	if expect = strings.TrimSpace(expect); expect != "" && s.options.Shell != nil && s.options.Shell.Expects() {
		findArgs.Shape = func(lines []string, limit int) string {
			return s.options.Shell.ShapeFind(ctx.Ctx, lines, expect, limit)
		}
	}
	return s.engine.Find(ctx, findArgs)
}

func (s *Server) edit(ctx *engine.Context, args arguments, notes *[]string, _ *call) (engine.Result, error) {
	input, ok, err := args.text("input")
	if err != nil {
		return engine.Result{}, err
	}
	if !ok || input == "" {
		return engine.Result{}, errors.New("edit needs input, the complete hashline patch")
	}
	return s.engine.Patch(ctx, patchText(input, notes))
}

var tagPattern = func(s string) bool {
	if len(s) != 4 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

func (s *Server) write(ctx *engine.Context, args arguments, notes *[]string, _ *call) (engine.Result, error) {
	path, ok, err := args.text("path")
	if err != nil {
		return engine.Result{}, err
	}
	if !ok || path == "" {
		return engine.Result{}, errors.New("write needs path")
	}
	content, ok, err := args.text("content")
	if err != nil {
		return engine.Result{}, err
	}
	if !ok {
		return engine.Result{}, errors.New("write needs content")
	}
	if len(content) > engine.TextLimit {
		return engine.Result{}, fmt.Errorf("content exceeds %d bytes", engine.TextLimit)
	}
	tagValue, _, err := args.text("tag")
	if err != nil {
		return engine.Result{}, err
	}
	if tagValue != "" && !tagPattern(tagValue) {
		return engine.Result{}, errors.New("tag is 4 hex digits, like 3C4D")
	}
	appends, _, err := args.flag("append", notes)
	if err != nil {
		return engine.Result{}, err
	}
	if appends {
		if tagValue != "" {
			return engine.Result{}, errors.New("append adds to the file's end whatever it holds, so it takes no tag")
		}
		return s.engine.Append(ctx, path, content)
	}
	return s.engine.Write(ctx, path, content, tagValue)
}

// nibashStatus lists what nibash runs for the calling client, every agent of it included: in text, or with json as a ShellStatus for a
// client's own display (Claude Code's nib mod polls it). Never as structured content, which Claude Code would show the model in the text's place.
func (s *Server) nibashStatus(ctx *engine.Context, args arguments, notes *[]string, c *call) (engine.Result, error) {
	tail, err := args.number("tail", 0)
	if err != nil {
		return engine.Result{}, err
	}
	lines := 0
	if tail != nil {
		lines = *tail
	}
	view, _, err := args.text("view")
	if err != nil {
		return engine.Result{}, err
	}
	if view != "" && !slices.Contains(views, view) {
		return engine.Result{}, fmt.Errorf("view is one of %s", strings.Join(views, ", "))
	}
	restore, _, err := args.text("restore")
	if err != nil {
		return engine.Result{}, err
	}
	summaries, set, err := args.flag("summaries", notes)
	if err != nil {
		return engine.Result{}, err
	}
	if set {
		s.options.Shell.SetSummaries(summaries)
	}
	asJSON, _, err := args.flag("json", notes)
	if err != nil {
		return engine.Result{}, err
	}
	status := s.options.Shell.Status(func(key any) (string, bool) {
		k, ok := key.(shellKey)
		if !ok || k.session != c.key {
			return "", false
		}
		if k.agent == "" {
			return "main", true
		}
		return k.agent, true
	}, lines)
	for _, f := range s.state(c.key).usage.flying() {
		if f.Hosted {
			status.Calls = append(status.Calls, f)
		}
	}
	if restore != "" {
		status.Restore = s.restore(ctx, restore)
	}
	if view == "trash" {
		status.Trash = s.trashView(ctx)
	}
	if view == "tokens" {
		status.Tokens = s.state(c.key).usage.tokens().with(s.shapes.tokens())
	}
	if view == "seen" {
		status.Seen = s.seenView(ctx, &s.state(c.key).usage)
	}
	if view == "names" {
		status.Names = s.namesView(ctx, &s.state(c.key).usage)
	}
	status.Alerts = append(status.Alerts, s.alerts()...)
	if asJSON {
		data, err := json.Marshal(status)
		if err != nil {
			return engine.Result{}, err
		}
		return engine.Result{Text: string(data), Verbatim: true}, nil
	}
	return engine.Result{Text: statusText(status, time.Now())}, nil
}

// unhookedAfter is how many calls the server answers without a word from nib's hook before it takes the hook for missing.
const unhookedAfter = 10

// alerts are what is wrong that the server itself knows of: what its start met, and a hook that never told it anything.
func (s *Server) alerts() []Alert {
	alerts := slices.Clone(s.options.Alerts)
	if s.options.Restarted != "" {
		alerts = append(alerts, Alert{ID: "restarted:" + s.options.Restarted, Text: s.options.Restarted})
	}
	if s.options.Hooked && s.activity.unhooked(unhookedAfter) {
		alerts = append(alerts, Alert{ID: "hook", Text: "nib's Claude Code hook told this session's nib nothing, so subagents, compactions and idle time go unseen; run nib setup"})
	}
	return alerts
}

// statusText is a status as the model reads it: one row per command and job, its output lines after it behind "| ", which no anchor starts with.
func statusText(status ShellStatus, now time.Time) string {
	var lines []string
	tail := func(rows []string) {
		for _, row := range rows {
			lines = append(lines, "  | "+row)
		}
	}
	for _, command := range status.Commands {
		row := fmt.Sprintf("[%s] running %s: %s", command.Agent, elapsed(now.Sub(time.UnixMilli(command.Started))), command.Command)
		if command.Description != "" {
			row += " (" + command.Description + ")"
		}
		lines = append(lines, row)
		tail(command.Tail)
	}
	for _, job := range status.Jobs {
		state := "running " + elapsed(now.Sub(time.UnixMilli(job.Started)))
		if !job.Running {
			state = fmt.Sprintf("exit %d after %s", *job.Exit, elapsed(time.UnixMilli(job.Ended).Sub(time.UnixMilli(job.Started))))
		}
		lines = append(lines, fmt.Sprintf("job %%%d [%s] %s: %s; output: %s", job.ID, job.Agent, state, job.Command, job.Log))
		tail(job.Tail)
	}
	for _, a := range status.Alerts {
		lines = append(lines, "alert: "+a.Text)
	}
	lines = append(lines, viewLines(status)...)
	if len(lines) == 0 {
		return "Nothing running, and no job ended in the last 10 minutes."
	}
	return strings.Join(lines, "\n")
}

// elapsed is a duration as m:ss, or h:mm:ss from an hour on.
func elapsed(d time.Duration) string {
	seconds := int(max(d, 0) / time.Second)
	if seconds >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
	}
	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}

func (s *Server) nibash(ctx *engine.Context, args arguments, notes *[]string, c *call) (engine.Result, error) {
	command, ok, err := args.text("command")
	if err != nil {
		return engine.Result{}, err
	}
	if !ok || strings.TrimSpace(command) == "" {
		return engine.Result{}, errors.New("nibash needs a command")
	}
	call := ShellCall{Command: command}
	if call.Description, _, err = args.text("description"); err != nil {
		return engine.Result{}, err
	}
	if call.Expect, _, err = args.text("expect"); err != nil {
		return engine.Result{}, err
	}
	if call.Timeout, err = args.number("timeout", 1); err != nil {
		return engine.Result{}, err
	}
	if call.Background, _, err = args.flag("background", notes); err != nil {
		return engine.Result{}, err
	}
	if call.Memory, _, err = args.text("memory"); err != nil {
		return engine.Result{}, err
	}
	call.Push = s.pushes(c)
	return s.options.Shell.Run(ctx.Ctx, s.shell(c), call, ctx)
}

// Engine is the server's engine, which nibash's own commands share.
func (s *Server) Engine() *engine.Engine { return s.engine }

// hosted is a provider tool's action: the provider answers, and nib shows its prose and prints its locations as read does, or shows its
// text when nib cannot read the answer.
func (s *Server) hosted(p *providers.Provider, tool string) action {
	return func(ctx *engine.Context, args arguments, _ *[]string, _ *call) (engine.Result, error) {
		raw, err := json.Marshal(args)
		if err != nil {
			return engine.Result{}, err
		}
		result, err := p.Call(ctx.Ctx, tool, raw)
		if err != nil {
			return engine.Result{}, err
		}
		if result.IsError {
			return engine.Result{}, errors.New(providers.Text(result))
		}
		pieces, ok := providers.Pieces(result)
		if !ok {
			pieces = []engine.Piece{{Text: providers.Text(result)}}
		}
		return s.engine.Show(ctx, p.Name, pieces)
	}
}
