package engine

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Confined is argv run in dir as the sandbox runs every program, in bwrap: the system read-only, the workspace roots writable (or not, with
// readOnly), a private /tmp and /dev, and no network unless NIB_SANDBOX_NETWORK=1. The home folder, /run and /var/tmp are empty, but for the
// toolchain directories there on PATH, those in NIB_SANDBOX_BIND and visible: the sockets of the user's session bus, of systemd and of
// container engines are in /run, and each would start a program outside the sandbox.
func (ctx *Context) Confined(dir string, argv []string, readOnly bool, visible ...string) ([]string, error) {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, errors.New("the sandbox runs programs in bwrap, which is not installed")
	}
	roots, err := ctx.WorkspaceRoots()
	if err != nil {
		return nil, err
	}
	args := []string{bwrap, "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc"}
	hidden := []string{"/tmp", "/run", "/var/tmp"}
	if home, err := os.UserHomeDir(); err == nil && filepath.Clean(home) != "/" {
		hidden = append(hidden, filepath.Clean(home))
	}
	for _, path := range hidden {
		// A link, as /var/run is one to /run, shows what its target does.
		if info, err := os.Lstat(path); err == nil && info.IsDir() {
			args = append(args, "--tmpfs", path)
		}
	}
	online := os.Getenv("NIB_SANDBOX_NETWORK") == "1"
	if real, err := filepath.EvalSymlinks("/etc/resolv.conf"); err == nil && online {
		visible = append(visible, real)
	}
	for _, path := range slices.Concat(filepath.SplitList(os.Getenv("PATH")), filepath.SplitList(os.Getenv("NIB_SANDBOX_BIND")), visible) {
		if !slices.ContainsFunc(hidden, func(under string) bool { return strings.HasPrefix(path, under+"/") }) {
			continue
		}
		if _, err := os.Stat(path); err == nil {
			args = append(args, "--ro-bind", path, path)
		}
	}
	bind := "--bind"
	if readOnly {
		bind = "--ro-bind"
	}
	for _, root := range roots {
		args = append(args, bind, root, root)
	}
	if !online {
		args = append(args, "--unshare-net")
	}
	args = append(args, "--unsetenv", "DBUS_SESSION_BUS_ADDRESS", "--unsetenv", "XDG_RUNTIME_DIR", "--die-with-parent", "--chdir", dir, "--")
	return append(args, argv...), nil
}
