package nibash

import (
	"fmt"
	"os"
	"strings"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/sh/interp"
)

// --- head and tail

type edgePlan struct {
	tail     bool
	count    int
	from     bool // tail -n +N or -c +N
	butLast  bool // head -n -N or -c -N: all but the last N
	bytes    bool // -c: count counts bytes
	quiet    bool
	verbose  bool
	operands []string
}

// edgeSpec is head's and tail's options: -n and -c, the last one given counting.
var edgeSpec = optionSpec{flags: "qv", values: "nc", numeric: true, long: map[string]string{"lines=": "n", "bytes=": "c", "quiet": "q", "silent": "q", "verbose": "v"}}

func prepareHead(_ string, args []string) (plan, error) { return prepareEdge(false, args) }

// following are tail's options that go on reading a file as it grows, which prints as it comes.
var following = []string{"-f", "-F", "--follow", "--retry", "-s", "--sleep-interval", "--pid"}

func prepareTail(_ string, args []string) (plan, error) {
	for i, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		if arg == "--" {
			break
		}
		if len(name) > 2 && name[0] == '-' && name[1] != '-' && (name[1] == 'f' || name[1] == 'F' || strings.HasSuffix(name, "f") && isDigits(name[1:len(name)-1])) {
			name = "-f"
		}
		for _, f := range following {
			if name == f {
				return nil, errForeign
			}
		}
		// tail +N, from before -n, is tail -n +N when it comes first, with at most one file after it.
		if i == 0 && len(args) <= 2 && strings.HasPrefix(arg, "+") && isDigits(arg[1:]) && (len(args) == 1 || args[1] == "-" || !strings.HasPrefix(args[1], "-")) {
			args = append([]string{"-n", arg}, args[1:]...)
			break
		}
	}
	return prepareEdge(true, args)
}

func prepareEdge(tail bool, args []string) (plan, error) {
	options, operands, err := parseOptions(edgeSpec, args)
	if err != nil {
		return nil, err
	}
	p := &edgePlan{tail: tail, count: 10, operands: operands}
	for _, o := range options {
		switch o.name {
		case "q":
			p.quiet, p.verbose = true, false
			continue
		case "v":
			p.quiet, p.verbose = false, true
			continue
		}
		value := o.value
		from := tail && strings.HasPrefix(value, "+")
		butLast := !tail && strings.HasPrefix(value, "-")
		if from || butLast || tail && strings.HasPrefix(value, "-") {
			value = value[1:]
		}
		n, ok := sized(value)
		if !ok {
			return nil, unsupported("a count nib's own does not read")
		}
		p.count, p.from, p.butLast, p.bytes = n, from, butLast, o.name == "c"
	}
	return p, nil
}

// sizeSuffixes are the multipliers a count of head's or tail's can end in.
var sizeSuffixes = map[string]int{"": 1, "b": 512, "k": 1 << 10, "K": 1 << 10, "KiB": 1 << 10, "kB": 1000, "KB": 1000, "m": 1 << 20, "M": 1 << 20,
	"MiB": 1 << 20, "MB": 1000 * 1000}

// sized parses a count with its suffix, as 5K; ok is false for one nib's own does not read.
func sized(value string) (int, bool) {
	digits := leadingDigits(value)
	n, ok := count(digits)
	times, known := sizeSuffixes[value[len(digits):]]
	return n * times, ok && known && n <= 1<<40/times
}

// standIn leaves a device to the system program, as /dev/urandom, which never ends and which nib opens for no command of its own.
func (p *edgePlan) standIn(_ *call, hc interp.HandlerContext) error {
	for _, operand := range p.operands {
		if path := absolute(hc.Dir, operand); path == os.DevNull || isStdin(operand) {
			continue
		} else if info, err := os.Stat(path); err == nil && info.Mode()&os.ModeDevice != 0 {
			return errForeign
		}
	}
	return nil
}

// readsBytes is set for head -c and tail -c, which must read their input's bytes as a program wrote them, never rows sent between nib's
// own commands.
func (p *edgePlan) readsBytes() bool { return p.bytes }

func (p *edgePlan) run(inv *invocation) int {
	operands := p.operands
	if len(operands) == 0 {
		operands = []string{"-"}
	}
	status, headed := 0, false
	header := func(name string) {
		if !p.verbose && (p.quiet || len(operands) < 2) {
			return
		}
		if headed && (inv.out.sink == nil || !inv.out.unended) {
			// At the terminal a last line without its line break ends all the same, which is what this one does for it.
			inv.out.emit(record{text: ""})
		}
		headed = true
		inv.out.emit(record{text: fmt.Sprintf("==> %s <==", name)})
	}
	for _, operand := range operands {
		if isStdin(operand) {
			header("standard input")
			if p.bytes {
				status = max(status, p.bytesOfStdin(inv))
			} else {
				p.edgeOfStdin(inv)
			}
			if !p.tail {
				inv.in.giveBack()
			}
			continue
		}
		source := inv.open(operand, false)
		if source == nil {
			status = 1
			continue
		}
		header(operand)
		if p.bytes {
			status = max(status, p.bytesOfFile(inv, operand, source))
		} else {
			p.edgeOfFile(inv, source)
		}
	}
	return status
}

func (p *edgePlan) edgeOfFile(inv *invocation, source *engine.Source) {
	var kept []record
	total := 0
	lines(source, func(r record) bool {
		total++
		switch {
		case !p.tail && !p.butLast:
			if total > p.count {
				return false
			}
			kept = append(kept, r)
		case p.from:
			if total >= max(1, p.count) {
				kept = append(kept, r)
			}
		default:
			kept = append(kept, r)
			if p.tail && len(kept) > p.count {
				kept = kept[1:]
			}
		}
		return true
	})
	if p.butLast {
		kept = kept[:max(0, len(kept)-p.count)]
	}
	// A head of a file nib does not hold stops reading, so how many lines it has is unknown.
	known := true
	if !p.tail && !p.butLast && total > p.count {
		known = source.View != nil
		if known {
			total = len(source.View.Lines)
		}
	}
	for _, r := range kept {
		if !inv.out.emit(r) {
			break
		}
	}
	if known && len(kept) > 0 {
		first, last := 1, len(kept)
		if p.tail {
			first, last = total-len(kept)+1, total
		}
		inv.spanFact(source, first, last, total)
	}
}

// spanFact says, at the terminal, which of a file's lines a head or tail showed when it showed only some.
func (inv *invocation) spanFact(source *engine.Source, first, last, total int) {
	if inv.out.sink == nil || last-first+1 >= total {
		return
	}
	inv.out.sink.fact(func() string {
		return fmt.Sprintf("[%s: %s of %s]", source.Display(), lineSpan(first, last), thousands(total))
	})
}

func (p *edgePlan) edgeOfStdin(inv *invocation) {
	if p.butLast {
		// All but the last count lines: each goes on once count lines followed it.
		var held []record
		inv.stdin(func(r record) bool {
			held = append(held, r)
			if len(held) <= p.count {
				return true
			}
			next := held[0]
			held = held[1:]
			return inv.out.emit(next)
		})
		return
	}
	if !p.tail {
		shown, matched := 0, 0
		files := map[string]bool{}
		if p.count > 0 {
			inv.stdin(func(r record) bool {
				shown++
				if !r.context && !r.separator {
					matched++
				}
				if r.input != "" {
					files[r.input] = true
				}
				inv.out.emit(r)
				return shown < p.count
			})
		} else {
			inv.in.stop()
		}
		inv.edgeFact(shown, matched, len(files))
		return
	}
	// tail of program output keeps everything it read in a log, so the model can grep it instead of running the command again.
	if inv.in.link == nil && inv.out.sink != nil {
		inv.in.all = &transcript{}
	}
	var kept []record
	total := 0
	inv.stdin(func(r record) bool {
		total++
		if p.from {
			if total >= max(1, p.count) {
				inv.out.emit(r)
			}
			return true
		}
		kept = append(kept, r)
		if len(kept) > p.count {
			kept = kept[1:]
		}
		return true
	})
	for _, r := range kept {
		inv.out.emit(r)
	}
	if all := inv.in.all; all != nil && total-len(kept) >= tailNoted && !p.from {
		raw := all.text.String()
		log := inv.call.logs.save(raw)
		log.lines = all.lines
		inv.out.sink.addTail(&tailed{raw: raw, log: log, total: total, shown: len(kept)})
	}
}

// edgeFact says, for head at the terminal reading another nib command, how much its writer had in all: matched are the rows head showed
// that were not grep's context, and files the inputs they came from.
func (inv *invocation) edgeFact(shown, matched, files int) {
	if inv.out.sink == nil || inv.inLink == nil {
		return
	}
	l := inv.inLink
	inv.out.sink.fact(func() string {
		s := l.stats
		switch s.kind {
		case "grep":
			if s.total <= matched {
				return ""
			}
			atLeast := ""
			if s.partial {
				atLeast = "at least "
			}
			fact := fmt.Sprintf("[head: %d of %s%s %s shown", matched, atLeast, thousands(s.total), s.unit)
			// From one input, which a piped grep always reads, the files say nothing.
			if s.unit != "files" && s.files > 1 {
				fact += fmt.Sprintf(", from %d of %s%d files", files, atLeast, s.files)
			}
			return fact + "]"
		case "lines":
			if s.total <= shown || s.single == nil {
				return ""
			}
			return fmt.Sprintf("[%s: %s of %s]", s.single.Display(), lineSpan(1, shown), thousands(s.total))
		}
		return ""
	})
}
