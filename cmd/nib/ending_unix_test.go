//go:build unix

package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// started runs this test binary as a nib server in a folder and environment of its own, initialized, and returns it with what sends it a
// tool call.
func started(t *testing.T, env ...string) (server *exec.Cmd, directory string, call func(tool, arguments string)) {
	t.Helper()
	root := t.TempDir()
	directory = filepath.Join(root, "work")
	for _, name := range []string{"work", "run"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	server = exec.Command(self)
	server.Dir = directory
	server.Env = append([]string{serveEnv + "=1", "PATH=" + os.Getenv("PATH"), "HOME=" + root, "XDG_RUNTIME_DIR=" + filepath.Join(root, "run"), "TMPDIR=" + root}, env...)
	in, err := server.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Process.Kill() })
	fmt.Fprintln(in, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	id := 0
	return server, directory, func(tool, arguments string) {
		id++
		fmt.Fprintf(in, `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`+"\n", id, tool, arguments)
	}
}

// pidIn is the process id a program wrote to path, once it did.
func pidIn(t *testing.T, path string) int {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		data, _ := os.ReadFile(path)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && strings.HasSuffix(string(data), "\n") {
			return pid
		}
	}
	t.Fatalf("no program wrote its pid to %s", path)
	return 0
}

// gone waits for the process pid to end.
func gone(pid int) bool {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return true
		}
	}
	return false
}

func TestASignalEndsNibDuringACallWithTheProgramsItRuns(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			server, directory, call := started(t)
			call("nibash", `{"command":"sh -c 'echo $$ > call; exec sleep 300'"}`)
			call("nibash", `{"command":"sh -c 'echo $$ > job; exec sleep 300'","background":true}`)
			call("nibash", `{"command":"sh -c 'echo $$ > disowned; exec sleep 300' & disown"}`)
			programs := []int{pidIn(t, filepath.Join(directory, "call")), pidIn(t, filepath.Join(directory, "job"))}
			disowned := pidIn(t, filepath.Join(directory, "disowned"))
			defer syscall.Kill(disowned, syscall.SIGKILL)
			// The disowning call must be over: its shell ends with the call.
			time.Sleep(300 * time.Millisecond)
			if err := server.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 1)
			go func() { ended <- server.Wait() }()
			select {
			case <-ended:
			case <-time.After(10 * time.Second):
				t.Fatal("nib still runs 10 s after the signal")
			}
			for i, pid := range programs {
				if !gone(pid) {
					t.Errorf("program %d outlived nib", i)
					syscall.Kill(pid, syscall.SIGKILL)
				}
			}
			if syscall.Kill(disowned, 0) != nil {
				t.Error("the disowned program ended with nib")
			}
		})
	}
}
