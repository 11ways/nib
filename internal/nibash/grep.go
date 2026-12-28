package nibash

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/sh/interp"
)

// --- grep, egrep, fgrep

type grepPlan struct {
	name                                  string
	dialect                               dialect
	patterns                              []string
	files                                 []string // -f
	operands                              []string
	number, recursive, invert, ignoreCase bool
	follow                                bool // -R
	word, line, list, listMissing, count  bool
	only, quiet, silent                   bool
	withName, noName                      bool
	maxCount, before, after               int
	context                               bool
	// text is -a, which takes every file for text, and skipBinary -I, which finds nothing in a binary one.
	text, skipBinary             bool
	include, exclude, excludeDir []string
	matcher                      *matcher
	// null is -z: a NUL ends each record, not a line break.
	null bool
}

func (p *grepPlan) printsRows() bool { return !p.list && !p.listMissing && !p.count && !p.quiet }

var grepSpec = optionSpec{
	flags:   "nrREFGPviywxlLchHsqoaIz",
	values:  "mABCef",
	numeric: true,
	long: map[string]string{
		"line-number": "n", "recursive": "r", "dereference-recursive": "R", "extended-regexp": "E", "fixed-strings": "F", "basic-regexp": "G",
		"perl-regexp": "P", "invert-match": "v", "ignore-case": "i", "word-regexp": "w", "line-regexp": "x", "files-with-matches": "l",
		"files-without-match": "L", "count": "c", "no-filename": "h", "with-filename": "H", "no-messages": "s", "quiet": "q", "silent": "q",
		"only-matching": "o", "text": "a", "null-data": "z", "line-buffered": "", "max-count=": "m", "after-context=": "A", "before-context=": "B", "context=": "C",
		"regexp=": "e", "file=": "f", "include=": "", "exclude=": "", "exclude-dir=": "", "color=": "", "colour=": "", "binary-files=": "",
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
	given := false
	after, before, around := -1, -1, -1
	for _, o := range options {
		switch o.name {
		case "n":
			p.number = true
		case "r":
			p.recursive = true
		case "R":
			p.recursive, p.follow = true, true
		case "E":
			p.dialect = extended
		case "F":
			p.dialect = fixed
		case "G":
			p.dialect = basic
		case "P":
			p.dialect = perl
		case "v":
			p.invert = true
		case "i", "y":
			p.ignoreCase = true
		case "w":
			p.word = true
		case "x":
			p.line = true
		case "l":
			p.list, p.listMissing = true, false
		case "L":
			p.list, p.listMissing = false, true
		case "c":
			p.count = true
		case "h":
			p.noName, p.withName = true, false
		case "H":
			p.noName, p.withName = false, true
		case "s":
			p.silent = true
		case "q":
			p.quiet = true
		case "o":
			p.only = true
		case "a":
			p.text, p.skipBinary = true, false
		case "I":
			p.text, p.skipBinary = false, true
		case "binary-files":
			switch o.value {
			case "text", "without-match", "binary":
				p.text, p.skipBinary = o.value == "text", o.value == "without-match"
			default:
				return nil, unsupported("option --binary-files=" + o.value)
			}
		case "z":
			p.null = true
		case "e":
			given = true
			p.patterns = append(p.patterns, strings.Split(o.value, "\n")...)
		case "f":
			given = true
			p.files = append(p.files, o.value)
		case "m", "A", "B", "C", "#":
			n, ok := count(o.value)
			if !ok {
				return nil, unsupported("a -" + o.name + " count nib's own does not read")
			}
			switch o.name {
			case "m":
				p.maxCount = n
			case "A":
				after = n
			case "B":
				before = n
			default:
				around = n
			}
			p.context = p.context || o.name != "m"
		case "include":
			p.include = append(p.include, o.value)
		case "exclude":
			p.exclude = append(p.exclude, o.value)
		case "exclude-dir":
			p.excludeDir = append(p.excludeDir, strings.TrimRight(o.value, "/"))
		case "color", "colour":
			if o.value != "never" && o.value != "auto" {
				return nil, unsupported("option --color=" + o.value)
			}
		}
	}
	// -C stands for the one of -A and -B not given, wherever it stands.
	p.after, p.before = max(after, 0), max(before, 0)
	if after < 0 {
		p.after = max(around, 0)
	}
	if before < 0 {
		p.before = max(around, 0)
	}
	if !given {
		if len(operands) == 0 {
			return nil, unsupported("grep without a pattern")
		}
		p.patterns, operands = strings.Split(operands[0], "\n"), operands[1:]
	}
	p.operands = operands
	if p.null {
		if err := p.nullOnly(); err != nil {
			return nil, err
		}
	}
	if len(p.files) == 0 {
		if err := p.compile(); err != nil {
			return nil, err
		}
	}
	if p.recursive {
		if _, err := exec.LookPath("rg"); err != nil {
			return nil, unsupported("grep -r without rg on PATH")
		}
	}
	return p, nil
}

func (p *grepPlan) compile() (err error) {
	p.matcher, err = newMatcher(p.patterns, p.dialect, p.ignoreCase, p.word, p.line, p.null)
	return err
}

// nullOnly refuses a grep -z but for one that only tells whether, where or how often files match, as of what a process was started with: the
// records it would print hold line breaks, and those of a pipe may come long before one. BSD's -z reads compressed files.
func (p *grepPlan) nullOnly() error {
	switch {
	case runtime.GOOS != "linux" && runtime.GOOS != "windows":
		return unsupported("option -z of a grep that may not be GNU's")
	case p.printsRows():
		return unsupported("option -z printing what it finds")
	case p.skipBinary || p.maxCount >= 0:
		return unsupported("option -z with -I or -m")
	case !p.recursive && len(p.operands) == 0 || slices.ContainsFunc(p.operands, isStdin):
		return unsupported("option -z on standard input")
	}
	return nil
}

// standIn leaves a file too large to be held, of which no row can be an anchor, to the system grep, which is many times as fast, and reads the
// patterns of -f's files, which are known only as the command runs.
func (p *grepPlan) standIn(c *call, hc interp.HandlerContext) error {
	for _, operand := range p.operands {
		if info, err := os.Stat(absolute(hc.Dir, operand)); err == nil && info.Mode().IsRegular() && info.Size() > engine.TextLimit {
			return errForeign
		}
	}
	if len(p.files) == 0 {
		return nil
	}
	// The plan may run again, in a loop, with the files changed since.
	p.patterns = slices.Clone(p.patterns)
	for _, name := range p.files {
		path := absolute(hc.Dir, name)
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || c.allowedPath(path) != nil {
			return unsupported("a grep -f file that is no regular file")
		}
		data, err := os.ReadFile(path)
		if err != nil || !utf8.Valid(data) {
			return unsupported("a grep -f file that cannot be read as text")
		}
		if len(data) > 0 {
			p.patterns = append(p.patterns, strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")...)
		}
	}
	return p.compile()
}

// grepState is what one grep run has found so far, over all its files: rows counts the rows it printed or would have printed after its
// reader stopped, context and separators aside.
type grepState struct {
	matched bool
	status  int
	rows    int
	files   int
	// grouped is whether a line with its context was printed, which a -- parts from the next group.
	grouped  bool
	counting bool
	deadline time.Time
	// bytewise is set where the locale takes every byte for a character, so that no line has an invalid one.
	bytewise bool
}

func (p *grepPlan) run(inv *invocation) int {
	state := &grepState{bytewise: !characterLocale(interp.HandlerCtx(inv.ctx))}
	operands := p.operands
	implicit := len(operands) == 0
	if implicit {
		operands = []string{"-"}
		if p.recursive {
			operands = []string{"."}
		}
	}
	if (p.maxCount == 0 || len(p.patterns) == 0 && !p.invert) && !p.listMissing {
		// No line is selected, so none is read.
		return 1
	}
	named := (len(operands) > 1 || p.withName) && !p.noName
	for _, operand := range operands {
		if p.quiet && state.matched {
			break
		}
		if isStdin(operand) {
			p.grepRecords(inv, state, "(standard input)", named, !p.text && inv.in.startsBinary(), func(each func(record) bool) { inv.stdin(each) })
			continue
		}
		if info, err := os.Stat(inv.path(operand)); p.recursive && err == nil && info.IsDir() {
			// A folder's files are named, but one file given alone is not.
			p.grepTree(inv, state, operand, implicit, !p.noName)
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
	case state.status != 0:
		return state.status
	case state.matched:
		return 0
	}
	return 1
}

// unreadable is a line ripgrep prints of a path it could not read.
var unreadable = regexp.MustCompile(`^(?:rg: )?(.+): ([^:]+) \(os error \d+\)$`)

// grepTree searches below a directory: ripgrep finds the files that may match, without ignore files as GNU grep -r has none, and each is then
// searched like a named file. implicit is set for the current directory without an operand, whose files are named without ./.
func (p *grepPlan) grepTree(inv *invocation, state *grepState, operand string, implicit, named bool) {
	walk := []string{"--null", "--no-config", "--hidden", "--no-ignore"}
	if p.follow {
		walk = append(walk, "--follow")
	}
	for _, glob := range p.include {
		walk = append(walk, "--glob", bracesLiteral(glob))
		if at := strings.IndexByte(glob, '{'); at >= 0 && strings.Contains(glob[at:], ",") {
			inv.call.closingNote(fmt.Sprintf("[grep reads no braces: --include='%s' takes only files whose names hold them; without the quotes the shell gives grep one --include for each]", glob))
		}
	}
	for _, glob := range p.exclude {
		walk = append(walk, "--glob", "!"+bracesLiteral(glob))
	}
	for _, dir := range p.excludeDir {
		walk = append(walk, "--glob", "!"+bracesLiteral(dir)+"/")
	}
	every := append(slices.Clone(walk), "--files", "--", operand)
	var output []byte
	var refused string
	// Candidates are found with the translated pattern; -v and -L need every file, as does a pattern ripgrep reads otherwise, and -z, whose
	// records may hold several of its lines.
	if p.invert || p.listMissing || p.count || p.null {
		output, refused = ripgrep(inv, every)
	} else {
		candidates := append(walk, "--files-with-matches", "--regexp", p.matcher.re.String())
		if !p.skipBinary {
			candidates = append(candidates, "--text")
		}
		if output, refused = ripgrep(inv, append(candidates, "--", operand)); refused != "" && strings.Contains(refused, "regex") {
			output, refused = ripgrep(inv, every)
		}
	}
	for _, line := range strings.Split(refused, "\n") {
		if found := unreadable.FindStringSubmatch(line); found != nil {
			state.status = 2
			if !p.silent {
				inv.fail("%s: %s", treeName(found[1], implicit), found[2])
			}
		}
	}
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
			p.grepSource(inv, state, source, treeName(name, implicit), named)
		} else if _, err := os.Open(inv.path(name)); errors.Is(err, os.ErrPermission) {
			state.status = 2
			if !p.silent {
				inv.fail("%s: Permission denied", treeName(name, implicit))
			}
		}
	}
}

func treeName(name string, implicit bool) string {
	if implicit {
		return strings.TrimPrefix(name, "./")
	}
	return name
}

// bracesLiteral is a glob of grep's, which knows no {a,b}, for ripgrep, which does.
func bracesLiteral(glob string) string {
	return strings.NewReplacer("{", "[{]", "}", "[}]").Replace(glob)
}

func ripgrep(inv *invocation, args []string) (output []byte, refused string) {
	cmd := exec.CommandContext(inv.ctx, "rg", args...)
	cmd.Dir = inv.dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, _ = cmd.Output()
	return output, stderr.String()
}

// binaryStart is how much of a file a NUL byte in makes the file binary, as in grep's first buffer.
const binaryStart = 96 << 10

func binarySource(source *engine.Source, path string) bool {
	if source.View != nil || source.Streamed() {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	head := make([]byte, binaryStart)
	n, _ := file.Read(head)
	return bytes.IndexByte(head[:n], 0) >= 0
}

func (p *grepPlan) grepSource(inv *invocation, state *grepState, source *engine.Source, name string, named bool) {
	if p.null {
		p.grepRecords(inv, state, name, named, false, func(each func(record) bool) { nullRecords(source, each) })
		return
	}
	binary := !p.text && binarySource(source, source.Canonical)
	p.grepRecords(inv, state, name, named, binary, func(each func(record) bool) { lines(source, each) })
}

// nullRecords feeds the records of a source that a NUL ends, as -z reads them, line breaks and all.
func nullRecords(source *engine.Source, each func(record) bool) {
	file, err := source.Reader()
	if err != nil {
		return
	}
	defer file.Close()
	for reader := bufio.NewReader(file); ; {
		raw, err := reader.ReadString(0)
		text, ended := strings.CutSuffix(raw, "\x00")
		if raw != "" && !each(lineRecord(text, ended)) || err != nil {
			return
		}
	}
}

// grepRecords searches one file's records, printing GNU grep's forms: name and number prefixes, -- between groups of context, counts and
// names, and for a binary file, one with a NUL byte or a line to print that is no text, only that it matches.
func (p *grepPlan) grepRecords(inv *invocation, state *grepState, name string, named, binary bool, feed func(func(record) bool)) {
	if binary && p.skipBinary {
		feed = func(func(record) bool) {}
	}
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
	silent := p.quiet || p.count || p.list || p.listMissing
	// odd is set once a line to print was no text, after which grep prints no more of the file.
	odd := false
	prints := func(r record) bool {
		if !p.text && !state.bytewise && r.raw != "" && !utf8.ValidString(r.raw) {
			odd = true
			return false
		}
		return true
	}
	print := func(r record, sep string, line int) bool {
		if sep == "-" {
			if p.only {
				return true
			}
			if !prints(r) {
				return false
			}
			c := r.prefixed(prefix("-", line))
			c.context = true
			emit(c)
			return true
		}
		if p.only {
			if p.invert {
				return true
			}
			raw := r.bytes()
			for _, span := range p.matcher.matches(raw) {
				piece := lineRecord(raw[span[0]:span[1]], true)
				if !prints(piece) {
					return false
				}
				emit(piece.prefixed(prefix(":", line)))
			}
			return true
		}
		if !prints(r) {
			return false
		}
		m := r.prefixed(prefix(":", line))
		if m.isProcess() && !p.invert {
			m.process = m.process.matched(p.matcher.matches(m.text))
		}
		m.match = p.context || m.origin != nil
		emit(m)
		return true
	}
	var pending []record // the lines before this one that context may need
	afterLeft, lastPrinted, matches, line := 0, 0, 0, 0
	at := int64(-1)
	search := func(r record) bool {
		line++
		if state.counting && time.Now().After(state.deadline) {
			return false
		}
		full := p.maxCount >= 0 && matches >= p.maxCount
		if full || p.matcher.match(r.bytes()) == p.invert {
			if afterLeft > 0 {
				afterLeft--
				lastPrinted = line
				if !print(r, "-", line) {
					return false
				}
			} else if p.before > 0 {
				if pending = append(pending, r); len(pending) > p.before {
					pending = pending[1:]
				}
			}
			return !full || afterLeft > 0
		}
		if matches++; matches == 1 {
			state.files++
		}
		state.matched = true
		if p.maxCount >= 0 && matches == p.maxCount {
			at = inv.in.position()
		}
		switch {
		case p.quiet || p.list || p.listMissing || binary && !p.count:
			return false
		case p.count:
			return p.maxCount < 0 || matches < p.maxCount
		}
		if p.context && state.grouped && (lastPrinted == 0 || line-len(pending) > lastPrinted+1) {
			emit(record{text: "--", separator: true})
		}
		for i, c := range pending {
			if !print(c, "-", line-len(pending)+i) {
				return false
			}
		}
		pending = nil
		if !print(r, ":", line) {
			return false
		}
		state.grouped = true
		lastPrinted, afterLeft = line, p.after
		return p.maxCount < 0 || matches < p.maxCount || afterLeft > 0
	}
	feed(func(r record) bool {
		if !binary && !p.text && strings.IndexByte(r.bytes(), 0) >= 0 {
			if binary = true; p.skipBinary {
				return false
			}
		}
		if !binary {
			return search(r)
		}
		// In a binary file a NUL ends a line too.
		for _, piece := range strings.Split(r.bytes(), "\x00") {
			if !search(lineRecord(piece, true)) {
				return false
			}
		}
		return true
	})
	if at >= 0 {
		inv.in.seek(at)
	}
	named = named || p.list || p.listMissing
	switch {
	case p.list && matches > 0, p.listMissing && matches == 0:
		emit(record{text: name})
	case p.count && !p.quiet && !p.list && !p.listMissing:
		text := strconv.Itoa(matches)
		if named {
			text = name + ":" + text
		}
		emit(record{text: text})
	case (odd || binary && matches > 0) && !silent && !p.silent:
		state.rows++
		fmt.Fprintf(inv.stderr, "%s: %s: binary file matches\n", "grep", name)
	}
}
