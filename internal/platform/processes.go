package platform

import "time"

// Process is a process of the machine as the system tells of it.
type Process struct {
	PID int
	// Name is the kernel's short name for it, all there is of one without a command line.
	Name string
	// CPU is the processor time it used so far, and Started how long after the system it began.
	CPU, Started time.Duration
	// Memory is what it holds of its own in bytes, without files' pages and what it shares with others.
	Memory int64
}

// Machine is what the whole machine does.
type Machine struct {
	Cores int
	// Load is the three load averages, and CPU the processor time all cores were busy since the system started, Up ago.
	Load    string
	CPU, Up time.Duration
	// LoadNow is the load of the last five seconds, 0 where the system does not tell it.
	LoadNow float64
	// Memory and Swap are in bytes; Available is what programs can still get without swapping.
	Memory, Available, Swap, SwapFree int64
	// WaitsForCPU, WaitsForDisk and WaitsForMemory are the shares of the last ten seconds, of 100, in which some program waited for them.
	WaitsForCPU, WaitsForDisk, WaitsForMemory float64
	// MemoryOut says that the system itself finds hardly any memory left, false where it judges nothing.
	MemoryOut bool
}
