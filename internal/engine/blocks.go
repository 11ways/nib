package engine

import (
	"regexp"
	"strings"

	"github.com/11ways/nib/internal/js"
)

// The lines that close or go on with a block in a language nib has no grammar for. A word closes only the block its opener's own word opens,
// as the language writes it: `done: true` or `end = 5` under a deeper line is the next key of a file, not an end.
var (
	bracketCloser = regexp.MustCompile(`^[)\]}]`)
	endCloser     = regexp.MustCompile(`^end_?(\w*)` + jsSpace + `*(.?)`)
	shellCloser   = regexp.MustCompile(`^(fi|done|esac)` + jsSpace + `*(?:$|[;|)&<>#]|[0-9]+[<>])`)
	tagCloser     = regexp.MustCompile(`^</([A-Za-z][\w:.-]*)`)
	templateEnder = regexp.MustCompile(`^\{%-?` + jsSpace + `*(?:/` + jsSpace + `*|end_?)(\w+)`)
	continuation  = regexp.MustCompile(`^([)\]}]|[{(\[]` + jsSpace + `*$|(else|elif|elsif|except|rescue|ensure|finally|catch)\b|(then|do)` + jsSpace + `*(#.*)?$|\{%-?` + jsSpace + `*(else|elif|elseif|elsif)\b)`)

	tagOpener      = regexp.MustCompile(`^<([A-Za-z][\w:.-]*)`)
	templateOpener = regexp.MustCompile(`^\{%-?` + jsSpace + `*(\w+)`)
	openerWord     = regexp.MustCompile(`[A-Za-z]+`)
)

// shellOpeners are the words that open what each of a shell's closing words ends.
var shellOpeners = map[string][]string{"fi": {"if"}, "done": {"for", "while", "until", "select", "do"}, "esac": {"case"}}

// closes says whether line reads like one that only closes a block, whatever opened it.
func closes(line string) bool {
	trimmed := js.Trim(line)
	return bracketCloser.MatchString(trimmed) || shellCloser.MatchString(trimmed) || tagCloser.MatchString(trimmed) || templateEnder.MatchString(trimmed) || endsWord(trimmed)
}

// endsWord says whether trimmed starts with end, or a word made with it, that is no key given a value.
func endsWord(trimmed string) bool {
	found := endCloser.FindStringSubmatch(trimmed)
	return found != nil && found[2] != ":" && found[2] != "="
}

// closesBlock says whether line, at the depth of opener, ends the block opener starts.
func closesBlock(opener, line string) bool {
	opener, line = js.Trim(opener), js.Trim(line)
	if bracketCloser.MatchString(line) {
		return true
	}
	opens := func(words ...string) bool {
		for _, word := range openerWord.FindAllString(opener, -1) {
			for _, w := range words {
				if strings.EqualFold(word, w) {
					return true
				}
			}
		}
		return false
	}
	if endsWord(line) {
		word := endCloser.FindStringSubmatch(line)[1]
		return word == "" || opens(word)
	}
	if found := shellCloser.FindStringSubmatch(line); found != nil {
		return opens(shellOpeners[found[1]]...)
	}
	same := func(opening, closing *regexp.Regexp) bool {
		o, c := opening.FindStringSubmatch(opener), closing.FindStringSubmatch(line)
		return o != nil && c != nil && o[1] == c[1]
	}
	return same(tagOpener, tagCloser) || same(templateOpener, templateEnder) || line == "/>" && tagOpener.MatchString(opener)
}
