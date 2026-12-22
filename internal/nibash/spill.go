package nibash

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/11ways/nib/internal/engine"
)

// Output past heldBytes or heldLines goes only to its log, and the sink holds the first and last endBytes of it: a line shown as a row takes
// hundreds of bytes, so a runaway program would otherwise take all of the machine's memory. Output that long is not judged by a decider or
// summarized. Variables so a test can reach them.
var (
	heldBytes = 16 << 20
	heldLines = 200_000
	endBytes  = 256 << 10
)

// recordBytes is what holding a record costs beside its text.
const recordBytes = 200

// lineBytes caps one line a nib command reads from a pipe, which it holds whole; a program can write without ever ending a line.
var lineBytes = 64 << 20

// errTooLong ends the copying of a program's output into memory that has no log to spill to, as a command substitution's.
var errTooLong = errors.New("more output than nibash holds")

// spill is output too long to hold: its log, written as the output comes, and its last whole lines. The sink's entries are its first ones.
type spill struct {
	log *rawLog
	// buffer gathers what goes to file, which records reach a line at a time.
	buffer *bufio.Writer
	file   *cappedWriter
	path   string
	tail   []entry
	size   int
	// skipping is set while a line longer than endBytes goes by, which the tail leaves out.
	skipping bool
}

func (en entry) size() int {
	if en.record != nil {
		return len(en.record.text) + recordBytes
	}
	return len(en.bytes)
}

// grew counts n more bytes and lines the sink holds, and past its limits turns it to a spill. The caller holds s.mu.
func (s *sink) grew(n, lines int) {
	s.held, s.heldLines = s.held+n, s.heldLines+lines
	if s.held <= heldBytes && s.heldLines <= heldLines || s.logs == nil {
		return
	}
	sp := &spill{file: &cappedWriter{}}
	sp.buffer = bufio.NewWriterSize(sp.file, 64<<10)
	sp.log = &rawLog{w: sp.buffer}
	if path, err := s.logs.file(outputKind); err == nil {
		if file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600); err == nil {
			sp.path, sp.file.file = path, file
		}
	}
	for _, en := range s.entries {
		sp.add(en)
	}
	s.entries, s.spill = firstLines(s.entries, endBytes), sp
}

// add logs en and holds it as the end of the output so far.
func (sp *spill) add(en entry) {
	if en.record != nil {
		sp.log.record(en.record.text)
		// A record starts a line of its own.
		sp.skipping = false
		sp.tail = append(sp.tail, en)
		sp.size += en.size()
		sp.trim()
		return
	}
	sp.log.bytes(en.bytes)
	p := en.bytes
	if sp.skipping {
		at := bytes.IndexByte(p, '\n')
		if at < 0 {
			return
		}
		p, sp.skipping = p[at+1:], false
	}
	if len(p) == 0 {
		return
	}
	// Only its end can stay, however long it is.
	if n := len(sp.tail); n > 0 && sp.tail[n-1].record == nil {
		sp.tail[n-1].bytes = append(sp.tail[n-1].bytes, p...)
	} else {
		sp.tail = append(sp.tail, entry{bytes: bytes.Clone(p)})
	}
	sp.size += len(p)
	sp.trim()
}

// trim drops whole lines from the start of the tail once it is twice endBytes, down to endBytes or less.
func (sp *spill) trim() {
	if sp.size <= 2*endBytes {
		return
	}
	drop := 0
	for sp.size > endBytes {
		en := &sp.tail[drop]
		excess := sp.size - endBytes
		if size := en.size(); en.record != nil || size <= excess {
			sp.size -= size
			drop++
			// What is left of a line dropped with its break still to come goes too, when more of it follows.
			sp.skipping = drop == len(sp.tail) && en.record == nil && !bytes.HasSuffix(en.bytes, []byte("\n"))
			continue
		}
		at := bytes.IndexByte(en.bytes[excess-1:], '\n')
		if at < 0 {
			sp.size -= len(en.bytes)
			drop++
			sp.skipping = drop == len(sp.tail)
			continue
		}
		rest := bytes.Clone(en.bytes[excess+at:])
		sp.size -= len(en.bytes) - len(rest)
		en.bytes, en.part = rest, true
		if len(rest) == 0 {
			drop++
		}
		break
	}
	sp.tail = slices.Clone(sp.tail[drop:])
}

// firstLines are entries up to limit bytes, cut after a whole line.
func firstLines(entries []entry, limit int) []entry {
	var kept []entry
	for _, en := range entries {
		size := en.size()
		if size > limit {
			if en.record == nil {
				if at := bytes.LastIndexByte(en.bytes[:limit], '\n'); at >= 0 {
					kept = append(kept, entry{bytes: bytes.Clone(en.bytes[:at+1]), part: true})
				}
			}
			break
		}
		limit -= size
		kept = append(kept, en)
	}
	return kept
}

// base is how many lines of the log come before the tail.
func (sp *spill) base() int {
	counted := &rawLog{w: io.Discard}
	for _, en := range sp.tail {
		if en.record != nil {
			counted.record(en.record.text)
		} else {
			counted.bytes(en.bytes)
		}
	}
	return sp.log.newlines - counted.newlines
}

// saved is the log as written so far.
func (sp *spill) saved() saved {
	_ = sp.buffer.Flush()
	lines := sp.log.newlines
	if sp.log.open {
		lines++
	}
	return saved{path: sp.path, lines: lines, holds: sp.file.lines()}
}

// copyTo writes what the log holds to w, for the log of a job the call became, and returns the state of the log's text there.
func (sp *spill) copyTo(w io.Writer) *rawLog {
	_ = sp.buffer.Flush()
	if file, err := os.Open(sp.path); err == nil {
		_, _ = io.Copy(w, file)
		file.Close()
	}
	return &rawLog{w: w, newlines: sp.log.newlines, open: sp.log.open}
}

// spilled is the rows of output too long to hold: its first headRows, a note of what is left out, and its last tailRows.
func (s *sink) spilled(e *engine.Engine, ctx *engine.Context, sp *spill, log saved) (rows []row, echoed bool, own []int) {
	first, _, echoedFirst, ownFirst := s.collect(e, ctx, s.entries, 0)
	last, _, echoedLast, ownLast := s.collect(e, ctx, sp.tail, sp.base())
	first = first[:min(len(first), headRows)]
	start := max(0, len(last)-tailRows)
	var under []row
	if start < len(last) {
		if h := last[start].header; h >= 0 && h < start {
			under = []row{last[h]}
		}
	}
	last = last[start:]
	from, to := 1, log.lines
	if _, end := logLines(first); end > 0 {
		from = end + 1
	}
	if at, _ := logLines(last); at > 0 {
		to = at - 1
	}
	clauses := []string{
		"log " + log.span(from, to) + " left out",
		fmt.Sprintf("output past %s or %s lines is not judged, so %s the log for what you need", megabytes(heldBytes), thousands(heldLines), engine.Skim),
	}
	rows = append(rows, first...)
	rows = append(rows, row{text: closing(len(first)+len(under)+len(last), log, logEnding, clauses), header: -1})
	rows = append(rows, under...)
	// A tail row's header is an index into the rows it was laid out with.
	moved := len(rows) - start
	for _, r := range last {
		switch {
		case r.header >= start:
			r.header += moved
		case r.header >= 0:
			r.header = len(first) + 1
		}
		rows = append(rows, r)
	}
	return rows, echoedFirst || echoedLast, append(ownFirst, ownLast...)
}

func megabytes(n int) string {
	if n%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return thousands(n) + " bytes"
}

// transcript is the output nib's own tail reads from a program, for the log that keeps what the tail leaves out: up to logLimit of it, and
// how many lines came in all.
type transcript struct {
	text  strings.Builder
	lines int
	full  bool
}

func (t *transcript) add(line string) {
	t.lines++
	if t.full = t.full || t.text.Len()+len(line)+1 > logLimit; !t.full {
		t.text.WriteString(line)
		t.text.WriteByte('\n')
	}
}

// boundedWriter passes on up to logLimit bytes, then fails, which ends the program writing them.
type boundedWriter struct {
	w       io.Writer
	written int
	over    bool
}

func (b *boundedWriter) Write(p []byte) (int, error) {
	if b.written += len(p); b.written > logLimit {
		b.over = true
		return 0, errTooLong
	}
	return b.w.Write(p)
}
