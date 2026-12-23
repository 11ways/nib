package nibash

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/platform"
	"github.com/11ways/nib/internal/server"
)

// DefaultMemory is what the programs of one call may hold together unless the call or NIB_MEMORY says otherwise.
const DefaultMemory int64 = 2 << 30

// limitsWait is how long the server's start and a call wait to know whether this system limits a program's memory.
const limitsWait = 3 * time.Second

// limiting is whether this system limits the memory of a call's programs, which takes a look systemd answers: known is closed once why holds the
// answer, nil when it does.
type limiting struct {
	known chan struct{}
	why   error
}

// Limiting has the programs of each call share bytes of memory unless the call asks for another amount; 0 limits none. Call it before serving.
func (s *Shell) Limiting(bytes int64) *Shell {
	if s.memory = bytes; bytes > 0 {
		s.limits = &limiting{known: make(chan struct{})}
		go func() {
			s.limits.why = platform.Budgets()
			close(s.limits.known)
		}()
	}
	return s
}

// limited is whether something limits the memory of a call's programs: why is nil when it does, and known is false while systemd has not
// answered yet, as on a machine with no time for it.
func (s *Shell) limited() (why error, known bool) {
	if s.limits == nil {
		return errors.New("nib was started without memory limits"), true
	}
	select {
	case <-s.limits.known:
		return s.limits.why, true
	case <-time.After(limitsWait):
		return fmt.Errorf("systemd has not given nib its control group in %s", limitsWait), false
	}
}

// Memory is what a call's programs may hold together, as the memory argument writes it; "" where it is known that nothing limits them.
func (s *Shell) Memory() string {
	if why, known := s.limited(); why != nil && known {
		return ""
	}
	s.promised.Store(true)
	return Amount(s.memory)
}

// Amount is bytes in the largest unit they fill, as the memory argument takes them: 2G, 1.5G, 500M.
func Amount(bytes int64) string {
	for _, unit := range []struct {
		name string
		size int64
	}{{"G", 1 << 30}, {"M", 1 << 20}, {"K", 1 << 10}} {
		if bytes >= unit.size {
			return strconv.FormatFloat(math.Round(float64(bytes)/float64(unit.size)*100)/100, 'f', -1, 64) + unit.name
		}
	}
	return strconv.FormatInt(bytes, 10)
}

// budget is the memory the programs of a call and of the jobs it starts may hold together; nil limits nothing.
type budget struct {
	bytes int64
	mu    sync.Mutex
	// calls are the call and those of its jobs that still run.
	calls map[*call]bool
	// group is the kernel's limit, made for the first program, and failed why it could not be.
	group  *platform.Budget
	failed error
}

// budgetOf is the budget of a call that asks for request.Memory, nil where nothing limits a call; note tells so an agent that asked for one,
// and any agent whose tool promises a limit, as one does that was offered before systemd refused.
func (s *Shell) budgetOf(request server.ShellCall) (b *budget, note string, err error) {
	bytes := s.memory
	if request.Memory != "" {
		if bytes, err = engine.ParseSize(request.Memory); err != nil || bytes == 0 {
			return nil, "", fmt.Errorf("memory is a size like 8G or 500M, not %q", request.Memory)
		}
	}
	why, known := s.limited()
	switch {
	case why == nil:
		return &budget{bytes: bytes, calls: map[*call]bool{}}, "", nil
	case request.Memory != "":
		note = fmt.Sprintf("[memory: %q has no effect: %v]", request.Memory, why)
	case !known, s.promised.Load():
		note = fmt.Sprintf(unlimitedCall, why)
	}
	return nil, note, nil
}

// unlimitedCall tells of a call that ran without the limit its tool's description promises, and why.
const unlimitedCall = "[nothing limited the memory of this call's programs: %v]"

// join has c start its programs under b until it leaves; with the last to leave b lets go of the kernel's limit.
func (b *budget) join(c *call) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls[c] = true
}

func (b *budget) leave(c *call) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if delete(b.calls, c); len(b.calls) == 0 && b.group != nil {
		b.group.Close()
		b.group = nil
	}
}

// halt halts the call and each of its jobs that still runs, whose programs the kernel ended together: a wait for a job that is gone must not
// end as if the job had done its work.
func (b *budget) halt(s *stopped) {
	b.mu.Lock()
	calls := slices.Collect(maps.Keys(b.calls))
	b.mu.Unlock()
	for _, c := range calls {
		c.haltWith(s)
	}
}

// place makes cmd, not started yet, start under b.
func (b *budget) place(cmd *exec.Cmd) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.group == nil && b.failed == nil {
		b.group, b.failed = platform.NewBudget(b.bytes)
	}
	if b.group != nil {
		b.group.Place(cmd)
	}
	return b.failed
}

// mark marks b's programs as the first to go, false when b has no group to find them by.
func (b *budget) mark() bool {
	b.mu.Lock()
	group := b.group
	b.mu.Unlock()
	if group != nil {
		group.FirstToGo()
	}
	return group != nil
}

// toll is what b's programs met so far: over how often they needed more than b holds, ended how many the kernel ended for want of memory.
func (b *budget) toll() (over, ended int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.group == nil {
		return 0, 0
	}
	return b.group.Toll()
}

// guarded is one program of a call under its budget: what the budget's programs had met when it started.
type guarded struct {
	call        *call
	name        string
	over, ended int
}

// watch puts cmd, the program name run in dir and not started yet, under the call's budget; nil when nib.json leaves it to itself or nib
// limits nothing.
func (c *call) watch(cmd *exec.Cmd, dir, name string) *guarded {
	if c.session.shell.memory == 0 || c.leftAlone(dir, name) {
		return nil
	}
	w := &guarded{call: c, name: name}
	if c.budget == nil {
		return w
	}
	if err := c.budget.place(cmd); err != nil {
		c.mu.Lock()
		if c.unlimitedNote == "" {
			c.unlimitedNote = fmt.Sprintf(unlimitedCall, err)
		}
		c.mu.Unlock()
		return w
	}
	w.over, w.ended = c.budget.toll()
	return w
}

// started marks the program, which leads pid, and what it started already as the first to go when the whole machine runs out of memory.
func (w *guarded) started(pid int) {
	if w == nil {
		return
	}
	if w.call.budget == nil || !w.call.budget.mark() {
		platform.FirstToGo(pid)
	}
}

// killed halts the call, and all that shares its budget, when it was for want of memory that a SIGKILL ended the program: what the rest of the
// command line would work with is not there, and it would likely ask for as much again.
func (w *guarded) killed() {
	if w == nil || w.call.budget == nil {
		return
	}
	over, ended := w.call.budget.toll()
	var why string
	switch bytes := w.call.budget.bytes; {
	case over > w.over:
		why = fmt.Sprintf("[%s was stopped, and the call with it: its programs needed more than the %s of memory they share, so nothing after it ran; memory: %q gives a call more]",
			filepath.Base(w.name), Amount(bytes), Amount(2*bytes))
	case ended > w.ended:
		why = fmt.Sprintf("[%s was stopped, and the call with it: the whole machine ran out of memory, and what nibash runs goes first, so nothing after it ran]", filepath.Base(w.name))
	default:
		return
	}
	w.call.budget.halt(&stopped{note: why, status: 128 + int(syscall.SIGKILL), trap: true})
}

// leftAlone says whether the nearest nib.json with "unlimited", at or above the directory a program runs in or the call's own, names it: a
// program that watches over its own memory.
func (c *call) leftAlone(dir, name string) bool {
	for _, d := range []string{c.tools.Directory, dir} {
		file := nearest(d, c.tools, func(f *ruleFile) bool { return len(f.unlimited) > 0 })
		if file != nil && slices.Contains(file.unlimited, filepath.Base(name)) {
			return true
		}
	}
	return false
}
