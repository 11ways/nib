//go:build !linux

package platform

import "os"

// Written is 0: only Linux counts the bytes a program sent to disk; others count its writes, of any size.
func Written(*os.ProcessState) int64 { return 0 }
