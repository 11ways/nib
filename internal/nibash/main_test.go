package nibash

import (
	"os"
	"testing"
	"time"

	"github.com/11ways/nib/internal/trash"
)

// waits, set in the environment of this test binary, makes it a process that only waits, or uses a core ("spins"), so a test can give a
// process any command line.
const waits = "NIB_TEST_WAITS"

func TestMain(m *testing.M) {
	if how := os.Getenv(waits); how != "" {
		for began := time.Now(); time.Since(began) < time.Minute; {
			if how != "spins" {
				time.Sleep(time.Second)
			}
		}
		return
	}
	cleanup := trash.Isolated()
	status := m.Run()
	cleanup()
	os.Exit(status)
}
