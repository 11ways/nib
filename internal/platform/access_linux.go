//go:build linux

package platform

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// accessList is the extended attribute a POSIX access control list is kept in.
const accessList = "system.posix_acl_access"

// CopyAccess gives to the access control list from has, or none when it has none: a file made in a folder with a default list starts with
// that one. The mode's group bits are such a list's mask, so a file given the bits without the list would let its group do what only a
// named user may.
func CopyAccess(from, to *os.File) error {
	list, err := readAccess(from)
	if err != nil {
		return err
	}
	conn, err := to.SyscallConn()
	if err != nil {
		return err
	}
	failed := error(nil)
	if err := conn.Control(func(fd uintptr) {
		if list == nil {
			failed = unix.Fremovexattr(int(fd), accessList)
		} else {
			failed = unix.Fsetxattr(int(fd), accessList, list, 0)
		}
	}); err != nil {
		return err
	}
	if list == nil && noList(failed) {
		return nil
	}
	return failed
}

// readAccess is file's list as the kernel gives it, nil for none.
func readAccess(file *os.File) ([]byte, error) {
	conn, err := file.SyscallConn()
	if err != nil {
		return nil, err
	}
	var list []byte
	failed := error(nil)
	if err := conn.Control(func(fd uintptr) {
		for {
			size, err := unix.Fgetxattr(int(fd), accessList, nil)
			if err != nil || size == 0 {
				failed = err
				return
			}
			list = make([]byte, size)
			size, err = unix.Fgetxattr(int(fd), accessList, list)
			// A list that grew between the two calls is read again.
			if errors.Is(err, unix.ERANGE) {
				continue
			}
			list, failed = list[:max(size, 0)], err
			return
		}
	}); err != nil {
		return nil, err
	}
	if noList(failed) {
		return nil, nil
	}
	if failed != nil || len(list) == 0 {
		return nil, failed
	}
	return list, nil
}

// noList says whether err means the file has no list, or its filesystem keeps none.
func noList(err error) bool { return errors.Is(err, unix.ENODATA) || errors.Is(err, unix.EOPNOTSUPP) }
