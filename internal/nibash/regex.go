package nibash

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
)

// dialect is how grep reads a pattern: basic (-G), extended (-E) or fixed strings (-F).
type dialect int

const (
	basic dialect = iota
	extended
	fixed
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
	if d == fixed {
		return regexp.QuoteMeta(pattern), nil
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

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// unicodeClasses are POSIX's classes inside brackets, as a UTF-8 locale has them.
var unicodeClasses = map[string]string{"[:alpha:]": `\pL\pM`, "[:digit:]": "0-9", "[:alnum:]": `\pL\pM\pN`, "[:upper:]": `\p{Lu}`, "[:lower:]": `\p{Ll}`,
	"[:space:]": `\s\v`, "[:blank:]": ` \t`, "[:punct:]": "[:punct:]", "[:xdigit:]": "[:xdigit:]", "[:cntrl:]": "[:cntrl:]", "[:print:]": `\PC`, "[:graph:]": `\pL\pM\pN\pP\pS`}

// matcher matches one line the way grep's options ask: any of its patterns, case-insensitively, as a word or as the whole line.
type matcher struct {
	re    *regexp.Regexp
	word  bool
	empty bool
}

func newMatcher(patterns []string, d dialect, ignoreCase, word, line bool) (*matcher, error) {
	var parts []string
	empty := false
	for _, pattern := range patterns {
		if pattern == "" {
			empty = true
		}
		translated, err := translate(pattern, d)
		if err != nil {
			return nil, err
		}
		parts = append(parts, "(?:"+translated+")")
	}
	expression := strings.Join(parts, "|")
	if line {
		expression = "^(?:" + expression + ")$"
	}
	if ignoreCase {
		expression = "(?i)" + expression
	}
	re, err := regexp.Compile(expression)
	if err != nil {
		return nil, untranslatable("a pattern RE2 does not compile, such as a repeat past 1000")
	}
	return &matcher{re: re, word: word, empty: empty && !word && !line}, nil
}

func wordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b >= 0x80
}

// matches are the spans of a line's matches; with word, only those with a non-word character or the line's edge on both sides.
func (m *matcher) matches(text string) [][]int {
	found := m.re.FindAllStringIndex(text, -1)
	if !m.word {
		return found
	}
	var kept [][]int
	for _, span := range found {
		before := span[0] == 0 || !wordByte(text[span[0]-1])
		after := span[1] == len(text) || !wordByte(text[span[1]])
		if before && after && span[1] > span[0] {
			kept = append(kept, span)
		}
	}
	return kept
}

func (m *matcher) match(text string) bool {
	if !m.word {
		return m.re.MatchString(text)
	}
	return len(m.matches(text)) > 0
}
