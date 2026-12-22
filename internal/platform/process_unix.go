//go:build unix

package platform

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// Prepare makes cmd start a process group of its own, which SignalGroup reaches with everything the program starts; Join must follow Start.
func Prepare(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// Join holds the group of a started cmd; a process group needs no holding.
func Join(*exec.Cmd) error { return nil }

// Release lets go of the group pid leads once its program ended.
func Release(int) {}

// SignalGroup sends sig to the process group pid leads.
func SignalGroup(pid int, sig syscall.Signal) error { return syscall.Kill(-pid, sig) }

// GroupLeft says whether processes of the group pid led still run now that nib reaped pid itself: a process there under pid is another one,
// which the system gives the number only once the group is gone.
func GroupLeft(pid int) bool {
	return errors.Is(Signal(pid, 0), syscall.ESRCH) && !errors.Is(SignalGroup(pid, 0), syscall.ESRCH)
}

// Signal sends sig to one process.
func Signal(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }

// Ignored are the signals nib must outlive: a write past the file size limit fails with EFBIG rather than ending the server.
var Ignored = []os.Signal{syscall.SIGXFSZ}
