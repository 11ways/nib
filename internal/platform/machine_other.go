//go:build !linux && !darwin

package platform

// ReadMachine tells nothing.
func ReadMachine() (Machine, bool) { return Machine{}, false }
