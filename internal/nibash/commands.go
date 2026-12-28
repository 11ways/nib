package nibash

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/11ways/nib/internal/engine"
)

// countAfter is how long a writer whose reader stopped keeps counting, for a fact like "20 of 312 matches".
const countAfter = 2 * time.Second

// invocation is one run of a nib command.
type invocation struct {
	ctx    context.Context
	call   *call
	name   string
	dir    string
	stderr io.Writer
	// env is what a real program the command runs gets beside the shell's environment, as COLUMNS for git.
	env []string
	in  *input
	out *output
	// inLink is the link the command reads, for facts about what its writer saw.
	inLink *link
	// outLink is the link it writes, whose stats it keeps.
	outLink *link
}

// plan is a command whose options nibash implements, ready to run.
type plan interface {
	run(inv *invocation) int
}

// command is one of nibash's own commands; prepare refuses with errUnsupported for anything it does not implement. renders marks a command
// that runs the real program and only reshapes its output, which has no rows to edit from; into another nib command its lines go as the
// program printed them. prepare refuses with errForeign for a form it never handles, which then runs as the system program without a note.
type command struct {
	name    string
	prepare func(name string, args []string) (plan, error)
	renders bool
	// rows marks a command that prints a file's lines as rows, which a real program after it gets as plain text without their numbers.
	rows bool
	// alias marks another name of the command before it, which the server instructions leave out.
	alias bool
}

// ownCommands are nibash's own commands, in the order the tool description and the server instructions name them.
var ownCommands = []command{
	{name: "cat", prepare: prepareCat, rows: true},
	{name: "head", prepare: prepareHead, rows: true},
	{name: "tail", prepare: prepareTail, rows: true},
	{name: "grep", prepare: prepareGrep, rows: true},
	{name: "egrep", prepare: prepareGrep, rows: true, alias: true},
	{name: "fgrep", prepare: prepareGrep, rows: true, alias: true},
	{name: "rg", prepare: prepareRg, rows: true},
	{name: "sed", prepare: prepareSed, rows: true},
	{name: "cut", prepare: prepareCut, rows: true},
	{name: "wc", prepare: prepareWc},
	{name: "git", prepare: prepareGit, renders: true},
	{name: "find", prepare: prepareFind, renders: true},
	{name: "ls", prepare: prepareLs, renders: true},
	{name: "ps", prepare: preparePs, renders: true},
	{name: gitEach, prepare: prepareGitEach, renders: true},
	{name: busyName, prepare: prepareBusy, renders: true},
}

// commands are nibash's own commands by name.
var commands = func() map[string]command {
	byName := map[string]command{}
	for _, c := range ownCommands {
		byName[c.name] = c
	}
	return byName
}()

// ownNames lists the commands that pass file lines on, every name of each, as "cat, head, ... and wc", the way the tool description names them.
func ownNames() string {
	var names []string
	for _, c := range ownCommands {
		if c.renders {
			continue
		}
		names = append(names, c.name)
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// fail prints a GNU-style error for a command.
func (inv *invocation) fail(format string, args ...any) {
	fmt.Fprintf(inv.stderr, inv.name+": "+format+"\n", args...)
}

// isStdin says whether an operand names the command's own standard input.
func isStdin(operand string) bool {
	switch operand {
	case "-", "/dev/stdin", "/dev/fd/0", "/proc/self/fd/0":
		return true
	}
	return false
}

// path is an operand made absolute against the shell's directory.
func (inv *invocation) path(operand string) string {
	if filepath.IsAbs(operand) {
		return operand
	}
	return filepath.Join(inv.dir, operand)
}

// lineSpan is "line N" or "lines N-M".
func lineSpan(first, last int) string {
	if first == last {
		return fmt.Sprintf("line %d", first)
	}
	return fmt.Sprintf("lines %d-%d", first, last)
}

func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// --- rg

type rgPlan struct {
	args     []string
	number   bool
	list     bool
	count    bool
	only     bool
	context  bool
	withName bool
	noName   bool
	operands []string
	pattern  string
	// given is whether pattern was given as the first operand; it may be empty.
	given bool
	// quiet is -q: only the exit status tells whether anything matched.
	quiet bool
}

func (p *rgPlan) printsRows() bool { return !p.list && !p.count && !p.quiet }

// rgSpec holds the options that change what ripgrep searches or finds, which go to it as they are, and those that change how nib prints it.
var rgSpec = optionSpec{
	flags:  "niSFwlcvuNaPxLUzsoHIq",
	values: "gtTABCmefjEd",
	long: map[string]string{
		"text": "a", "pcre2": "P", "line-regexp": "x", "follow": "L", "multiline": "U", "search-zip": "z", "case-sensitive": "s", "unrestricted": "u",
		"only-matching": "o", "with-filename": "H", "no-filename": "I", "quiet": "q", "crlf": "", "no-ignore-vcs": "", "no-ignore-parent": "", "no-ignore-global": "",
		"no-ignore-dot": "", "no-ignore-exclude": "", "no-ignore-files": "", "no-ignore-messages": "", "no-messages": "", "one-file-system": "",
		"multiline-dotall": "", "no-config": "", "binary": "", "glob-case-insensitive": "", "no-heading": "", "no-unicode": "", "mmap": "", "no-mmap": "",
		"file=": "f", "threads=": "j", "encoding=": "E", "max-depth=": "d", "iglob=": "", "sort=": "", "sortr=": "", "max-filesize=": "", "type-add=": "",
		"engine=": "", "ignore-file=": "", "dfa-size-limit=": "", "regex-size-limit=": "",
		"line-number": "n", "ignore-case": "i", "smart-case": "S", "fixed-strings": "F", "word-regexp": "w", "files-with-matches": "l",
		"count": "c", "invert-match": "v", "hidden": "", "no-ignore": "", "no-line-number": "N", "glob=": "g", "type=": "t", "type-not=": "T",
		"after-context=": "A", "before-context=": "B", "context=": "C", "max-count=": "m", "regexp=": "e", "color=": "", "colour=": "",
	},
}

// rgForeign are the options with which ripgrep prints its help or what it knows.
var rgForeign = []string{"-h", "--help", "-V", "--version", "--type-list"}

func prepareRg(name string, args []string) (plan, error) {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--files" {
			return &listerPlan{name: name, args: args, parse: pathLines}, nil
		}
		if slices.Contains(rgForeign, a) {
			return nil, errForeign
		}
	}
	options, operands, err := parseOptions(rgSpec, args)
	if err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("rg"); err != nil {
		return nil, unsupported("rg without rg on PATH")
	}
	p := &rgPlan{}
	patterns := 0
	for _, o := range options {
		switch o.name {
		case "n":
			p.number = true
		case "N":
			p.number = false
		case "l":
			// List and count come from ripgrep's JSON events: given -l or -c, ripgrep prints plain paths or counts instead.
			p.list = true
			continue
		case "c":
			p.count = true
			continue
		case "A", "B", "C":
			p.context = true
		case "e", "f":
			patterns++
		case "o":
			p.only = true
			continue
		case "q":
			p.quiet = true
			continue
		case "H":
			p.withName, p.noName = true, false
			continue
		case "I":
			p.withName, p.noName = false, true
			continue
		case "no-heading", "no-config":
			continue
		case "color", "colour":
			if o.value != "never" && o.value != "auto" {
				return nil, unsupported("option --color=" + o.value)
			}
			continue
		}
		switch {
		case len(o.name) == 1 && strings.Contains(rgSpec.values, o.name):
			p.args = append(p.args, "-"+o.name, o.value)
		case len(o.name) == 1:
			p.args = append(p.args, "-"+o.name)
		default:
			if _, valued := rgSpec.long[o.name+"="]; valued {
				p.args = append(p.args, "--"+o.name+"="+o.value)
			} else {
				p.args = append(p.args, "--"+o.name)
			}
		}
	}
	if p.only && (p.count || p.list || p.context) {
		return nil, unsupported("rg -o with -c, -l or context")
	}
	if patterns == 0 {
		if len(operands) == 0 {
			return nil, unsupported("rg without a pattern")
		}
		p.pattern, p.given, operands = operands[0], true, operands[1:]
	}
	p.operands = operands
	return p, nil
}

type rgEvent struct {
	Type string `json:"type"`
	Data struct {
		Path struct {
			Text string `json:"text"`
		} `json:"path"`
		LineNumber int `json:"line_number"`
		// BinaryOffset is where ripgrep met the first NUL byte of a binary file.
		BinaryOffset   *int64 `json:"binary_offset"`
		AbsoluteOffset int64  `json:"absolute_offset"`
		Lines          struct {
			Text  string `json:"text"`
			Bytes []byte `json:"bytes"`
		} `json:"lines"`
		Submatches []struct {
			Match struct {
				Text string `json:"text"`
			} `json:"match"`
			Start int `json:"start"`
			End   int `json:"end"`
		} `json:"submatches"`
		Stats struct {
			MatchedLines int `json:"matched_lines"`
		} `json:"stats"`
	} `json:"data"`
}

// rgHeld is how many matches of a file wait for its end, and rgBuffer how far into a file ripgrep looks for a NUL byte before it prints any.
const (
	rgHeld   = 5000
	rgBuffer = 64 << 10
)

// run runs ripgrep itself, so every match and every file it searches is ripgrep's own decision; its rows then take their origin from nib's
// copy of each file.
func (p *rgPlan) run(inv *invocation) int {
	form := "--json"
	if p.quiet {
		form = "--quiet"
	}
	args := append([]string{form, "--no-config"}, p.args...)
	if p.given {
		args = append(args, "--regexp="+p.pattern)
	}
	args = append(append(args, "--"), p.operands...)
	cmd := exec.CommandContext(inv.ctx, "rg", args...)
	cmd.Dir = inv.dir
	cmd.Stderr = inv.stderr
	reads := len(p.operands) == 0 || slices.Contains(p.operands, "-")
	// processes are the lines of ps among those ripgrep reads, by number, which the terminal prints short as grep's.
	processes := map[int]*processLine{}
	if reads && inv.in.reader != nil && inv.in.rows == nil {
		cmd.Stdin = inv.in.file
	} else if reads && (inv.in.link != nil || inv.in.rows != nil) {
		// Records from other nib commands reach ripgrep as their text.
		var buffer bytes.Buffer
		for line := 1; ; line++ {
			r, ok := inv.in.next()
			if !ok {
				break
			}
			if r.isProcess() {
				processes[line] = r.process
			}
			buffer.WriteString(r.bytes() + r.lineBreak())
		}
		cmd.Stdin = &buffer
	}
	var exit *exec.ExitError
	if p.quiet {
		if err := cmd.Run(); errors.As(err, &exit) {
			return exit.ExitCode()
		} else if err != nil {
			inv.fail("%v", err)
			return 2
		}
		return 0
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		inv.fail("%v", err)
		return 2
	}
	if err := cmd.Start(); err != nil {
		inv.fail("%v", err)
		return 2
	}
	sources := map[string]*engine.Source{}
	source := func(path string) *engine.Source {
		if s, ok := sources[path]; ok {
			return s
		}
		s := inv.open(path, true)
		sources[path] = s
		return s
	}
	paths := map[string]bool{}
	var order []string
	counts := map[string]int{}
	total, files := 0, 0
	stopped := false
	lastLine := map[string]int{}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	multiple := len(p.operands) != 1 || p.withName
	if len(p.operands) == 1 {
		if info, err := os.Stat(inv.path(p.operands[0])); err == nil && info.IsDir() {
			multiple = true
		}
	}
	names := func(path string) bool {
		if path == "<stdin>" {
			// ripgrep names its standard input only beside other files.
			return p.withName || len(p.operands) > 1 && !p.noName
		}
		return (multiple || p.withName) && !p.noName
	}
	show := func(event rgEvent) {
		path := event.Data.Path.Text
		named := names(path)
		if !paths[path] {
			paths[path] = true
			order = append(order, path)
		}
		if event.Type == "match" {
			total++
			counts[path]++
			if counts[path] == 1 {
				files++
			}
		}
		if stopped || p.list || p.count {
			return
		}
		sep := ":"
		if event.Type == "context" {
			sep = "-"
		}
		if p.context && lastLine[path] > 0 && event.Data.LineNumber > lastLine[path]+1 {
			inv.out.emit(record{text: "--", separator: true})
		}
		// A match of -U is all the lines it is on; every other event is one line.
		raw := event.Data.Lines.Text
		if event.Data.Lines.Bytes != nil {
			raw = string(event.Data.Lines.Bytes)
		}
		texts := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
		if p.only {
			texts = nil
			for _, m := range event.Data.Submatches {
				texts = append(texts, m.Match.Text)
			}
		}
		for i, text := range texts {
			number := event.Data.LineNumber
			if !p.only {
				number += i
			}
			lastLine[path] = number
			prefix := ""
			if named {
				prefix = path + sep
			}
			if p.number {
				prefix += strconv.Itoa(number) + sep
			}
			r := lineRecord(text, true).prefixed(prefix)
			r.match, r.context, r.input = event.Type == "match", event.Type == "context", path
			if process := processes[number]; process != nil && path == "<stdin>" {
				var spans [][]int
				for _, m := range event.Data.Submatches {
					spans = append(spans, []int{m.Start, m.End})
				}
				r.process = process.matched(spans)
			}
			if s := source(path); !p.only && s != nil && s.View != nil {
				r.origin = &origin{source: s, line: number}
			}
			if !inv.out.emit(r) {
				stopped = true
				break
			}
		}
	}
	// A file's first rows wait until ripgrep says whether it is binary, which its JSON tells only at the file's end.
	var held []rgEvent
	holds := true
	release := func() {
		for _, event := range held {
			show(event)
		}
		held = nil
	}
	for scanner.Scan() {
		var event rgEvent
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		switch event.Type {
		case "begin":
			held, holds = nil, true
		case "match", "context":
			if held = append(held, event); !holds || len(held) == rgHeld {
				holds = false
				release()
			}
		case "end":
			path := event.Data.Path.Text
			offset := event.Data.BinaryOffset
			if offset == nil || p.list || p.count {
				release()
				break
			}
			matched := counts[path] > 0 || slices.ContainsFunc(held, func(e rgEvent) bool { return e.Type == "match" })
			note := "WARNING: stopped searching binary file after match"
			if slices.Contains(p.operands, path) || path == "<stdin>" {
				// Of a file it was given ripgrep shows what it found before it met the NUL byte, past its first buffer.
				note = "binary file matches"
				held = slices.DeleteFunc(held, func(e rgEvent) bool { return *offset < rgBuffer || e.Data.AbsoluteOffset >= *offset })
			}
			release()
			if matched {
				if note = fmt.Sprintf("%s (found \"\\0\" byte around offset %d)", note, *offset); names(path) {
					note = path + ": " + note
				}
				if counts[path] == 0 {
					total++
				}
				inv.out.emit(record{text: note, input: path})
			}
		}
	}
	err = cmd.Wait()
	switch {
	case p.list:
		for _, path := range order {
			inv.out.emit(record{text: path})
		}
	case p.count:
		for _, path := range order {
			text := strconv.Itoa(counts[path])
			if (multiple || p.withName) && !p.noName && path != "<stdin>" {
				text = path + ":" + text
			}
			inv.out.emit(record{text: text})
		}
	}
	if inv.outLink != nil {
		unit, rows := "matching lines", total
		if p.list || p.count {
			unit, rows = "files", len(order)
		}
		inv.outLink.stats = linkStats{kind: "grep", total: rows, files: files, unit: unit}
	}
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	if total == 0 {
		return 1
	}
	return 0
}
