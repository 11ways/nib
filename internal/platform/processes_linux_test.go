//go:build linux

package platform

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestProcessesTellWhatEachUsesAndWhereItWorks(t *testing.T) {
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", "while :; do :; done", "a b", "")
	cmd.Dir = folder
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	pid := cmd.Process.Pid
	find := func(pid int) Process {
		all := Processes()
		at := slices.IndexFunc(all, func(p Process) bool { return p.PID == pid })
		if at < 0 {
			t.Fatalf("%d is not among %d processes", pid, len(all))
		}
		return all[at]
	}
	for began := time.Now(); find(pid).CPU < 100*time.Millisecond; time.Sleep(20 * time.Millisecond) {
		if time.Since(began) > 20*time.Second {
			t.Fatal("a process that spins uses no time")
		}
	}
	m, ok := ReadMachine()
	if p := find(pid); p.Started <= 0 || p.Started > m.Up+time.Second || m.Up-p.Started > time.Hour {
		t.Errorf("started %v into %v", p.Started, m.Up)
	}
	if !ok || m.Cores < 1 || m.CPU <= 0 || m.Available <= 0 || m.Available > m.Memory || m.Load == "" {
		t.Errorf("the machine: %+v", m)
	}
	if own := find(os.Getpid()); own.Memory < 1<<20 || own.Memory > m.Memory {
		t.Errorf("this test holds %d bytes", own.Memory)
	}
	if got := WorkingFolder(pid); got != folder {
		t.Errorf("works in %q, want %q", got, folder)
	}
	// A last empty word is no longer told from the end.
	if got := CommandLine(pid); !slices.Equal(got, []string{"sh", "-c", "while :; do :; done", "a b"}) {
		t.Errorf("words %q", got)
	}
	if CommandLine(1<<30) != nil || WorkingFolder(1<<30) != "" {
		t.Error("a process that is not there")
	}
}

func TestStatLinesAreReadPastTheNamesTheyHold(t *testing.T) {
	line := "4246 (a (b) c) S 2222 1 1 0 -1 4194560 1 2 3 4 150 50 7 8 20 0 40 0 300 746 7988 0"
	p, ok := parseStat(line)
	if !ok || p.Name != "a (b) c" || p.CPU != 2*time.Second || p.Started != 3*time.Second {
		t.Errorf("got %+v, %v", p, ok)
	}
	for _, line := range []string{"", "1 (x", "1 (x) S 1 2"} {
		if _, ok := parseStat(line); ok {
			t.Errorf("%q is read", line)
		}
	}
}
