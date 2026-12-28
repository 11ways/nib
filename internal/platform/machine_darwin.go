//go:build darwin

package platform

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// pressureCritical is the memory pressure at which programs take memory faster than swapping frees it; at the one below, 2, macOS swaps
	// and all still works at its usual speed.
	pressureCritical = 4
	// hostLoadInfo asks mach for the load averages of 5, 30 and 60 seconds, in thousandths, and for three numbers nib does not use.
	hostLoadInfo, hostLoadWords, hostLoadScale = 1, 6, 1000
)

// ReadMachine tells the load and whether memory ran out, all that nib asks of macOS; ok is false when the system does not tell. The load counts
// only what runs or could, not what waits for the disk or for swapped memory, as Linux's does.
func ReadMachine() (m Machine, ok bool) {
	// Three averages, and after four empty bytes the number that stands for 1 in them.
	raw, err := unix.SysctlRaw("vm.loadavg")
	if err != nil || len(raw) != 24 {
		return m, false
	}
	scale := float64(binary.NativeEndian.Uint64(raw[16:]))
	if scale == 0 {
		return m, false
	}
	average := func(i int) float64 { return float64(binary.NativeEndian.Uint32(raw[4*i:])) / scale }
	m.Cores, m.Load, m.LoadNow = runtime.NumCPU(), fmt.Sprintf("%.2f %.2f %.2f", average(0), average(1), average(2)), loadNow()
	if level, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level"); err == nil {
		m.MemoryOut = level >= pressureCritical
	}
	return m, true
}

// loadNow is the load of the last five seconds, which only mach tells, 0 when it does not.
func loadNow() float64 {
	var averages [hostLoadWords]uint32
	words := uint32(len(averages))
	failed, _, _ := syscall_syscall6(libc_host_statistics_trampoline_addr, machHost(), hostLoadInfo, uintptr(unsafe.Pointer(&averages)), uintptr(unsafe.Pointer(&words)), 0, 0)
	if int32(failed) != 0 {
		return 0
	}
	return float64(averages[0]) / hostLoadScale
}

// machHost is the port that answers for the machine, asked for once, as each asking adds a reference to it.
var machHost = sync.OnceValue(func() uintptr {
	port, _, _ := syscall_syscall6(libc_mach_host_self_trampoline_addr, 0, 0, 0, 0, 0, 0)
	return port
})

// The two calls go to libSystem as golang.org/x/sys/unix makes its own, without cgo; machine_darwin.s has their addresses.

//go:linkname syscall_syscall6 syscall.syscall6
func syscall_syscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)

var libc_mach_host_self_trampoline_addr, libc_host_statistics_trampoline_addr uintptr

//go:cgo_import_dynamic libc_mach_host_self mach_host_self "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic libc_host_statistics host_statistics "/usr/lib/libSystem.B.dylib"
