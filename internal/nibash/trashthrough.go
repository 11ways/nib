package nibash

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/11ways/nib/internal/sh/interp"
)

// What another program deletes with the system's rm is deleted for good. nibash sees to the two programs that mostly do on a command line
// given to it, xargs rm and find -exec rm: each runs with a printf in rm's place that prints the words rm would get, and nibash's rm then
// takes each of them to the trash. For any other the call's closing note says that what it deleted is gone.

// xargsValues are xargs's short options that take a value, xargsWords its long ones that take the next word as theirs.
const xargsValues = "adEILnPs"

var xargsWords = []string{"--arg-file", "--delimiter", "--max-lines", "--max-args", "--max-procs", "--max-chars"}

// xargsCommand is where in args, an xargs command line, the command it runs begins; ok is false when it names none or prints or asks before
// each run, which a printf in its place would show.
func xargsCommand(args []string) (at int, ok bool) {
	for i := 1; i < len(args); i++ {
		word := args[i]
		switch {
		case word == "--":
			return i + 1, i+1 < len(args)
		case word == "-" || !strings.HasPrefix(word, "-"):
			return i, true
		case strings.HasPrefix(word, "--"):
			name, _, valued := strings.Cut(word, "=")
			if strings.HasPrefix(name, "--i") || strings.HasPrefix(name, "--v") || strings.HasPrefix(name, "--h") || strings.HasPrefix(name, "--sh") || strings.HasPrefix(name, "--o") {
				return 0, false
			}
			if !valued && slices.Contains(xargsWords, name) {
				i++
			}
		default:
			for j := 1; j < len(word); j++ {
				if strings.IndexByte("tpo", word[j]) >= 0 {
					return 0, false
				}
				if strings.IndexByte(xargsValues, word[j]) >= 0 {
					if j == len(word)-1 {
						i++
					}
					break
				}
				if strings.IndexByte("eil", word[j]) >= 0 {
					break
				}
			}
		}
	}
	return 0, false
}

// findExec is where in args, a find command line, a last -exec CMD ... ends it, with CMD's place; ok is false when there is none, or when
// what follows it, or an option before it that asks, makes find depend on what CMD does.
func findExec(args []string) (at int, ok bool) {
	last := len(args) - 1
	if last < 3 || args[last] != ";" && args[last] != "+" {
		return 0, false
	}
	at = -1
	for i, word := range args {
		switch word {
		case "-exec":
			if at >= 0 {
				return 0, false
			}
			at = i + 1
		case "-execdir", "-ok", "-okdir", "-delete":
			return 0, false
		}
	}
	return at, at > 0 && at < last
}

func isRemover(word string) bool { return filepath.Base(word) == "rm" }

// deletesThrough runs xargs rm and find -exec rm so that what they delete goes to the trash.
func (c *call) deletesThrough(ctx context.Context, name string, args []string) (handled bool, err error) {
	at, ok, failed := 0, false, 0
	switch filepath.Base(name) {
	case "xargs":
		at, ok = xargsCommand(args)
		failed = 123
	case "find":
		at, ok = findExec(args)
		// find fails for a failed rm only when it gives it many files at once.
		if ok && args[len(args)-1] == "+" {
			failed = 1
		}
	}
	if !ok || !isRemover(args[at]) || slices.Contains(args[at:], "--help") || slices.Contains(args[at:], "--version") {
		return false, nil
	}
	hc := interp.HandlerCtx(ctx)
	if _, err := interp.LookPathDir(hc.Dir, hc.Env, "printf"); err != nil {
		return false, nil
	}
	token := make([]byte, 8)
	rand.Read(token)
	marker := "nibtrash" + hex.EncodeToString(token)
	argv := slices.Clone(args[:at])
	argv[0] = name
	if filepath.Base(name) == "xargs" {
		// Two printfs at once could print into each other's words.
		argv = slices.Insert(argv, at-boolInt(args[at-1] == "--"), "-P", "1")
	}
	argv = append(append(argv, "printf", `%s\0`, marker), args[at:]...)
	out, status := c.capture(ctx, argv, hc.Stderr)
	removed := 0
	printed, runs, _ := strings.Cut(string(out), marker+"\x00")
	_, _ = io.WriteString(hc.Stdout, printed)
	for _, run := range strings.Split(runs, marker+"\x00") {
		if run == "" {
			continue
		}
		words := strings.Split(strings.TrimSuffix(run, "\x00"), "\x00")
		removed = max(removed, c.rmReading(ctx, words, nil))
	}
	if status == 0 && removed != 0 {
		status = failed
	}
	return true, statusError(status)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// removesForGood is whether a real program about to run runs the system's rm or unlink on what nibash's never sees: behind a wrapper such as
// sudo, in a shell's -c script, or through xargs or find in a form deletesThrough leaves alone.
func (c *call) removesForGood(ctx context.Context, name string, args []string) bool {
	base := filepath.Base(name)
	if _, wraps := wrappers[base]; !wraps && !shells[base] && base != "find" {
		return false
	}
	known := make([]bool, len(args)+1)
	for i := range known {
		known[i] = true
	}
	sc := &scan{ctx: ctx, directory: interp.HandlerCtx(ctx).Dir}
	sc.command(append([]string{name}, args...), known, 0)
	return slices.ContainsFunc(sc.commands, func(found simpleCommand) bool {
		return found.program == "rm" || found.program == "unlink"
	})
}
