package nibash

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/sh/interp"
)

// --- wc

type wcPlan struct {
	lines, words, chars, bytes bool
	operands                   []string
}

func prepareWc(_ string, args []string) (plan, error) {
	options, operands, err := parseOptions(optionSpec{flags: "lwcm", long: map[string]string{"lines": "l", "words": "w", "bytes": "c", "chars": "m"}}, args)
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
		case "m":
			p.chars = true
		}
	}
	if len(options) == 0 {
		p.lines, p.words, p.bytes = true, true, true
	}
	return p, nil
}

// counters are how many numbers a row holds.
func (p *wcPlan) counters() int {
	return boolInt(p.lines) + boolInt(p.words) + boolInt(p.chars) + boolInt(p.bytes)
}

// tally counts bytes as they come; inWord is whether the last ones were in a word.
type tally struct {
	lines, words, chars, bytes int
	inWord                     bool
	// quick is set when only lines and bytes are asked for.
	quick bool
	// split is the start of a character the next bytes end.
	split []byte
}

func (t *tally) add(data []byte) {
	t.bytes += len(data)
	if t.quick {
		t.lines += bytes.Count(data, []byte{'\n'})
		return
	}
	if len(t.split) > 0 {
		data = append(t.split, data...)
		t.split = nil
	}
	for len(data) > 0 {
		r, size := rune(data[0]), 1
		if r >= utf8.RuneSelf {
			if !utf8.FullRune(data) {
				t.split = append([]byte(nil), data...)
				return
			}
			r, size = utf8.DecodeRune(data)
		}
		data = data[size:]
		if r == utf8.RuneError && size == 1 {
			// A byte that is no character is part of a word, and counts as none.
			t.word(true)
			continue
		}
		t.chars++
		if r == '\n' {
			t.lines++
		}
		switch {
		case unicode.IsSpace(r):
			t.word(false)
		default:
			t.word(true)
		}
	}
}

func (t *tally) word(in bool) {
	if in && !t.inWord {
		t.words++
	}
	t.inWord = in
}

func (t *tally) read(r io.Reader) error {
	buffer := make([]byte, 1<<16)
	for {
		n, err := r.Read(buffer)
		t.add(buffer[:n])
		if err != nil {
			if len(t.split) > 0 {
				t.word(true)
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (p *wcPlan) format(t tally, name string, width int) string {
	var parts []string
	for _, field := range []struct {
		on    bool
		value int
	}{{p.lines, t.lines}, {p.words, t.words}, {p.chars, t.chars}, {p.bytes, t.bytes}} {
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
	// Characters are bytes where the locale has no others.
	bytewise := !characterLocale(interp.HandlerCtx(inv.ctx))
	operands, named := p.operands, true
	if len(operands) == 0 {
		operands, named = []string{"-"}, false
	}
	status := 0
	var results []tally
	var names []string
	var total tally
	for _, operand := range operands {
		t := tally{quick: !p.words && !p.chars}
		var err error
		if isStdin(operand) {
			err = inv.count(&t)
		} else {
			source := inv.open(operand, false)
			if source == nil {
				status = 1
				if info, err := os.Stat(inv.path(operand)); err == nil && info.IsDir() {
					results, names = append(results, t), append(names, operand)
				}
				continue
			}
			err = countSource(&t, source)
		}
		if err != nil {
			inv.fail("%s: %s", operand, errText(err))
			status = 1
		}
		if bytewise {
			t.chars = t.bytes
		}
		if !named {
			operand = ""
		}
		results, names = append(results, t), append(names, operand)
		total.lines += t.lines
		total.words += t.words
		total.chars += t.chars
		total.bytes += t.bytes
	}
	if len(operands) > 1 {
		results, names = append(results, total), append(names, "total")
	}
	width := p.width(inv, operands)
	for i, t := range results {
		inv.out.emit(record{text: p.format(t, names[i], width)})
	}
	return status
}

func countSource(t *tally, source *engine.Source) error {
	file, err := source.Reader()
	if err != nil {
		return err
	}
	defer file.Close()
	return t.read(file)
}

// count tallies standard input: its bytes, or those another nib command's records stand for.
func (inv *invocation) count(t *tally) error {
	if inv.in.link == nil && inv.in.rows == nil {
		if inv.in.reader == nil {
			return nil
		}
		return t.read(inv.in.reader)
	}
	inv.stdin(func(r record) bool {
		t.add([]byte(r.bytes() + r.lineBreak()))
		return true
	})
	return nil
}

// width is how wide GNU wc makes its columns: as the sizes of the files need together, at least 7 with an input whose size is not known, and
// no wider than each number for one counter of one input.
func (p *wcPlan) width(inv *invocation, operands []string) int {
	if len(operands) == 1 && p.counters() == 1 {
		return 1
	}
	least, sizes := 1, int64(0)
	for _, operand := range operands {
		var info os.FileInfo
		var err error
		if !isStdin(operand) {
			info, err = os.Stat(inv.path(operand))
		} else if inv.in.file != nil {
			info, err = inv.in.file.Stat()
		}
		switch {
		case err != nil:
		case info != nil && info.Mode().IsRegular():
			sizes += info.Size()
		default:
			least = 7
		}
	}
	return max(least, len(strconv.FormatInt(sizes, 10)))
}

// characterLocale is whether the shell's locale has characters of more than a byte.
func characterLocale(hc interp.HandlerContext) bool {
	for _, name := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if value := hc.Env.Get(name).String(); value != "" {
			lower := strings.ToLower(value)
			return strings.Contains(lower, "utf-8") || strings.Contains(lower, "utf8")
		}
	}
	return false
}
