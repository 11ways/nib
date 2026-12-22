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
	name string
	// form is how the tool description names it, as "sed -n" for the one form of sed nib runs; empty for its name.
	form    string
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
	{name: "sed", form: "sed -n", prepare: prepareSed, rows: true},
	{name: "cut", form: "cut -c", prepare: prepareCut, rows: true},
	{name: "wc", prepare: prepareWc},
	{name: "git", prepare: prepareGit, renders: true},
	{name: "find", prepare: prepareFind, renders: true},
	{name: "ls", prepare: prepareLs, renders: true},
	{name: gitEach, prepare: prepareGitEach, renders: true},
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
	var forms []string
	for _, c := range ownCommands {
		if c.renders {
			continue
		}
		form := c.form
		if form == "" {
			form = c.name
		}
		forms = append(forms, form)
	}
	return strings.Join(forms[:len(forms)-1], ", ") + " and " + forms[len(forms)-1]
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

// open opens an operand through the engine; on failure it prints the GNU message and returns nil.
func (inv *invocation) open(operand string, quiet bool) *engine.Source {
	source, err := inv.call.engine.OpenSource(inv.call.tools, inv.path(operand))
	if err == nil {
		// A log shows as program output, so its rows reach the deciders and a summary; read still shows it as anchored rows.
		if source.View != nil && looksLikeLog(source.Canonical, source.View.Lines) {
			source.View = nil
		}
		return source
	}
	if !quiet {
		var outside *engine.Outside
		switch {
		case errors.As(err, &outside):
			inv.fail("%s", outside.Error())
		case errors.Is(err, engine.ErrDirectory):
			inv.fail("%s: Is a directory", operand)
		default:
			var missing *engine.NotFound
			if errors.As(err, &missing) || errors.Is(err, os.ErrNotExist) {
				inv.fail("%s: No such file or directory", operand)
			} else {
				inv.fail("%s: %v", operand, err)
			}
		}
	}
	return nil
}

// lines feeds each line of a source as a record with its origin when nib holds the file whole.
func lines(source *engine.Source, each func(record) bool) {
	_ = source.Lines(func(line int, text string) bool {
		r := record{text: text}
		if source.View != nil {
			r.origin = &origin{source: source, line: line}
		}
		return each(r)
	})
}

// stdin feeds standard input's records.
func (inv *invocation) stdin(each func(record) bool) {
	for {
		r, ok := inv.in.next()
		if !ok {
			return
		}
		if !each(r) {
			inv.in.stop()
			return
		}
	}
}

// --- cat

type catPlan struct {
	number   bool
	operands []string
}

func prepareCat(name string, args []string) (plan, error) {
	options, operands, err := parseOptions(optionSpec{flags: "n", long: map[string]string{"number": "n"}}, args)
	if err != nil {
		return nil, err
	}
	p := &catPlan{operands: operands}
	for _, o := range options {
		p.number = p.number || o.name == "n"
	}
	return p, nil
}

func (p *catPlan) run(inv *invocation) int {
	operands := p.operands
	if len(operands) == 0 {
		operands = []string{"-"}
	}
	status, number := 0, 0
	emit := func(r record) bool {
		if p.number {
			number++
			r.text = fmt.Sprintf("%6d\t%s", number, r.text)
		}
		return inv.out.emit(r)
	}
	for _, operand := range operands {
		if inv.out.stopped {
			break
		}
		if isStdin(operand) {
			inv.stdin(emit)
			continue
		}
		source := inv.open(operand, false)
		if source == nil {
			status = 1
			continue
		}
		total := 0
		lines(source, func(r record) bool {
			total++
			return emit(r)
		})
		if inv.outLink != nil && len(operands) == 1 && source.View != nil {
			inv.outLink.stats = linkStats{kind: "lines", total: len(source.View.Lines), single: source}
		}
	}
	return status
}

// --- head and tail

type edgePlan struct {
	tail     bool
	count    int
	from     bool // tail -n +N or -c +N
	butLast  bool // head -n -N: all but the last N lines
	bytes    bool // -c: count counts bytes
	operands []string
}

// edgeSpec is head's and tail's options: -n and -c, the last one given counting.
var edgeSpec = optionSpec{values: "nc", numeric: true, long: map[string]string{"lines=": "n", "bytes=": "c"}}

func prepareHead(name string, args []string) (plan, error) { return prepareEdge(false, args) }
func prepareTail(name string, args []string) (plan, error) { return prepareEdge(true, args) }

func prepareEdge(tail bool, args []string) (plan, error) {
	options, operands, err := parseOptions(edgeSpec, args)
	if err != nil {
		return nil, err
	}
	p := &edgePlan{tail: tail, count: 10, operands: operands}
	for _, o := range options {
		value := o.value
		from := tail && strings.HasPrefix(value, "+")
		butLast := !tail && o.name != "c" && strings.HasPrefix(value, "-")
		if from || butLast {
			value = value[1:]
		}
		n, ok := count(value)
		if !ok {
			// head -c -N (all but the last N bytes) and suffixes like 5K are left to the real program.
			return nil, unsupported("a count such as -N or 5K")
		}
		p.count, p.from, p.butLast, p.bytes = n, from, butLast, o.name == "c"
	}
	return p, nil
}

// readsBytes is set for head -c and tail -c, which must read their input's bytes as a program wrote them, never rows sent between nib's
// own commands.
func (p *edgePlan) readsBytes() bool { return p.bytes }

func (p *edgePlan) run(inv *invocation) int {
	operands := p.operands
	if len(operands) == 0 {
		operands = []string{"-"}
	}
	status := 0
	for index, operand := range operands {
		if len(operands) > 1 {
			if index > 0 {
				inv.out.emit(record{text: ""})
			}
			name := operand
			if isStdin(operand) {
				name = "standard input"
			}
			inv.out.emit(record{text: fmt.Sprintf("==> %s <==", name)})
		}
		if isStdin(operand) {
			if p.bytes {
				status = max(status, p.bytesOfStdin(inv))
			} else {
				p.edgeOfStdin(inv)
			}
			continue
		}
		source := inv.open(operand, false)
		if source == nil {
			status = 1
			continue
		}
		if p.bytes {
			status = max(status, p.bytesOfFile(inv, operand, source))
		} else {
			p.edgeOfFile(inv, source)
		}
	}
	return status
}

func (p *edgePlan) edgeOfFile(inv *invocation, source *engine.Source) {
	var kept []record
	total := 0
	lines(source, func(r record) bool {
		total++
		switch {
		case !p.tail && !p.butLast:
			if total > p.count {
				return false
			}
			kept = append(kept, r)
		case p.from:
			if total >= max(1, p.count) {
				kept = append(kept, r)
			}
		default:
			kept = append(kept, r)
			if p.tail && len(kept) > p.count {
				kept = kept[1:]
			}
		}
		return true
	})
	if p.butLast {
		kept = kept[:max(0, len(kept)-p.count)]
	}
	// A head of a file nib does not hold stops reading, so how many lines it has is unknown.
	known := true
	if !p.tail && !p.butLast && total > p.count {
		known = source.View != nil
		if known {
			total = len(source.View.Lines)
		}
	}
	for _, r := range kept {
		if !inv.out.emit(r) {
			break
		}
	}
	if known && len(kept) > 0 {
		first, last := 1, len(kept)
		if p.tail {
			first, last = total-len(kept)+1, total
		}
		inv.spanFact(source.Display, first, last, total)
	}
}

// spanFact says, at the terminal, which of a file's lines a head or tail showed when it showed only some.
func (inv *invocation) spanFact(display string, first, last, total int) {
	if inv.out.sink == nil || last-first+1 >= total {
		return
	}
	inv.out.sink.fact(func() string { return fmt.Sprintf("[%s: %s of %s]", display, lineSpan(first, last), thousands(total)) })
}

func (p *edgePlan) edgeOfStdin(inv *invocation) {
	if p.butLast {
		// All but the last count lines: each goes on once count lines followed it.
		var held []record
		inv.stdin(func(r record) bool {
			held = append(held, r)
			if len(held) <= p.count {
				return true
			}
			next := held[0]
			held = held[1:]
			return inv.out.emit(next)
		})
		return
	}
	if !p.tail {
		shown, matched := 0, 0
		files := map[string]bool{}
		if p.count > 0 {
			inv.stdin(func(r record) bool {
				shown++
				if !r.context && !r.separator {
					matched++
				}
				if r.input != "" {
					files[r.input] = true
				}
				inv.out.emit(r)
				return shown < p.count
			})
		} else {
			inv.in.stop()
		}
		inv.edgeFact(shown, matched, len(files))
		return
	}
	// tail of program output keeps everything it read in a log, so the model can grep it instead of running the command again.
	if inv.in.link == nil && inv.out.sink != nil {
		inv.in.all = &transcript{}
	}
	var kept []record
	total := 0
	inv.stdin(func(r record) bool {
		total++
		if p.from {
			if total >= max(1, p.count) {
				inv.out.emit(r)
			}
			return true
		}
		kept = append(kept, r)
		if len(kept) > p.count {
			kept = kept[1:]
		}
		return true
	})
	for _, r := range kept {
		inv.out.emit(r)
	}
	if all := inv.in.all; all != nil && total-len(kept) >= tailNoted && !p.from {
		raw := all.text.String()
		log := inv.call.logs.save(raw)
		log.lines = all.lines
		inv.out.sink.addTail(&tailed{raw: raw, log: log, total: total, shown: len(kept)})
	}
}

// edgeFact says, for head at the terminal reading another nib command, how much its writer had in all: matched are the rows head showed
// that were not grep's context, and files the inputs they came from.
func (inv *invocation) edgeFact(shown, matched, files int) {
	if inv.out.sink == nil || inv.inLink == nil {
		return
	}
	l := inv.inLink
	inv.out.sink.fact(func() string {
		s := l.stats
		switch s.kind {
		case "grep":
			if s.total <= matched {
				return ""
			}
			atLeast := ""
			if s.partial {
				atLeast = "at least "
			}
			fact := fmt.Sprintf("[head: %d of %s%s %s shown", matched, atLeast, thousands(s.total), s.unit)
			// From one input, which a piped grep always reads, the files say nothing.
			if s.unit != "files" && s.files > 1 {
				fact += fmt.Sprintf(", from %d of %s%d files", files, atLeast, s.files)
			}
			return fact + "]"
		case "lines":
			if s.total <= shown || s.single == nil {
				return ""
			}
			return fmt.Sprintf("[%s: %s of %s]", s.single.Display, lineSpan(1, shown), thousands(s.total))
		}
		return ""
	})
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

// --- wc

type wcPlan struct {
	lines, words, bytes bool
	operands            []string
}

func prepareWc(name string, args []string) (plan, error) {
	options, operands, err := parseOptions(optionSpec{flags: "lwc", long: map[string]string{"lines": "l", "words": "w", "bytes": "c"}}, args)
	if err != nil {
		return nil, err
	}
	p := &wcPlan{operands: operands}
	for _, o := range options {
		switch o.name {
		case "l":
			p.lines = true
		case "w":
			p.words = true
		case "c":
			p.bytes = true
		}
	}
	if !p.lines && !p.words && !p.bytes {
		p.lines, p.words, p.bytes = true, true, true
	}
	return p, nil
}

type tally struct{ lines, words, bytes int }

func (t *tally) add(text string, newline bool) {
	if newline {
		t.lines++
		t.bytes++
	}
	t.bytes += len(text)
	t.words += len(strings.Fields(text))
}

func (p *wcPlan) format(t tally, name string, width int) string {
	var parts []string
	for _, field := range []struct {
		on    bool
		value int
	}{{p.lines, t.lines}, {p.words, t.words}, {p.bytes, t.bytes}} {
		if field.on {
			parts = append(parts, fmt.Sprintf("%*d", width, field.value))
		}
	}
	line := strings.Join(parts, " ")
	if name != "" {
		line += " " + name
	}
	return line
}

func (p *wcPlan) run(inv *invocation) int {
	operands := p.operands
	if len(operands) == 0 {
		var t tally
		inv.stdin(func(r record) bool {
			t.add(r.text, true)
			return true
		})
		inv.out.emit(record{text: p.format(t, "", 1)})
		return 0
	}
	status := 0
	var results []tally
	var names []string
	var total tally
	for _, operand := range operands {
		var t tally
		if isStdin(operand) {
			inv.stdin(func(r record) bool {
				t.add(r.text, true)
				return true
			})
		} else {
			// open judges the path (sandbox, links) before its bytes are counted.
			source := inv.open(operand, false)
			if source == nil {
				status = 1
				continue
			}
			data, err := os.ReadFile(source.Canonical)
			if err != nil {
				inv.fail("%s: %s", operand, err)
				status = 1
				continue
			}
			// A file is counted by its bytes, so a missing final newline counts as GNU counts it.
			t.lines = bytes.Count(data, []byte{'\n'})
			t.bytes = len(data)
			t.words = len(bytes.Fields(data))
		}
		results = append(results, t)
		names = append(names, operand)
		total.lines += t.lines
		total.words += t.words
		total.bytes += t.bytes
	}
	if len(results) > 1 {
		results = append(results, total)
		names = append(names, "total")
	}
	width := 1
	if len(results) > 1 || (p.lines && p.words) || (p.lines && p.bytes) || (p.words && p.bytes) {
		width = len(strconv.Itoa(max(total.lines, total.words, total.bytes)))
	}
	for i, t := range results {
		inv.out.emit(record{text: p.format(t, names[i], width)})
	}
	return status
}

// --- grep, egrep, fgrep

type grepPlan struct {
	name                                  string
	dialect                               dialect
	patterns                              []string
	operands                              []string
	number, recursive, invert, ignoreCase bool
	word, line, list, listMissing, count  bool
	only, quiet, silent                   bool
	withName, noName                      bool
	maxCount, before, after               int
	context                               bool
	include, exclude, excludeDir          []string
	matcher                               *matcher
}

func (p *grepPlan) printsRows() bool { return !p.list && !p.listMissing && !p.count && !p.quiet }

var grepSpec = optionSpec{
	flags:  "nrREFGviwxlLchHsqo",
	values: "mABCe",
	long: map[string]string{
		"line-number": "n", "recursive": "r", "dereference-recursive": "R", "extended-regexp": "E", "fixed-strings": "F", "basic-regexp": "G",
		"invert-match": "v", "ignore-case": "i", "word-regexp": "w", "line-regexp": "x", "files-with-matches": "l", "files-without-match": "L",
		"count": "c", "no-filename": "h", "with-filename": "H", "no-messages": "s", "quiet": "q", "silent": "q", "only-matching": "o",
		"max-count=": "m", "after-context=": "A", "before-context=": "B", "context=": "C", "regexp=": "e",
		"include=": "", "exclude=": "", "exclude-dir=": "", "color=": "", "colour=": "",
	},
}

func prepareGrep(name string, args []string) (plan, error) {
	options, operands, err := parseOptions(grepSpec, args)
	if err != nil {
		return nil, err
	}
	p := &grepPlan{name: name, maxCount: -1}
	switch name {
	case "egrep":
		p.dialect = extended
	case "fgrep":
		p.dialect = fixed
	}
	for _, o := range options {
		switch o.name {
		case "n":
			p.number = true
		case "r", "R":
			p.recursive = true
		case "E":
			p.dialect = extended
		case "F":
			p.dialect = fixed
		case "G":
			p.dialect = basic
		case "v":
			p.invert = true
		case "i":
			p.ignoreCase = true
		case "w":
			p.word = true
		case "x":
			p.line = true
		case "l":
			p.list = true
		case "L":
			p.listMissing = true
		case "c":
			p.count = true
		case "h":
			p.noName = true
		case "H":
			p.withName = true
		case "s":
			p.silent = true
		case "q":
			p.quiet = true
		case "o":
			p.only = true
		case "e":
			p.patterns = append(p.patterns, o.value)
		case "m", "A", "B", "C":
			n, ok := count(o.value)
			if !ok {
				return nil, unsupported("a -" + o.name + " count nib's own does not read")
			}
			switch o.name {
			case "m":
				p.maxCount = n
			case "A":
				p.after = n
			case "B":
				p.before = n
			case "C":
				p.before, p.after = n, n
			}
			if o.name != "m" {
				p.context = true
			}
		case "include":
			p.include = append(p.include, o.value)
		case "exclude":
			p.exclude = append(p.exclude, o.value)
		case "exclude-dir":
			p.excludeDir = append(p.excludeDir, o.value)
		case "color", "colour":
			if o.value != "never" && o.value != "auto" {
				return nil, unsupported("option --color=" + o.value)
			}
		}
	}
	if len(p.patterns) == 0 {
		if len(operands) == 0 {
			return nil, unsupported("grep without a pattern")
		}
		p.patterns, operands = strings.Split(operands[0], "\n"), operands[1:]
	}
	p.operands = operands
	if p.matcher, err = newMatcher(p.patterns, p.dialect, p.ignoreCase, p.word, p.line); err != nil {
		if errors.Is(err, errUntranslatable) {
			return nil, err
		}
		return nil, unsupported("a pattern nib's own cannot run")
	}
	if p.recursive {
		if _, err := exec.LookPath("rg"); err != nil {
			return nil, unsupported("grep -r without rg on PATH")
		}
	}
	return p, nil
}

// grepState is what one grep run has found so far, over all its files: rows counts the rows it printed or would have printed after its
// reader stopped, context and separators aside.
type grepState struct {
	matched  bool
	status   int
	rows     int
	files    int
	counting bool
	deadline time.Time
}

func (p *grepPlan) run(inv *invocation) int {
	state := &grepState{}
	operands := p.operands
	if p.recursive && len(operands) == 0 {
		operands = []string{"."}
	}
	if len(operands) == 0 {
		operands = []string{"-"}
	}
	named := (len(operands) > 1 || p.recursive || p.withName) && !p.noName
	for _, operand := range operands {
		if p.quiet && state.matched {
			break
		}
		if isStdin(operand) {
			p.grepRecords(inv, state, "(standard input)", named, func(each func(record) bool) { inv.stdin(each) })
			continue
		}
		if p.recursive {
			p.grepTree(inv, state, operand, named)
			continue
		}
		source := inv.open(operand, p.silent)
		if source == nil {
			state.status = 2
			continue
		}
		p.grepSource(inv, state, source, operand, named)
	}
	if inv.outLink != nil {
		unit := "matching lines"
		switch {
		case p.count || p.list || p.listMissing:
			unit = "files"
		case p.only:
			unit = "matches"
		}
		inv.outLink.stats = linkStats{kind: "grep", total: state.rows, files: state.files, unit: unit,
			partial: state.counting && time.Now().After(state.deadline)}
	}
	switch {
	case p.quiet && state.matched:
		return 0
	case state.status != 0 && !(p.quiet && state.matched):
		return state.status
	case state.matched:
		return 0
	}
	return 1
}

// grepTree searches below a directory: ripgrep finds the files that may match, without ignore files as GNU grep -r has none, and each is then
// searched like a named file.
func (p *grepPlan) grepTree(inv *invocation, state *grepState, operand string, named bool) {
	info, err := os.Stat(inv.path(operand))
	if err != nil {
		if !p.silent {
			inv.fail("%s: No such file or directory", operand)
		}
		state.status = 2
		return
	}
	if !info.IsDir() {
		if source := inv.open(operand, p.silent); source != nil {
			p.grepSource(inv, state, source, operand, named)
		}
		return
	}
	args := []string{"--files-with-matches", "--null", "--no-config", "--hidden", "--no-ignore", "--no-messages"}
	if p.ignoreCase {
		args = append(args, "--ignore-case")
	}
	for _, glob := range p.include {
		args = append(args, "--glob", glob)
	}
	for _, glob := range p.exclude {
		args = append(args, "--glob", "!"+glob)
	}
	for _, dir := range p.excludeDir {
		args = append(args, "--glob", "!"+dir)
	}
	// Candidates are found with the translated pattern; -v needs every file, since any line may not match.
	if p.invert || p.listMissing {
		args = []string{"--files", "--null", "--no-config", "--hidden", "--no-ignore", "--no-messages"}
		for _, glob := range p.include {
			args = append(args, "--glob", glob)
		}
		for _, glob := range p.exclude {
			args = append(args, "--glob", "!"+glob)
		}
		for _, dir := range p.excludeDir {
			args = append(args, "--glob", "!"+dir)
		}
	} else {
		args = append(args, "--regexp", p.matcher.re.String())
	}
	cmd := exec.CommandContext(inv.ctx, "rg", append(args, "--", operand)...)
	cmd.Dir = inv.dir
	output, _ := cmd.Output()
	var names []string
	for _, name := range strings.Split(string(output), "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		if p.quiet && state.matched {
			return
		}
		if source := inv.open(name, true); source != nil {
			p.grepSource(inv, state, source, name, named)
		}
	}
}

func binarySource(source *engine.Source, path string) bool {
	if source.View != nil {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	head := make([]byte, 32*1024)
	n, _ := file.Read(head)
	return bytes.IndexByte(head[:n], 0) >= 0
}

func (p *grepPlan) grepSource(inv *invocation, state *grepState, source *engine.Source, name string, named bool) {
	if binarySource(source, inv.path(name)) {
		found := false
		lines(source, func(r record) bool {
			found = p.matcher.match(r.text) != p.invert
			return !found
		})
		if found {
			state.matched = true
			state.files++
			if !p.quiet && !p.count && !p.list {
				state.rows++
				inv.out.emit(record{text: fmt.Sprintf("grep: %s: binary file matches", name), input: name})
			} else if p.list {
				state.rows++
				inv.out.emit(record{text: name, input: name})
			}
		}
		return
	}
	p.grepRecords(inv, state, name, named, func(each func(record) bool) { lines(source, each) })
}

// grepRecords searches one file's records, printing GNU grep's forms: name and number prefixes, -- between groups of context, counts and names.
func (p *grepPlan) grepRecords(inv *invocation, state *grepState, name string, named bool, feed func(func(record) bool)) {
	prefix := func(sep string, line int) string {
		text := ""
		if named {
			text = name + sep
		}
		if p.number {
			text += strconv.Itoa(line) + sep
		}
		return text
	}
	var pending []record // before-context, with their line numbers in text already
	var pendingLines []int
	afterLeft := 0
	lastPrinted := 0
	matches := 0
	line := 0
	stopped := false
	emit := func(r record) {
		if !r.context && !r.separator {
			state.rows++
		}
		if stopped {
			return
		}
		r.input = name
		if !inv.out.emit(r) {
			stopped = true
			if inv.outLink != nil && !state.counting {
				// The reader stopped; keep counting a while, without printing, for its fact.
				state.counting = true
				state.deadline = time.Now().Add(countAfter)
			}
		}
	}
	quietDone := false
	feed(func(r record) bool {
		line++
		if state.counting && time.Now().After(state.deadline) {
			return false
		}
		hit := p.matcher.match(r.text) != p.invert
		if !hit {
			if afterLeft > 0 && !p.count && !p.list && !p.listMissing && !p.quiet {
				afterLeft--
				c := r
				c.text = prefix("-", line) + r.text
				c.context = true
				emit(c)
				lastPrinted = line
			} else if p.before > 0 {
				pending = append(pending, r)
				pendingLines = append(pendingLines, line)
				if len(pending) > p.before {
					pending, pendingLines = pending[1:], pendingLines[1:]
				}
			}
			return true
		}
		matches++
		if matches == 1 {
			state.files++
		}
		state.matched = true
		if p.quiet {
			quietDone = true
			return false
		}
		if p.list || p.listMissing {
			return false
		}
		if p.count {
			return p.maxCount < 0 || matches < p.maxCount
		}
		if p.maxCount >= 0 && matches > p.maxCount {
			return false
		}
		if p.context && lastPrinted > 0 && len(pendingLines) > 0 && pendingLines[0] > lastPrinted+1 || p.context && lastPrinted > 0 && len(pendingLines) == 0 && line > lastPrinted+1 {
			emit(record{text: "--", separator: true})
		}
		for i, c := range pending {
			c.text = prefix("-", pendingLines[i]) + c.text
			c.context = true
			emit(c)
		}
		pending, pendingLines = nil, nil
		if p.only {
			for _, span := range p.matcher.matches(r.text) {
				emit(record{text: prefix(":", line) + r.text[span[0]:span[1]]})
			}
		} else {
			m := r
			m.text = prefix(":", line) + r.text
			m.match = p.context
			if !p.context && m.origin != nil {
				m.match = true
			}
			emit(m)
		}
		lastPrinted = line
		afterLeft = p.after
		return p.maxCount < 0 || matches < p.maxCount || afterLeft > 0
	})
	_ = quietDone
	switch {
	case p.count:
		text := strconv.Itoa(matches)
		if named {
			text = name + ":" + text
		}
		emit(record{text: text})
	case p.list && matches > 0:
		emit(record{text: name})
	case p.listMissing && matches == 0:
		emit(record{text: name})
	}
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
}

func (p *rgPlan) printsRows() bool { return !p.list && !p.count }

// rgSpec holds the options that change what ripgrep searches or finds, which go to it as they are, and those that change how nib prints it.
var rgSpec = optionSpec{
	flags:  "niSFwlcvuNaPxLUzsoHI",
	values: "gtTABCmefjEd",
	long: map[string]string{
		"text": "a", "pcre2": "P", "line-regexp": "x", "follow": "L", "multiline": "U", "search-zip": "z", "case-sensitive": "s", "unrestricted": "u",
		"only-matching": "o", "with-filename": "H", "no-filename": "I", "crlf": "", "no-ignore-vcs": "", "no-ignore-parent": "", "no-ignore-global": "",
		"no-ignore-dot": "", "no-ignore-exclude": "", "no-ignore-files": "", "no-ignore-messages": "", "no-messages": "", "one-file-system": "",
		"multiline-dotall": "", "no-config": "", "binary": "", "glob-case-insensitive": "", "no-heading": "", "no-unicode": "", "mmap": "", "no-mmap": "",
		"file=": "f", "threads=": "j", "encoding=": "E", "max-depth=": "d", "iglob=": "", "sort=": "", "sortr=": "", "max-filesize=": "", "type-add=": "",
		"engine=": "", "ignore-file=": "", "dfa-size-limit=": "", "regex-size-limit=": "",
		"line-number": "n", "ignore-case": "i", "smart-case": "S", "fixed-strings": "F", "word-regexp": "w", "files-with-matches": "l",
		"count": "c", "invert-match": "v", "hidden": "", "no-ignore": "", "no-line-number": "N", "glob=": "g", "type=": "t", "type-not=": "T",
		"after-context=": "A", "before-context=": "B", "context=": "C", "max-count=": "m", "regexp=": "e", "color=": "", "colour=": "",
	},
}

// rgForeign are the options with which ripgrep prints nothing to read, or its help.
var rgForeign = []string{"-q", "--quiet", "-h", "--help", "-V", "--version", "--type-list"}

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
		Lines      struct {
			Text  string `json:"text"`
			Bytes []byte `json:"bytes"`
		} `json:"lines"`
		Submatches []struct {
			Match struct {
				Text string `json:"text"`
			} `json:"match"`
		} `json:"submatches"`
		Stats struct {
			MatchedLines int `json:"matched_lines"`
		} `json:"stats"`
	} `json:"data"`
}

// run runs ripgrep itself, so every match and every file it searches is ripgrep's own decision; its rows then take their origin from nib's
// copy of each file.
func (p *rgPlan) run(inv *invocation) int {
	args := append([]string{"--json", "--no-config"}, p.args...)
	if p.given {
		args = append(args, "--regexp="+p.pattern)
	}
	args = append(append(args, "--"), p.operands...)
	cmd := exec.CommandContext(inv.ctx, "rg", args...)
	cmd.Dir = inv.dir
	cmd.Stderr = inv.stderr
	reads := len(p.operands) == 0 || slices.Contains(p.operands, "-")
	if reads && inv.in.reader != nil && inv.in.rows == nil {
		cmd.Stdin = inv.in.file
	} else if reads && (inv.in.link != nil || inv.in.rows != nil) {
		// Records from other nib commands reach ripgrep as their text.
		var buffer bytes.Buffer
		for {
			r, ok := inv.in.next()
			if !ok {
				break
			}
			buffer.WriteString(r.text + "\n")
		}
		cmd.Stdin = &buffer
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
	for scanner.Scan() {
		var event rgEvent
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		if event.Type != "match" && event.Type != "context" {
			continue
		}
		path := event.Data.Path.Text
		named := (multiple || p.withName) && !p.noName
		if path == "<stdin>" {
			// ripgrep names its standard input only beside other files.
			named = p.withName || len(p.operands) > 1 && !p.noName
		}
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
			continue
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
			r := record{text: prefix + strings.ToValidUTF8(strings.TrimSuffix(text, "\r"), "\uFFFD"), match: event.Type == "match", context: event.Type == "context", input: path}
			if s := source(path); !p.only && s != nil && s.View != nil {
				r.origin = &origin{source: s, line: number}
			}
			if !inv.out.emit(r) {
				stopped = true
				break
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
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	if total == 0 {
		return 1
	}
	return 0
}
