package interp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/11ways/nib/internal/sh/expand"
	"mvdan.cc/sh/v3/syntax"
)

// maxLine caps one line mapfile reads.
const maxLine = 64 << 20

// reading is how the read builtin was asked to read.
type reading struct {
	from      int
	raw       bool
	delimiter byte
	// count stops after that many characters, 0 for none; exact keeps reading them past a delimiter.
	count int
	exact bool
	until time.Time
}

// read runs the read builtin.
func (r *Runner) read(ctx context.Context, args []string) (exit exitStatus) {
	failf := func(code uint8, format string, args ...any) exitStatus {
		r.errf("read: "+format+"\n", args...)
		exit.code = code
		return exit
	}
	how := reading{delimiter: '\n'}
	prompt, array, silent, poll := "", "", false, false
	fp := flagParser{remaining: args}
	for fp.more() {
		flag := fp.flag()
		value := ""
		if strings.Contains("-a-d-i-n-N-p-t-u", flag) {
			var ok bool
			if value, ok = fp.optionValue(); !ok {
				return failf(2, "%s: option requires an argument", flag)
			}
		}
		switch flag {
		case "-r":
			how.raw = true
		case "-s":
			silent = true
		case "-e", "-i":
			// Editing a line, or beginning it, takes a terminal.
		case "-p":
			prompt = value
		case "-a":
			array = value
		case "-d":
			how.delimiter = 0
			if value != "" {
				how.delimiter = value[0]
			}
		case "-n", "-N":
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return failf(1, "%s: invalid number", value)
			}
			how.count, how.exact = n, flag == "-N"
		case "-t":
			seconds, err := strconv.ParseFloat(value, 64)
			if err != nil || seconds < 0 {
				return failf(1, "%s: invalid timeout specification", value)
			}
			how.until = time.Now().Add(time.Duration(seconds * float64(time.Second)))
			poll = seconds == 0
		case "-u":
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return failf(1, "%s: invalid file descriptor specification", value)
			}
			how.from = n
		default:
			return failf(2, "%s: invalid option", flag)
		}
	}
	names := fp.args()
	for _, name := range names {
		base, _, indexed := cutElemSubscript(name)
		if !syntax.ValidName(name) && !(indexed && syntax.ValidName(base)) {
			return failf(1, "`%s': not a valid identifier", name)
		}
	}
	in, ok := r.file(how.from).(*os.File)
	if !ok || in == nil {
		return failf(1, "read error: %d: Bad file descriptor", how.from)
	}
	fd, terminal := stdinTerminal(in)
	if prompt != "" && terminal {
		r.errf("%s", prompt)
	}
	if poll {
		exit.oneIf(!readable(in))
		return exit
	}
	var line []byte
	var err error
	if silent && terminal {
		// Only a terminal echoes what we read, so it is the only case
		// where we need to read without echoing.
		line, err = term.ReadPassword(fd)
	} else {
		line, err = r.readUntil(ctx, in, how)
	}
	// A NUL ends no variable's value, and is left out of one.
	text := strings.ReplaceAll(string(line), "\x00", "")
	switch {
	case array != "":
		r.setVar(array, expand.Variable{Set: true, Kind: expand.Indexed, List: append([]string{}, expand.ReadFields(r.ecfg, text, -1, how.raw)...)})
	case how.exact && len(names) > 0:
		r.setVarString(names[0], unescaped(text, how.raw))
		for _, name := range names[1:] {
			r.setVarString(name, "")
		}
	case len(names) == 0:
		// Bare "read" assigns the whole line to REPLY without any
		// trimming, only discarding backslash escapes unless raw.
		r.setVarString(shellReplyVar, unescaped(text, how.raw))
	default:
		values := expand.ReadFields(r.ecfg, text, len(names), how.raw)
		for i, name := range names {
			value := ""
			if i < len(values) {
				value = values[i]
			}
			if base, sub, ok := cutElemSubscript(name); ok {
				if index, err := syntax.NewParser().Arithmetic(strings.NewReader(sub)); err == nil {
					r.setVarWithIndex(r.lookupVar(base), base, index, expand.Variable{Set: true, Kind: expand.String, Str: value})
				}
				continue
			}
			r.setVarString(name, value)
		}
	}
	// We can get data back and an error at the same time, so
	// check err after we process the data.
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded) && ctx.Err() == nil:
		exit.code = 128 + 14 // as SIGALRM ended it
	case err != nil:
		exit.code = 1
	}
	return exit
}

// unescaped is a line without the backslashes that escape its characters, or as it is when raw.
func unescaped(line string, raw bool) string {
	if raw {
		return line
	}
	var b strings.Builder
	esc := false
	for i := range len(line) {
		if line[i] == '\\' && !esc {
			esc = true
			continue
		}
		b.WriteByte(line[i])
		esc = false
	}
	return b.String()
}

// readLine reads a line of the shell's standard input.
func (r *Runner) readLine(ctx context.Context, raw bool) ([]byte, error) {
	if r.stdin == nil {
		return nil, fmt.Errorf("interp: can't read, there's no stdin")
	}
	return r.readUntil(ctx, r.stdin, reading{raw: raw, delimiter: '\n'})
}

// readUntil reads what how asks from in, a byte at a time so nothing past it is taken; the delimiter that ended it is left out.
func (r *Runner) readUntil(ctx context.Context, in *os.File, how reading) ([]byte, error) {
	var line []byte
	esc := false
	if !how.until.IsZero() {
		if err := in.SetReadDeadline(how.until); err != nil {
			// A regular file has no deadline and never waits.
			how.until = time.Time{}
		} else {
			defer in.SetReadDeadline(time.Time{})
		}
	}
	stopc := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		in.SetReadDeadline(time.Now())
		close(stopc)
	})
	defer func() {
		if !stop() {
			// The AfterFunc was started.
			// Wait for it to complete, and reset the file's deadline.
			<-stopc
			in.SetReadDeadline(time.Time{})
		}
	}()
	characters := 0
	for {
		if how.count > 0 && characters >= how.count && utf8.Valid(line) {
			return line, nil
		}
		var buf [1]byte
		n, err := in.Read(buf[:])
		if n > 0 {
			b := buf[0]
			switch {
			case !how.raw && b == '\\':
				line = append(line, b)
				esc = !esc
			case !how.raw && b == '\n' && esc:
				// line continuation; drop the trailing backslash
				line = line[:len(line)-1]
				esc = false
				continue
			case b == how.delimiter && !how.exact && !esc:
				return line, nil
			default:
				line = append(line, b)
				esc = false
			}
			if how.count > 0 {
				characters = utf8.RuneCount(line)
			}
		}
		if err != nil {
			return line, err
		}
	}
}
