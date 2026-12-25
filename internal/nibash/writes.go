package nibash

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/11ways/nib/internal/platform"
	"github.com/11ways/nib/internal/server"
)

// DefaultWrites is how much a session's programs may write to disk in a day before nib raises an alert, unless NIB_WRITES says otherwise.
const DefaultWrites int64 = 100 << 30

const (
	// writesTold is how much the programs of one call, or of one job, write for nib to tell the agent, who alone can have them write less.
	writesTold int64 = 1 << 30
	// writesHours is how far back the writes of a session count, by the hour.
	writesHours = 24
	// writesNamed is how many programs an alert names, those that wrote most, and writerWidth cuts the name of each.
	writesNamed = 3
	writerWidth = 48
)

// writes is what the programs of every agent of the server sent to disk in the last day; a program counts when it ends, with the children it
// waited for, so one still running is not in it, nor a daemon a program leaves behind. nil counts nothing.
type writes struct {
	// most is what a day may hold before alert speaks, and told what one call or job may before its agent hears of it.
	most, told int64
	now        func() time.Time
	mu         sync.Mutex
	// hours are what each program wrote, by the hour it ended in, counted from 1970.
	hours map[int64]map[string]int64
	// level is how often most was doubled to reach what the session wrote, from 1 at most itself; 0 while it stays under. It never falls
	// while the alert stands, so a client tells each doubling once.
	level int
}

// Counting has the shell count what its programs write to disk and raise an alert once a day's writes pass most; 0 counts nothing. Call it
// before serving.
func (s *Shell) Counting(most int64) *Shell {
	s.writes = nil
	if most > 0 {
		s.writes = &writes{most: most, told: writesTold, now: time.Now, hours: map[int64]map[string]int64{}}
	}
	return s
}

// add counts bytes that the program writer wrote.
func (w *writes) add(writer string, bytes int64) {
	if w == nil || bytes <= 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	hour := w.now().Unix() / 3600
	if w.hours[hour] == nil {
		w.hours[hour] = map[string]int64{}
	}
	w.hours[hour][writer] += bytes
}

// day is what each program wrote in the last day and all of them did together. The caller holds w.mu.
func (w *writes) day() (by map[string]int64, all int64) {
	oldest := w.now().Unix()/3600 - writesHours
	maps.DeleteFunc(w.hours, func(hour int64, _ map[string]int64) bool { return hour <= oldest })
	by = map[string]int64{}
	for _, hour := range w.hours {
		for writer, bytes := range hour {
			by[writer] += bytes
			all += bytes
		}
	}
	return by, all
}

// alerts tell the user of a session that wears the disk, and which programs do: one alert, whose id changes each time the writes doubled.
func (w *writes) alerts() []server.Alert {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	by, all := w.day()
	if all < w.most {
		w.level = 0
		return nil
	}
	for w.level = max(w.level, 1); all>>w.level >= w.most; {
		w.level++
	}
	writers := slices.SortedFunc(maps.Keys(by), func(a, b string) int { return cmp.Or(cmp.Compare(by[b], by[a]), cmp.Compare(a, b)) })
	named := make([]string, 0, writesNamed)
	for _, writer := range writers[:min(len(writers), writesNamed)] {
		named = append(named, fmt.Sprintf("%s %s", writer, Amount(by[writer])))
	}
	return []server.Alert{{ID: fmt.Sprintf("writes:%d", w.level), Text: fmt.Sprintf("this session's programs wrote %s to disk in the last %d hours, most of it by %s", Amount(all), writesHours, strings.Join(named, ", "))}}
}

// note tells an agent that the programs of whose, its call or a job, wrote bytes, with what its session's did; "" for less than is worth a line.
func (w *writes) note(whose string, bytes int64) string {
	if w == nil || bytes < w.told {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, all := w.day()
	return fmt.Sprintf("[%s's programs wrote %s to disk, this session's %s in the last %d hours; that wears the disk, so write what is not kept to memory (/dev/shm) or not at all]", whose, Amount(bytes), Amount(all), writesHours)
}

// writesNotes are the notes on what the call's programs wrote and those of each job that ended while it waited for it.
func (c *call) writesNotes() []string {
	w := c.session.shell.writes
	notes := []string{w.note("this call", c.written.Load())}
	c.mu.Lock()
	waited := slices.Clone(c.waited)
	c.mu.Unlock()
	for i, j := range waited {
		if !j.running() && !slices.Contains(waited[:i], j) {
			notes = append(notes, w.note(j.spec(), j.wrote))
		}
	}
	return slices.DeleteFunc(notes, func(note string) bool { return note == "" })
}

func (j *job) spec() string { return fmt.Sprintf("job %%%d", j.id) }

// wroteToDisk counts what the ended program of args sent to disk, for its call, the job that call may be, and the session.
func (c *call) wroteToDisk(args []string, state *os.ProcessState) {
	bytes := platform.Written(state)
	c.written.Add(bytes)
	c.session.shell.writes.add(writerName(args), bytes)
}

// writerName is what an alert calls the program of args: its name past any wrapper's, and the script or subcommand it was given first.
func writerName(args []string) string {
	known := slices.Repeat([]bool{true}, len(args))
	for len(args) > 0 {
		n, ok := wrapped(args, known)
		if !ok || n >= len(args) {
			break
		}
		args, known = args[n:], known[n:]
	}
	name := filepath.Base(args[0])
	if len(args) > 1 && args[1] != "" && !strings.HasPrefix(args[1], "-") && !strings.ContainsAny(args[1], "\n@") {
		name += " " + args[1]
	}
	if runes := []rune(name); len(runes) > writerWidth {
		name = string(runes[:writerWidth-1]) + "…"
	}
	return name
}
