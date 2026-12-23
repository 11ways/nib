//go:build linux

package platform

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// groupsRoot is where Linux keeps its control groups; budgets need version 2 of them, the one every current distribution uses.
const groupsRoot = "/sys/fs/cgroup"

// homeWait is how long nib waits for systemd to give it a control group of its own, long enough for a machine with no time for it, which
// needs the limits most.
const homeWait = 30 * time.Second

// home is nib's own control group, below which every budget is one, made once.
var home struct {
	once sync.Once
	path string
	err  error
}

// groups numbers the budgets' groups; left are those whose programs outlived their budget, to be removed once they ended.
var groups struct {
	mu   sync.Mutex
	next int
	left []string
}

// Budget is a memory limit the programs started in it share. The kernel holds it: once they hold more together, it ends every one of them.
type Budget struct {
	path string
	dir  *os.File
	// marking keeps one FirstToGo at a time, whose look at the group is only sound while nothing else marks what is in it.
	marking sync.Mutex
}

// Budgets says why this system gives nib no budgets, nil when it does. The first call moves nib itself into a scope of the user's systemd,
// since only a control group handed to nib may hold groups of nib's making, and tries one, so that a nil is known to be so.
func Budgets() error {
	home.once.Do(func() {
		if home.path, home.err = moveHome(); home.err == nil {
			home.err = tryBudget()
		}
	})
	return home.err
}

// NewBudget makes a budget of bytes, which Close lets go of.
func NewBudget(bytes int64) (*Budget, error) {
	if err := Budgets(); err != nil {
		return nil, err
	}
	return newBudget(bytes)
}

func newBudget(bytes int64) (*Budget, error) {
	groups.mu.Lock()
	groups.next++
	path := filepath.Join(home.path, "call-"+strconv.Itoa(groups.next))
	groups.mu.Unlock()
	if err := os.Mkdir(path, 0o755); err != nil {
		return nil, err
	}
	// Without swap: a program past its budget would push the rest of the machine to disk long before the kernel ends it. Together, as what
	// is left of a pipeline or a build whose largest program is gone does nobody any good. A kernel without swap has no file for it.
	err := errors.Join(tell(filepath.Join(path, "memory.max"), strconv.FormatInt(bytes, 10)), tell(filepath.Join(path, "memory.oom.group"), "1"))
	if swap := tell(filepath.Join(path, "memory.swap.max"), "0"); !errors.Is(swap, fs.ErrNotExist) {
		err = errors.Join(err, swap)
	}
	var dir *os.File
	if err == nil {
		dir, err = os.Open(path)
	}
	if err != nil {
		_ = syscall.Rmdir(path)
		return nil, err
	}
	return &Budget{path: path, dir: dir}, nil
}

// Place makes cmd, not started yet, start in the budget, and so everything it starts.
func (b *Budget) Place(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.UseCgroupFD, cmd.SysProcAttr.CgroupFD = true, int(b.dir.Fd())
}

// Toll counts what the budget's programs met: over is how often they needed more than it holds, and ended how many the kernel ended, for that
// or because the whole machine had no memory left.
func (b *Budget) Toll() (over, ended int) {
	events, _ := os.ReadFile(filepath.Join(b.path, "memory.events"))
	for line := range strings.Lines(string(events)) {
		name, count, _ := strings.Cut(strings.TrimSpace(line), " ")
		n, _ := strconv.Atoi(count)
		switch name {
		case "oom":
			over = n
		case "oom_kill":
			ended = n
		}
	}
	return over, ended
}

// Close lets go of the budget. Programs that still run stay under it, and their group goes once they ended: with a later budget, or with
// nib's own scope.
func (b *Budget) Close() {
	_ = b.dir.Close()
	groups.mu.Lock()
	defer groups.mu.Unlock()
	groups.left = slices.DeleteFunc(append(groups.left, b.path), func(path string) bool {
		return !errors.Is(syscall.Rmdir(path), syscall.EBUSY)
	})
}

// firstToGo is the mark of the first programs the kernel ends when the whole machine runs out of memory, which what they start inherits.
const firstToGo = "1000"

// FirstToGo marks the started program pid as the first to go. It fails without a word, as for a program that ended already.
func FirstToGo(pid int) { _ = tell(fmt.Sprintf("/proc/%d/oom_score_adj", pid), firstToGo) }

// FirstToGo marks all that runs in the budget as the first to go. A program may have started others before its mark reached it, so it looks
// again until it finds nothing without one: what is started from then on inherits it.
func (b *Budget) FirstToGo() {
	b.marking.Lock()
	defer b.marking.Unlock()
	for marked := true; marked; {
		marked = false
		members, _ := os.ReadFile(filepath.Join(b.path, "cgroup.procs"))
		for _, member := range strings.Fields(string(members)) {
			path := "/proc/" + member + "/oom_score_adj"
			// One that is gone, or another user's by now (sudo), is not marked, and no reason to look again.
			if score, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(score)) != firstToGo && tell(path, firstToGo) == nil {
				marked = true
			}
		}
	}
}

// moveHome moves nib into a scope of its own and hands the scope's memory limit on to the groups below it; it returns the scope's path.
func moveHome() (string, error) {
	if _, err := os.Stat(filepath.Join(groupsRoot, "cgroup.controllers")); err != nil {
		return "", errors.New("this system has no control groups of version 2")
	}
	busctl, err := exec.LookPath("busctl")
	if err != nil {
		return "", errors.New("systemd's busctl is not on PATH")
	}
	// systemd moves whatever has nib's pid where it runs itself, so it must run where nib does: a container that only reaches the host's
	// systemd has numbers of its own, and nib's would be a stranger's there.
	if first, err := os.ReadFile("/proc/1/comm"); err != nil || strings.TrimSpace(string(first)) != "systemd" {
		return "", errors.New("systemd does not run this system")
	}
	ctx, cancel := context.WithTimeout(context.Background(), homeWait)
	defer cancel()
	// What an earlier nib left running keeps its scope, and may have had this one's pid, so the name holds the time too.
	pid := strconv.Itoa(os.Getpid())
	scope := "nib-" + pid + "-" + strconv.FormatInt(time.Now().Unix(), 36) + ".scope"
	out, err := exec.CommandContext(ctx, busctl, "--user", "call", "org.freedesktop.systemd1", "/org/freedesktop/systemd1",
		"org.freedesktop.systemd1.Manager", "StartTransientUnit", "ssa(sv)a(sa(sv))", scope, "fail", "4", "PIDs", "au", "1", pid,
		"Delegate", "b", "true", "Description", "s", "nib and the programs it runs", "CollectMode", "s", "inactive-or-failed", "0").CombinedOutput()
	if err != nil {
		why := strings.TrimSpace(string(out))
		if why == "" {
			why = err.Error()
		}
		return "", fmt.Errorf("the user's systemd gave nib no scope (%s)", why)
	}
	path := ""
	for filepath.Base(path) != scope {
		if path, err = ownGroup(); err != nil {
			return "", err
		}
		if pause(ctx) != nil {
			return "", errors.New("the user's systemd did not move nib into its scope")
		}
	}
	path = filepath.Join(groupsRoot, path)
	keeper := filepath.Join(path, "nib")
	if err := os.Mkdir(keeper, 0o755); err != nil {
		return "", err
	}
	// A group hands its limits on only while it holds no process itself, so nib moves below it, with what it started since it came here.
	for {
		members, _ := os.ReadFile(filepath.Join(path, "cgroup.procs"))
		for _, member := range strings.Fields(string(members)) {
			_ = tell(filepath.Join(keeper, "cgroup.procs"), member)
		}
		err := tell(filepath.Join(path, "cgroup.subtree_control"), "+memory")
		switch {
		case err == nil:
			return path, nil
		case !errors.Is(err, syscall.EBUSY) || pause(ctx) != nil:
			return "", fmt.Errorf("nib's scope hands no memory limit on: %w", err)
		}
	}
}

// tryBudget starts a program in a budget, which a container's filter of system calls can refuse.
func tryBudget() error {
	b, err := newBudget(64 << 20)
	if err != nil {
		return fmt.Errorf("nib cannot make a control group with a memory limit: %w", err)
	}
	defer b.Close()
	cmd := exec.Command("true")
	b.Place(cmd)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("no program starts in a control group of nib's: %w", err)
	}
	return nil
}

// ownGroup is the control group nib is in, below groupsRoot.
func ownGroup() (string, error) {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(data)) {
		if path, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			return path, nil
		}
	}
	return "", errors.New("nib is in no control group of version 2")
}

// pause waits a moment before another look, or fails once ctx is done.
func pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Millisecond):
		return nil
	}
}

// tell writes text to a file of the kernel's, which must exist.
func tell(path, text string) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = file.WriteString(text)
	return errors.Join(err, file.Close())
}
