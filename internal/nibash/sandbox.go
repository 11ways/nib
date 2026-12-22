package nibash

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// sandboxed wraps a real program in bwrap (see Confined), with the logs of nib's it is given, which are in a folder the sandbox hides, readable.
// through is set when argv runs the program through nib's own binary (ignoringArgv), which the sandbox then holds too.
func (c *call) sandboxed(dir string, argv []string, through bool) ([]string, error) {
	var visible []string
	for _, arg := range argv[1:] {
		if strings.HasPrefix(arg, c.logs.path+string(filepath.Separator)) && filepath.Clean(arg) == arg {
			if info, err := os.Lstat(arg); err == nil && info.Mode().IsRegular() {
				visible = append(visible, arg)
			}
		}
	}
	args, err := c.tools.Confined(dir, argv, false, visible...)
	if err != nil || !through {
		return args, err
	}
	return slices.Insert(args, slices.Index(args, "--unsetenv"), "--ro-bind", argv[0], argv[0]), nil
}

// devices are the files of /dev the shell opens in the sandbox: the others, as those in /dev/shm, are the system's.
var devices = []string{"/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom", "/dev/tty", "/dev/stdin", "/dev/stdout", "/dev/stderr"}

func isDevice(path string) bool {
	return slices.Contains(devices, path) || strings.HasPrefix(path, "/dev/fd/") || strings.HasPrefix(path, "/proc/self/fd/")
}
