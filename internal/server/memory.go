package server

import (
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/11ways/nib/internal/syntax"
)

// giveBackAfter is how long after a call ended nib gives back the memory calls worked with: long enough that a burst of calls shares one round,
// short enough that a session at rest, which most are, holds only what it keeps.
const giveBackAfter = 15 * time.Second

// givingBack returns memory to the system some time after work, one round at a time. Go alone keeps the heap at twice what lives in it, and
// tree-sitter's pools, up to some 300 MB, for good.
type givingBack struct {
	pending atomic.Bool
	after   time.Duration
	give    func()
}

func newGivingBack() *givingBack { return &givingBack{after: giveBackAfter, give: giveBack} }

// soon has a round come after g.after. A round already coming is not put off, so a session that is never at rest has them too.
func (g *givingBack) soon() {
	if g.pending.CompareAndSwap(false, true) {
		time.AfterFunc(g.after, func() {
			g.pending.Store(false)
			g.give()
		})
	}
}

func giveBack() {
	syntax.Drain()
	debug.FreeOSMemory()
}
