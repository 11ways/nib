//go:build !linux

package platform

// SeesProcesses is false: only Linux tells nib what each process of the machine uses and where it works.
const SeesProcesses = false

// Processes finds none.
func Processes() []Process { return nil }

// CommandLine knows none.
func CommandLine(int) []string { return nil }

// WorkingFolder knows none.
func WorkingFolder(int) string { return "" }

// ReadMachine tells nothing.
func ReadMachine() (Machine, bool) { return Machine{}, false }
