package nibash

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// reachLimit bounds the directories and named paths one call keeps for attribution; past it a change below none of them is not credited.
const reachLimit = 256

// run is what crediting a file's change needs of a call: when its command ran, a job's included, and what that reached. It is apart from the
// call, as nib keeps it for as long as any command that began before its end still runs, which may be days, and the call holds its output.
type run struct {
	// origin is the run of the call whose command started this one's, a job's statement; nil for a call of its own.
	origin *run
	from   time.Time
	mu     sync.Mutex
	// to is zero while it runs.
	to time.Time
	// reach are the directories its commands ran in and the paths their arguments named, canonical.
	reach []string
	// written are the files a redirect opened for writing, and whether each existed before.
	written map[string]bool
}

func newRun(origin *call) *run {
	r := &run{from: time.Now(), written: map[string]bool{}}
	if origin != nil {
		r.origin = origin.run
	}
	return r
}

// register lists c's run among the server's writers from now until it ends, and forgets writers no running call overlaps any more.
func (s *Shell) register(c *call) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writers == nil {
		s.writers = map[*run]bool{}
	}
	earliest := c.run.from
	for w := range s.writers {
		if w.ended().IsZero() && w.from.Before(earliest) {
			earliest = w.from
		}
	}
	for w := range s.writers {
		if to := w.ended(); !to.IsZero() && to.Before(earliest) {
			delete(s.writers, w)
		}
	}
	s.writers[c.run] = true
}

// end marks that c's run, a job's included, is over, and lets go of its budget.
func (c *call) end() {
	c.budget.leave(c)
	c.run.mu.Lock()
	c.run.to = time.Now()
	c.run.mu.Unlock()
	c.writeFallbacks()
}

// running says whether c's run, a job's included, goes on.
func (c *call) running() bool { return c.run.ended().IsZero() }

// ended is when the run ended, zero while it goes on.
func (r *run) ended() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.to
}

// wrote notes a file a redirect opened for writing.
func (r *run) wrote(path string, existed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, seen := r.written[path]; !seen {
		r.written[path] = existed
	}
}

// wrotes are the files wrote noted.
func (r *run) wrotes() map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.written)
}

// reachIn notes what a command of the run can reach: the directory it ran in and the paths its arguments name. The bare root is never one, so
// a pattern like tr's / does not make every file the command's.
func (r *run) reachIn(dir string, args []string) {
	add := func(path string) {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		if filepath.Dir(path) == path {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.reach) < reachLimit && !slices.Contains(r.reach, path) {
			r.reach = append(r.reach, path)
		}
	}
	add(dir)
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			_, value, ok := strings.Cut(arg, "=")
			if !ok {
				continue
			}
			arg = value
		}
		if arg != "" {
			add(absolute(dir, arg))
		}
	}
}

// reaches says whether path, canonical, lies in what the run's commands reached or is a file one of its redirects wrote.
func (r *run) reaches(path string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, reached := range r.reach {
		if reached == path || strings.HasPrefix(path, reached+string(filepath.Separator)) {
			return true
		}
	}
	for written := range r.written {
		if real, err := filepath.EvalSymlinks(written); err == nil && real == path {
			return true
		}
	}
	return false
}

// root is the run of the call whose command started r, r itself for a call of its own.
func (r *run) root() *run {
	for r.origin != nil {
		r = r.origin
	}
	return r
}

// root is the call whose command started c, c itself for a call of its own.
func (c *call) root() *call {
	for c.origin != nil {
		c = c.origin
	}
	return c
}

// own says whether nib can credit the change of path, canonical, to c's command: the command or a job it started reached it, and no edit or
// write of nib's, and no other nibash call that ran meanwhile and reached it, could have made it instead. A writer outside this server, such
// as another server's agent or an editor, is seen only when the path lies beyond what the command reached.
func (c *call) own(path string) bool {
	if c.engine.WroteSince(path, c.run.from) {
		return false
	}
	s := c.session.shell
	s.mu.Lock()
	writers := slices.Collect(maps.Keys(s.writers))
	s.mu.Unlock()
	mine := false
	for _, w := range writers {
		to := w.ended()
		switch {
		case w.root() == c.run.root():
			mine = mine || w.reaches(path)
		case (to.IsZero() || to.After(c.run.from)) && w.reaches(path):
			return false
		}
	}
	return mine
}
