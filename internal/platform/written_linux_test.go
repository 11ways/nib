//go:build linux

package platform

import (
	"os"
	"os/exec"
	"testing"
)

func TestWrittenCountsWhatAProgramAndItsChildrenSendToDiskAlone(t *testing.T) {
	folder, err := os.MkdirTemp("/var/tmp", "nib-written-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	const size = 3 << 20
	written := func(folder string) int64 {
		cmd := exec.Command("sh", "-c", `dd if=/dev/zero of="$0/f" bs=1M count=3 conv=fsync 2>/dev/null; true`, folder)
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return Written(cmd.ProcessState)
	}
	if !InMemory(folder) {
		if got := written(folder); got < size || got > 2*size {
			t.Errorf("a disk: %d bytes", got)
		}
	}
	if shared, err := os.MkdirTemp("/dev/shm", "nib-written-"); err == nil && InMemory(shared) {
		t.Cleanup(func() { _ = os.RemoveAll(shared) })
		if got := written(shared); got != 0 {
			t.Errorf("memory: %d bytes", got)
		}
	}
}
