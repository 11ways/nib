package server

import (
	"context"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/11ways/nib/internal/hookstate"
)

// About is what a running server tells nib doctor of itself.
type About struct {
	Pid       int    `json:"pid"`
	Version   string `json:"version"`
	Directory string `json:"directory"`
	// Replaced is whether the program file it was started from is another one now, as after an install.
	Replaced bool    `json:"replaced,omitempty"`
	Alerts   []Alert `json:"alerts,omitempty"`
}

// executable is a program file as it was when this process started.
type executable struct {
	path string
	info fs.FileInfo
}

func runningProgram() executable {
	path, err := os.Executable()
	if err != nil {
		return executable{}
	}
	info, err := os.Stat(path)
	if err != nil {
		return executable{}
	}
	return executable{path, info}
}

// replaced is whether another file, or none, stands at the program's path now; false when it was never known.
func (e executable) replaced() bool {
	if e.info == nil {
		return false
	}
	now, err := os.Stat(e.path)
	return err != nil || !os.SameFile(e.info, now) || !now.ModTime().Equal(e.info.ModTime()) || now.Size() != e.info.Size()
}

func (s *Server) about() *About {
	about := &About{Pid: os.Getpid(), Version: s.options.Version, Directory: s.options.Directory, Replaced: s.program.replaced()}
	if s.options.Shell != nil {
		// No agent's commands are asked for: what one session runs is no other program's business.
		about.Alerts = s.options.Shell.Status(func(any) (string, bool) { return "", false }, 0).Alerts
	}
	about.Alerts = append(about.Alerts, s.alerts()...)
	return about
}

// aboutWait bounds how long nib doctor waits for one server, which answers at once unless it hangs.
const aboutWait = 5 * time.Second

// Running are this user's nib servers, asked through the sockets they listen on: what each tells of itself, by folder, how many are of an
// older nib that tells nothing, and how many took the question and never answered. A socket a dead server left is skipped, and none is
// asked in a folder others may enter.
func Running(ctx context.Context) (servers []About, older, silent int) {
	if !hookstate.Private(RuntimeDirectory(), false) {
		return nil, 0, 0
	}
	paths, _ := filepath.Glob(SocketPath("*"))
	seen := map[int]bool{}
	// An older server cannot say which of the sockets are its own: under Claude Code each has one named by session and one by process.
	oldByPid, oldOther := 0, 0
	for _, path := range paths {
		ctx, cancel := context.WithTimeout(ctx, aboutWait)
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, "unix", path)
		if err != nil {
			cancel()
			continue
		}
		answer, ok := exchange(ctx, conn, ShapeRequest{About: true})
		cancel()
		switch {
		case !ok:
			silent++
		case answer.About != nil:
			if !seen[answer.About.Pid] {
				seen[answer.About.Pid] = true
				servers = append(servers, *answer.About)
			}
		case strings.HasPrefix(filepath.Base(path), filepath.Base(strings.TrimSuffix(SocketPath("claude-pid-"), ".sock"))):
			oldByPid++
		default:
			oldOther++
		}
	}
	slices.SortStableFunc(servers, func(a, b About) int { return strings.Compare(a.Directory, b.Directory) })
	return servers, max(oldByPid, oldOther), silent
}
