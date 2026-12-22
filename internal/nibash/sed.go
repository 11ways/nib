package nibash

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// --- sed

// sedAddress is one address of a sed command: a line number, the last line, every step-th line, a regular expression, or as a range's
// end a count of lines more.
type sedAddress struct {
	line int
	step int // first~step, with line its first; 0 for none
	last bool
	more bool // +N, N in line
	re   *regexp.Regexp
}

// sedCommand is one command: the lines it takes, what it does, and where its range stands.
type sedCommand struct {
	from, to *sedAddress
	negate   bool
	name     byte
	block    []sedCommand
	sub      *sedSubstitution
	// from and to are y's characters, text what a, i and c print, exit q's and Q's status.
	mapped map[rune]rune
	text   string
	exit   int
	// open is whether a range has begun and not ended, closed whether it once ended, and until the line it ends at when its end is a line.
	open, closed bool
	until        int
}

type sedSubstitution struct {
	re          *regexp.Regexp
	replacement []sedPiece
	nth         int
	global      bool
	print       bool
}

// sedPiece is a part of a replacement: text, a group of the match (0 for all of it), or a change of case: U, L, E, u or l.
type sedPiece struct {
	text  string
	group int
	fold  byte
}

type sedPlan struct {
	quiet, extended bool
	// script is what was read into commands.
	script   string
	commands []sedCommand
	operands []string
}

// sedParser reads a script; what nib's sed does not run exactly as GNU's is errUnsupported.
type sedParser struct {
	rest    string
	dialect dialect
}

func prepareSed(name string, args []string) (plan, error) {
	for _, a := range args {
		if a == "--" {
			break
		}
		// Editing files in place prints nothing, and is not run by where its output goes (editsInPlace).
		if a == "--in-place" || strings.HasPrefix(a, "--in-place=") || !strings.HasPrefix(a, "--") && strings.HasPrefix(a, "-") && sedInPlace(a) {
			return nil, errForeign
		}
	}
	options, operands, err := parseOptions(optionSpec{flags: "nEru", values: "e", long: map[string]string{"quiet": "n", "silent": "n", "expression=": "e", "regexp-extended": "E", "unbuffered": "u"}}, args)
	if err != nil {
		return nil, err
	}
	p := &sedPlan{}
	d := basic
	var scripts []string
	for _, o := range options {
		switch o.name {
		case "n":
			p.quiet = true
		case "E", "r":
			d, p.extended = extended, true
		case "e":
			scripts = append(scripts, o.value)
		}
	}
	if len(scripts) == 0 {
		if len(operands) == 0 {
			return nil, unsupported("sed without a script")
		}
		scripts, operands = operands[:1], operands[1:]
	}
	p.operands = operands
	p.script = strings.Join(scripts, "\n")
	parser := sedParser{rest: p.script, dialect: d}
	if p.commands, err = parser.commands(false); err != nil {
		return nil, err
	}
	if len(p.commands) == 0 {
		return nil, unsupported("a sed script without a command")
	}
	return p, nil
}

// sedInPlace says whether a word of short options has i, whose value is the rest of the word.
func sedInPlace(word string) bool {
	for _, letter := range word[1:] {
		switch letter {
		case 'i':
			return true
		case 'e', 'f', 'l':
			return false
		}
	}
	return false
}

// commands reads commands up to the end of the script, or of a block.
func (p *sedParser) commands(block bool) ([]sedCommand, error) {
	var list []sedCommand
	for {
		p.rest = strings.TrimLeft(p.rest, " \t\n;")
		switch {
		case p.rest == "" && block:
			return nil, unsupported("an unclosed sed block")
		case p.rest == "":
			return list, nil
		case p.rest[0] == '}' && block:
			p.rest = p.rest[1:]
			return list, p.end()
		case p.rest[0] == '#':
			// #n on the first line is -n.
			return nil, unsupported("a comment in a sed script")
		}
		c, err := p.command()
		if err != nil {
			return nil, err
		}
		list = append(list, c)
	}
}

// end checks that a command ends here: at a ; or a newline, the end of the script or of a block.
func (p *sedParser) end() error {
	p.rest = strings.TrimLeft(p.rest, " \t")
	if p.rest == "" || strings.IndexByte(";\n}", p.rest[0]) >= 0 {
		return nil
	}
	return unsupported("more after a sed command than ; or a newline")
}

func (p *sedParser) command() (sedCommand, error) {
	var c sedCommand
	from, err := p.address(false)
	if err != nil {
		return c, err
	}
	c.from = from
	p.rest = strings.TrimLeft(p.rest, " \t")
	if from != nil && strings.HasPrefix(p.rest, ",") {
		p.rest = strings.TrimLeft(p.rest[1:], " \t")
		if c.to, err = p.address(true); err != nil {
			return c, err
		}
		if c.to == nil {
			return c, unsupported("a sed range without its end")
		}
	}
	if from != nil && from.line == 0 && from.re == nil && !from.last && from.step == 0 && (c.to == nil || c.to.re == nil) {
		return c, unsupported("a sed address of line 0")
	}
	p.rest = strings.TrimLeft(p.rest, " \t")
	for strings.HasPrefix(p.rest, "!") {
		c.negate = true
		p.rest = strings.TrimLeft(p.rest[1:], " \t")
	}
	if p.rest == "" {
		return c, unsupported("the sed command nothing (an address alone)")
	}
	c.name = p.rest[0]
	p.rest = p.rest[1:]
	switch c.name {
	case '{':
		c.block, err = p.commands(true)
		return c, err
	case 'p', 'd', '=':
		return c, p.end()
	case 'q', 'Q':
		p.rest = strings.TrimLeft(p.rest, " \t")
		if digits := leadingDigits(p.rest); digits != "" {
			c.exit, _ = strconv.Atoi(digits)
			c.exit &= 0xff
			p.rest = p.rest[len(digits):]
		}
		if c.to != nil {
			return c, unsupported("a sed q with a range")
		}
		return c, p.end()
	case 's':
		c.sub, err = p.substitution()
		return c, err
	case 'y':
		c.mapped, err = p.mapping()
		return c, err
	case 'a', 'i', 'c':
		c.text, err = p.lineText()
		return c, err
	}
	letter, _ := utf8.DecodeRuneInString(string(c.name) + p.rest)
	return c, unsupported("the sed command " + string(letter))
}

func leadingDigits(s string) string {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return s[:n]
}

// address reads the address the rest of the script begins with, a range's end when end; nil when there is none.
func (p *sedParser) address(end bool) (*sedAddress, error) {
	number := func() (int, bool) {
		digits := leadingDigits(p.rest)
		n, ok := count(digits)
		p.rest = p.rest[len(digits):]
		return n, ok
	}
	switch {
	case p.rest == "":
		return nil, nil
	case p.rest[0] >= '0' && p.rest[0] <= '9':
		line, ok := number()
		if !ok {
			return nil, unsupported("a sed line number past nine digits")
		}
		if strings.HasPrefix(p.rest, "~") && !end {
			p.rest = p.rest[1:]
			step, ok := number()
			if !ok {
				return nil, unsupported("a sed first~step without its step")
			}
			if step == 0 {
				return &sedAddress{line: line}, nil
			}
			return &sedAddress{line: line, step: step}, nil
		}
		return &sedAddress{line: line}, nil
	case p.rest[0] == '$':
		p.rest = p.rest[1:]
		return &sedAddress{last: true}, nil
	case end && p.rest[0] == '~':
		// Where such a range that begins on a multiple ends depends on the version of sed.
		return nil, unsupported("a sed range to a multiple, addr,~N")
	case end && p.rest[0] == '+':
		p.rest = p.rest[1:]
		n, ok := number()
		if !ok {
			return nil, unsupported("a sed addr,+N whose N is not a line count")
		}
		return &sedAddress{line: n, more: true}, nil
	case p.rest[0] == '/' || p.rest[0] == '\\':
		if p.rest[0] == '\\' {
			p.rest = p.rest[1:]
		}
		pattern, err := p.delimited(true)
		if err != nil {
			return nil, err
		}
		fold := false
		for strings.HasPrefix(p.rest, "I") {
			fold, p.rest = true, p.rest[1:]
		}
		if strings.HasPrefix(p.rest, "M") {
			return nil, unsupported("the sed flag M")
		}
		re, err := sedRegexp(pattern, p.dialect, fold)
		if err != nil {
			return nil, err
		}
		return &sedAddress{re: re}, nil
	}
	return nil, nil
}

// delimited reads the text between the delimiter the rest begins with and its next one, which stays for a next part to begin with unless
// closing; a delimiter after a backslash is itself.
func (p *sedParser) delimited(closing bool) (string, error) {
	delimiter, size := utf8.DecodeRuneInString(p.rest)
	if size == 0 || delimiter == '\n' || delimiter == '\\' {
		return "", unsupported("a sed delimiter that is a newline or a backslash")
	}
	var text strings.Builder
	for i := size; i < len(p.rest); {
		r, width := utf8.DecodeRuneInString(p.rest[i:])
		switch {
		case r == delimiter:
			p.rest = p.rest[i:]
			if closing {
				p.rest = p.rest[width:]
			}
			return text.String(), nil
		case r == '\\' && i+1 < len(p.rest):
			next, nextWidth := utf8.DecodeRuneInString(p.rest[i+1:])
			if next == delimiter {
				// The delimiter as itself; whether one that means something in a pattern still does is GNU's to say.
				if strings.ContainsRune(`|(){}+?*.[]^$&n`, next) {
					return "", unsupported("an escaped sed delimiter with a meaning of its own")
				}
				text.WriteRune(next)
			} else {
				text.WriteString(p.rest[i : i+1+nextWidth])
			}
			i += 1 + nextWidth
			continue
		case r == '\n' && closing:
			return "", unsupported("a newline inside a sed pattern")
		}
		text.WriteString(p.rest[i : i+width])
		i += width
	}
	return "", unsupported("an unclosed sed pattern")
}

// sedRegexp is a pattern of sed's as a regular expression matching leftmost and longest.
func sedRegexp(pattern string, d dialect, fold bool) (*regexp.Regexp, error) {
	// An empty pattern is the last one sed matched, which only sed knows.
	if pattern == "" {
		return nil, unsupported("the empty sed pattern //")
	}
	expression, err := translateWith(pattern, d, sedEscapes)
	if err != nil {
		return nil, err
	}
	if fold {
		expression = "(?i)" + expression
	}
	re, err := regexp.Compile("(?s)" + expression)
	if err != nil {
		return nil, unsupported("a sed pattern RE2 does not compile")
	}
	re.Longest()
	return re, nil
}

// sedEscapes are the escapes that stand for a character in sed's patterns and replacements, and not in grep's.
var sedEscapes = map[rune]string{'n': "\n", 't': "\t", 'f': "\f", 'v': "\v", 'a': "\a", 'r': "\r"}

func (p *sedParser) substitution() (*sedSubstitution, error) {
	pattern, err := p.delimited(false)
	if err != nil {
		return nil, err
	}
	if strings.Contains(pattern, "\n") {
		return nil, unsupported("a newline inside a sed pattern")
	}
	replacement, err := p.delimited(false)
	if err != nil {
		return nil, err
	}
	_, size := utf8.DecodeRuneInString(p.rest)
	p.rest = p.rest[size:]
	s := &sedSubstitution{}
	fold := false
flags:
	for p.rest != "" {
		switch c := p.rest[0]; {
		case c == 'g':
			s.global = true
		case c == 'p':
			s.print = true
		case c == 'i' || c == 'I':
			fold = true
		case c >= '1' && c <= '9':
			digits := leadingDigits(p.rest)
			n, ok := count(digits)
			if !ok || s.nth != 0 {
				return nil, unsupported("a sed s flag nib's own does not read")
			}
			s.nth = n
			p.rest = p.rest[len(digits)-1:]
		case strings.IndexByte(" \t;\n}", c) >= 0:
			break flags
		default:
			return nil, unsupported("the sed s flag " + string(rune(c)))
		}
		p.rest = p.rest[1:]
	}
	if s.re, err = sedRegexp(pattern, p.dialect, fold); err != nil {
		return nil, err
	}
	groups := false
	if s.replacement, groups, err = sedReplacement(replacement, s.re.NumSubexp()); err != nil {
		return nil, err
	}
	// Where a pattern has alternatives, which of them a group holds follows POSIX's rules, which RE2 does not keep.
	if groups && strings.Contains(pattern, "|") {
		return nil, unsupported("a sed s whose group may hold one of several alternatives")
	}
	return s, p.end()
}

// sedReplacement reads a replacement; groups says whether it names one.
func sedReplacement(text string, count int) (pieces []sedPiece, groups bool, err error) {
	var plain strings.Builder
	add := func(piece sedPiece) {
		if plain.Len() > 0 {
			pieces = append(pieces, sedPiece{text: plain.String(), group: -1})
			plain.Reset()
		}
		pieces = append(pieces, piece)
	}
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		switch r := runes[i]; {
		case r == '&':
			add(sedPiece{group: 0})
		case r != '\\':
			plain.WriteRune(r)
		case i+1 == len(runes):
			return nil, false, unsupported("a sed replacement that ends in a backslash")
		default:
			i++
			next := runes[i]
			switch {
			case next >= '0' && next <= '9':
				group := int(next - '0')
				if group > count {
					return nil, false, unsupported("a sed replacement naming a group the pattern lacks")
				}
				groups = groups || group > 0
				add(sedPiece{group: group})
			case strings.ContainsRune("ULEul", next):
				add(sedPiece{group: -1, fold: byte(next)})
			case sedEscapes[next] != "":
				plain.WriteString(sedEscapes[next])
			case next == 'x':
				if i+2 >= len(runes) {
					return nil, false, unsupported("a sed \\x without two digits")
				}
				n, err := strconv.ParseUint(string(runes[i+1:i+3]), 16, 8)
				if err != nil || n >= utf8.RuneSelf || n == '&' || n == '\\' {
					return nil, false, unsupported("a sed \\x nib's own does not read")
				}
				plain.WriteByte(byte(n))
				i += 2
			case unicode.IsLetter(next):
				return nil, false, unsupported(`the sed escape \` + string(next))
			default:
				plain.WriteRune(next)
			}
		}
	}
	if plain.Len() > 0 {
		pieces = append(pieces, sedPiece{text: plain.String(), group: -1})
	}
	return pieces, groups, nil
}

func (p *sedParser) mapping() (map[rune]rune, error) {
	from, err := p.delimited(false)
	if err != nil {
		return nil, err
	}
	to, err := p.delimited(false)
	if err != nil {
		return nil, err
	}
	_, size := utf8.DecodeRuneInString(p.rest)
	p.rest = p.rest[size:]
	a, b := []rune(from), []rune(to)
	if strings.Contains(from+to, `\`) || len(a) != len(b) {
		return nil, unsupported("a sed y nib's own does not read")
	}
	mapped := map[rune]rune{}
	for i, r := range a {
		if _, given := mapped[r]; !given {
			mapped[r] = b[i]
		}
	}
	return mapped, p.end()
}

// lineText is the text of an a, i or c on one line, which runs to the line's end.
func (p *sedParser) lineText() (string, error) {
	p.rest = strings.TrimLeft(p.rest, " \t")
	p.rest = strings.TrimPrefix(p.rest, "\\\n")
	text, rest, _ := strings.Cut(p.rest, "\n")
	if text == "" || strings.Contains(text, `\`) {
		return "", unsupported("a sed text of no line or with a backslash")
	}
	p.rest = rest
	return text, nil
}

func (a *sedAddress) matches(line int, last bool, text string) bool {
	switch {
	case a.re != nil:
		return a.re.MatchString(text)
	case a.last:
		return last
	case a.step > 0:
		return line >= a.line && (line-a.line)%a.step == 0
	}
	return line == a.line
}

// takes says whether the command runs on this line, the next of its input, and moves its range on.
func (c *sedCommand) takes(line int, last bool, text string) bool {
	return c.inRange(line, last, text) != c.negate
}

func (c *sedCommand) inRange(line int, last bool, text string) bool {
	switch {
	case c.from == nil:
		return true
	case c.to == nil:
		return c.from.matches(line, last, text)
	}
	if c.numbered() && c.from.line == 0 && !c.closed {
		// 0,/re/ is a range already open before the first line.
		c.open = true
	}
	if c.open {
		switch {
		case c.to.re != nil:
			c.end(c.to.re.MatchString(text))
		case c.to.last:
			c.end(last)
		default:
			c.end(line >= c.until)
			// A line past the end, the ones before it having gone by while the command did not look, is out of a range to a line, but
			// the last of one to a count of lines more.
			return line <= c.until || c.to.more
		}
		return true
	}
	if c.numbered() {
		// A range from a line begins at the first line from there on that the command looks at, once.
		if c.closed || line < c.from.line {
			return false
		}
	} else if !c.from.matches(line, last, text) {
		return false
	}
	c.open = true
	switch {
	case c.to.re != nil:
	case c.to.last:
		c.end(last)
	case c.to.more:
		c.until = line + c.to.line
		c.end(line >= c.until)
	default:
		c.until = c.to.line
		c.end(line >= c.until)
		// An end at or before the first line takes that one line, unless that went by.
		return !c.numbered() || line == c.from.line || line <= c.until
	}
	return true
}

// numbered is whether the command's range begins at a line number.
func (c *sedCommand) numbered() bool { return c.from.re == nil && !c.from.last && c.from.step == 0 }

// end closes the range when over.
func (c *sedCommand) end(over bool) {
	if over {
		c.open, c.closed = false, true
	}
}

// each calls f with every command, blocks' own included.
func eachSed(commands []sedCommand, f func(*sedCommand)) {
	for i := range commands {
		f(&commands[i])
		eachSed(commands[i].block, f)
	}
}

// last is the highest line any command can print, so a quiet sed stops reading after it; 0 when one may print up to the end.
func (p *sedPlan) last() int {
	if !p.quiet {
		return 0
	}
	top := 0
	// A range that did not see its lines, as those a d before it took or a block's others, may still end later.
	open := p.uses(func(c *sedCommand) bool { return c.to != nil && c.to.more }) && p.uses(func(c *sedCommand) bool { return strings.IndexByte("dc{", c.name) >= 0 })
	for _, c := range p.commands {
		switch {
		case c.from == nil || c.negate || c.from.re != nil || c.from.last || c.from.step > 0 || c.to != nil && (c.to.re != nil || c.to.last):
			open = true
		case c.to != nil && c.to.more:
			top = max(top, c.from.line+c.to.line)
		case c.to != nil:
			top = max(top, c.from.line, c.to.line)
		default:
			top = max(top, c.from.line)
		}
	}
	if open {
		return 0
	}
	return top
}

// uses says whether any command, or any address of one, is as is says.
func (p *sedPlan) uses(is func(*sedCommand) bool) bool {
	found := false
	eachSed(p.commands, func(c *sedCommand) { found = found || is(c) })
	return found
}

// changes is whether what is printed may differ from the lines read, which then print as text rather than as the file's rows.
func (p *sedPlan) changes() bool {
	return p.uses(func(c *sedCommand) bool { return strings.IndexByte("s=yaic", c.name) >= 0 })
}

// sedRun is one run of a script over its input.
type sedRun struct {
	plan  *sedPlan
	emit  func(record) bool
	line  int
	exit  int
	ended bool
	plain bool
	after []string
	// held is a line without its line break, which it gets once anything follows it.
	held   *record
	closes bool
}

// put prints r; false means nothing reads any more.
func (s *sedRun) put(r record) bool {
	if before := s.held; before != nil {
		s.held = nil
		before.open = false
		if !s.emit(*before) {
			return false
		}
	}
	if r.open {
		s.held = &r
		return true
	}
	return s.emit(r)
}

// end prints what put held, as the last line it is.
func (s *sedRun) end() {
	if s.held != nil {
		s.held.open = s.held.open && !s.closes
		s.emit(*s.held)
		s.held = nil
	}
}

// next runs the script on one line; false once nothing more is to be read.
func (s *sedRun) next(r record, last bool) bool {
	s.line++
	space := r.bytes()
	print := func() {
		if !s.plain {
			s.ended = !s.put(r) || s.ended
			return
		}
		texts := strings.Split(space, "\n")
		for i, text := range texts {
			s.ended = !s.put(lineRecord(text, i < len(texts)-1 || !r.open)) || s.ended
		}
	}
	deleted, quit := false, false
	var run func([]sedCommand)
	run = func(commands []sedCommand) {
		for i := range commands {
			c := &commands[i]
			if !c.takes(s.line, last, space) {
				continue
			}
			switch c.name {
			case '{':
				run(c.block)
			case 'p':
				print()
			case 'd':
				deleted = true
			case 'q', 'Q':
				quit, s.exit, deleted = true, c.exit, c.name == 'Q'
				// q, unlike the end of the input, gives a last line the line break it lacks.
				if s.closes = c.name == 'q'; !s.closes {
					s.after = nil
				}
			case '=':
				s.ended = !s.put(record{text: strconv.Itoa(s.line)}) || s.ended
			case 's':
				changed, done := c.sub.apply(space)
				if done {
					space = changed
					if c.sub.print {
						print()
					}
				}
			case 'y':
				space = strings.Map(func(r rune) rune {
					if to, ok := c.mapped[r]; ok {
						return to
					}
					return r
				}, space)
			case 'i':
				s.ended = !s.put(record{text: c.text}) || s.ended
			case 'a':
				s.after = append(s.after, c.text)
			case 'c':
				// A range is changed as a whole, at its end.
				if c.to == nil || c.negate || !c.open {
					s.ended = !s.put(record{text: c.text}) || s.ended
				}
				deleted = true
			}
			if deleted || quit || s.ended {
				return
			}
		}
	}
	run(s.plan.commands)
	if !deleted && !s.plan.quiet && !s.ended {
		print()
	}
	for _, text := range s.after {
		s.ended = !s.put(record{text: text}) || s.ended
	}
	s.after = nil
	s.ended = s.ended || quit
	return !s.ended
}

// apply is text with the matches the flags take replaced; done is whether any was.
func (s *sedSubstitution) apply(text string) (string, bool) {
	var b strings.Builder
	at, n, done := 0, 0, false
	for _, m := range s.re.FindAllStringSubmatchIndex(text, -1) {
		n++
		if n < max(s.nth, 1) {
			continue
		}
		b.WriteString(text[at:m[0]])
		s.replace(&b, text, m)
		at, done = m[1], true
		if !s.global {
			break
		}
	}
	if !done {
		return text, false
	}
	b.WriteString(text[at:])
	return b.String(), true
}

func (s *sedSubstitution) replace(b *strings.Builder, text string, m []int) {
	// fold is what \U or \L asks of all that follows, and one what \u or \l asks of the next character.
	fold, one := byte('E'), byte(0)
	for _, piece := range s.replacement {
		switch piece.fold {
		case 'U', 'L', 'E':
			fold, one = piece.fold, 0
			continue
		case 'u', 'l':
			one = piece.fold
			continue
		}
		part := piece.text
		if piece.group >= 0 {
			part = ""
			if from := m[2*piece.group]; from >= 0 {
				part = text[from:m[2*piece.group+1]]
			}
		}
		if part == "" {
			continue
		}
		switch fold {
		case 'U':
			part = strings.ToUpper(part)
		case 'L':
			part = strings.ToLower(part)
		}
		if one != 0 {
			r, size := utf8.DecodeRuneInString(part)
			if one == 'u' {
				r = unicode.ToUpper(r)
			} else {
				r = unicode.ToLower(r)
			}
			part, one = string(r)+part[size:], 0
		}
		b.WriteString(part)
	}
}

func (p *sedPlan) run(inv *invocation) int {
	operands := p.operands
	if len(operands) == 0 {
		operands = []string{"-"}
	}
	// Its ranges move with the lines, so each run has commands of its own.
	fresh := *p
	fresh.commands = cloneSed(p.commands)
	s := &sedRun{plan: &fresh, emit: inv.out.emit, plain: p.changes()}
	status, last := 0, p.last()
	// A script that asks for the last line hears of each line once it is known whether another follows.
	waits := p.uses(func(c *sedCommand) bool { return c.from != nil && c.from.last || c.to != nil && c.to.last })
	var held *record
	each := func(r record) bool {
		if !waits {
			return s.next(r, false) && (last == 0 || s.line < last)
		}
		before := held
		held = &r
		return before == nil || s.next(*before, false)
	}
	// Like GNU sed without -s, the files are one stream and their lines are numbered on.
	for _, operand := range operands {
		if s.ended || last != 0 && s.line >= last {
			// sed opens every file it is given, and fails for one that is not there.
			if !isStdin(operand) && !s.ended {
				if _, err := os.Stat(inv.path(operand)); err != nil {
					inv.fail("can't read %s: No such file or directory", operand)
					status = 2
				}
			}
			continue
		}
		if isStdin(operand) {
			inv.stdin(each)
			continue
		}
		source := inv.open(operand, false)
		if source == nil {
			status = 2
			continue
		}
		lines(source, each)
	}
	if held != nil && !s.ended {
		s.next(*held, true)
	}
	s.end()
	// A file sed could not read decides its status, whatever a q gives.
	if status == 0 {
		return s.exit
	}
	return status
}

func cloneSed(commands []sedCommand) []sedCommand {
	cloned := append([]sedCommand(nil), commands...)
	for i := range cloned {
		cloned[i].block = cloneSed(cloned[i].block)
	}
	return cloned
}
