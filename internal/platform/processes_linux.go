//go:build linux

package platform

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// SeesProcesses says whether this system tells nib of the machine's processes, what each uses and where it works.
const SeesProcesses = true

// tick is the unit /proc counts processor time and starts in, which Linux gives programs as a hundredth of a second on every machine nib
// runs on.
const tick = time.Second / 100

// Processes are the processes nib can see now.
func Processes() []Process {
	entries, _ := os.ReadDir("/proc")
	page := int64(os.Getpagesize())
	var found []Process
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			// It ended meanwhile.
			continue
		}
		p, ok := parseStat(string(stat))
		if !ok {
			continue
		}
		p.PID = pid
		if held, err := os.ReadFile("/proc/" + entry.Name() + "/statm"); err == nil {
			// The size, what is in memory, and what of that is files' or shared, in pages.
			if pages := strings.Fields(string(held)); len(pages) > 2 {
				resident, _ := strconv.ParseInt(pages[1], 10, 64)
				shared, _ := strconv.ParseInt(pages[2], 10, 64)
				p.Memory = max(0, resident-shared) * page
			}
		}
		found = append(found, p)
	}
	return found
}

// parseStat reads a process's stat line, whose name in parentheses may hold spaces and parentheses.
func parseStat(line string) (Process, bool) {
	from, to := strings.IndexByte(line, '('), strings.LastIndexByte(line, ')')
	if from < 0 || to < from {
		return Process{}, false
	}
	// From the state on, the third field.
	fields := strings.Fields(line[to+1:])
	if len(fields) < 20 {
		return Process{}, false
	}
	ticks := func(field int) time.Duration {
		n, _ := strconv.ParseInt(fields[field-3], 10, 64)
		return time.Duration(n) * tick
	}
	return Process{Name: line[from+1 : to], CPU: ticks(14) + ticks(15), Started: ticks(22)}, true
}

// CommandLine is the words pid was started with, nil for a kernel thread, one that ended, or one that is another's to see.
func CommandLine(pid int) []string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return nil
	}
	// A program that writes its own title there leaves the rest of the space empty.
	text := strings.TrimRight(string(data), "\x00")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\x00")
}

// WorkingFolder is the folder pid works in, "" when nib cannot see it.
func WorkingFolder(pid int) string {
	folder, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(folder, " (deleted)")
}

// ReadMachine is what the whole machine does now; ok is false when the system does not tell.
func ReadMachine() (m Machine, ok bool) {
	stat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return m, false
	}
	for line := range strings.Lines(string(stat)) {
		fields := strings.Fields(line)
		if len(fields) < 8 || !strings.HasPrefix(fields[0], "cpu") {
			break
		}
		if fields[0] != "cpu" {
			m.Cores++
			continue
		}
		// User, nice, system, idle, waiting for the disk, interrupts and their rest, stolen; guests count as user time already.
		for i, field := range fields[1:min(len(fields), 9)] {
			n, _ := strconv.ParseInt(field, 10, 64)
			if i != 3 && i != 4 {
				m.CPU += time.Duration(n) * tick
			}
		}
	}
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		if fields := strings.Fields(string(data)); len(fields) > 2 {
			m.Load = strings.Join(fields[:3], " ")
		}
	}
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		seconds, _ := strconv.ParseFloat(strings.Fields(string(data) + " 0")[0], 64)
		m.Up = time.Duration(seconds * float64(time.Second))
	}
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		for line := range strings.Lines(string(data)) {
			name, value, _ := strings.Cut(line, ":")
			fields := strings.Fields(value)
			if len(fields) == 0 {
				continue
			}
			n, _ := strconv.ParseInt(fields[0], 10, 64)
			switch n *= 1024; name {
			case "MemTotal":
				m.Memory = n
			case "MemAvailable":
				m.Available = n
			case "SwapTotal":
				m.Swap = n
			case "SwapFree":
				m.SwapFree = n
			}
		}
	}
	m.WaitsForCPU, m.WaitsForDisk, m.WaitsForMemory = pressure("cpu"), pressure("io"), pressure("memory")
	return m, m.Cores > 0 && m.Memory > 0
}

// pressure is the share of the last ten seconds, of 100, in which something waited for what, 0 where the kernel does not count it.
func pressure(what string) float64 {
	data, err := os.ReadFile("/proc/pressure/" + what)
	if err != nil {
		return 0
	}
	_, after, _ := strings.Cut(string(data), "some avg10=")
	value, _, _ := strings.Cut(after, " ")
	share, _ := strconv.ParseFloat(value, 64)
	return share
}
