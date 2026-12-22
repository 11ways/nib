package nibash

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/11ways/nib/internal/sh/expand"
	"github.com/11ways/nib/internal/sh/interp"
	"mvdan.cc/sh/v3/syntax"
)

// timeVariable holds, in the shell a time command runs in and so in the copies its stages and subshells run in, the timers running there, so a
// program counts toward those it runs under and no other.
const timeVariable = "NIBASH_TIME"

// ownVariables begins the names of the variables nibash sets for itself, which no program sees.
const ownVariables = "NIBASH_"

// timedFailed tells the stop of a timer after its command failed from the one that always follows.
const timedFailed = "failed"

// The formats bash prints times in, as TIMEFORMAT writes them: its default, and time -p's.
const (
	timeFormat      = "\nreal\t%3lR\nuser\t%3lU\nsys\t%3lS"
	posixTimeFormat = "real %2R\nuser %2U\nsys %2S"
)

// stopwatch is one running time command: when it began and the processor time its programs took. own are nib's own commands that ran under it,
// whose processor time is nib's and goes uncounted.
type stopwatch struct {
	started   time.Time
	user, sys time.Duration
	own       []string
}

// timeCommands rewrites every time command under file and in the statements its jobs run: mvdan's prints no processor time, to standard output
// where bash's goes to standard error, and knows no TIMEFORMAT.
func timeCommands(file *syntax.File, jobs map[int]background) {
	rewrite := func(node syntax.Node) {
		syntax.Walk(node, func(node syntax.Node) bool {
			s, ok := node.(*syntax.Stmt)
			if !ok {
				return true
			}
			timed, ok := s.Cmd.(*syntax.TimeClause)
			if !ok {
				return true
			}
			var args []string
			if timed.PosixFormat {
				args = []string{"-p"}
			}
			block := &syntax.Block{Stmts: []*syntax.Stmt{internal(internalTime)}}
			if inner := timed.Stmt; inner != nil {
				if _, simple := inner.Cmd.(*syntax.CallExpr); simple {
					// Under set -e a failure would end the shell before its times print.
					inner = &syntax.Stmt{Cmd: &syntax.BinaryCmd{Op: syntax.OrStmt, X: inner, Y: internal(internalTimed, append(slices.Clone(args), timedFailed)...)}}
				}
				block.Stmts = append(block.Stmts, inner)
			}
			block.Stmts = append(block.Stmts, internal(internalTimed, args...))
			s.Cmd = block
			return true
		})
	}
	rewrite(file)
	for _, job := range jobs {
		rewrite(job.stmt)
	}
}

// startTimer and stopTimer handle nibash's own commands around a timed one, each replaced by shell code that keeps $?. A timer stops once:
// after a failure it was stopped at, the stop that follows prints nothing.
func (c *call) startTimer(ctx context.Context) []string {
	hc := interp.HandlerCtx(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timers == nil {
		c.timers = map[int]*stopwatch{}
	}
	c.nextTimer++
	c.timers[c.nextTimer] = &stopwatch{started: time.Now()}
	running := strings.TrimSpace(strconv.Itoa(c.nextTimer) + " " + hc.Env.Get(timeVariable).String())
	return []string{"eval", fmt.Sprintf("%s='%s'\n%s", timeVariable, running, keepStatus(hc.LastExitStatus))}
}

func (c *call) stopTimer(ctx context.Context, posix, failed bool) []string {
	hc := interp.HandlerCtx(ctx)
	keep := keepStatus(hc.LastExitStatus)
	first, outer, _ := strings.Cut(hc.Env.Get(timeVariable).String(), " ")
	id, _ := strconv.Atoi(first)
	c.mu.Lock()
	watch := c.timers[id]
	delete(c.timers, id)
	c.mu.Unlock()
	if watch != nil {
		format := timeFormat
		if set := hc.Env.Get("TIMEFORMAT"); set.IsSet() {
			format = set.String()
		}
		if posix {
			format = posixTimeFormat
		}
		text, invalid := formatTimes(format, time.Since(watch.started), watch.user, watch.sys)
		if invalid != "" {
			text = fmt.Sprintf("nibash: TIMEFORMAT: `%s': invalid format character", invalid)
		}
		if text != "" {
			fmt.Fprintln(hc.Stderr, text)
		}
		c.noteUntimed(watch.own)
	}
	if failed {
		// The timer's other stop follows, and takes it off.
		return []string{"eval", keep}
	}
	return []string{"eval", fmt.Sprintf("%s='%s'\n%s", timeVariable, outer, keep)}
}

// noteUntimed tells that nib's own commands ran under a time, whose user and sys leave them out.
func (c *call) noteUntimed(own []string) {
	if len(own) == 0 {
		return
	}
	note := fmt.Sprintf("[time: user and sys leave out %s, which ran inside nib; /usr/bin/%s would be timed whole]", strings.Join(own, ", "), own[0])
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Contains(c.system, note) {
		c.system = append(c.system, note)
	}
}

// timersIn are the timers running where env is from. The caller holds mu.
func (c *call) timersIn(env expand.Environ) []*stopwatch {
	if len(c.timers) == 0 {
		return nil
	}
	var running []*stopwatch
	for _, field := range strings.Fields(env.Get(timeVariable).String()) {
		if id, err := strconv.Atoi(field); err == nil && c.timers[id] != nil {
			running = append(running, c.timers[id])
		}
	}
	return running
}

// ranProgram counts an ended program's processor time, its children's included, toward the timers it ran under.
func (c *call) ranProgram(env expand.Environ, user, sys time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.timersIn(env) {
		t.user, t.sys = t.user+user, t.sys+sys
	}
}

// ranOwn notes that nib's own command name ran under the timers running where env is from.
func (c *call) ranOwn(env expand.Environ, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range c.timersIn(env) {
		if !slices.Contains(t.own, name) {
			t.own = append(t.own, name)
		}
	}
}

// formatTimes is times in bash's TIMEFORMAT: %[p][l]R, U and S are the elapsed, user and system seconds with p decimals (3 unless given, at
// most 6), in minutes and seconds with l; %P is the share of a processor they took, and %% a percent sign. invalid is the character no format
// has, for which bash prints no times.
func formatTimes(format string, elapsed, user, sys time.Duration) (text, invalid string) {
	var b strings.Builder
	for i := 0; i < len(format); i++ {
		if format[i] != '%' || i+1 == len(format) {
			b.WriteByte(format[i])
			continue
		}
		i++
		switch format[i] {
		case '%':
			b.WriteByte('%')
			continue
		case 'P':
			share := 0.0
			if elapsed > 0 {
				share = 100 * float64(user+sys) / float64(elapsed)
			}
			fmt.Fprintf(&b, "%.2f", share)
			continue
		}
		digits, long := 3, false
		if format[i] >= '0' && format[i] <= '9' {
			digits = min(int(format[i]-'0'), 6)
			i++
		}
		if i < len(format) && format[i] == 'l' {
			long = true
			i++
		}
		if i == len(format) {
			return "", ""
		}
		of, ok := map[byte]time.Duration{'R': elapsed, 'E': elapsed, 'U': user, 'S': sys}[format[i]]
		if !ok {
			return "", format[i : i+1]
		}
		b.WriteString(seconds(of, digits, long))
	}
	return b.String(), ""
}

// seconds is d with digits decimals, cut and not rounded, as bash prints a time.
func seconds(d time.Duration, digits int, long bool) string {
	whole, fraction := int64(d/time.Second), fmt.Sprintf("%06d", d%time.Second/time.Microsecond)
	text := strconv.FormatInt(whole, 10)
	if long {
		text = strconv.FormatInt(whole%60, 10)
	}
	if digits > 0 {
		text += "." + fraction[:digits]
	}
	if long {
		text = fmt.Sprintf("%dm%ss", whole/60, text)
	}
	return text
}
