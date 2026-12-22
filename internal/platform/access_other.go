//go:build !linux

package platform

import "os"

// CopyAccess does nothing: only Linux gives access control lists to a program without the C library, so elsewhere a replaced file keeps its
// owner and mode alone.
func CopyAccess(_, _ *os.File) error { return nil }
