package nibash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/11ways/nib/internal/decider"
	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/names"
	"github.com/11ways/nib/internal/server"
	"github.com/11ways/nib/internal/sh/interp"
)

// A rule is one entry of nib.json's "rules": exact when it names programs and no text, which refuses a matching command always, or vague
// when it is text, which a decision model judges each command against; a vague rule that names programs is asked only of a call that
// runs one of them. A rule with piped is exact even with a text, which then only tells the agent the rule: a nib from before piped reads
// such a rule as a vague one, where without the text it would refuse every run of the program.
type rule struct {
	Program programs `json:"program"`
	// Args is a regular expression the command's arguments, joined by spaces, must match; empty matches any.
	Args string `json:"args"`
	// Piped narrows an exact rule to a program whose output goes into a pipe.
	Piped bool   `json:"piped"`
	Rule  string `json:"rule"`
	// Match is a regular expression a vague rule's command text must match before the decision model is asked; empty asks always.
	Match string `json:"match"`
	Why   string `json:"why"`
	args  *regexp.Regexp
	match *regexp.Regexp
}

func (r rule) exact() bool { return len(r.Program) > 0 && (r.Rule == "" || r.Piped) }

// words are what a refusal tells the agent of the rule: its text and why it holds, whichever it has.
func (r rule) words() string { return strings.TrimSpace(r.Rule + " " + r.Why) }

// runs is the first of commands that the rule's programs and args name, piped when the rule asks for that; ok is false when none does or
// the rule names no programs.
func (r rule) runs(commands []simpleCommand) (simpleCommand, bool) {
	for _, c := range commands {
		if slices.Contains(r.Program, c.program) && (c.piped || !r.Piped) && (r.args == nil || r.args.MatchString(strings.Join(c.args, " "))) {
			return c, true
		}
	}
	return simpleCommand{}, false
}

// programs is one program name or a list of them, matched by base name.
type programs []string

func (p *programs) UnmarshalJSON(data []byte) error {
	var one string
	if json.Unmarshal(data, &one) == nil {
		*p = programs{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return errors.New("programs are a name or a list of names")
	}
	*p = many
	return nil
}

// ruleFile is the rules of one nib.json, or why they cannot be read, the programs it leaves without a memory limit and the folders whose
// deletes are final.
type ruleFile struct {
	path      string
	rules     []rule
	unlimited programs
	// disposable are names and slash paths below the file's folder (disposableFolders).
	disposable []string
	err        error
}

// ruleCache keeps parsed rule files by path while their size and modification time stay the same.
type ruleCache struct {
	mu    sync.Mutex
	files map[string]cachedRules
}

type cachedRules struct {
	size     int64
	modified time.Time
	file     *ruleFile
}

var rulesRead = ruleCache{files: map[string]cachedRules{}}

// load reads path's rules; nil when the file has none and names no program without a limit and no disposable folder.
func (c *ruleCache) load(path string, info os.FileInfo) *ruleFile {
	c.mu.Lock()
	defer c.mu.Unlock()
	if got, ok := c.files[path]; ok && got.size == info.Size() && got.modified.Equal(info.ModTime()) {
		return got.file
	}
	file := parseRules(path)
	c.files[path] = cachedRules{info.Size(), info.ModTime(), file}
	return file
}

func parseRules(path string) *ruleFile {
	data, err := os.ReadFile(path)
	if err != nil {
		return &ruleFile{path: path, err: err}
	}
	var config struct {
		Rules      []rule   `json:"rules"`
		Unlimited  programs `json:"unlimited"`
		Disposable []string `json:"disposable"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return &ruleFile{path: path, err: err}
	}
	if len(config.Rules) == 0 && len(config.Unlimited) == 0 && len(config.Disposable) == 0 {
		return nil
	}
	disposable, err := disposableFolders(config.Disposable)
	if err != nil {
		return &ruleFile{path: path, err: err}
	}
	for i, p := range config.Unlimited {
		config.Unlimited[i] = filepath.Base(p)
	}
	for i := range config.Rules {
		r := &config.Rules[i]
		switch {
		case len(r.Program) == 0 && r.Rule == "":
			return &ruleFile{path: path, err: fmt.Errorf("rule %d needs \"program\", \"rule\" or both", i+1)}
		case r.exact() && r.words() == "":
			return &ruleFile{path: path, err: fmt.Errorf("rule %d names programs but no \"why\" to tell the agent", i+1)}
		case len(r.Program) == 0 && r.Piped:
			return &ruleFile{path: path, err: fmt.Errorf("rule %d has \"piped\" but no \"program\"", i+1)}
		case len(r.Program) == 0 && r.Args != "":
			return &ruleFile{path: path, err: fmt.Errorf("rule %d has \"args\" but no \"program\"", i+1)}
		case r.exact() && r.Match != "":
			return &ruleFile{path: path, err: fmt.Errorf("rule %d has \"match\", which only a vague \"rule\" takes; \"args\" narrows a program", i+1)}
		}
		if r.Args != "" {
			if r.args, err = regexp.Compile(r.Args); err != nil {
				return &ruleFile{path: path, err: fmt.Errorf("rule %d: %v", i+1, err)}
			}
		}
		if r.Match != "" {
			if r.match, err = regexp.Compile(r.Match); err != nil {
				return &ruleFile{path: path, err: fmt.Errorf("rule %d: %v", i+1, err)}
			}
		}
		for j, p := range r.Program {
			r.Program[j] = filepath.Base(p)
		}
	}
	return &ruleFile{path: path, rules: config.Rules, unlimited: config.Unlimited, disposable: disposable}
}

// governing is the nearest nib.json at or above directory that holds rules.
func governing(directory string, tools *engine.Context) *ruleFile {
	return nearest(directory, tools, func(f *ruleFile) bool { return f.err != nil || len(f.rules) > 0 })
}

// nearest is the first nib.json at or above directory that holds what is looked for; under the sandbox only one inside the roots counts.
func nearest(directory string, tools *engine.Context, holds func(*ruleFile) bool) *ruleFile {
	for d := directory; ; {
		path := filepath.Join(d, names.ConfigFile)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			allowed := true
			if tools.Sandbox {
				why, err := tools.Refused(path)
				allowed = err == nil && why == ""
			}
			if allowed {
				if file := rulesRead.load(path, info); file != nil && holds(file) {
					return file
				}
			}
		}
		parent := filepath.Dir(d)
		if parent == d {
			return nil
		}
		d = parent
	}
}

// simpleCommand is one command a call may run, as far as its words are known before it runs: unknown words keep their source text.
type simpleCommand struct {
	program string
	args    []string
	// piped says that what the command prints goes into a pipe, as far as the call's text shows it.
	piped bool
}

func (c simpleCommand) String() string {
	return strings.Join(append([]string{c.program}, c.args...), " ")
}

// shells are the programs whose -c argument is itself a command line.
var shells = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true}

// wrappers run the command that follows their own options, and the short options of each that take the next word as their value.
var wrappers = map[string]string{"env": "uSC", "nohup": "", "exec": "a", "command": "", "builtin": "", "nice": "n", "timeout": "sk",
	"stdbuf": "ioe", "setsid": "", "sudo": "ugCDhpr", "xargs": "nIPdLsaE", "time": "fo", "ionice": "cnp", "chrt": ""}

var (
	duration   = regexp.MustCompile(`^[0-9.]+[smhd]?$`)
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

// scan finds the commands a parsed call may run and the directories it cds into, starting in directory; a cd changes directory for
// what follows it in the source, which is only roughly where those commands run, so the caller applies every directory's rules to the
// whole call.
type scan struct {
	ctx       context.Context
	home      string
	view      namer
	commands  []simpleCommand
	dirs      []string
	directory string
	// reads are the known words of the call that may name files it reads, in source order: arguments and what < redirects in.
	reads []string
	// flow is where the output of the command looked at goes, which what it runs inherits.
	flow flow
}

// flow says which of a command's output and error output go into a pipe.
type flow struct{ out, err bool }

// redirected is where f goes after redirects, taken in order as bash does: 2>&1 >FILE leaves the errors in the pipe. A file, a closed
// output and a descriptor past 2 are no pipe; >(COMMAND) is one.
func (f flow) redirected(redirects []*syntax.Redirect) flow {
	for _, r := range redirects {
		if r.Word == nil {
			continue
		}
		out, err := r.N == nil || r.N.Value == "1", r.N != nil && r.N.Value == "2"
		to := false
		switch r.Op {
		case syntax.RdrOut, syntax.AppOut, syntax.RdrClob:
		case syntax.RdrAll, syntax.AppAll:
			err = true
		case syntax.DplOut:
			switch target := r.Word.Lit(); target {
			case "1":
				to = f.out
			case "2":
				to = f.err
			default:
				// >&FILE takes both, >&- and >&3 the output alone.
				err = err || r.N == nil && strings.Trim(target, "0123456789-") != ""
			}
		default:
			continue
		}
		if p, ok := r.Word.Parts[0].(*syntax.ProcSubst); ok && p.Op == syntax.CmdOut {
			to = true
		}
		if out {
			f.out = to
		}
		if err {
			f.err = to
		}
	}
	return f
}

func (s *scan) node(node syntax.Node, depth int) {
	// outer is the flow at each node walked into, the last the current one's; stages holds that of a pipeline's earlier stages.
	outer := []flow{s.flow}
	stages := map[*syntax.Stmt]bool{}
	was := s.flow
	defer func() { s.flow = was }()
	syntax.Walk(node, func(n syntax.Node) bool {
		if n == nil {
			outer = outer[:len(outer)-1]
			return true
		}
		now := outer[len(outer)-1]
		switch n := n.(type) {
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				stages[n.X] = n.Op == syntax.PipeAll
			}
		case *syntax.Stmt:
			all, stage := stages[n]
			if stage {
				now.out = true
			}
			// |& sends the errors along with the output, after the stage's own redirects.
			if now = now.redirected(n.Redirs); all {
				now.err = now.out
			}
			for _, r := range n.Redirs {
				if r.Op == syntax.RdrIn && r.Word != nil {
					if word, known := s.word(r.Word); known {
						s.reads = append(s.reads, word)
					}
				}
			}
		case *syntax.CmdSubst:
			// $(...) keeps the output for the shell; its errors go where the call's do.
			now.out = false
		case *syntax.ProcSubst:
			now.out = now.out || n.Op == syntax.CmdIn
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				break
			}
			words := make([]string, len(n.Args))
			known := make([]bool, len(n.Args))
			for i, w := range n.Args {
				words[i], known[i] = s.word(w)
			}
			for i := 1; i < len(words); i++ {
				if known[i] {
					s.reads = append(s.reads, words[i])
				}
			}
			s.flow = now
			s.command(words, known, depth)
		}
		outer = append(outer, now)
		return true
	})
}

// wrapped is how many of words, a command line whose first word is known, a wrapper takes before the command it runs; ok is false where the
// program is no wrapper.
func wrapped(words []string, known []bool) (n int, ok bool) {
	wrapper := filepath.Base(words[0])
	values, ok := wrappers[wrapper]
	if !ok {
		return 0, false
	}
	n = 1
	// An assignment's value need not be known to pass over it.
	for n < len(words) && (known[n] && strings.HasPrefix(words[n], "-") || assignment.MatchString(words[n])) {
		if len(words[n]) == 2 && words[n][0] == '-' && strings.ContainsRune(values, rune(words[n][1])) {
			n++
		}
		n++
	}
	if wrapper == "timeout" && n < len(words) && (!known[n] || duration.MatchString(words[n])) {
		n++
	}
	return min(n, len(words)), true
}

// command records one command line and looks into what it runs: a cd's directory, a wrapper's command, a shell's -c script, eval's words.
func (s *scan) command(words []string, known []bool, depth int) {
	for len(words) > 0 && known[0] {
		i, ok := wrapped(words, known)
		if !ok {
			break
		}
		s.commands = append(s.commands, s.runs(filepath.Base(words[0]), words[1:i]))
		words, known = words[i:], known[i:]
	}
	if len(words) == 0 {
		return
	}
	program := words[0]
	if known[0] {
		program = filepath.Base(program)
	}
	s.commands = append(s.commands, s.runs(program, words[1:]))
	if !known[0] {
		return
	}
	switch {
	case program == "git":
		// A rule on a subcommand's arguments is one on them behind git's own options too, as in git -C dir push.
		if globals, dirs, subcommand, rest, ok := gitArgs(words); ok && len(globals) > 0 {
			s.commands = append(s.commands, s.runs("git", append([]string{subcommand}, rest...)))
			directory := s.directory
			for _, d := range dirs {
				directory = absolute(directory, d)
			}
			s.dirs = append(s.dirs, directory)
		}
	case program == "find":
		for i, word := range words {
			if (word == "-exec" || word == "-execdir" || word == "-ok" || word == "-okdir") && i+1 < len(words) {
				end := i + 1
				for end < len(words) && words[end] != ";" && words[end] != "+" {
					end++
				}
				s.command(words[i+1:end], known[i+1:end], depth+1)
			}
		}
	case program == gitEach:
		// git-each runs git in every repository below its directory: rules on git judge that git, and each repository's own rules count.
		_, git := eachWords(words[1:])
		s.commands = append(s.commands, s.runs("git", git))
		if repositories, _, err := engine.Repositories(s.ctx, s.directory); err == nil {
			s.dirs = append(s.dirs, repositories...)
		}
	case program == "cd" && len(words) > 1 && known[1]:
		target := words[1]
		if !filepath.IsAbs(target) {
			target = filepath.Join(s.directory, target)
		}
		s.directory = filepath.Clean(target)
		s.dirs = append(s.dirs, s.directory)
	case shells[program] && depth < 4:
		for i := 1; i < len(words); i++ {
			if !known[i] || !strings.HasPrefix(words[i], "-") {
				// The script it runs: bash ./gradlew is gradlew.
				s.command(words[i:], known[i:], depth+1)
				break
			}
			if !strings.HasPrefix(words[i], "--") && strings.Contains(words[i], "c") {
				if i+1 < len(words) && known[i+1] {
					s.source(words[i+1], depth+1)
				}
				break
			}
			if words[i] == "-o" || words[i] == "-O" {
				i++
			}
		}
	case (program == "." || program == "source") && len(words) > 1:
		s.command(words[1:], known[1:], depth+1)
	case program == "eval" && depth < 4 && !slices.Contains(known[1:], false):
		s.source(strings.Join(words[1:], " "), depth+1)
	}
}

// runs is a command as the scan finds it here.
func (s *scan) runs(program string, args []string) simpleCommand {
	return simpleCommand{program, args, s.flow.out || s.flow.err}
}

// source scans a command line a command passes to a shell; one that does not parse is left to the shell to refuse.
func (s *scan) source(text string, depth int) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(text), "")
	if err == nil {
		s.node(file, depth)
	}
}

// programs are the distinct programs the call may run, in the order found.
func (s *scan) programs() []string {
	var found []string
	for _, c := range s.commands {
		if !slices.Contains(found, c.program) {
			found = append(found, c.program)
		}
	}
	return found
}

// word is w's value when it is known before the call runs: literals and quotes, with ~ and ~name/ expanded; else its source text.
func (s *scan) word(w *syntax.Word) (string, bool) {
	var b strings.Builder
	for i, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			value := p.Value
			if i == 0 && strings.HasPrefix(value, "~") {
				name, rest, _ := strings.Cut(value[1:], "/")
				home := s.home
				if name != "" {
					found, ok := "", false
					if s.view != nil {
						found, ok = s.view.Home(name)
					}
					if !ok {
						return source(w), false
					}
					home = found
				}
				value = home
				if rest != "" || strings.Contains(p.Value, "/") {
					value += "/" + rest
				}
			}
			b.WriteString(value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, inner := range p.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok {
					return source(w), false
				}
				b.WriteString(lit.Value)
			}
		default:
			return source(w), false
		}
	}
	return b.String(), true
}

func source(node syntax.Node) string {
	var b strings.Builder
	syntax.NewPrinter().Print(&b, node)
	return b.String()
}

// ruled is the refusal of a command of a running call that an exact rule names now that its words are expanded, which the check of the command
// line as written could not see, as in t=build; ./tool $t; "" for one no rule names. Where a running command's output goes it does not know,
// so a piped rule holds for the line as written alone.
func (c *call) ruled(ctx context.Context, name string, args []string) string {
	hc := interp.HandlerCtx(ctx)
	home, _ := os.UserHomeDir()
	sc := &scan{ctx: ctx, home: home, view: c.names, directory: hc.Dir}
	known := make([]bool, len(args)+1)
	for i := range known {
		known[i] = true
	}
	files := []*ruleFile{c.rulesAt(c.tools.Directory), c.rulesAt(hc.Dir)}
	if files[0] == nil && files[1] == nil && name != "git" && name != gitEach && !shells[filepath.Base(name)] {
		return ""
	}
	sc.command(append([]string{name}, args...), known, 0)
	for _, d := range sc.dirs {
		files = append(files, c.rulesAt(d))
	}
	for _, f := range files {
		if f == nil || f.err != nil {
			continue
		}
		for _, r := range f.rules {
			if !r.exact() {
				continue
			}
			if found, ok := r.runs(sc.commands); ok {
				return fmt.Sprintf("[%s did not run, nor what came after it: it is against a rule in %s: %s]", found, f.path, r.words())
			}
		}
	}
	return ""
}

// rulesAt is governing for a running call, which looks each directory up once.
func (c *call) rulesAt(directory string) *ruleFile {
	c.mu.Lock()
	defer c.mu.Unlock()
	if found, ok := c.rules[directory]; ok {
		return found
	}
	if c.rules == nil {
		c.rules = map[string]*ruleFile{}
	}
	found := governing(directory, c.tools)
	c.rules[directory] = found
	return found
}

// ruleCheck is what the rules say of a call before it runs: why it is refused, or notes to show beside its output.
type ruleCheck struct {
	refusal string
	notes   []string
}

// checkRules judges a parsed call against the rules of the directory it starts in and every directory it cds into, before anything runs.
func (s *Shell) checkRules(ctx context.Context, sess *session, file *syntax.File, request server.ShellCall, tools *engine.Context, view namer) ruleCheck {
	home, _ := os.UserHomeDir()
	sc := &scan{ctx: ctx, home: home, view: view, directory: tools.Directory}
	sc.node(file, 0)
	var files []*ruleFile
	for _, d := range append([]string{tools.Directory}, sc.dirs...) {
		if f := governing(d, tools); f != nil && !slices.Contains(files, f) {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		return ruleCheck{}
	}
	var broken []string
	type vague struct {
		file *ruleFile
		rule rule
	}
	var vagues []vague
	for _, f := range files {
		if f.err != nil {
			return ruleCheck{refusal: fmt.Sprintf("[nothing ran: the rules in %s cannot be read: %v; fix that file]", f.path, f.err)}
		}
		for _, r := range f.rules {
			if !r.exact() {
				// A vague rule whose pattern the command text misses, or whose programs the call does not run, cannot apply, so no model is
				// asked about it.
				_, runs := r.runs(sc.commands)
				if (r.match == nil || r.match.MatchString(request.Command)) && (len(r.Program) == 0 || runs) {
					vagues = append(vagues, vague{f, r})
				}
				continue
			}
			if c, ok := r.runs(sc.commands); ok {
				broken = append(broken, fmt.Sprintf("[nothing ran: %s is against a rule in %s: %s]", c, f.path, r.words()))
			}
		}
	}
	if len(broken) > 0 {
		return ruleCheck{refusal: strings.Join(broken, "\n") + s.skimHint(sc, tools)}
	}
	if len(vagues) == 0 {
		return ruleCheck{}
	}
	judge, _ := s.decider.(decider.RuleJudge)
	if judge == nil {
		return ruleCheck{notes: sess.uncheckedOnce(vagues[0].file.path, "no decision model is configured")}
	}
	texts := make([]string, len(vagues))
	for i, v := range vagues {
		texts[i] = v.rule.Rule
	}
	verdict := judge.Breaks(ctx, decider.RuleQuestion{Command: request.Command, Programs: sc.programs(), Purpose: request.Description, Directory: tools.Directory, Rules: texts})
	if verdict.Failure != "" {
		return ruleCheck{notes: sess.uncheckedOnce(vagues[0].file.path, verdict.Failure)}
	}
	for _, i := range verdict.Broken {
		v := vagues[i]
		line := fmt.Sprintf("[nothing ran: %s judged it against a rule in %s: %s", verdict.Who, v.file.path, v.rule.Rule)
		if v.rule.Why != "" {
			line += " " + v.rule.Why
		}
		broken = append(broken, line+"]")
	}
	if len(broken) == 0 {
		return ruleCheck{}
	}
	return ruleCheck{refusal: strings.Join(broken, "\n") + s.skimHint(sc, tools)}
}

// skimHint points a refused call that reads logs of nib's shells, as an argument or a redirect, at skim, which answers from a log without a
// pipe; "" when it reads none.
func (s *Shell) skimHint(sc *scan, tools *engine.Context) string {
	var logs []string
	for _, read := range sc.reads {
		if !filepath.IsAbs(read) {
			read = filepath.Join(tools.Directory, read)
		}
		if read = filepath.Clean(read); s.logs.holds(read) {
			if shown := tools.Display(read); !slices.Contains(logs, shown) {
				logs = append(logs, shown)
			}
		}
	}
	if len(logs) == 0 {
		return ""
	}
	return fmt.Sprintf("\n[%s %s with an expect answers this without a pipe]", engine.Skim, strings.Join(logs, ", "))
}

// uncheckedOnce is the note that a file's vague rules went unchecked, shown to an agent once per file and reason.
func (sess *session) uncheckedOnce(path, reason string) []string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	key := path + "\x00" + reason
	if sess.unchecked[key] {
		return nil
	}
	if sess.unchecked == nil {
		sess.unchecked = map[string]bool{}
	}
	sess.unchecked[key] = true
	return []string{fmt.Sprintf("[the vague rules in %s were not checked (%s); the command ran]", path, reason)}
}
