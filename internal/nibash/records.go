package nibash

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/platform"
)

// record is one line as a stage passes it on: text is what the stage would print (with grep's own prefixes), origin the file line it shows,
// when it shows one whole and unchanged.
type record struct {
	text   string
	origin *origin
	// match marks a grep match, as opposed to a context line; context records render with a space where matches get a *.
	match   bool
	context bool
	// added marks a line a diff adds, which renders with a +.
	added bool
	// separator is grep's "--" between groups of context.
	separator bool
	// display is a line of nib's own or a program's that belongs under origin's file header but is not that file's line, as text shows it.
	display bool
	// listed is the path the line names, when the program that printed it read one there.
	listed *listedLine
	// raw is the line as read from bytes when it was not valid UTF-8, which text shows with U+FFFD in its place.
	raw string
	// kept are the stretches of origin's line a command like cut kept, nil when text shows it whole.
	kept []engine.Stretch
	// shape is how the terminal prints a line of git's that nib reshapes for the model, whose text stays git's line; nil prints text.
	shape *shaped
	// input is the file, or "(standard input)", grep found the line in, which head counts files by.
	input string
}

type origin struct {
	source *engine.Source
	line   int
}

// linkCapacity bounds a link, so a writer waits for its reader instead of filling memory.
const linkCapacity = 1024

// pipeCapacity is what a nib command holds of its output for a real pipe or a file before writing it, as a program's buffered output and a
// pipe's own capacity do: a small output goes in one write, so a reader that stops early, as head does, does not end its writer with
// SIGPIPE halfway, which the real program writing the same lines in one go would not meet.
const pipeCapacity = 64 << 10

// link joins two nib stages through one pipe: records go over a channel, and the pipe itself carries nothing.
type link struct {
	records chan record
	done    chan struct{}
	once    sync.Once
	// Written by the writer before it closes records; read by the renderer after the call.
	stats linkStats
}

// linkStats is what a writer saw, also after its reader stopped, for facts like "20 of 312 matches".
type linkStats struct {
	kind    string // "grep" or "lines"
	total   int
	files   int
	partial bool
	single  *engine.Source
	// unit is what one of grep's rows other than context stands for: "matching lines", "matches" (-o) or "files" (-l, -L, -c).
	unit string
}

// finish is called by the reader when it stops, so the writer stops sending.
func (l *link) finish() { l.once.Do(func() { close(l.done) }) }

// links is a call's registry of links, keyed by the pipe both ends share.
type links struct {
	mu    sync.Mutex
	byKey map[string]*link
}

func (l *links) get(file *os.File) *link {
	key, ok := platform.PipeKey(file)
	if !ok {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byKey == nil {
		l.byKey = map[string]*link{}
	}
	found := l.byKey[key]
	if found == nil {
		found = &link{records: make(chan record, linkCapacity), done: make(chan struct{})}
		l.byKey[key] = found
	}
	return found
}

// output is where a nib command's lines go: the terminal sink, a link to the next nib stage, a pipe whose nib reader takes rows in band
// (rows), or plain bytes.
type output struct {
	ctx    context.Context
	sink   *sink
	link   *link
	rows   *rowBand
	writer io.Writer
	// buffer holds what goes to writer, a real pipe or a file, until flush; bufMu guards it, as a command's standard error flushes it too.
	buffer *bufio.Writer
	bufMu  sync.Mutex
	// model is whether what the command writes reaches the model through nothing but nib's own commands passing whole lines on.
	model    bool
	stopped  bool
	sent     int
	reporter func(record)
	// pending go out before the next record, or before the command's next standard error, and not at all when neither comes: a header
	// that shows only above output. mu keeps them ahead of what a program's two streams write at once.
	pending []record
	// fold, when set, is the name a header in pending gives: the first plain record after it is held, and goes out alone on the header's
	// line, as "fold: text", when unfold finds no other came.
	fold string
	held *record
	mu   sync.Mutex
}

// emit sends one record; false means nothing reads any more, so the command may stop (or keep counting for a fact).
func (o *output) emit(r record) bool {
	o.mu.Lock()
	if o.fold != "" && o.held == nil && len(o.pending) > 0 && plain(r) {
		o.held = &r
		o.mu.Unlock()
		return !o.stopped
	}
	o.mu.Unlock()
	if !o.flushPending() {
		return false
	}
	return o.send(r)
}

// flushPending sends the pending records, and a record a fold held; false means nothing reads any more.
func (o *output) flushPending() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	pending := o.pending
	if o.held != nil {
		pending = append(pending, *o.held)
	}
	o.pending, o.held = nil, nil
	for _, r := range pending {
		if !o.send(r) {
			return false
		}
	}
	return true
}

// unfold ends what pending and fold began: a record held alone goes out on its header's line, and a header nothing followed is dropped;
// false means nothing reads any more.
func (o *output) unfold() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	held, name := o.held, o.fold
	o.pending, o.held, o.fold = nil, nil, ""
	if held == nil {
		return !o.stopped
	}
	return o.send(record{text: name + ": " + held.text})
}

// plain is whether r is a line of text alone: no file's line, no grep or diff row, no path a program named, no reshaped git line.
func plain(r record) bool {
	return r.origin == nil && r.listed == nil && r.shape == nil && r.kept == nil && r.raw == "" && r.input == "" &&
		!r.match && !r.context && !r.added && !r.separator && !r.display
}

func (o *output) send(r record) bool {
	if o.stopped {
		return false
	}
	switch {
	case o.sink != nil:
		o.sink.add(r)
	case o.link != nil:
		select {
		case o.link.records <- r:
		case <-o.link.done:
			o.stopped = true
			return false
		case <-o.ctx.Done():
			o.stopped = true
			return false
		}
	case o.rows != nil:
		if !o.write(o.rows.put(r) + "\n") {
			return false
		}
	default:
		if !o.write(r.text + "\n") {
			return false
		}
	}
	o.sent++
	return true
}

// write puts text out to writer; false means nothing reads any more.
func (o *output) write(text string) bool {
	o.bufMu.Lock()
	defer o.bufMu.Unlock()
	if _, err := io.WriteString(o.writer, text); err != nil {
		o.stopped = true
		return false
	}
	return true
}

// flush writes what buffer holds; false means its reader stopped, as a write into a closed pipe tells. It leaves stopped to the command's own
// goroutine, as a standard error written elsewhere flushes too: the buffer keeps the error for the command's next write.
func (o *output) flush() bool {
	o.bufMu.Lock()
	defer o.bufMu.Unlock()
	return o.buffer == nil || o.buffer.Flush() == nil
}

// close ends the output, writing what it holds; a link's reader sees the end of its records.
func (o *output) close() {
	o.flush()
	if o.link != nil {
		close(o.link.records)
	}
}

// flushedWriter is a command's standard error, written after what its output holds, so a 2>&1 pipe keeps the order the command wrote in.
type flushedWriter struct {
	out *output
	w   io.Writer
}

func (f flushedWriter) Write(p []byte) (int, error) {
	f.out.flush()
	return f.w.Write(p)
}

// flushingReader is a command's input from a pipe or a file: each read first writes what its output holds, so a stage that waits for input
// has passed on what it made, as a program reading its pipe would have.
type flushingReader struct {
	out *output
	r   io.Reader
}

func (f flushingReader) Read(p []byte) (int, error) {
	f.out.flush()
	return f.r.Read(p)
}

// input is where a nib command reads standard input from: a link's records, or bytes split into plain records, among which rows a nib writer
// sent in band (rows) come back as its records.
type input struct {
	link   *link
	reader *bufio.Reader
	file   *os.File
	rows   *rowBand
	// all keeps the lines read from bytes, for tail's log of program output it dropped.
	all *transcript
	// tooLong is set once a line went past lineBytes, which ends the input there.
	tooLong bool
}

// line is the reader's next line with its line break, as bufio's ReadString gives it, but no longer than lineBytes.
func (in *input) line() (string, error) {
	var held []byte
	for {
		part, err := in.reader.ReadSlice('\n')
		if err != bufio.ErrBufferFull {
			if held == nil {
				return string(part), err
			}
			return string(append(held, part...)), err
		}
		if held = append(held, part...); len(held) > lineBytes {
			in.tooLong = true
			return "", io.ErrShortBuffer
		}
	}
}

// next is the next record; ok is false at the end.
func (in *input) next() (record, bool) {
	if in.link != nil {
		r, ok := <-in.link.records
		return r, ok
	}
	if in.reader == nil {
		return record{}, false
	}
	text, err := in.line()
	if text == "" && err != nil {
		return record{}, false
	}
	text = strings.TrimSuffix(text, "\n")
	if in.rows != nil {
		if r, ok := in.rows.take(text); ok {
			if in.all != nil {
				in.all.add(r.text)
			}
			return r, true
		}
	}
	if in.all != nil {
		in.all.add(text)
	}
	r := record{text: text}
	if !utf8.ValidString(text) {
		r.text, r.raw = strings.ToValidUTF8(text, "�"), text
	}
	return r, true
}

// rowBand carries records through a real pipe: a nib writer whose reader is a nib command that reads the pipe as bytes, because a compound
// command or other programs write to it too, puts each record here and writes a line naming it, so the rows keep their place among the other
// lines. The token is the call's own, so no program's output can name a row.
type rowBand struct {
	prefix string
	mu     sync.Mutex
	next   int
	held   map[int]record
}

func newRowBand() *rowBand {
	token := make([]byte, 12)
	_, _ = rand.Read(token)
	return &rowBand{prefix: "\x1bnib-row:" + hex.EncodeToString(token) + ":", held: map[int]record{}}
}

// put keeps a record and returns the line that names it.
func (b *rowBand) put(r record) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	b.held[b.next] = r
	return b.prefix + strconv.Itoa(b.next)
}

// take is the record a line names, which it gives once.
func (b *rowBand) take(line string) (record, bool) {
	rest, ok := strings.CutPrefix(line, b.prefix)
	if !ok {
		return record{}, false
	}
	id, err := strconv.Atoi(rest)
	if err != nil {
		return record{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.held[id]
	delete(b.held, id)
	return r, ok
}

// stop says the command reads no more: a link's writer stops sending, and a pipe's writer gets SIGPIPE as under bash once the shell closes it.
func (in *input) stop() {
	if in.link != nil {
		in.link.finish()
		// Drain what is already queued so a writer blocked mid-send sees done promptly.
		go func() {
			for range in.link.records {
			}
		}()
	}
}
