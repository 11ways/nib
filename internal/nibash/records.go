package nibash

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"maps"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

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
	// process is what the line of ps says, which the terminal prints short while the line is as ps printed it or a cut shortened it.
	process *processLine
	// raw is the line's bytes where text does not show them as they are: a byte order mark, a carriage return at the end, invalid UTF-8.
	raw string
	// open is set for a last line without a line break, which what the writer writes next goes on.
	open bool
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
	// written and read are whether a command took each end, and gone how many of the pipe's ends the shell closed; links' lock guards them.
	written, read bool
	gone          int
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

// links is a call's registry of links, keyed by the names of their pipes' ends, which only some systems give both ends alike.
type links struct {
	mu    sync.Mutex
	byKey map[string]*link
}

// join makes the link of a new pipe, found by either of its ends from here on. It replaces what an earlier pipe left under their names, as the
// system may name a new one the same.
func (l *links) join(reader, writer *os.File) {
	found := newLink()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byKey == nil {
		l.byKey = map[string]*link{}
	}
	for _, end := range []*os.File{reader, writer} {
		if key, ok := platform.PipeKey(end); ok {
			l.byKey[key] = found
		}
	}
}

func newLink() *link {
	return &link{records: make(chan record, linkCapacity), done: make(chan struct{})}
}

// writes is the link of the pipe file writes to, for the command that sends its records and closes them; nil for anything but a pipe.
func (l *links) writes(file *os.File) *link {
	return l.take(file, func(found *link) { found.written = true })
}

// reads is the link of the pipe file reads from, for the command that takes its records and finishes it.
func (l *links) reads(file *os.File) *link {
	return l.take(file, func(found *link) { found.read = true })
}

func (l *links) take(file *os.File, by func(*link)) *link {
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
		found = newLink()
		l.byKey[key] = found
	}
	by(found)
	return found
}

// closing is told of an end of a pipe the shell closes as the stage that had it ended. A stage whose command never started, as one whose
// redirect fails, ends its side of the link here, or the stage at the other end would wait for it for ever.
func (l *links) closing(end *os.File, writes bool) {
	found := l.take(end, func(found *link) {
		switch {
		case writes && !found.written:
			found.written = true
			close(found.records)
		case !writes && !found.read:
			found.read = true
			(&input{link: found}).stop()
		}
		found.gone++
	})
	if found == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if found.gone == 2 {
		maps.DeleteFunc(l.byKey, func(_ string, kept *link) bool { return kept == found })
	}
}

// bytesOf is a pipe's reading end that gives a link's records as the bytes the stage before would have written, for a program that reads in
// place of a nib command.
func bytesOf(l *link) (*os.File, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	go func() {
		in := &input{link: l}
		out := bufio.NewWriterSize(writer, pipeCapacity)
		for {
			r, ok := in.next()
			if !ok {
				break
			}
			_, err := out.WriteString(r.bytes() + r.lineBreak())
			if err == nil && len(l.records) == 0 {
				err = out.Flush()
			}
			if err != nil {
				in.stop()
				break
			}
		}
		_ = out.Flush()
		_ = writer.Close()
	}()
	return reader, nil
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
	model   bool
	stopped bool
	// unended is whether the last line sent had no line break.
	unended  bool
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

// plain is whether r is a line of text alone: no file's line, no grep or diff row, no path or process a program named, no reshaped git line.
func plain(r record) bool {
	return r.origin == nil && r.listed == nil && r.process == nil && r.shape == nil && r.kept == nil && r.raw == "" && r.input == "" &&
		!r.match && !r.context && !r.added && !r.separator && !r.display
}

func (o *output) send(r record) bool {
	if o.stopped {
		return false
	}
	switch {
	case o.sink != nil && plain(r) && (r.open || o.sink.midline()):
		// A line without its line break goes on with what the terminal gets next.
		_, _ = o.sink.Write([]byte(r.text + r.lineBreak()))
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
		if !o.write(r.bytes() + r.lineBreak()) {
			return false
		}
	}
	o.sent++
	o.unended = r.open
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
	// ahead are records of the link read before the command asked for them.
	ahead []record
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

// next is the next record; ok is false at the end. A record without its line break goes on with the one after it, whichever command wrote it.
func (in *input) next() (record, bool) {
	r, ok := in.one()
	for ok && r.open {
		after, more := in.one()
		if !more {
			break
		}
		r = lineRecord(r.bytes()+after.bytes(), !after.open)
	}
	return r, ok
}

// giveBack puts what the command read ahead of what it used of a file back for the next command that shares it, as head's lines end where a
// tail after it in the same shell goes on.
func (in *input) giveBack() { in.seek(in.position()) }

// position is where in its file the command stands, -1 for an input that is no regular file.
func (in *input) position() int64 {
	if in.file == nil || in.reader == nil || in.rows != nil {
		return -1
	}
	if info, err := in.file.Stat(); err != nil || !info.Mode().IsRegular() {
		return -1
	}
	at, err := in.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return -1
	}
	return at - int64(in.reader.Buffered())
}

func (in *input) seek(at int64) {
	if at >= 0 {
		_, _ = in.file.Seek(at, io.SeekStart)
	}
}

// startsBinary is whether the first of the input, as much as grep's first buffer holds and is there already, has a NUL byte in it.
func (in *input) startsBinary() bool {
	if in.link == nil {
		if in.reader == nil {
			return false
		}
		if _, err := in.reader.Peek(1); err != nil {
			return false
		}
		start, _ := in.reader.Peek(in.reader.Buffered())
		return bytes.IndexByte(start, 0) >= 0
	}
	// Another nib command writes without pause, so a moment without a record is the end of what there is.
	pause := time.NewTimer(20 * time.Millisecond)
	defer pause.Stop()
	for size := 0; size < binaryStart; {
		select {
		case r, ok := <-in.link.records:
			if !ok {
				return false
			}
			in.ahead = append(in.ahead, r)
			if strings.IndexByte(r.bytes(), 0) >= 0 {
				return true
			}
			size += len(r.bytes()) + 1
		case <-pause.C:
			return false
		}
	}
	return false
}

func (in *input) one() (record, bool) {
	if len(in.ahead) > 0 {
		r := in.ahead[0]
		in.ahead = in.ahead[1:]
		return r, true
	}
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
	text, ended := strings.CutSuffix(text, "\n")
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
	return lineRecord(text, ended), true
}

// linkWriter is a pipe's writing end whose lines become the records of a link, for a program that writes in place of a nib command; ended
// waits until the last is sent, once the program's end is closed.
func linkWriter(ctx context.Context, l *link) (w *os.File, ended func(), err error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer reader.Close()
		out := &output{ctx: ctx, link: l}
		defer out.close()
		in := &input{reader: bufio.NewReaderSize(reader, 1<<16)}
		for {
			r, ok := in.next()
			if !ok || !out.emit(r) {
				return
			}
		}
	}()
	return writer, func() { _ = writer.Close(); <-done }, nil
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
