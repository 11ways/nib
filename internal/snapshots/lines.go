package snapshots

import (
	"encoding/json"
	"errors"
	"iter"
	"slices"
)

// Run is the consecutive lines From to To, 1-based, that joined a set at the moment At, in Unix nanoseconds.
type Run struct {
	From, To int
	At       int64
}

// Lines is a set of lines as sorted runs that share no line, so a file read whole costs one run and not an entry per line. No set changes
// once made, each change builds another, so a caller may read one it holds beside any record. Nil is no set at all, unlike an empty one.
type Lines []Run

// find is the index of the run holding line, or -1.
func (l Lines) find(line int) int {
	i, _ := slices.BinarySearchFunc(l, line, func(r Run, line int) int { return r.To - line })
	if i < len(l) && l[i].From <= line {
		return i
	}
	return -1
}

// Has reports whether the set holds line.
func (l Lines) Has(line int) bool { return l.find(line) >= 0 }

// At is when line joined the set; ok is false when it holds no such line.
func (l Lines) At(line int) (moment int64, ok bool) {
	if i := l.find(line); i >= 0 {
		return l[i].At, true
	}
	return 0, false
}

// All yields each line, ascending, with the moment it joined.
func (l Lines) All() iter.Seq2[int, int64] {
	return func(yield func(int, int64) bool) {
		for _, r := range l {
			for line := r.From; line <= r.To; line++ {
				if !yield(line, r.At) {
					return
				}
			}
		}
	}
}

// push adds a run that starts after every line of l, which only a set still being built may take.
func (l Lines) push(r Run) Lines {
	if n := len(l); n > 0 && l[n-1].To+1 == r.From && l[n-1].At == r.At {
		l[n-1].To = r.To
		return l
	}
	return append(l, r)
}

// with is l and those of lines it lacks, which join at now.
func (l Lines) with(lines []int, now int64) Lines {
	fresh := make([]int, 0, len(lines))
	for _, line := range lines {
		if !l.Has(line) {
			fresh = append(fresh, line)
		}
	}
	if len(fresh) == 0 && l != nil {
		return l
	}
	slices.Sort(fresh)
	added := Lines{}
	for _, line := range slices.Compact(fresh) {
		added = added.push(Run{line, line, now})
	}
	return union(l, added)
}

// union holds the lines of both sets, one in both with the earlier of its moments; it is never nil.
func union(a, b Lines) Lines {
	out := make(Lines, 0, len(a)+len(b))
	take := func(l *Lines) Run {
		r := (*l)[0]
		*l = (*l)[1:]
		return r
	}
	var x, y *Run
	for {
		if x == nil && len(a) > 0 {
			r := take(&a)
			x = &r
		}
		if y == nil && len(b) > 0 {
			r := take(&b)
			y = &r
		}
		switch {
		case x == nil && y == nil:
			return slices.Clip(out)
		case y == nil || x != nil && x.To < y.From:
			out, x = out.push(*x), nil
		case x == nil || y.To < x.From:
			out, y = out.push(*y), nil
		case x.From < y.From:
			out = out.push(Run{x.From, y.From - 1, x.At})
			x.From = y.From
		case y.From < x.From:
			out = out.push(Run{y.From, x.From - 1, y.At})
			y.From = x.From
		default:
			end := min(x.To, y.To)
			out = out.push(Run{x.From, end, min(x.At, y.At)})
			if x.From = end + 1; x.From > x.To {
				x = nil
			}
			if y.From = end + 1; y.From > y.To {
				y = nil
			}
		}
	}
}

// where is the part of the set whose moments keep allows; that of no set is none.
func (l Lines) where(keep func(at int64) bool) Lines {
	if l == nil || !slices.ContainsFunc(l, func(r Run) bool { return !keep(r.At) }) {
		return l
	}
	kept := Lines{}
	for _, r := range l {
		if keep(r.At) {
			kept = append(kept, r)
		}
	}
	return slices.Clip(kept)
}

// before is the part of the set that joined it before moment, and after the part that joined at or after it.
func (l Lines) before(moment int64) Lines {
	return l.where(func(at int64) bool { return at < moment })
}

func (l Lines) after(moment int64) Lines {
	return l.where(func(at int64) bool { return at >= moment })
}

// within is the part of the set a file of length lines has.
func (l Lines) within(length int) Lines {
	kept := make(Lines, 0, len(l))
	for _, r := range l {
		if r.To = min(r.To, length); r.From <= r.To {
			kept = append(kept, r)
		}
	}
	return kept
}

// MarshalJSON writes the runs as [from, to, moment].
func (l Lines) MarshalJSON() ([]byte, error) {
	rows := make([][3]int64, len(l))
	for i, r := range l {
		rows[i] = [3]int64{int64(r.From), int64(r.To), r.At}
	}
	return json.Marshal(rows)
}

// UnmarshalJSON takes only sorted runs that share no line, as MarshalJSON writes them.
func (l *Lines) UnmarshalJSON(data []byte) error {
	var rows [][3]int64
	if err := json.Unmarshal(data, &rows); err != nil {
		return err
	}
	runs := make(Lines, len(rows))
	last := int64(0)
	for i, row := range rows {
		if row[0] <= last || row[1] < row[0] {
			return errors.New("runs of lines must be sorted and share no line")
		}
		runs[i] = Run{int(row[0]), int(row[1]), row[2]}
		last = row[1]
	}
	*l = runs
	return nil
}
