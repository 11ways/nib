//go:build unix

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// connection is a client of a nib of its own, which it started as Claude Code would.
type connection struct {
	t         *testing.T
	nib       *exec.Cmd
	directory string
	send      func(line string)
	lines     chan string
	next      int
}

func connected(t *testing.T) *connection {
	t.Helper()
	root := t.TempDir()
	s := &connection{t: t, directory: filepath.Join(root, "work"), lines: make(chan string, 100)}
	for _, name := range []string{"work", "run"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s.nib = exec.Command(self)
	s.nib.Dir = s.directory
	s.nib.Env = []string{serveEnv + "=1", "PATH=" + os.Getenv("PATH"), "HOME=" + root, "XDG_RUNTIME_DIR=" + filepath.Join(root, "run"), "TMPDIR=" + root, "CLAUDE_CODE_SESSION_ID=relayed"}
	in, err := s.nib.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.nib.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.nib.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		s.nib.Process.Kill()
	})
	s.send = func(line string) { fmt.Fprintln(in, line) }
	go func() {
		defer close(s.lines)
		for reader := bufio.NewReader(out); ; {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			s.lines <- line
		}
	}()
	s.send(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	s.answer(0)
	s.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	return s
}

// ask sends a call and returns its id.
func (s *connection) ask(tool, arguments string) int {
	s.next++
	s.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, s.next, tool, arguments))
	return s.next
}

// answer is the text of the answer to id, or its error's message.
func (s *connection) answer(id int) (text, failed string) {
	s.t.Helper()
	for {
		select {
		case line, ok := <-s.lines:
			if !ok {
				s.t.Fatal("nib ended")
			}
			var got struct {
				ID     *int
				Result struct{ Content []struct{ Text string } }
				Error  struct{ Message string }
			}
			if err := json.Unmarshal([]byte(line), &got); err != nil {
				s.t.Fatalf("%v: %s", err, line)
			}
			if got.ID == nil || *got.ID != id {
				continue
			}
			for _, content := range got.Result.Content {
				text += content.Text
			}
			return text, got.Error.Message
		case <-time.After(30 * time.Second):
			s.t.Fatalf("no answer to %d", id)
		}
	}
}

// server is the pid of the server that answers now, with what it told before that.
func (s *connection) server() (pid int, told string) {
	s.t.Helper()
	text, failed := s.answer(s.ask("nibash", `{"command":"echo $$ $PPID"}`))
	told, last := "", text
	if cut := strings.LastIndex(text, "\n"); cut >= 0 {
		told, last = text[:cut], text[cut+1:]
	}
	var client int
	if _, err := fmt.Sscan(last, &pid, &client); err != nil || failed != "" {
		s.t.Fatalf("%v: %q, %q", err, text, failed)
	}
	if client != os.Getpid() || pid == s.nib.Process.Pid {
		s.t.Errorf("$$ is %d and $PPID %d, in a nib the client %d started as %d", pid, client, os.Getpid(), s.nib.Process.Pid)
	}
	return pid, told
}

func TestASessionOutlivesTheServerThatIsKilled(t *testing.T) {
	s := connected(t)
	first, told := s.server()
	if told != "" {
		t.Errorf("the first server told %q", told)
	}
	call := s.ask("nibash", `{"command":"sh -c 'echo $$ > call; exec sleep 300'"}`)
	left := pidIn(t, filepath.Join(s.directory, "call"))
	defer syscall.Kill(left, syscall.SIGKILL)
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if _, failed := s.answer(call); !strings.Contains(failed, "signal: killed") || !strings.Contains(failed, "while this call ran") {
		t.Errorf("the call it ran was answered with %q", failed)
	}
	// The mod's polls take the word from no agent.
	if status, _ := s.answer(s.ask("nibash_status", `{}`)); !strings.Contains(status, "alert: nib's server ended") {
		t.Errorf("the status is %q", status)
	}
	second, told := s.server()
	if second == first || !strings.Contains(told, "signal: killed") || !strings.Contains(told, "jobs and timers it had are gone") {
		t.Errorf("the server %d after %d told %q", second, first, told)
	}
	if _, told := s.server(); told != "" {
		t.Errorf("the agent was told again: %q", told)
	}
	// Claude Code's hooks find the server by Claude Code's own pid.
	if _, err := os.Stat(filepath.Join(filepath.Dir(s.directory), "run", "nib", fmt.Sprintf("session-claude-pid-%d.sock", os.Getpid()))); err != nil {
		t.Error(err)
	}
	if _, failed := s.answer(s.ask("nibash", fmt.Sprintf(`{"command":"kill %d; kill -9 %d"}`, s.nib.Process.Pid, os.Getpid()))); failed != "" {
		t.Error(failed)
	}
	s.server()
}

func TestAServerEndsWithItsKilledRelay(t *testing.T) {
	s := connected(t)
	server, _ := s.server()
	s.ask("nibash", `{"command":"sh -c 'echo $$ > call; exec sleep 300'"}`)
	program := pidIn(t, filepath.Join(s.directory, "call"))
	defer syscall.Kill(program, syscall.SIGKILL)
	if err := s.nib.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	s.nib.Wait()
	if !gone(server) || !gone(program) {
		t.Error("the server or the program it ran outlived the relay")
	}
}

// A relay stays beside each session's server, so what only a server needs must not be set up in it: the runtime tells the order.
func TestTheRelayRunsBeforeTheRestOfNibStarts(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "--provider", "no provider")
	cmd.Env = append(os.Environ(), "GODEBUG=inittrace=1", serveEnv+"=1")
	var trace strings.Builder
	cmd.Stderr = &trace
	// The server refuses the flag, so the relay ends with its status.
	if err := cmd.Run(); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 2 {
		t.Fatalf("nib ended with %v:\n%s", err, trace.String())
	}
	// The server's own trace follows the relay's.
	runs := strings.Split(trace.String(), "init runtime ")
	if len(runs) != 3 {
		t.Fatalf("%d traces:\n%s", len(runs)-1, trace.String())
	}
	for _, late := range []string{"net", "net/http", "github.com/11ways/nib/internal/engine", "github.com/11ways/nib/internal/syntax", "github.com/11ways/nib/internal/server", "github.com/11ways/nib/internal/nibash", "modernc.org/sqlite"} {
		if strings.Contains(runs[1], "init "+late+" ") {
			t.Errorf("%s was set up in the relay", late)
		}
	}
}
