package nibash

import (
	"errors"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// dialect is how grep reads a pattern: basic (-G), extended (-E) or fixed strings (-F).
type dialect int

const (
	basic dialect = iota
	extended
	fixed
	perl
)

// errUntranslatable marks a pattern feature RE2 cannot run exactly, such as a backreference; the command then runs as the real program.
var errUntranslatable = errors.New("pattern needs the system grep")

// untranslatable is errUntranslatable for the feature reason names.
func untranslatable(reason string) error { return formError{errUntranslatable, reason} }

// translate turns a GNU grep pattern into RE2 syntax. Features without an exact RE2 meaning (backreferences, \` and \', most \< and \>) and
// patterns GNU reads in a way of its own, such as a repeat of a repeat or of nothing, refuse.
func translate(pattern string, d dialect) (string, error) { return translateWith(pattern, d, nil) }

// translateWith is translate with escapes that stand for a character, as sed's \n and \t.
func translateWith(pattern string, d dialect, escapes map[rune]string) (string, error) {
	switch d {
	case fixed:
		return regexp.QuoteMeta(pattern), nil
	case perl:
		return translatePerl(pattern)
	}
	var out strings.Builder
	inClass := false
	classStart := 0
	runes := []rune(pattern)
	// repeatable is whether what came last can be repeated: not at the start of an expression, nor after another repeat.
	repeatable := false
	operator := func(r rune, escaped bool) bool { return strings.ContainsRune("|(){}+?", r) && escaped == (d == basic) }
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if inClass {
			// Inside a bracket expression backslash is literal in POSIX, and ] right after [ or [^ is a member.
			switch {
			case r == '\\' && escapes != nil && i+1 < len(runes) && escapes[runes[i+1]] != "":
				i++
				out.WriteString(escapes[runes[i]])
			case r == '\\':
				out.WriteString(`\\`)
			case r == ':' && i == classStart && strings.HasSuffix(upTo(runes[i+1:], ']'), ":"):
				// [:alpha:] on its own, which GNU grep refuses as the mistake it is.
				return "", untranslatable("a [:class:] outside brackets")
			case r == '[' && i+1 < len(runes) && (runes[i+1] == ':' || runes[i+1] == '=' || runes[i+1] == '.'):
				end := strings.Index(string(runes[i+2:]), string(runes[i+1])+"]")
				if end < 0 {
					return "", untranslatable("an unclosed [" + string(runes[i+1]) + " class")
				}
				if runes[i+1] != ':' {
					return "", untranslatable("a [" + string(runes[i+1]) + "...] bracket element")
				}
				name := string(runes[i : i+2+end+2])
				class, known := unicodeClasses[name]
				if !known {
					return "", untranslatable("a class RE2 lacks")
				}
				out.WriteString(class)
				i += 1 + end + 2
			case r == ']' && i > classStart:
				out.WriteRune(r)
				inClass, repeatable = false, true
			case r == '-' && i > classStart && i+1 < len(runes) && runes[i+1] != ']' && !exactRange(runes[i-1], runes[i+1]):
				return "", untranslatable("a range whose characters the locale picks, such as [ -~]")
			default:
				out.WriteRune(r)
			}
			continue
		}
		switch r {
		case '[':
			inClass = true
			out.WriteRune(r)
			classStart = i + 1
			if i+1 < len(runes) && runes[i+1] == '^' {
				out.WriteRune('^')
				i++
				classStart = i + 1
			}
			// A ] right after the opening counts as a member.
			if i+1 < len(runes) && runes[i+1] == ']' {
				out.WriteString(`\]`)
				i++
			}
		case '\\':
			if i+1 >= len(runes) {
				return "", untranslatable("a trailing backslash")
			}
			i++
			next := runes[i]
			switch {
			case next >= '1' && next <= '9':
				return "", untranslatable(`a backreference \` + string(next))
			case next == '<' && i+1 < len(runes) && isWord(runes[i+1]), next == '>' && i >= 2 && isWord(runes[i-2]) && (i == 2 || runes[i-3] != '\\' || runes[i-2] == 'w'):
				// Next to a word character the start or end of a word is a word boundary.
				out.WriteString(`\b`)
				repeatable = false
			case strings.ContainsRune("<>`'", next):
				return "", untranslatable(`the anchor \` + string(next))
			case operator(next, true):
				// In basic syntax these are operators only when escaped.
				if err := repeat(&out, runes, &i, next, d, &repeatable); err != nil {
					return "", err
				}
			case strings.ContainsRune("wW", next):
				out.WriteString(map[rune]string{'w': `[\pL\pM\pN_]`, 'W': `[^\pL\pM\pN_]`}[next])
				repeatable = true
			case strings.ContainsRune("sSbB", next):
				out.WriteRune('\\')
				out.WriteRune(next)
				repeatable = next == 's' || next == 'S'
			case escapes[next] != "":
				out.WriteString(regexp.QuoteMeta(escapes[next]))
				repeatable = true
			case escapes != nil && unicode.IsLetter(next):
				return "", untranslatable(`the escape \` + string(next))
			default:
				// GNU grep reads other escaped characters as themselves.
				out.WriteString(regexp.QuoteMeta(string(next)))
				repeatable = true
			}
		default:
			if operator(r, false) {
				if err := repeat(&out, runes, &i, r, d, &repeatable); err != nil {
					return "", err
				}
				continue
			}
			if d == basic && strings.ContainsRune("|(){}+?", r) {
				// Unescaped, these are ordinary characters in basic syntax.
				out.WriteString(regexp.QuoteMeta(string(r)))
				repeatable = true
				continue
			}
			if d == basic && r == '^' && !(i == 0 || (i >= 2 && runes[i-2] == '\\' && (runes[i-1] == '(' || runes[i-1] == '|'))) {
				// In basic syntax ^ anchors only at the start of the pattern or of a group or branch.
				out.WriteString(`\^`)
				repeatable = true
				continue
			}
			if d == basic && r == '$' && !(i == len(runes)-1 || (i+2 < len(runes) && runes[i+1] == '\\' && (runes[i+2] == ')' || runes[i+2] == '|'))) {
				out.WriteString(`\$`)
				repeatable = true
				continue
			}
			if r == '*' {
				if !repeatable && d == basic && (i == 0 || runes[i-1] == '^' && i == 1) {
					// A leading * is a literal star in basic syntax.
					out.WriteString(`\*`)
					repeatable = true
					continue
				}
				if !repeatable {
					return "", untranslatable("a repeat of nothing or of a repeat")
				}
				out.WriteRune(r)
				repeatable = false
				continue
			}
			out.WriteRune(r)
			repeatable = r != '^' && r != '$'
		}
	}
	if inClass {
		return "", untranslatable("an unclosed bracket expression")
	}
	return out.String(), nil
}

// perlOnly are the parts of a Perl pattern RE2 reads otherwise than PCRE does, with the characters of a UTF-8 locale: classes and boundaries
// that hold letters past ASCII, \v, a repeat without its lower bound. What RE2 lacks, as a lookahead, it refuses itself.
var perlOnly = regexp.MustCompile(`\\[wWbBsSvhHRXKGN]|\[[:.=]|\{,|\(\?[^:imsP<]|\(\*`)

// translatePerl is a -P pattern for RE2, which matches as Perl does, the first alternative that fits, where the two read it alike.
func translatePerl(pattern string) (string, error) {
	if perlOnly.MatchString(pattern) {
		return "", untranslatable("a Perl pattern RE2 lacks")
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return "", untranslatable("a Perl pattern RE2 lacks")
	}
	return pattern, nil
}

// repeat writes the operator r of the pattern at runes[*i]: a group, an alternative or a repeat, whose bounds it reads.
func repeat(out *strings.Builder, runes []rune, i *int, r rune, d dialect, repeatable *bool) error {
	switch r {
	case '(':
		if *i+1 < len(runes) && runes[*i+1] == '?' && d == extended {
			return untranslatable("a repeat of nothing or of a repeat")
		}
		*repeatable = false
	case '|':
		*repeatable = false
	case ')':
		*repeatable = true
	case '}':
		out.WriteString(`\}`)
		*repeatable = true
		return nil
	default:
		if !*repeatable {
			return untranslatable("a repeat of nothing or of a repeat")
		}
		*repeatable = false
		if r != '{' {
			break
		}
		at := *i + 1
		for at < len(runes) && (runes[at] >= '0' && runes[at] <= '9' || runes[at] == ',') {
			at++
		}
		bounds := string(runes[*i+1 : at])
		closed := at < len(runes) && runes[at] == '}'
		if d == basic {
			closed = at+1 < len(runes) && runes[at] == '\\' && runes[at+1] == '}'
			at++
		}
		if !closed || bounds == "" || strings.Count(bounds, ",") > 1 {
			return untranslatable("a { that begins no repeat")
		}
		if strings.HasPrefix(bounds, ",") {
			bounds = "0" + bounds
		}
		out.WriteString("{" + bounds + "}")
		*i = at
		return nil
	}
	out.WriteRune(r)
	return nil
}

// exactRange is whether [from-to] holds the same characters in every locale, on ASCII text at least: the C library orders them as a
// dictionary would, in which signs, digits and letters of either case each stand together, and é between e and f.
func exactRange(from, to rune) bool {
	for _, kind := range [][2]rune{{'a', 'z'}, {'A', 'Z'}, {'0', '9'}} {
		if from >= kind[0] && from <= kind[1] {
			return to >= from && to <= kind[1]
		}
	}
	return false
}

// upTo is runes before the first end, or all of them.
func upTo(runes []rune, end rune) string {
	before, _, _ := strings.Cut(string(runes), string(end))
	return before
}

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// unicodeClasses are POSIX's classes inside brackets, as a UTF-8 locale has them.
var unicodeClasses = map[string]string{"[:alpha:]": `\pL\pM`, "[:digit:]": "0-9", "[:alnum:]": `\pL\pM\pN`, "[:upper:]": `\p{Lu}`, "[:lower:]": `\p{Ll}`,
	"[:space:]": `\s\v`, "[:blank:]": ` \t`, "[:punct:]": "[:punct:]", "[:xdigit:]": "[:xdigit:]", "[:cntrl:]": "[:cntrl:]", "[:print:]": `\PC`, "[:graph:]": `\pL\pM\pN\pP\pS`}

// matcher matches one line's bytes the way a grep dialect does: leftmost and longest, or leftmost first as Perl does.
type matcher struct {
	// re finds the matches, and any only whether there is one, which takes no search for the longest.
	re, any *regexp.Regexp
	// first and next find a match with -w's boundaries around it, at the line's start and after its first character: RE2 has no boundary
	// that knows letters past ASCII, so each takes the character on both sides, the match itself being its first group.
	first, next *regexp.Regexp
}

// notWord is any character but a letter, digit or underscore.
const notWord = `[^\pL\pM\pN_]`

// newMatcher is the matcher of patterns; broken says that a line may hold line breaks, as one of -z does.
func newMatcher(patterns []string, d dialect, ignoreCase, word, line, broken bool) (*matcher, error) {
	if d == perl && len(patterns) > 1 {
		return nil, untranslatable("more than one Perl pattern")
	}
	if d == perl && broken && (word || line || slices.ContainsFunc(patterns, func(p string) bool { return strings.Contains(p, "$") })) {
		return nil, untranslatable("a Perl $ before a last line break")
	}
	var parts []string
	for _, pattern := range patterns {
		translated, err := translate(pattern, d)
		if err != nil {
			return nil, err
		}
		if broken && d != perl && anchoredWithin(translated) {
			return nil, untranslatable("an anchor within a pattern, which GNU grep may hold at a line break")
		}
		parts = append(parts, "(?:"+translated+")")
	}
	expression := strings.Join(parts, "|")
	if len(parts) == 0 {
		// No pattern, as an empty -f file gives, matches nothing.
		expression = `[^\x00-\x{10FFFF}]`
	}
	if line {
		expression, word = "^(?:"+expression+")$", false
	}
	compile := func(expression string) (*regexp.Regexp, error) {
		if ignoreCase {
			expression = "(?i)" + expression
		}
		if broken && d != perl {
			// But for Perl's, a dot is a line break too.
			expression = "(?s)" + expression
		}
		re, err := regexp.Compile(expression)
		if err != nil {
			return nil, untranslatable("a pattern RE2 does not compile, such as a repeat past 1000")
		}
		if d != perl {
			re.Longest()
		}
		return re, nil
	}
	m := &matcher{}
	var err error
	if m.re, err = compile(expression); err != nil {
		return nil, err
	}
	if m.any = m.re; d != perl {
		m.any = regexp.MustCompile(m.re.String())
	}
	if !word {
		return m, nil
	}
	if d == perl || m.re.MatchString("") {
		return nil, untranslatable("-w with a pattern that matches nothing at all")
	}
	if m.first, err = compile("(?:^|" + notWord + ")(" + expression + ")(?:$|" + notWord + ")"); err != nil {
		return nil, err
	}
	m.next, err = compile(notWord + "(" + expression + ")(?:$|" + notWord + ")")
	return m, err
}

// anchoredWithin says whether expression has an anchor other than a ^ it starts with and a $ it ends with.
func anchoredWithin(expression string) bool {
	parsed, err := syntax.Parse(expression, syntax.Perl)
	if err != nil {
		return true
	}
	anchors := 0
	var walk func(re *syntax.Regexp)
	walk = func(re *syntax.Regexp) {
		if re.Op == syntax.OpBeginText || re.Op == syntax.OpEndText {
			anchors++
		}
		for _, sub := range re.Sub {
			walk(sub)
		}
	}
	walk(parsed)
	if strings.HasPrefix(expression, "^") {
		anchors--
	}
	if strings.HasSuffix(expression, "$") && !strings.HasSuffix(expression, `\$`) {
		anchors--
	}
	return anchors > 0
}

// matches are the spans of a line's matches that hold anything, one after another.
func (m *matcher) matches(text string) [][]int {
	var found [][]int
	if m.first == nil {
		for _, span := range m.re.FindAllStringIndex(text, -1) {
			if span[1] > span[0] {
				found = append(found, span)
			}
		}
		return found
	}
	// Each search begins at the character before where it may match.
	re, from := m.first, 0
	for {
		span := re.FindStringSubmatchIndex(text[from:])
		if span == nil {
			return found
		}
		start, end := from+span[2], from+span[3]
		found = append(found, []int{start, end})
		_, size := utf8.DecodeLastRuneInString(text[:end])
		re, from = m.next, end-size
	}
}

func (m *matcher) match(text string) bool {
	if m.first != nil {
		return m.first.MatchString(text)
	}
	return m.any.MatchString(text)
}
