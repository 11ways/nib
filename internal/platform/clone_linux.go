//go:build linux

package platform

import (
	"os"

	"golang.org/x/sys/unix"
)

// MayClone says whether the filesystem holding dir is one whose files can share their data on disk. Some of these can only when they were made
// so, and two of them never between each other: Clone tells.
func MayClone(dir string) bool {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil {
		return false
	}
	switch uint32(st.Type) {
	case unix.BTRFS_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.BCACHEFS_SUPER_MAGIC, unix.OCFS2_SUPER_MAGIC:
		return true
	}
	return false
}

// Clone makes target, a new file open for writing, hold what source does by sharing its data on disk (a reflink), until either is written to.
func Clone(target, source *os.File) error {
	return unix.IoctlFileClone(int(target.Fd()), int(source.Fd()))
}

// ReadAhead has the kernel read file into memory without waiting for it, for a program that is to read it soon.
func ReadAhead(file *os.File) { _ = unix.Fadvise(int(file.Fd()), 0, 0, unix.FADV_WILLNEED) }
