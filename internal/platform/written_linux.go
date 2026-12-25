//go:build linux

package platform

import (
	"os"
	"syscall"
)

// Written is how many bytes an ended program sent to disk, with the children it waited for, as Linux counts them: what it wrote to a
// filesystem in memory is not in it, nor what a filesystem writes besides, as btrfs does for every change.
func Written(state *os.ProcessState) int64 {
	if usage, ok := state.SysUsage().(*syscall.Rusage); ok && usage != nil {
		// Linux gives blocks of 512 bytes, whatever the disk's are.
		return int64(usage.Oublock) * 512
	}
	return 0
}
