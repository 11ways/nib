package nibash

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/sh/interp"
)

// The lines nib's own commands work on: each record's text is what nib shows, and bytes what the file or program really has there, a carriage
// return, a byte order mark and invalid UTF-8 included, which is what a command matches, counts and passes on.

// lineRecord is a line read from bytes, without its line break; ended is false for a last line that has none.
func lineRecord(raw string, ended bool) record {
	r := record{text: raw, open: !ended}
	if strings.HasSuffix(raw, "\r") || !utf8.ValidString(raw) {
		r.text, r.raw = strings.ToValidUTF8(strings.TrimRight(raw, "\r"), "\uFFFD"), raw
	}
	return r
}

// bytes is the line as a program would have written it, without its line break.
func (r record) bytes() string {
	if r.raw != "" {
		return r.raw
	}
	return r.text
}

// lineBreak is what follows the line's bytes: nothing for a last line without a line break.
func (r record) lineBreak() string {
	if r.open {
		return ""
	}
	return "\n"
}

// prefixed is r with prefix before its line, as grep prints it, which ends the line.
func (r record) prefixed(prefix string) record {
	if r.raw != "" {
		r.raw = prefix + r.raw
	}
	r.text, r.open = prefix+r.text, false
	return r
}

// open opens an operand through the engine, a pipe, the null device or one of the shell's descriptors as a stream; on failure it prints the
// GNU message and returns nil.
func (inv *invocation) open(operand string, quiet bool) *engine.Source {
	path := inv.path(operand)
	source, err := inv.openPath(path)
	if err == nil {
		// A log shows as program output, so its rows reach the deciders and a summary; read still shows it as anchored rows.
		if source.View != nil && looksLikeLog(source.Canonical, source.View.Lines) {
			source.View = nil
		}
		return source
	}
	if quiet {
		return nil
	}
	var outside *engine.Outside
	var missing *engine.NotFound
	switch {
	case errors.As(err, &outside):
		inv.fail("%s", outside.Error())
	case errors.Is(err, engine.ErrDirectory):
		inv.fail("%s: Is a directory", operand)
	case errors.As(err, &missing) || errors.Is(err, os.ErrNotExist):
		inv.cannotOpen(operand, "No such file or directory")
	case errors.Is(err, os.ErrPermission):
		inv.cannotOpen(operand, "Permission denied")
	default:
		inv.fail("%s: %v", operand, err)
	}
	return nil
}

// cannotOpen words a file that does not open as the command does.
func (inv *invocation) cannotOpen(operand, why string) {
	switch inv.name {
	case "head", "tail":
		inv.fail("cannot open '%s' for reading: %s", operand, why)
	case "sed":
		inv.fail("can't read %s: %s", operand, why)
	default:
		inv.fail("%s: %s", operand, why)
	}
}

// descriptorPath starts the paths of this process's descriptors and the system's devices.
var descriptorPath = regexp.MustCompile(`^(?:/dev/|/proc/[^/]+/(?:task/\d+/)?fd/)`)

func (inv *invocation) openPath(path string) (*engine.Source, error) {
	e, tools := inv.call.engine, inv.call.tools
	// The shell's descriptors by their paths are the shell's, where opening them here would reach nib's own.
	if !descriptorPath.MatchString(path) {
		source, err := e.OpenSource(tools, path)
		if !errors.Is(err, engine.ErrNotRegular) {
			return source, err
		}
	}
	return e.OpenStream(tools, path, engine.Streams{Descriptor: inv.descriptor, Own: inv.ownPipe})
}

// descriptor is the shell's descriptor n for reading, nil when it has none.
func (inv *invocation) descriptor(n int) io.Reader {
	if n == 0 {
		if inv.in.reader == nil {
			return nil
		}
		return inv.in.reader
	}
	reader, _ := interp.HandlerCtx(inv.ctx).Files[n].(io.Reader)
	return reader
}

// ownPipe is whether path is a pipe the interpreter made for a <(...).
func (inv *invocation) ownPipe(path string) bool {
	folder := os.TempDir()
	if given := interp.HandlerCtx(inv.ctx).Env.Get("TMPDIR").String(); given != "" {
		folder = given
	}
	return filepath.Dir(path) == filepath.Clean(folder) && strings.HasPrefix(filepath.Base(path), interp.FIFONamePrefix)
}

// lines feeds each line of a source as a record with its origin when nib holds the file whole.
func lines(source *engine.Source, each func(record) bool) {
	_ = source.Lines(func(line int, text, raw string, ended bool) bool {
		r := record{text: text, open: !ended}
		if raw != text {
			r.raw = raw
		}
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
