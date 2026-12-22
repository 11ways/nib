package nibash

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/js"
)

// --- head -c and tail -c

// span is the bytes [from, to) of an input of size bytes that the plan prints.
func (p *edgePlan) span(size int64) (from, to int64) {
	n := int64(p.count)
	switch {
	case p.butLast:
		return 0, max(size-n, 0)
	case !p.tail:
		return 0, min(n, size)
	case p.from:
		return min(max(n, 1)-1, size), size
	default:
		return max(size-n, 0), size
	}
}

// bytesOfFile prints the bytes of a file head -c or tail -c prints, as whole lines: a line it prints whole is the file's row where nib holds
// the file, and the one it cuts at an edge prints as a row naming the characters it shows, never an anchor; where a cut splits a character,
// or the file is not held, the line is plain text.
func (p *edgePlan) bytesOfFile(inv *invocation, operand string, source *engine.Source) int {
	if source.Streamed() {
		stream, err := source.Reader()
		if err != nil {
			inv.fail("%s: %v", operand, err)
			return 1
		}
		defer stream.Close()
		return p.bytesOf(inv, bufio.NewReaderSize(stream, 1<<16))
	}
	file, err := source.Open()
	if err != nil {
		inv.fail("%s: %v", operand, err)
		return 1
	}
	defer file.Close()
	var reader io.Reader = file
	var size int64
	held := source.View != nil
	if held {
		data, err := io.ReadAll(file)
		if err != nil {
			inv.fail("%s: %v", operand, err)
			return 1
		}
		// The rows are the held version's only while the bytes are that version.
		body, bom := bytes.CutPrefix(data, []byte("\xef\xbb\xbf"))
		held = bom == source.BOM && strings.ReplaceAll(string(body), "\r\n", "\n") == source.View.Key
		reader, size = bytes.NewReader(data), int64(len(data))
	} else {
		info, err := file.Stat()
		if err != nil {
			inv.fail("%s: %v", operand, err)
			return 1
		}
		size = info.Size()
	}
	from, to := p.span(size)
	buffered := bufio.NewReaderSize(reader, 1<<16)
	first, last, total := 0, 0, 0
	var at int64
	for {
		line, err := buffered.ReadBytes('\n')
		if len(line) == 0 {
			break
		}
		total++
		start := at
		at += int64(len(line))
		if at > from && start < to {
			if first == 0 {
				first = total
			}
			last = total
			lo, hi := max(from, start)-start, min(to, at)-start
			var r record
			if held {
				r = heldPiece(source, total, line, int(lo), int(hi))
			} else {
				r = plainPiece(line[lo:hi])
			}
			if !inv.out.emit(r) {
				break
			}
		}
		// A head need not read what it does not print, except to count a held file's lines, which nib knows.
		if err != nil || !p.tail && at >= to && !held {
			break
		}
	}
	if held {
		total = len(source.View.Lines)
	}
	if first > 0 && (p.tail || held) {
		inv.spanFact(source.Display, first, last, total)
	}
	return 0
}

// heldPiece is what prints of line n of a held file, whose raw bytes are line, when the bytes lo to hi of it print.
func heldPiece(source *engine.Source, n int, line []byte, lo, hi int) record {
	content := source.View.Lines[n-1]
	start := 0
	if n == 1 && source.BOM {
		start = 3
	}
	end := start + len(content)
	whole := record{text: content, origin: &origin{source: source, line: n}}
	piece := plainPiece(line[lo:hi])
	exact := func(r record) record {
		if r.open = piece.open; piece.bytes() != r.text {
			r.raw = piece.bytes()
		}
		return r
	}
	switch {
	case start > 0 && (lo > 0 && lo < start || hi < start):
		// Part of the byte order mark, which no row shows.
		return plainPiece(line[lo:hi])
	case lo <= start && hi >= end:
		return exact(whole)
	}
	clamp := func(at int) int { return min(max(at, start), end) - start }
	from, to := clamp(lo), clamp(hi)
	between := func(at int) bool { return at == len(content) || utf8.RuneStart(content[at]) }
	if !between(from) || !between(to) || engine.Visible(content) != content {
		return piece
	}
	kept := []engine.Stretch{}
	if to > from {
		kept = append(kept, engine.Stretch{Start: js.UnitsOf(content, from), End: js.UnitsOf(content, to)})
	}
	whole.text, whole.kept = content[from:to], kept
	return exact(whole)
}

// plainPiece is printed bytes as a plain line, without its newline.
func plainPiece(piece []byte) record {
	text, ended := strings.CutSuffix(string(piece), "\n")
	return lineRecord(text, ended)
}

// bytesOfStdin prints the bytes of standard input head -c or tail -c prints, each line plain; a tail of a real program's output at the
// model's end keeps all of it in a log, as tail -n does.
func (p *edgePlan) bytesOfStdin(inv *invocation) int {
	if inv.in.link != nil || inv.in.rows != nil {
		// Classification never joins a byte count to nib's rows; an option an expansion gave can.
		reader, writer := io.Pipe()
		go func() {
			inv.stdin(func(r record) bool {
				_, err := io.WriteString(writer, r.bytes()+r.lineBreak())
				return err == nil
			})
			writer.Close()
		}()
		defer reader.Close()
		return p.bytesOf(inv, bufio.NewReaderSize(reader, 1<<16))
	}
	if inv.in.reader == nil {
		return 0
	}
	return p.bytesOf(inv, inv.in.reader)
}

// bytesOf is bytesOfStdin for any reader.
func (p *edgePlan) bytesOf(inv *invocation, reader *bufio.Reader) int {
	in := &input{reader: reader}
	defer func() { inv.in.tooLong = in.tooLong }()
	each := func() {
		for {
			line, err := in.line()
			if line == "" || !inv.out.emit(plainPiece([]byte(line))) || err != nil {
				return
			}
		}
	}
	switch {
	case p.butLast:
		in.reader = bufio.NewReaderSize(&allButLast{r: reader, n: p.count}, 1<<16)
		each()
		return 0
	case !p.tail:
		in.reader = bufio.NewReader(io.LimitReader(reader, int64(p.count)))
		each()
		return 0
	}
	data, _ := io.ReadAll(io.LimitReader(reader, int64(logLimit)+1))
	if len(data) > logLimit {
		if p.from {
			// What +N skips is no end nib kept from the model, so it needs no log.
			whole := bufio.NewReaderSize(io.MultiReader(bytes.NewReader(data), reader), 1<<16)
			_, _ = io.CopyN(io.Discard, whole, max(int64(p.count), 1)-1)
			in.reader = whole
			each()
			return 0
		}
		p.endOfLongStdin(inv, reader, data)
		return 0
	}
	from, _ := p.span(int64(len(data)))
	all, shown := data, data[from:]
	for len(shown) > 0 {
		at := bytes.IndexByte(shown, '\n') + 1
		if at == 0 {
			at = len(shown)
		}
		if !inv.out.emit(plainPiece(shown[:at])) {
			break
		}
		shown = shown[at:]
	}
	if inv.out.sink != nil && from > 0 {
		lines := len(plainLines(all))
		whole := len(plainLines(all[from:]))
		if all[from-1] != '\n' {
			whole--
		}
		if lines-whole >= tailNoted {
			raw := string(all)
			inv.out.sink.addTail(&tailed{raw: raw, log: inv.call.logs.save(raw), total: lines, shown: whole})
		}
	}
	return 0
}

// endOfLongStdin prints the last bytes of standard input past logLimit, whose start is data, without holding what comes between; its log holds
// that start.
func (p *edgePlan) endOfLongStdin(inv *invocation, reader io.Reader, data []byte) {
	log := inv.call.logs.save(string(data))
	lines := bytes.Count(data, []byte("\n"))
	end := bytes.Clone(data[max(0, len(data)-p.count):])
	data = nil
	chunk := make([]byte, 1<<20)
	for {
		n, err := reader.Read(chunk)
		lines += bytes.Count(chunk[:n], []byte("\n"))
		if end = append(end, chunk[:n]...); len(end) > 2*max(p.count, len(chunk)) {
			end = bytes.Clone(end[len(end)-p.count:])
		}
		if err != nil {
			break
		}
	}
	end = end[max(0, len(end)-p.count):]
	for _, line := range bytes.SplitAfter(end, []byte("\n")) {
		if len(line) > 0 && !inv.out.emit(plainPiece(line)) {
			return
		}
	}
	if inv.out.sink == nil {
		return
	}
	if len(end) > 0 && end[len(end)-1] != '\n' {
		lines++
	}
	log.lines = lines
	inv.out.sink.addTail(&tailed{log: log, total: lines, shown: len(plainLines(end))})
}

// allButLast reads r without its last n bytes.
type allButLast struct {
	r    io.Reader
	n    int
	held []byte
	err  error
}

func (a *allButLast) Read(p []byte) (int, error) {
	chunk := make([]byte, 1<<16)
	for len(a.held) <= a.n && a.err == nil {
		var n int
		n, a.err = a.r.Read(chunk)
		a.held = append(a.held, chunk[:n]...)
	}
	if len(a.held) <= a.n {
		return 0, a.err
	}
	n := copy(p, a.held[:len(a.held)-a.n])
	a.held = append(a.held[:0], a.held[n:]...)
	return n, nil
}
