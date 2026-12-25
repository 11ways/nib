package nibash

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/fallback"
	"github.com/11ways/nib/internal/sh/interp"
)

// sed -i is nib's own where nib can tell that it does exactly what GNU sed would: nib reads the script, and the file is plain text under one
// name. What it writes it knows line by line, so the call lists the file with its new tag and the changed rows, also a file the agent never
// read. From the first file on that it leaves alone, the system sed edits the rest.

// inPlaceFiles is how many of the system sed's files nib looks at, and inPlaceBytes how large each may be.
const (
	inPlaceFiles = 64
	inPlaceBytes = engine.TextLimit
)

// sedFiles are the files a sed command line edits in place; nil for one without -i, or with an option nib does not know.
func sedFiles(args []string) []string {
	inPlace, scripted := false, false
	var operands []string
	for i := 1; i < len(args); i++ {
		word := args[i]
		switch {
		case word == "--":
			operands = append(operands, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(word, "--"):
			name, _, valued := strings.Cut(word, "=")
			switch name {
			case "--in-place":
				inPlace = true
			case "--expression", "--file":
				scripted = true
				if !valued {
					i++
				}
			case "--quiet", "--silent", "--regexp-extended", "--separate", "--null-data", "--unbuffered", "--posix":
			default:
				return nil
			}
		case len(word) > 1 && word[0] == '-':
		letters:
			for j := 1; j < len(word); j++ {
				switch word[j] {
				case 'i':
					inPlace = true
					break letters
				case 'e', 'f':
					scripted = true
					if j == len(word)-1 {
						i++
					}
					break letters
				case 'n', 'E', 'r', 's', 'z', 'u':
				default:
					return nil
				}
			}
		default:
			operands = append(operands, word)
		}
	}
	if !inPlace {
		return nil
	}
	if !scripted {
		operands = operands[min(1, len(operands)):]
	}
	return operands
}

// watchInPlace reads the files a sed -i is about to edit; what it returns says, once sed succeeded, which of them it left as they were, as a
// pattern that matches nothing does, which sed itself does not tell, and has the call list the others.
func (c *call) watchInPlace(ctx context.Context, args []string) (ended func(error)) {
	if filepath.Base(args[0]) != "sed" {
		return func(error) {}
	}
	directory := interp.HandlerCtx(ctx).Dir
	before, tags := map[string][]byte{}, map[string]string{}
	var names []string
	for _, name := range sedFiles(args) {
		path := absolute(directory, name)
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > inPlaceBytes || len(names) == inPlaceFiles {
			// Of files nib does not see all of, it says nothing.
			return func(error) {}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return func(error) {}
		}
		if view, ok := c.engine.Snapshot(c.tools, path, false); ok {
			tags[path] = view.Tag
		}
		before[path] = data
		names = append(names, path)
	}
	return func(err error) {
		if err != nil || len(names) == 0 {
			return
		}
		var same []string
		for _, path := range names {
			now, err := os.ReadFile(path)
			switch {
			case err != nil:
			case bytes.Equal(now, before[path]):
				same = append(same, c.tools.Display(path))
			case tags[path] != "":
				c.rewrote(path, tags[path])
			}
		}
		c.leftAsTheyWere(same, len(names))
	}
}

// leftAsTheyWere notes the files a sed -i of total files left as they were.
func (c *call) leftAsTheyWere(same []string, total int) {
	switch {
	case len(same) == 0:
	case len(same) > 3:
		c.closingNote(fmt.Sprintf("[sed -i left %d of its %d files as they were]", len(same), total))
	case len(same) > 1:
		c.closingNote(fmt.Sprintf("[sed -i left %s as they were]", strings.Join(same, ", ")))
	default:
		c.closingNote(fmt.Sprintf("[sed -i left %s as it was]", same[0]))
	}
}

// withoutInPlace is args, a sed command line's words, without -i and the -s it implies; inPlace is false for one without -i, and for one that
// keeps a backup, which is the system sed's to make.
func withoutInPlace(args []string) (words []string, inPlace bool) {
	for i := 0; i < len(args); i++ {
		word := args[i]
		takesNext := false
		switch {
		case word == "--":
			return append(words, args[i:]...), inPlace
		case word == "--in-place":
			inPlace = true
			continue
		case word == "--separate":
			continue
		case strings.HasPrefix(word, "--"):
			takesNext = word == "--expression" || word == "--file"
		case len(word) > 1 && word[0] == '-':
			kept := "-"
		letters:
			for j := 1; j < len(word); j++ {
				switch word[j] {
				case 'i':
					if j < len(word)-1 {
						return nil, false
					}
					inPlace = true
				case 's':
				case 'e', 'f', 'l':
					kept += word[j:]
					takesNext = j == len(word)-1
					break letters
				default:
					kept += string(word[j])
				}
			}
			if word = kept; word == "-" {
				continue
			}
		}
		words = append(words, word)
		if takesNext && i+1 < len(args) {
			i++
			words = append(words, args[i])
		}
	}
	return words, inPlace
}

// lettered finds in a translated pattern what tells letters, spaces or cases apart, on which RE2 and the C library agree for ASCII only: in
// most locales [a-z] takes é too.
// GNU sed also splits a longer character where a pattern matches nothing before it.
var lettered = regexp.MustCompile(`\\[pPbBsSdDwW]|\[:|\(\?i\)|[a-zA-Z]-[a-zA-Z]`)

// exactOn says whether the script does to text what GNU sed's would to the byte: any that nib reads does on ASCII, and on other text, or when
// it writes other text itself, one that only compares characters, where the locale has them.
func (p *sedPlan) exactOn(text string, characters bool) bool {
	plain := func(s string) bool {
		return strings.IndexFunc(s, func(r rune) bool { return r > '~' || r < ' ' && r != '\n' && r != '\t' && r != '\r' }) < 0
	}
	if plain(text) && plain(p.script) {
		return true
	}
	return characters && !p.uses(func(c *sedCommand) bool {
		for _, a := range []*sedAddress{c.from, c.to} {
			if a != nil && a.re != nil && lettered.MatchString(a.re.String()) {
				return true
			}
		}
		if c.sub == nil {
			return false
		}
		for _, piece := range c.sub.replacement {
			if piece.fold != 0 {
				return true
			}
		}
		return lettered.MatchString(c.sub.re.String()) || c.sub.re.MatchString("")
	})
}

// onText runs the script on a whole file; quit is whether it ended the command, with status.
func (p *sedPlan) onText(text string) (edited string, quit bool, status int) {
	var b strings.Builder
	b.Grow(len(text))
	fresh := *p
	fresh.commands = cloneSed(p.commands)
	s := &sedRun{plan: &fresh, plain: true, emit: func(r record) bool {
		b.WriteString(r.bytes())
		b.WriteString(r.lineBreak())
		return true
	}}
	for text != "" && !s.ended {
		line, rest, ended := strings.Cut(text, "\n")
		text = rest
		s.next(lineRecord(line, ended), rest == "")
	}
	s.end()
	return b.String(), s.ended, s.exit
}

// editsInPlace runs a sed -i as nib's own, wherever its output goes, since it prints none; handled is false when it leaves the whole command to
// the system sed.
func (c *call) editsInPlace(ctx context.Context, name string, args []string) (handled bool, err error) {
	// Elsewhere sed is BSD's, whose -i takes the next word for its suffix.
	if name != "sed" || runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		return false, nil
	}
	words, inPlace := withoutInPlace(args[1:])
	if !inPlace {
		return false, nil
	}
	hc := interp.HandlerCtx(ctx)
	prepared, err := prepareSed(name, words)
	if err != nil {
		if !errors.Is(err, errForeign) {
			c.fellBack(name, fallback.Missing, fallbackReason(err), fallbackForm(name, args[1:]))
		}
		return false, nil
	}
	p := prepared.(*sedPlan)
	if len(p.operands) == 0 {
		return false, nil
	}
	characters := characterLocale(hc)
	var same []string
	status := 0
	for i, operand := range p.operands {
		path := absolute(hc.Dir, operand)
		quit, exit := false, 0
		var unchanged bool
		was, err := c.engine.Rewrite(c.tools, path, func(text string) (string, error) {
			if !p.exactOn(text, characters) {
				return "", engine.ErrNotPlain
			}
			var edited string
			edited, quit, exit = p.onText(text)
			unchanged = edited == text
			return edited, nil
		})
		var outside *engine.Outside
		switch {
		case ctx.Err() != nil && err != nil:
			return true, ctx.Err()
		case errors.As(err, &outside):
			fmt.Fprintf(stderrOf(ctx), "sed: %s\n", outside.Error())
			status = 4
			continue
		case errors.Is(err, os.ErrNotExist):
			fmt.Fprintf(stderrOf(ctx), "sed: can't read %s: No such file or directory\n", operand)
			status = 2
			continue
		case err != nil && i == 0:
			return false, nil
		case err != nil:
			// The files are edited one by one, so the system sed takes over where nib stops, and says what is wrong with this one.
			c.leftAsTheyWere(same, i)
			if err := c.runReal(ctx, append(p.command(), p.operands[i:]...)); err != nil {
				return true, err
			}
			return true, statusError(status)
		}
		ranOwn(ctx, name)
		c.rewrote(path, was)
		if unchanged {
			same = append(same, c.tools.Display(path))
		}
		if quit {
			if status == 0 {
				status = exit
			}
			break
		}
	}
	c.leftAsTheyWere(same, len(p.operands))
	return true, statusError(status)
}

// command is the sed command line that edits the operands after it in place.
func (p *sedPlan) command() []string {
	words := []string{"sed", "-i"}
	if p.quiet {
		words = append(words, "-n")
	}
	if p.extended {
		words = append(words, "-E")
	}
	return append(words, "-e", p.script, "--")
}

// rewrote notes a file the call's own sed edited in place, and the tag of the version it read, whether the agent had seen that or not.
func (c *call) rewrote(path, was string) {
	c.run.wrote(path, true)
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, noted := c.rewritten[path]; !noted {
		if c.rewritten == nil {
			c.rewritten = map[string]string{}
		}
		c.rewritten[path] = was
	}
}
