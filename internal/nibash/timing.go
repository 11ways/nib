package nibash

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/11ways/nib/internal/sh/interp"
)

// ownVariables begins the names of the variables nibash sets for itself, which no program sees.
const ownVariables = "NIBASH_"

// The formats bash prints times in, as TIMEFORMAT writes them: its default, and time -p's.
const (
	timeFormat      = "\nreal\t%3lR\nuser\t%3lU\nsys\t%3lS"
	posixTimeFormat = "real %2R\nuser %2U\nsys %2S"
)

// stopwatch is one running time command: when it began and the processor time its programs took. own are nib's own commands that ran under it,
// whose processor time is nib's and goes uncounted.
type stopwatch struct {
	mu        sync.Mutex
	started   time.Time
	user, sys time.Duration
	own       []string
}

// timersKey is under which a context holds the timers running where a command runs, so a program counts toward those it runs under and no other.
type timersKey struct{}

// timed is what runs around the statement of a time command: it counts the programs run in the context it gives, and prints their times where
// bash does, on standard error, as TIMEFORMAT or -p asks.
func (sess *session) timed(ctx context.Context, posix bool) (context.Context, func(context.Context)) {
	watch := &stopwatch{started: time.Now()}
	running, _ := ctx.Value(timersKey{}).([]*stopwatch)
	return context.WithValue(ctx, timersKey{}, append(slices.Clip(running), watch)), func(ctx context.Context) {
		hc := interp.HandlerCtx(ctx)
		format := timeFormat
		if set := hc.Env.Get("TIMEFORMAT"); set.IsSet() {
			format = set.String()
		}
		if posix {
			format = posixTimeFormat
		}
		watch.mu.Lock()
		defer watch.mu.Unlock()
		text, invalid := formatTimes(format, time.Since(watch.started), watch.user, watch.sys)
		if invalid != "" {
			text = fmt.Sprintf("nibash: TIMEFORMAT: `%s': invalid format character", invalid)
		}
		if text != "" {
			fmt.Fprintln(hc.Stderr, text)
		}
		if c := callOf(ctx); c != nil {
			c.noteUntimed(watch.own)
		}
	}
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

// ranProgram counts an ended program's processor time, its children's included, toward the timers it ran under.
func ranProgram(ctx context.Context, user, sys time.Duration) {
	running, _ := ctx.Value(timersKey{}).([]*stopwatch)
	for _, t := range running {
		t.mu.Lock()
		t.user, t.sys = t.user+user, t.sys+sys
		t.mu.Unlock()
	}
}

// ranOwn notes that nib's own command name ran under the timers running in ctx.
func ranOwn(ctx context.Context, name string) {
	running, _ := ctx.Value(timersKey{}).([]*stopwatch)
	for _, t := range running {
		t.mu.Lock()
		if !slices.Contains(t.own, name) {
			t.own = append(t.own, name)
		}
		t.mu.Unlock()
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
