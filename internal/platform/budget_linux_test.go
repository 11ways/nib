//go:build linux

package platform

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// budgetOf makes a budget, and skips the test where the system gives nib none, as a container without the user's systemd does.
func budgetOf(t *testing.T, bytes int64) *Budget {
	t.Helper()
	if err := Budgets(); err != nil {
		t.Skip(err)
	}
	b, err := NewBudget(bytes)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// placed runs script in sh under b and returns what it printed and how it ended.
func placed(b *Budget, script string) (string, error) {
	cmd := exec.Command("sh", "-c", script)
	var out bytes.Buffer
	cmd.Stdout = &out
	b.Place(cmd)
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

func TestBudgetEndsEverythingInItAtOnce(t *testing.T) {
	b := budgetOf(t, 64<<20)
	defer b.Close()
	// tail keeps a text without a line break whole; the sleep beside it holds next to nothing.
	out, err := placed(b, "sleep 60 >/dev/null & echo $!; head -c 300000000 /dev/zero | tail -n 1 >/dev/null; echo survived")
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("sh ended with %v after printing %q", err, out)
	}
	if strings.Contains(out, "survived") {
		t.Errorf("the script went on: %q", out)
	}
	if over, ended := b.Toll(); over == 0 || ended < 3 {
		t.Errorf("over %d times, %d programs ended", over, ended)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		members, _ := os.ReadFile(filepath.Join(b.path, "cgroup.procs"))
		if len(bytes.TrimSpace(members)) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still running in the group: %s", members)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestBudgetLeavesWhatStaysWithinItAlone(t *testing.T) {
	b := budgetOf(t, 64<<20)
	defer b.Close()
	// The kernel keeps what a program writes and reads of files in memory too, but gives that back before it ends anything, unless memory is
	// the only place the files have, as on a /tmp that is a RAM disk.
	folder := t.TempDir()
	if InMemory(folder) {
		onDisk, err := os.MkdirTemp("/var/tmp", "nib-budget-")
		if err != nil {
			t.Skip(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(onDisk) })
		folder = onDisk
	}
	out, err := placed(b, "cat /proc/self/cgroup; cd '"+folder+"'; head -c 200000000 /dev/zero >f; cat f f | wc -c")
	if err != nil || !strings.Contains(out, filepath.Base(b.path)+"\n") || !strings.HasSuffix(out, "400000000") {
		t.Errorf("%q, %v", out, err)
	}
	if over, ended := b.Toll(); over != 0 || ended != 0 {
		t.Errorf("over %d times, %d programs ended", over, ended)
	}
}

func TestBudgetsGroupGoesOnceNothingRunsInIt(t *testing.T) {
	b := budgetOf(t, 64<<20)
	cmd := exec.Command("sleep", "60")
	b.Place(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	b.Close()
	if _, err := os.Stat(b.path); err != nil {
		t.Errorf("the group of a running program is gone: %v", err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	budgetOf(t, 64<<20).Close()
	if _, err := os.Stat(b.path); !os.IsNotExist(err) {
		t.Errorf("the group is still there after a later budget closed: %v", err)
	}
}

func TestABudgetMarksWhatAProgramStartedBeforeItsOwnMark(t *testing.T) {
	b := budgetOf(t, 64<<20)
	defer b.Close()
	cmd := exec.Command("sh", "-c", "sleep 60 & (sleep 60 & echo ready; wait) & wait")
	b.Place(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = tell(filepath.Join(b.path, "cgroup.kill"), "1")
		_ = cmd.Wait()
	}()
	if ready, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		t.Fatalf("%q, %v", ready, err)
	}
	b.FirstToGo()
	members, _ := os.ReadFile(filepath.Join(b.path, "cgroup.procs"))
	if len(strings.Fields(string(members))) < 4 {
		t.Fatalf("running in the budget: %s", members)
	}
	for _, member := range strings.Fields(string(members)) {
		if score, err := os.ReadFile("/proc/" + member + "/oom_score_adj"); err != nil || strings.TrimSpace(string(score)) != "1000" {
			t.Errorf("%s is marked %q, %v", member, score, err)
		}
	}
}

func TestFirstToGoMarksAProgramAndWhatItStarts(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", "read go; cat /proc/self/oom_score_adj")
	var out bytes.Buffer
	cmd.Stdin, cmd.Stdout = reader, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	FirstToGo(cmd.Process.Pid)
	_, _ = writer.WriteString("go\n")
	if err := cmd.Wait(); err != nil || strings.TrimSpace(out.String()) != "1000" {
		t.Errorf("%q, %v", out.String(), err)
	}
}
