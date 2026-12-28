package nibash

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/11ways/nib/internal/platform"
)

const (
	// overloadLoad is how many programs a processor must have, running or stuck, on average over a minute, for the machine to count as
	// overloaded. A build or two makes that 2 or 3, on a Mac too, whose load counts none that are stuck, and at 4 all still works, only slower.
	overloadLoad = 6
	// overloadWaits is in how much of the last ten seconds, of 100, programs must have waited too, as the load goes on after its cause.
	overloadWaits = 50
	// overloadAgain is how long an agent that was told hears nothing more of it, and overloadHolds how long what was measured serves others.
	overloadAgain = 5 * time.Minute
	overloadHolds = 30 * time.Second
	// overloadLooks is how often a running call looks, and overloadBreaks how long an agent that was told keeps its calls until their end.
	overloadLooks  = 15 * time.Second
	overloadBreaks = 30 * time.Minute
)

// overload has nibash tell an agent that the machine does so much at once that hardly anything gets done, which none sees by itself: its calls
// only take longer. nil tells nothing.
type overload struct {
	read func() (platform.Machine, bool)
	// most names what uses most of the machine, "" when that is not to be told; nil where nib cannot see it.
	most func() string
	now  func() time.Time
	// every is overloadLooks, but in tests.
	every time.Duration
	mu    sync.Mutex
	// told is when each agent last heard of it, by engine session; found is what most said at the time at.
	told  map[string]time.Time
	found string
	at    time.Time
}

// Overseeing has the shell tell agents of an overloaded machine. Call it before serving.
func (s *Shell) Overseeing() *Shell {
	// A sandboxed agent is told nothing of what else the machine does.
	if _, tells := platform.ReadMachine(); !tells || s.sandbox {
		return s
	}
	s.overload = &overload{read: platform.ReadMachine, now: time.Now, every: overloadLooks, told: map[string]time.Time{}}
	if platform.SeesProcesses {
		s.overload.most = mostNow
	}
	return s
}

// overloaded is the load of a machine on which hardly anything gets done now; ok is false for any other.
func overloaded(m platform.Machine) (load float64, ok bool) {
	if _, err := fmt.Sscan(m.Load, &load); err != nil || m.Cores == 0 {
		return 0, false
	}
	limit := overloadLoad * float64(m.Cores)
	switch {
	case m.MemoryOut:
		// Where the system says so, the load does not show it.
		return load, true
	case load < limit:
		return 0, false
	case m.LoadNow > 0:
		return load, m.LoadNow >= limit
	}
	// A kernel that counts no waits tells of none for the processors either, which cannot be at such a load.
	waits := max(m.WaitsForCPU, m.WaitsForDisk, m.WaitsForMemory)
	return load, waits == 0 || waits >= overloadWaits
}

// note is what the agent of session is to know of the machine now; "" when it works, however busy, or the agent was told a moment ago.
func (o *overload) note(session string) string {
	if o == nil {
		return ""
	}
	m, ok := o.read()
	if !ok {
		return ""
	}
	load, ok := overloaded(m)
	if !ok {
		return ""
	}
	// Held while measuring, so calls that end together measure once.
	o.mu.Lock()
	defer o.mu.Unlock()
	if last, was := o.told[session]; was && o.now().Sub(last) < overloadAgain {
		return ""
	}
	if o.most != nil && (o.at.IsZero() || o.now().Sub(o.at) >= overloadHolds) {
		o.found, o.at = o.most(), o.now()
	}
	o.told[session] = o.now()
	memory := ""
	if m.MemoryOut {
		memory = "its memory has run out, "
	}
	return fmt.Sprintf("[the machine is overloaded, so hardly anything gets done: %sload %.0f on %d cores%s. Start nothing heavy until that is over, and stop what you run that can wait]", memory, load, m.Cores, o.found)
}

// watch looks at the machine while a call of session's agent runs: breaks says, each time looks fires, whether the call is to return now and
// go on without the agent, who could otherwise do nothing about it until its end, and with which note. stop ends it.
func (o *overload) watch(session string) (looks <-chan time.Time, breaks func() (note string, ok bool), stop func()) {
	if o == nil {
		return nil, nil, func() {}
	}
	began, ticker := o.now(), time.NewTicker(o.every)
	heard := func() time.Time {
		o.mu.Lock()
		defer o.mu.Unlock()
		return o.told[session]
	}
	return ticker.C, func() (note string, ok bool) {
		if o.now().Sub(heard()) >= overloadBreaks {
			note = o.note(session)
		}
		// Told since the call began, if not by it then by one sent beside it, whose answer the agent may only get together with this one's.
		return note, heard().After(began)
	}, ticker.Stop
}

// mostNow measures which folder's processes use most of the machine.
func mostNow() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	users, _, _, ok := measure(ctx)
	if !ok {
		return ""
	}
	return mostOf(placesOf(users))
}

// mostOf names the first of places, which uses most, with its main programs.
func mostOf(places []*place) string {
	if len(places) == 0 {
		return ""
	}
	programs := strings.Join(mainOf(places[0].users), ", ")
	if places[0].folder == "/" {
		return ", the most of it used by " + programs
	}
	return fmt.Sprintf(", the most of it used in %s (%s)", places[0].name(), programs)
}
