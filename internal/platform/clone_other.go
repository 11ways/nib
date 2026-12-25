//go:build !linux

package platform

import (
	"errors"
	"os"
)

// MayClone is false: only on Linux does nib have files share their data on disk.
func MayClone(string) bool { return false }

// Clone always fails.
func Clone(_, _ *os.File) error { return errors.ErrUnsupported }

// ReadAhead does nothing.
func ReadAhead(*os.File) {}
