package nibash

import (
	"fmt"
	"strings"
)

// --- cat

type catPlan struct {
	number, filled, squeeze      bool
	ends, tabs, nonprinting, any bool
	operands                     []string
}

func prepareCat(_ string, args []string) (plan, error) {
	options, operands, err := parseOptions(optionSpec{flags: "nbsuvETAet", long: map[string]string{"number": "n", "number-nonblank": "b", "squeeze-blank": "s",
		"show-nonprinting": "v", "show-ends": "E", "show-tabs": "T", "show-all": "A"}}, args)
	if err != nil {
		return nil, err
	}
	p := &catPlan{operands: operands}
	for _, o := range options {
		switch o.name {
		case "n":
			p.number = true
		case "b":
			p.number, p.filled = true, true
		case "s":
			p.squeeze = true
		case "u":
		default:
			p.any = true
			p.nonprinting = p.nonprinting || strings.Contains("vAet", o.name)
			p.ends = p.ends || strings.Contains("EAe", o.name)
			p.tabs = p.tabs || strings.Contains("TAt", o.name)
		}
	}
	return p, nil
}

func (p *catPlan) run(inv *invocation) int {
	operands := p.operands
	if len(operands) == 0 {
		operands = []string{"-"}
	}
	status, number, blank := 0, 0, false
	// started is whether the line before had no line break, which the next one goes on.
	started := false
	var sent int64
	emit := func(r record) bool {
		raw := r.bytes()
		empty := raw == "" && !r.open && !started
		if p.squeeze && empty && blank {
			return true
		}
		blank = empty
		if p.any {
			r = lineRecord(p.shown(raw, !r.open), !r.open)
		}
		if p.number && !started && !(p.filled && empty) {
			number++
			open := r.open
			r = r.prefixed(fmt.Sprintf("%6d\t", number))
			r.open = open
		}
		started = r.open
		sent += int64(len(raw)) + 1
		return inv.out.emit(r)
	}
	for _, operand := range operands {
		if inv.out.stopped {
			break
		}
		if isStdin(operand) {
			inv.stdin(emit)
			continue
		}
		source := inv.open(operand, false)
		if source == nil {
			status = 1
			continue
		}
		sent = 0
		lines(source, emit)
		if inv.out.stopped && source.Size-sent > pipeCapacity {
			// More was left than a pipe holds, so the real cat would have met the closed pipe.
			return sigpipe
		}
		if inv.outLink != nil && len(operands) == 1 && source.View != nil {
			inv.outLink.stats = linkStats{kind: "lines", total: len(source.View.Lines), single: source}
		}
	}
	return status
}

// shown is a line as cat -v, -E and -T print it.
func (p *catPlan) shown(line string, ended bool) string {
	var b strings.Builder
	for i := 0; i < len(line); i++ {
		c := line[i]
		if p.nonprinting && c >= 128 {
			b.WriteString("M-")
			if c -= 128; c >= 32 && c < 127 {
				b.WriteByte(c)
				continue
			}
		}
		switch {
		case c == '\t' && line[i] < 128:
			if p.tabs {
				b.WriteString("^I")
			} else {
				b.WriteByte(c)
			}
		case p.nonprinting && c < 32, c == '\r' && p.ends && ended && i == len(line)-1:
			b.WriteByte('^')
			b.WriteByte(c + 64)
		case p.nonprinting && c == 127:
			b.WriteString("^?")
		default:
			b.WriteByte(c)
		}
	}
	if p.ends && ended {
		b.WriteByte('$')
	}
	return b.String()
}
