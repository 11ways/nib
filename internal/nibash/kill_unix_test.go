//go:build unix

package nibash

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/11ways/nib/internal/platform"
	"github.com/11ways/nib/internal/server"
)

// killHelper marks the run of the test binary that TestKillOfTheShellsGroupReachesNoProcessBeyondTheCall starts in a process group of its
// own, so a kill that reached the group would end only that run.
const killHelper = "NIB_KILL_HELPER"

func TestKillOfTheShellsGroupReachesNoProcessBeyondTheCall(t *testing.T) {
	if os.Getenv(killHelper) == "1" {
		killShellsGroup(t)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestKillOfTheShellsGroupReachesNoProcessBeyondTheCall$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), killHelper+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "survived") {
		t.Fatalf("the run in a group of its own ended with %v:\n%s", err, out)
	}
}

// killShellsGroup sends each kill that names the shell or its process group, which nib's client shares, from a process group of its own.
func killShellsGroup(t *testing.T) {
	f := newFixture(t, nil)
	live, ended := sleeper(t)
	pid, group := live.Process.Pid, syscall.Getpgrp()
	if group != os.Getpid() {
		t.Fatalf("not in a process group of its own: %d", group)
	}
	// The command that ended a session: its kill -0 sent SIGTERM to kill(0), nib's process group and its client's.
	expect(t, f.run(fmt.Sprintf("kill -0 %d 2>/dev/null && echo still || echo stopped", pid)), "still")
	expect(t, f.run(fmt.Sprintf("kill -0 %d; kill -s 0 %d; kill -n 0 %d; kill -0 0; kill -0 $$; kill -0 -- -%d; echo asked", pid, pid, pid, group)),
		"asked")
	note := "[kill sent %s to the shell's process group, so nothing after it ran]\n[exit %d]"
	for command, want := range map[string]string{
		"kill 0; echo after":                             fmt.Sprintf(note, "SIGTERM", 143),
		"kill -9 0; echo after":                          fmt.Sprintf(note, "SIGKILL", 137),
		"kill -- -0; echo after":                         fmt.Sprintf(note, "SIGTERM", 143),
		fmt.Sprintf("kill -KILL -- -%d", group):          fmt.Sprintf(note, "SIGKILL", 137),
		fmt.Sprintf("kill -TERM -%d", group):             fmt.Sprintf(note, "SIGTERM", 143),
		fmt.Sprintf("kill -s HUP -- -%d %d", group, pid): fmt.Sprintf(note, "SIGHUP", 129),
		"kill -INT $$; echo after":                       "[kill sent SIGINT to the shell, so nothing after it ran]\n[exit 130]",
		"kill -9 $$; echo after":                         "[kill sent SIGKILL to the shell, so nothing after it ran]\n[exit 137]",
	} {
		expect(t, f.run(command), want)
	}
	if sig := endedBy(t, ended); sig != syscall.SIGHUP {
		t.Errorf("the program was ended by %v, not by the one kill that named it", sig)
	}
	fmt.Println("survived")
}

func TestKillNeverSignalsNibsClient(t *testing.T) {
	f := newFixture(t, nil)
	client := exec.Command("sleep", "30")
	client.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- client.Wait() }()
	t.Cleanup(func() { _ = client.Process.Kill() })
	pid := client.Process.Pid
	f.shell.identify = func() identities {
		id := currentIdentities()
		id.client, id.clientGroup = pid, pid
		return id
	}
	refused := fmt.Sprintf("kill: (%d) - nibash sends no signal to nib's client: that would end the session\n[exit 1]", pid)
	grouped := fmt.Sprintf("kill: (-%d) - nibash sends no signal to the process group of nib's client: that would end the session\n[exit 1]", pid)
	for command, want := range map[string]string{
		"kill %d":             refused,
		"kill -9 %d":          refused,
		"kill -s HUP %d":      refused,
		"kill -KILL -- -%d":   grouped,
		"kill -TERM -%d":      grouped,
		"kill -0 %d; echo $?": "0",
		"kill -0 -- -%d && kill -EXIT %d && echo asked": "asked",
	} {
		expect(t, f.run(strings.ReplaceAll(command, "%d", fmt.Sprint(pid))), want)
	}
	select {
	case err := <-ended:
		t.Fatalf("the client ended: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestAGroupIsForgottenOnceNothingOfTheProgramThatLedItRuns(t *testing.T) {
	// The program ends at once and leaves one behind in its group, which a kill of the job must still reach.
	program := exec.Command("sh", "-c", "sleep 30 >/dev/null 2>&1 & echo $!")
	platform.Prepare(program)
	out, err := program.Output()
	if err != nil {
		t.Fatal(err)
	}
	ended := program.Process.Pid
	other, wait := sleeper(t)
	j := &job{groups: map[int]bool{}, done: make(chan struct{})}
	j.add(ended)
	j.childEnded(ended, 0)
	if _, held := j.groups[ended]; !held {
		t.Fatalf("the group of the program that ran on (%s) was forgotten", strings.TrimSpace(string(out)))
	}
	// Another process under a group's number: the group is gone, and its number was given away.
	j.groups[other.Process.Pid] = false
	j.sendGroups(syscall.SIGKILL)
	if _, held := j.groups[other.Process.Pid]; held {
		t.Error("a group whose number names another process now is still the job's")
	}
	if err := syscall.Kill(other.Process.Pid, 0); err != nil {
		t.Errorf("the kill of the job reached a process that is not its own: %v", err)
	}
	for range 100 {
		if j.dropGone(); len(j.groups) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(j.groups) != 0 {
		t.Errorf("groups that ended are kept: %v", j.groups)
	}
	_ = other.Process.Kill()
	endedBy(t, wait)
}

func TestARedirectFromANamedPipeEndsWithItsCallOrJob(t *testing.T) {
	f := newFixture(t, nil)
	expect(t, f.quiet("mkfifo p; cat < p & sleep 0.1; kill -9 %1; wait %1; echo $?"), "137")
	expect(t, f.quiet("(sleep 0.1; echo sent > p) & cat < p; wait"), "sent")
	started := time.Now()
	timeout := 200
	f.call(server.ShellCall{Command: "cat < p", Timeout: &timeout})
	if out := f.quiet("kill %3; wait %3; echo $?"); out != "143" || time.Since(started) > 5*time.Second {
		t.Errorf("the open that waited for a writer: %q after %v", out, time.Since(started))
	}
}
