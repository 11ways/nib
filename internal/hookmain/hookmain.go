// Package hookmain runs nib hook before the rest of nib starts. Claude Code starts the hook twice for every tool call, and most of what it
// cost was setting up packages it never uses: the engine's, the parsers' grammars, the shell's. Go sets packages up in the order of their
// import paths, each once those it imports are, and this one imports few and small ones, so its init has answered and exited before theirs
// run. It must stay so: a test reads the order from the runtime.
package hookmain

import (
	"context"
	"io"
	"os"
	"strings"
	"time"

	"github.com/11ways/nib/internal/contact"
	"github.com/11ways/nib/internal/hook"
)

func init() {
	if len(os.Args) > 1 && os.Args[1] == "hook" {
		run()
		os.Exit(0)
	}
}

// run answers one Claude Code hook call on stdin; it never fails the call, so a broken hook cannot block a tool or a message.
func run() {
	if input, err := io.ReadAll(os.Stdin); err == nil {
		_, _ = os.Stdout.WriteString(hook.Run(input, "", ask, tell))
	}
}

const (
	// askWait bounds how long a message the user sent waits for the session's server to say which named directories it uses.
	askWait = 3 * time.Second
	// tellWait bounds how long a tool call's end waits for the server to hear of it, which is at once unless it hangs; what it was sent it
	// reads later all the same.
	tellWait = 300 * time.Millisecond
)

// ask asks the session's nib server, found as nib shape finds it, which named directories of a message the main agent must be told.
func ask(mentioned []string, dropped time.Time) []string {
	ctx, cancel := context.WithTimeout(context.Background(), askWait)
	defer cancel()
	request := contact.Request{Mentioned: mentioned}
	if !dropped.IsZero() {
		request.Dropped = dropped.UnixNano()
	}
	answer, ok := contact.Ask(ctx, contact.Sockets(os.Getenv), request)
	if !ok || answer.Status != 0 || answer.Text == "" {
		return nil
	}
	return strings.Split(answer.Text, "\n")
}

// tell tells the session's nib server what the hook saw; a session without one hears nothing.
func tell(event, agent string) {
	ctx, cancel := context.WithTimeout(context.Background(), tellWait)
	defer cancel()
	contact.Ask(ctx, contact.Sockets(os.Getenv), contact.Request{Event: event, Agent: agent})
}
