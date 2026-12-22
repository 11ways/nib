// Package contact is how nib's other processes reach the nib server of a session: the sockets it listens on, what is asked there and how.
// nib's hook asks for every tool call, so this package imports nothing that takes time to set up.
package contact

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/11ways/nib/internal/hookstate"
	"github.com/11ways/nib/internal/platform"
)

// Request is what nib shape asks the session's server: the log, the run's description, its exit status and the command that wrote it.
// nib's hook asks with Mentioned instead of a log: the named directories a message the user sent uses, which the main agent's context last
// dropped at Dropped (Unix nanoseconds, 0 for never). Or it tells with Event what it saw the session do, of the subagent Agent names.
type Request struct {
	Log       string   `json:"log,omitempty"`
	Purpose   string   `json:"purpose,omitempty"`
	Command   string   `json:"command,omitempty"`
	Exit      int      `json:"exit,omitempty"`
	Mentioned []string `json:"mentioned,omitempty"`
	Dropped   int64    `json:"dropped,omitempty"`
	Event     string   `json:"event,omitempty"`
	Agent     string   `json:"agent,omitempty"`
	// About asks what the server is, for nib doctor.
	About bool `json:"about,omitempty"`
}

// Answer is the server's answer: the shaped text, or with Status 2 why the log was refused.
type Answer struct {
	Text   string `json:"text"`
	Status int    `json:"status"`
	Error  string `json:"error,omitempty"`
	About  *About `json:"about,omitempty"`
}

// About is what a running server tells nib doctor of itself.
type About struct {
	Pid       int    `json:"pid"`
	Version   string `json:"version"`
	Directory string `json:"directory"`
	// Replaced is whether the program file it was started from is another one now, as after an install.
	Replaced bool    `json:"replaced,omitempty"`
	Alerts   []Alert `json:"alerts,omitempty"`
}

// Alert is one thing wrong with nib that the user can put right; ID stays the same while it is the same trouble, so a client tells it once.
type Alert struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// askWait bounds how long an asker waits for the session's server, which may ask a decider and then a summarizer.
const askWait = 3 * time.Minute

// SocketEnv names the socket of the nib server whose programs see it, which is asked after the session's.
const SocketEnv = "NIB_SHAPE_SOCKET"

// RuntimeDirectory is nib's private runtime folder: nibash's logs and the session sockets a server is found by.
func RuntimeDirectory() string {
	if base := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(base) {
		return filepath.Join(base, "nib")
	}
	return platform.TempFolder()
}

// SocketPath is the socket of the nib server known by key.
func SocketPath(key string) string { return filepath.Join(RuntimeDirectory(), "session-"+key+".sock") }

// Key is the key this process's server socket is known by: Claude Code's session, which the session's other programs (another MCP server,
// a Bash command, a hook) see in their environment too, else this process.
func Key(getenv func(string) string) string {
	if session := getenv("CLAUDE_CODE_SESSION_ID"); hookstate.IsID(session) {
		return "claude-" + session
	}
	return fmt.Sprintf("nib-%d", os.Getpid())
}

// ParentKey is the key this server's second socket is known by under Claude Code: the process that started it, Claude Code itself, whose
// id its hooks and commands see as CLAUDE_PID; "" outside Claude Code. A /clear gives the session a new id but leaves its MCP servers
// with the old one, so after it only this socket is found.
func ParentKey(getenv func(string) string) string {
	if !hookstate.IsID(getenv("CLAUDE_CODE_SESSION_ID")) {
		return ""
	}
	return fmt.Sprintf("claude-pid-%d", os.Getppid())
}

// Sockets are the sockets nib shape and nib's hook ask, in order: the Claude Code session's they run in, its process's, then the one the nib
// server whose program started them named.
func Sockets(getenv func(string) string) []string {
	var paths []string
	if session := getenv("CLAUDE_CODE_SESSION_ID"); hookstate.IsID(session) {
		paths = append(paths, SocketPath("claude-"+session))
	}
	if pid, err := strconv.Atoi(getenv("CLAUDE_PID")); err == nil && pid > 0 {
		paths = append(paths, SocketPath(fmt.Sprintf("claude-pid-%d", pid)))
	}
	if named := getenv(SocketEnv); filepath.IsAbs(named) && !slices.Contains(paths, named) {
		paths = append(paths, named)
	}
	return paths
}

// Ask asks the server of the first of paths whose socket answers; ok is false when none did, or the answer could not be read, so the caller
// does without.
func Ask(ctx context.Context, paths []string, request Request) (answer Answer, ok bool) {
	if !hookstate.Private(RuntimeDirectory(), false) {
		return answer, false
	}
	for _, path := range paths {
		if _, err := os.Lstat(path); err != nil {
			continue
		}
		if answer, reached, ok := AskAt(ctx, path, request); reached {
			return answer, ok
		}
	}
	return answer, false
}

// AskAt asks the server listening on the socket at path, within askWait or ctx's deadline; reached is false when none is.
func AskAt(ctx context.Context, path string, request Request) (answer Answer, reached, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, askWait)
	defer cancel()
	line, err := json.Marshal(request)
	if err != nil {
		return answer, false, false
	}
	text, reached, err := platform.AskSocket(ctx, path, append(line, '\n'))
	if err != nil || json.Unmarshal(text, &answer) != nil {
		return answer, reached, false
	}
	return answer, true, answer.Status == 0 || answer.Status == 2
}
