package interp

import (
	"context"
	"os"
	"time"
)

// procSubst is a running <(...) or >(...), whose command and the one that got its path meet at a FIFO.
type procSubst struct {
	path string
	// reads is set for >(...), whose command reads the FIFO.
	reads bool
	// opened is closed once the process substitution's end of the FIFO is open, or never will be; done once its command ended.
	opened, done chan struct{}
}

// release lets go of a process substitution whose command line has ended, as Bash closes its own end then: one still waiting for the other
// end to open, which the command never did, finds it open and closed again.
func (p *procSubst) release() {
	select {
	case <-p.opened:
		return
	default:
	}
	go func() {
		for {
			if file, err := openFIFO(p.path, p.reads); err == nil {
				file.Close()
			}
			select {
			case <-p.opened:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
}

// waitProcs waits for the >(...) the shell started to end, so what they print comes before the shell's end.
func (r *Runner) waitProcs(ctx context.Context) {
	for _, p := range r.procs {
		select {
		case <-p.done:
		case <-ctx.Done():
			return
		}
	}
	r.procs = nil
}

// closeFIFO ends one end of a FIFO and takes its path away.
func (p *procSubst) closeFIFO(file *os.File) {
	file.Close()
	os.Remove(p.path)
}
