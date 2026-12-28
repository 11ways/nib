// Command nib is a stdio MCP server that gives coding agents hashline file tools and nibash, plus its setup and Claude Code hook.
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/11ways/nib/internal/contact"
	"github.com/11ways/nib/internal/decider"
	// Answers nib hook before main starts.
	_ "github.com/11ways/nib/internal/hookmain"
	"github.com/11ways/nib/internal/names"
	"github.com/11ways/nib/internal/platform"
	"github.com/11ways/nib/internal/providers"
	"github.com/11ways/nib/internal/server"
	"github.com/11ways/nib/internal/setup"
)

const usage = `nib: hashline file tools and a shell for coding agents
  nib                  run the MCP server on stdio
  nib --provider NAME=PROGRAM
                       also offer the tools of PROGRAM (run as PROGRAM nib-provider) as NAME_TOOL; repeatable
  nib setup            register nib in this folder (.mcp.json, .claude/settings.local.json, opencode.json); --user for every project, --dry-run to preview,
                       --provider NAME=PROGRAM to host a provider (NAME= stops hosting it), --decider KIND[:MODEL,...], --summary LIST, --gateway URL and --opencode PROGRAM for every nib
  nib doctor           check nib as a session in this folder gets it: program, registration, models and their key, providers, running servers
  nib hook             Claude Code hook: refuses the built-in Read for files nib reads better, tells nib's server which subagent calls it, and tells the agent the named directories a message uses
  nib shape --log PATH --purpose TEXT [--exit N] [--command TEXT]
                       print what nibash would show of a program whose whole output is the log at PATH, for tools that keep their own logs
  nib worktree add ARGS
                       git worktree add with the same ARGS, its files sharing their data on disk with this worktree's where they can, for tools that run git
  nib stats [--since 7d|12h|DATE] [--limit N]
                       count what the decision models and summarizers did, from the ledger every nib keeps of them
  nib stats fallbacks [--since 7d|12h|DATE] [--limit N] [--host HOST]... [--json]
                       count the forms nib's own commands handed to a real program, by reason, here and on each HOST over ssh
  nib stats tools [--since 7d|12h|DATE] [--limit N] [--host HOST]... [--json]
                       count the calls nib's own tools refused, by tool and reason, and how the agent's next call of the tool went
  nib --version        print the version`

// Keep the release name stable even when Go stamps an untagged checkout with a pseudo-version.
const releaseVersion = "v0.2.0"

func version() string {
	info, _ := debug.ReadBuildInfo()
	return buildVersion(info)
}

func buildVersion(info *debug.BuildInfo) string {
	v := releaseVersion
	if info == nil {
		return v
	}
	revision := ""
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			if len(setting.Value) >= 8 {
				revision = setting.Value[:8]
			}
		case "vcs.modified":
			if setting.Value == "true" {
				v += "+dirty"
			}
		}
	}
	if revision != "" {
		return v + " " + revision
	}
	return v
}

func main() {
	var specs []providers.Spec
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "setup":
			os.Exit(runSetup(os.Args[2:]))
		case "shape":
			os.Exit(runShape(os.Args[2:]))
		case "worktree":
			os.Exit(runWorktree(os.Args[2:]))
		case "doctor":
			os.Exit(runDoctor(os.Args[2:]))
		case "stats":
			os.Exit(runStats(os.Args[2:]))
		case "--version", "-v":
			fmt.Println("nib " + version())
			return
		case "--help", "-h":
			fmt.Println(usage)
			return
		}
		var err error
		if specs, err = serverFlags(os.Args[1:]); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n%s\n", err, usage)
			os.Exit(2)
		}
	}
	outlive(platform.Ignored...)
	directory := os.Getenv("NIB_DIRECTORY")
	if directory == "" {
		directory, _ = os.Getwd()
	}
	table, notes := names.Load(directory)
	for _, note := range notes {
		fmt.Fprintln(os.Stderr, "nib: "+note)
	}
	choice, problem, err := deciderChoice(os.Getenv)
	if problem != nil {
		fmt.Fprintln(os.Stderr, "nib: the decider choice nib setup remembered is not used:", problem)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "nib:", err)
		os.Exit(1)
	}
	memory, err := memoryLimit(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nib:", err)
		os.Exit(1)
	}
	writes, err := writesLimit(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nib:", err)
		os.Exit(1)
	}
	options := server.Options{
		Directory:           directory,
		ConfirmOutsideRoots: os.Getenv("NIB_CONFIRM_OUTSIDE_ROOTS") == "1",
		Sandbox:             os.Getenv("NIB_SANDBOX") == "1",
		Names:               table,
		Version:             version(),
		// Claude Code tells a server nothing of its channels; the launcher that names nib's says so in NIB_CHANNEL.
		Channel: server.ChannelOn(),
		// Read anew each time, as Claude Code takes a change of its settings during a session.
		Excludes: func() []string {
			home, _ := os.UserHomeDir()
			return setup.InstructionExcludes(directory, home, setup.ManagedFolder(), os.Getenv)
		},
	}
	// Sandbox mode confines nibash's programs with bwrap, which only Linux has; without it nib would run them unconfined, so it stops.
	if options.Sandbox && os.Getenv("NIB_SHELL") != "0" {
		if _, err := exec.LookPath("bwrap"); err != nil {
			fmt.Fprintln(os.Stderr, "nib: NIB_SANDBOX=1 runs nibash's programs in bwrap, which this system lacks (it exists on Linux only); install it, or set NIB_SHELL=0 to offer the file tools alone")
			os.Exit(1)
		}
	}
	// The names agents got in this directory before, theirs and nib's, are named from the start; NIB_AUTO_NAMES=0 turns both off.
	if file := names.LearnedFile(table.Base); file != "" && os.Getenv("NIB_AUTO_NAMES") != "0" {
		options.NamesFile = file
		table.AddLearned(file)
	}
	ctx, stop := signal.NotifyContext(context.Background(), endings()...)
	defer stop()
	options.Providers, options.Alerts = startProviders(ctx, specs, directory, options.Sandbox && os.Getenv("NIB_PROVIDERS_SANDBOX") != "1")
	// nib shape run by a program of the same Claude Code session (another MCP server, a Bash command, a hook) or by one of this server's
	// own programs asks this server.
	key := contact.Key(os.Getenv)
	listener, err := server.ListenShape(key)
	// Under Claude Code nib's hook tells the session's socket of every tool call.
	options.Hooked = listener != nil && contact.ParentKey(os.Getenv) != ""
	s := newServer(options, choice.New(), choice.Summarizer(), memory, writes)
	if err != nil {
		fmt.Fprintln(os.Stderr, "nib: nib shape requests are not taken:", err)
	} else if listener != nil {
		os.Setenv(contact.SocketEnv, contact.SocketPath(key))
		go s.ServeShape(ctx, listener)
		defer listener.Close()
	}
	// After a /clear, Claude Code's hooks and commands know the session by a new id; its process, which started this server, stays.
	if parent := contact.ParentKey(os.Getenv); parent != "" {
		if listener, err := server.ListenShape(parent); err == nil && listener != nil {
			go s.ServeShape(ctx, listener)
			defer listener.Close()
		}
	}
	err = s.Run(ctx, s.Transport(&mcp.StdioTransport{}))
	s.Close()
	for _, p := range options.Providers {
		p.Close()
	}
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "nib:", err)
		os.Exit(1)
	}
}

// deciderChoice is the decider and summarizers env chooses: a choice nib setup remembered applies unless env makes one of its own; problem is
// why a remembered one is not used.
func deciderChoice(env func(string) string) (choice decider.Config, problem, err error) {
	home, _ := os.UserHomeDir()
	saved, problem := setup.RememberedDecider(home, env)
	choice, err = decider.Parse(decider.Layered(env, saved))
	return choice, problem, err
}

// serverFlags reads the server's flags: --provider NAME=PROGRAM or --provider=NAME=PROGRAM, each name once.
func serverFlags(args []string) ([]providers.Spec, error) {
	var specs []providers.Spec
	for i := 0; i < len(args); i++ {
		value, ok := strings.CutPrefix(args[i], "--provider=")
		if !ok {
			if args[i] != "--provider" || i+1 == len(args) {
				return nil, fmt.Errorf("Unknown command or option %s", args[i])
			}
			i++
			value = args[i]
		}
		spec, err := providers.ParseSpec(value)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(specs, func(s providers.Spec) bool { return s.Name == spec.Name }) {
			return nil, fmt.Errorf("--provider %s is given twice", spec.Name)
		}
		specs = append(specs, spec)
	}
	return specs, nil
}

// startProviders starts every provider at once, leaving out with a note on stderr and an alert each that fails, and all of them when sandboxed.
func startProviders(ctx context.Context, specs []providers.Spec, directory string, sandboxed bool) ([]*providers.Provider, []contact.Alert) {
	if len(specs) > 0 && sandboxed {
		fmt.Fprintln(os.Stderr, "nib: providers are off under NIB_SANDBOX=1, as they run outside the sandbox; set NIB_PROVIDERS_SANDBOX=1 too to host them")
		return nil, nil
	}
	started := make([]*providers.Provider, len(specs))
	failed := make([]contact.Alert, len(specs))
	var wait sync.WaitGroup
	for i, spec := range specs {
		wait.Go(func() {
			p, err := providers.Start(ctx, spec, directory)
			if err != nil {
				failed[i] = contact.Alert{ID: "provider:" + spec.Name, Text: fmt.Sprintf("the provider %v; its tools are not offered in this session", err)}
				fmt.Fprintf(os.Stderr, "nib: provider %v; its tools are not offered\n", err)
				return
			}
			for _, skipped := range p.Skipped {
				fmt.Fprintf(os.Stderr, "nib: provider %s's tool %s, so it is not offered\n", p.Name, skipped)
			}
			started[i] = p
		})
	}
	wait.Wait()
	return slices.DeleteFunc(started, func(p *providers.Provider) bool { return p == nil }), slices.DeleteFunc(failed, func(a contact.Alert) bool { return a.ID == "" })
}

// endings are the signals that end nib after the programs it runs, which a signal nib does not take would leave running. The end of the
// terminal is one, but for a nib whose parent had it ignored, as nohup does.
func endings() []os.Signal {
	signals := []os.Signal{syscall.SIGTERM, syscall.SIGINT}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	return signals
}

// outlive makes nib take and drop each of signals, so a write past a file size limit fails with EFBIG rather than ending nib mid-write. An
// ignored signal would be inherited by the programs nibash starts, which bash's, under the same parent, would get at its default; one nib's
// parent gave it ignored stays so, as bash's programs would inherit it too.
func outlive(signals ...os.Signal) {
	for _, sig := range signals {
		if !signal.Ignored(sig) {
			signal.Notify(make(chan os.Signal, 1), sig)
		}
	}
}
