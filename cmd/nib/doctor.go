package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/11ways/nib/internal/contact"
	"github.com/11ways/nib/internal/decider"
	"github.com/11ways/nib/internal/hookstate"
	"github.com/11ways/nib/internal/names"
	"github.com/11ways/nib/internal/nibash"
	"github.com/11ways/nib/internal/platform"
	"github.com/11ways/nib/internal/providers"
	"github.com/11ways/nib/internal/server"
	"github.com/11ways/nib/internal/setup"
)

const doctorUsage = `Usage: nib doctor
Checks nib as a session started in this folder gets it, and changes nothing: the program, what it needs on PATH, how Claude Code starts it,
the hook and rules nib setup writes, the decision models and what OpenRouter says of their key (one request, which sends only the key), the
hosted providers, nib's private folders, and the nib servers running now. Exits 1 when something does not work.
CLAUDE_CONFIG_DIR names the Claude Code config folder to check, ~/.claude by default.`

const (
	// quietFrom is how many questions in a row no model must have answered before doctor calls the models silent; fewer may be one timeout.
	quietFrom = 5
	// keyLow is the part of a key's limit left below which doctor warns.
	keyLow = 0.1
	// keyWait bounds asking OpenRouter about the key.
	keyWait = 15 * time.Second
)

// A finding's level: fine, working but not as it should, or not working.
const (
	levelOK   = "ok"
	levelWarn = "warn"
	levelFail = "fail"
)

// finding is one line of the report, with what puts it right.
type finding struct{ level, text, fix string }

// doctor collects findings about nib as directory's sessions get it; env is the environment a registration gives nib over this process's.
type doctor struct {
	directory, home string
	env             func(string) string
	// budgets says why the system limits no program's memory, nil when it does; tests stand in for it.
	budgets  func() error
	findings []finding
}

func (d *doctor) ok(format string, args ...any) {
	d.findings = append(d.findings, finding{levelOK, fmt.Sprintf(format, args...), ""})
}

func (d *doctor) warn(fix, format string, args ...any) {
	d.findings = append(d.findings, finding{levelWarn, fmt.Sprintf(format, args...), fix})
}

func (d *doctor) fail(fix, format string, args ...any) {
	d.findings = append(d.findings, finding{levelFail, fmt.Sprintf(format, args...), fix})
}

// short is path with the home folder as ~.
func (d *doctor) short(path string) string {
	if d.home == "" {
		return path
	}
	if path == d.home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(path, d.home+string(filepath.Separator)); ok {
		return "~/" + filepath.ToSlash(rest)
	}
	return path
}

func runDoctor(args []string) int {
	if len(args) > 0 {
		if args[0] == "--help" || args[0] == "-h" {
			fmt.Println(doctorUsage)
			return 0
		}
		fmt.Fprintf(os.Stderr, "nib doctor: unknown option %s\n%s\n", args[0], doctorUsage)
		return 2
	}
	home, _ := os.UserHomeDir()
	directory, _ := os.Getwd()
	d := &doctor{directory: directory, home: home, env: os.Getenv, budgets: platform.Budgets}
	d.examine(context.Background())
	return d.report(os.Stdout)
}

// examine runs every check, the ones a later one rests on first.
func (d *doctor) examine(ctx context.Context) {
	d.program()
	hosts := d.registration()
	d.tools()
	d.config()
	d.models(ctx)
	d.providers(ctx, hosts)
	d.folders()
	d.repositories()
	d.servers(ctx)
}

// report prints the findings and returns the exit status.
func (d *doctor) report(w io.Writer) int {
	counts := map[string]int{}
	for _, f := range d.findings {
		counts[f.level]++
		fmt.Fprintf(w, "%-5s %s\n", f.level, f.text)
		if f.fix != "" {
			fmt.Fprintf(w, "      fix: %s\n", f.fix)
		}
	}
	switch {
	case counts[levelFail] > 0:
		fmt.Fprintf(w, "\n%d not working, %d to look at\n", counts[levelFail], counts[levelWarn])
		return 1
	case counts[levelWarn] > 0:
		fmt.Fprintf(w, "\nnib works; %d to look at\n", counts[levelWarn])
	default:
		fmt.Fprintln(w, "\nnib works")
	}
	return 0
}

// program checks that the nib PATH finds, which hooks and most registrations run, is this one.
func (d *doctor) program() {
	self, err := os.Executable()
	if err == nil {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil {
		d.warn("", "nib %s, whose own program file cannot be found: %v", version(), err)
		return
	}
	found, err := exec.LookPath("nib")
	if err != nil {
		d.warn("put a nib in a folder on PATH", "nib %s at %s; PATH has no nib, so only a registration by full path starts one", version(), d.short(self))
		return
	}
	if real, err := filepath.EvalSymlinks(found); err != nil || real != self {
		d.warn("run "+found+" doctor to check that one, or install this one over it", "nib %s at %s, but PATH finds another copy at %s", version(), d.short(self), d.short(found))
		return
	}
	d.ok("nib %s at %s, the one PATH finds", version(), d.short(found))
}

// registration checks how Claude Code starts nib in the folder and what nib setup would still change, and returns the providers it hosts.
func (d *doctor) registration() []providers.Spec {
	found := setup.Registrations(d.directory, d.home, os.Getenv)
	config := d.short(setup.ConfigFolder(d.home, os.Getenv))
	if len(found) == 0 {
		if _, err := exec.LookPath("claude"); err != nil {
			d.warn("", "Claude Code is not on PATH and has no nib registered; doctor checks no other client's registration")
			return nil
		}
		d.fail("nib setup --user, or nib setup for this folder only; with another config folder, set CLAUDE_CONFIG_DIR first", "Claude Code has no nib registered for this folder (config folder %s)", config)
		return nil
	}
	first := found[0]
	d.env = first.Getenv(os.Getenv)
	where := map[setup.Scope]string{setup.ScopeLocal: "for you in this folder", setup.ScopeProject: "for this folder", setup.ScopeUser: "for this user"}
	setupUser := slices.ContainsFunc(found, func(r setup.Registration) bool { return r.Scope == setup.ScopeUser })
	command := "nib setup"
	if setupUser {
		command += " --user"
	}
	broken := false
	for _, r := range found {
		if _, err := r.Starts(); err != nil {
			broken = true
			d.fail(command, "Claude Code starts nib %s by %s (%s), which cannot run: %v", where[r.Scope], r.Command[0], d.short(r.File), err)
		}
	}
	if !broken {
		d.ok("registered %s in %s", where[first.Scope], d.short(first.File))
	}
	// Setup's dry run says what is missing, except that a folder whose registration is not in .mcp.json needs none there.
	var missing []string
	for _, line := range setup.Setup(setup.Options{Directory: d.directory, Home: d.home, User: setupUser, DryRun: true, Quiet: true}) {
		switch {
		case strings.HasPrefix(line, ".mcp.json: ") && !slices.ContainsFunc(found, func(r setup.Registration) bool { return r.Scope == setup.ScopeProject }):
		case strings.Contains(line, ": already set up"):
			d.ok("%s", line)
		default:
			missing = append(missing, line)
		}
	}
	for _, line := range missing {
		d.warn(command, "%s", line)
	}
	if len(missing) == 0 {
		d.ok("%s finds nothing missing (config folder %s)", command, config)
	}
	return first.Hosts
}

// tools checks the programs nib runs for its own tools.
func (d *doctor) tools() {
	if path, err := exec.LookPath("rg"); err != nil {
		d.fail("install ripgrep", "rg (ripgrep) is not on PATH, so grep, find and nibash's recursive searches fail")
	} else {
		d.ok("rg at %s", d.short(path))
	}
	if _, err := exec.LookPath("git"); err != nil {
		d.warn("install git", "git is not on PATH, so searches in nested repositories and reads of path@REV go without it")
	}
	if d.env("NIB_SANDBOX") == "1" && d.env("NIB_SHELL") != "0" {
		if _, err := exec.LookPath("bwrap"); err != nil {
			d.fail("install bubblewrap (Linux only), or set NIB_SHELL=0 to offer the file tools alone", "NIB_SANDBOX=1 needs bwrap, which is not on PATH, so nib does not start")
		}
	}
	if d.env("NIB_SHELL") != "0" {
		d.memory()
		d.writes()
	}
}

// writes checks that nib tells of a session that wears the disk, which it sees on Linux only.
func (d *doctor) writes() {
	bytes, err := writesLimit(d.env)
	switch {
	case err != nil:
		d.fail("set NIB_WRITES to a size like 100G, or unset it", "%v, so nib does not start", err)
	case runtime.GOOS != "linux":
	case bytes == 0:
		d.warn("unset NIB_WRITES", "NIB_WRITES=off leaves nobody told of a session whose programs write hundreds of gigabytes to the disk")
	default:
		d.ok("a session whose programs write %s to disk in a day raises an alert", nibash.Amount(bytes))
	}
}

// memory checks that one command cannot take all of the machine's memory, which nib sees to on Linux only.
func (d *doctor) memory() {
	bytes, err := memoryLimit(d.env)
	switch {
	case err != nil:
		d.fail("set NIB_MEMORY to a size like 2G, or unset it", "%v, so nib does not start", err)
	case runtime.GOOS != "linux":
	case bytes == 0:
		d.warn("unset NIB_MEMORY", "NIB_MEMORY=off leaves nibash's programs without a memory limit, so one can take all of this machine's")
	default:
		if err := d.budgets(); err != nil {
			d.warn("", "nibash's programs run without a memory limit: %v", err)
		} else {
			d.ok("a nibash call's programs share %s of memory", nibash.Amount(bytes))
		}
	}
}

// config checks the folder's nib.json.
func (d *doctor) config() {
	_, notes := names.Load(d.directory)
	for _, note := range notes {
		d.warn("", "%s", note)
	}
}

// models checks the decider and summarizers sessions start with: that nib starts with them, the key, and whether any model answered lately.
func (d *doctor) models(ctx context.Context) {
	choice, problem, err := deciderChoice(d.env)
	if problem != nil {
		d.warn("", "the decider choice nib setup remembered is not used: %v", problem)
	}
	if errors.Is(err, decider.ErrNoKey) && os.Getenv(contact.SocketEnv) != "" {
		// Not what sessions get: this doctor's own environment lacks the key.
		d.warn("run nib doctor in a terminal", "nib doctor runs inside nibash, which keeps nib's key from programs, and found none elsewhere, so the models were not checked")
		return
	}
	if err != nil {
		d.fail("nib setup --decider KIND, or the variable it names", "nib does not start with this decider: %v", err)
		return
	}
	online := slices.ContainsFunc(choice.Summary, func(e decider.SummaryEntry) bool { return e.Program == "" })
	if choice.Kind != decider.OpenRouter && len(choice.Summary) == 0 {
		d.ok("no model is asked about long output: %s", choice.Kind.Cut())
		return
	}
	if choice.Kind == decider.OpenRouter || online {
		if choice.Gateway != "" {
			d.gateway(ctx, choice)
		} else {
			d.key(ctx, choice)
		}
	}
	if choice.OpenCode != "" && slices.ContainsFunc(choice.Summary, func(e decider.SummaryEntry) bool { return e.Program == "opencode" }) {
		if _, err := exec.LookPath(choice.OpenCode); err != nil {
			d.warn("nib setup --opencode PROGRAM", "opencode: summarizers run %s, which cannot run: %v", choice.OpenCode, err)
		}
	}
	if choice.Ledger == "" {
		return
	}
	events, err := decider.ReadLedger(choice.Ledger)
	if err != nil {
		d.warn("", "the ledger of model calls cannot be read: %v", err)
		return
	}
	for _, kind := range []struct {
		asked bool
		what  string
		calls []string
	}{
		{choice.Kind == decider.OpenRouter, "decision model", []string{decider.CallDecider, decider.CallRules}},
		{len(choice.Summary) > 0, "summarizer", []string{decider.CallSummary}},
	} {
		if !kind.asked {
			continue
		}
		if silence, ok := decider.Unanswered(events, kind.calls...); ok && silence.Count >= quietFrom {
			d.warn("nib stats shows the failures by reason", "no %s has answered since %s, the last %s questions in a row; the last failure: %s", kind.what, stamp(silence.Since), grouped(silence.Count), silence.Why)
		}
	}
	size := ""
	if bytes := decider.LedgerSize(choice.Ledger); bytes > 0 {
		size = fmt.Sprintf(" (%.1f MB)", float64(bytes)/1e6)
	}
	d.ok("%s model calls recorded in %s%s; nib stats counts them", grouped(len(events)), d.short(choice.Ledger), size)
}

// gateway asks the gateway whether it takes nib's key and offers the models nib is set up with.
func (d *doctor) gateway(ctx context.Context, choice decider.Config) {
	ctx, cancel := context.WithTimeout(ctx, keyWait)
	defer cancel()
	missing, unlisted, err := choice.NotOffered(ctx)
	if len(unlisted) > 0 && choice.Ledger != "" {
		// A model that answered nib before is served.
		events, _ := decider.ReadLedger(choice.Ledger)
		unlisted = slices.DeleteFunc(unlisted, func(model string) bool {
			// A summarizer answers under its entry, the model with its options.
			return slices.ContainsFunc(events, func(e decider.Event) bool { return e.Who == model || strings.HasPrefix(e.Who, model+"@") })
		})
	}
	var refused decider.KeyRefused
	switch {
	case errors.As(err, &refused):
		d.fail("put a working key in NIB_DECIDER_KEY or ~/.config/nib/gateway-key", "%s refuses nib's key: %v", choice.Service(), err)
	case err != nil:
		d.warn("", "%s was not asked about nib's key: %v", choice.Service(), err)
	case len(missing) > 0:
		d.fail("allow them for nib's key there, or name what it offers with nib setup --decider and --summary",
			"%s does not offer nib's key %s", choice.Service(), strings.Join(missing, ", "))
	case len(unlisted) > 0:
		d.warn("", "%s takes nib's key; not listed there and never answered yet: %s. Only asking tells whether they are served",
			choice.Service(), strings.Join(unlisted, ", "))
	default:
		d.ok("%s takes nib's key and offers the models nib asks", choice.Service())
	}
}

// key asks OpenRouter what is left of the key's limit.
func (d *doctor) key(ctx context.Context, choice decider.Config) {
	ctx, cancel := context.WithTimeout(ctx, keyWait)
	defer cancel()
	state, err := choice.KeyState(ctx)
	var refused decider.KeyRefused
	switch {
	case errors.As(err, &refused):
		d.fail("put a working key in NIB_DECIDER_KEY or ~/.config/nib/openrouter-key", "OpenRouter refuses nib's key: %v", err)
	case err != nil:
		d.warn("", "OpenRouter was not asked about nib's key: %v", err)
	case state.Limit == nil || state.Remaining == nil:
		d.ok("OpenRouter takes nib's key, which has no limit of its own ($%.2f used)", state.Usage)
	default:
		limit := fmt.Sprintf("$%.2f", *state.Limit)
		if state.Reset != "" {
			limit += " " + state.Reset
		}
		const raise = "raise the key's limit in OpenRouter's key settings"
		switch left := *state.Remaining; {
		case left <= 0:
			d.fail(raise, "nib's OpenRouter key has spent its %s limit, so no model on OpenRouter answers", limit)
		case left < keyLow**state.Limit:
			d.warn(raise, "nib's OpenRouter key has $%.2f left of its %s limit", left, limit)
		default:
			d.ok("nib's OpenRouter key has $%.2f left of its %s limit", left, limit)
		}
	}
}

// providers starts each hosted provider as nib would and ends it again.
func (d *doctor) providers(ctx context.Context, hosts []providers.Spec) {
	if len(hosts) > 0 && d.env("NIB_SANDBOX") == "1" && d.env("NIB_PROVIDERS_SANDBOX") != "1" {
		d.warn("set NIB_PROVIDERS_SANDBOX=1 to host them, outside the sandbox", "hosted providers are off under NIB_SANDBOX=1")
		return
	}
	for _, spec := range hosts {
		p, err := providers.Start(ctx, spec, d.directory)
		if err != nil {
			d.fail(fmt.Sprintf("run %s %s to see why, or nib setup --provider %s= to stop hosting it", spec.Program, providers.Subcommand, spec.Name), "the provider %v; sessions go without its tools", err)
			continue
		}
		p.Close()
		d.ok("the provider %s starts and offers %d tools", spec.Name, len(p.Tools))
		for _, skipped := range p.Skipped {
			d.warn("", "the provider %s's tool %s, so it is not offered", spec.Name, skipped)
		}
	}
}

// folders checks that the folders nib keeps sockets, logs and hook records in are the user's alone, as nib uses no other.
func (d *doctor) folders() {
	private := true
	for _, folder := range []struct{ path, without string }{
		{contact.RuntimeDirectory(), "nib shape and the hook cannot reach the session's nib"},
		{hookstate.Directory(), "nib cannot tell subagents apart or see compactions"},
	} {
		if _, err := os.Lstat(folder.path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if !hookstate.Private(folder.path, false) {
			private = false
			d.fail("chmod 700 "+folder.path+", or remove it if it is not yours", "%s is not a folder only you may enter, so nib does not use it: %s", d.short(folder.path), folder.without)
		}
	}
	if private {
		d.ok("nib's private folders are yours alone")
	}
}

// repositories looks for a .git folder that is no repository above the folder or the temporary one: git passes it by, but ripgrep takes the
// folder for a repository, and so applies the .gitignore files below it.
func (d *doctor) repositories() {
	seen := map[string]bool{}
	for _, start := range []string{d.directory, os.TempDir()} {
		for dir := filepath.Clean(start); !seen[dir]; dir = filepath.Dir(dir) {
			seen[dir] = true
			git := filepath.Join(dir, ".git")
			if info, err := os.Lstat(git); err != nil || !info.IsDir() {
				continue
			}
			if _, err := os.Lstat(filepath.Join(git, "HEAD")); err == nil {
				continue
			}
			fix := "see what is in it"
			if entries, err := os.ReadDir(git); err == nil && len(entries) == 0 {
				fix = "rmdir " + git
			}
			d.warn(fix, "%s is no git repository, but ripgrep takes %s for one, so searches below it follow .gitignore files they should not", git, dir)
		}
	}
}

// servers asks the nib servers running now what they are, and passes on what they would alert their users to.
func (d *doctor) servers(ctx context.Context) {
	running, older, silent := server.Running(ctx)
	const restart = "restart those sessions, or reconnect nib in each with /mcp"
	var outdated []string
	alerts := map[string]int{}
	var order []contact.Alert
	for _, s := range running {
		if s.Replaced || s.Version != version() {
			outdated = append(outdated, d.short(s.Directory))
		}
		for _, a := range s.Alerts {
			// What a refused model means is the key's to say, above.
			if strings.HasPrefix(a.ID, server.AlertModel) {
				continue
			}
			if alerts[a.ID] == 0 {
				order = append(order, contact.Alert{ID: a.ID, Text: d.short(s.Directory) + ": " + a.Text})
			}
			alerts[a.ID]++
		}
	}
	current := len(running) - len(outdated)
	if current > 0 {
		d.ok("%d running %s this nib", current, plural(current, "server is", "servers are"))
	}
	if len(outdated) > 0 {
		slices.Sort(outdated)
		d.warn(restart, "%d running %s another nib than this one: %s", len(outdated), plural(len(outdated), "server is", "servers are"), strings.Join(slices.Compact(outdated), ", "))
	}
	if older > 0 {
		d.warn(restart, "%d running %s an older nib, from before nib doctor", older, plural(older, "server is", "servers are"))
	}
	if silent > 0 {
		d.warn("", "%d running %s not answer", silent, plural(silent, "server did", "servers did"))
	}
	for _, a := range order {
		text := a.Text
		if n := alerts[a.ID] - 1; n > 0 {
			text += fmt.Sprintf(" (and in %d more)", n)
		}
		d.warn("", "%s", text)
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// grouped is n with a comma between thousands.
func grouped(n int) string {
	digits := fmt.Sprint(n)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}
