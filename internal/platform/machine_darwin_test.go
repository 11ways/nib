package platform

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAMacTellsItsLoadAndWhetherItsMemoryRanOut(t *testing.T) {
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
		}
	}()
	sysctl := func(name string) string {
		out, err := exec.Command("/usr/sbin/sysctl", "-n", name).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Trim(string(out), "{ }\n")
	}
	// The averages change every five seconds, so between the two askings now and then too.
	for began := time.Now(); ; time.Sleep(100 * time.Millisecond) {
		m, ok := ReadMachine()
		load, out := sysctl("vm.loadavg"), sysctl("kern.memorystatus_vm_pressure_level") == "4"
		if ok && m.Cores == runtime.NumCPU() && m.Load == load && m.MemoryOut == out && m.LoadNow > 0.1 && m.LoadNow < 10_000 {
			return
		}
		if time.Since(began) > 20*time.Second {
			t.Fatalf("got %+v, %v; sysctl says load %s, memory out %v", m, ok, load, out)
		}
	}
}
