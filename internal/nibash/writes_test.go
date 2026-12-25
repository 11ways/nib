package nibash

import (
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/11ways/nib/internal/platform"
	"github.com/11ways/nib/internal/server"
)

// diskFolder is a folder whose files are on a disk, as the temporary folder's may be in memory.
func diskFolder(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("only Linux counts what a program writes to disk")
	}
	folder := t.TempDir()
	if platform.InMemory(folder) {
		var err error
		if folder, err = os.MkdirTemp("/var/tmp", "nib-writes-"); err != nil {
			t.Skip(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(folder) })
		if platform.InMemory(folder) {
			t.Skip("no folder on a disk")
		}
	}
	return folder
}

// aboutMegabytes is text with its amounts in whole megabytes.
func aboutMegabytes(text string) string {
	return regexp.MustCompile(`(\d)\.\d+M\b`).ReplaceAllString(text, "${1}M")
}

func TestACallThatWritesALotToDiskSaysSo(t *testing.T) {
	folder := diskFolder(t)
	f := newFixture(t, nil)
	f.shell.Counting(1 << 40)
	f.shell.writes.told = 3 << 20
	write := func(name string, megabytes int) string {
		return fmt.Sprintf("dd if=/dev/zero of=%s/%s bs=1M count=%d conv=fsync 2>/dev/null", folder, name, megabytes)
	}
	// The filesystem's own records of the files come on top of what a program writes.
	run := func(command string) string { return aboutMegabytes(f.run(command)) }
	expect(t, run(write("little", 2)), "(no output)")
	// The child of a program that waits for it counts too.
	expect(t, run("sh -c '"+write("much", 4)+"; true'"),
		"[this call's programs wrote 4M to disk, this session's 6M in the last 24 hours; that wears the disk, so write what is not kept to memory (/dev/shm) or not at all]")

	// A job's writes are told where its end is.
	f.run(write("job", 5) + " &")
	for _, j := range f.shell.session("session").jobs.all() {
		<-j.done
	}
	if got := run("true"); !strings.Contains(got, "[job %1 finished, exit 0;") || !strings.Contains(got, "\n[job %1's programs wrote 5M to disk, this session's 11M in ") {
		t.Errorf("the next call's report: %s", got)
	}
	if got := run(write("waited", 5) + " & wait %2"); strings.Count(got, "[job %2's programs wrote 5M to disk, ") != 1 {
		t.Errorf("a wait's: %s", got)
	}
	var pushed string
	told := make(chan bool)
	f.call(server.ShellCall{Command: write("pushed", 5), Background: true, Push: func(content string, _ map[string]string) error {
		pushed = aboutMegabytes(content)
		close(told)
		return nil
	}})
	<-told
	if !strings.Contains(pushed, "\n[job %3's programs wrote 5M to disk, this session's 21M in ") {
		t.Errorf("a push: %s", pushed)
	}

	f.shell.Counting(0)
	expect(t, run(write("uncounted", 5)), "(no output)")
}

func TestAnAlertTellsOfASessionThatWearsTheDiskOnceForEachDoubling(t *testing.T) {
	s := New(nil, false).Counting(100 << 30)
	now := time.Unix(1_800_000_000, 0)
	s.writes.now = func() time.Time { return now }
	for _, step := range []struct {
		later  time.Duration
		writer string
		wrote  int64
		id     string
		text   string
	}{
		{0, "python3 a.py", 60, "", ""},
		{time.Hour, "make all", 39, "", ""},
		{time.Hour, "cp", 1, "writes:1", "this session's programs wrote 100G to disk in the last 24 hours, most of it by python3 a.py 60G, make all 39G, cp 1G"},
		{time.Hour, "tar", 2, "writes:1", "this session's programs wrote 102G to disk in the last 24 hours, most of it by python3 a.py 60G, make all 39G, tar 2G"},
		{time.Hour, "make all", 100, "writes:2", "this session's programs wrote 202G to disk in the last 24 hours, most of it by make all 139G, python3 a.py 60G, tar 2G"},
		// What the first hours wrote is a day old: the alert stands at its level, so nobody is told of the first one again.
		{21 * time.Hour, "cp", 1, "writes:2", "this session's programs wrote 104G to disk in the last 24 hours, most of it by make all 100G, cp 2G, tar 2G"},
		{24 * time.Hour, "cp", 1, "", ""},
	} {
		now = now.Add(step.later)
		s.writes.add(step.writer, step.wrote<<30)
		var id, text string
		if alerts := s.alerts(now); len(alerts) > 0 {
			id, text = alerts[0].ID, alerts[0].Text
		}
		if id != step.id || text != step.text {
			t.Errorf("after %s wrote %dG: %q %q, want %q %q", step.writer, step.wrote, id, text, step.id, step.text)
		}
	}
}

func TestWriterNameIsTheProgramAndWhatItRuns(t *testing.T) {
	for command, want := range map[string]string{
		"dd":                                    "dd",
		"/usr/bin/python3 preview/test_look.py": "python3 preview/test_look.py",
		"python3 -c x":                          "python3",
		"timeout -k 5 600 nice -n 5 ./gradlew":  "gradlew",
		"env A=b make all":                      "make all",
		"nice":                                  "nice",
		"curl https://me:secret@host/file":      "curl",
		"bash " + strings.Repeat("x", 60):       "bash " + strings.Repeat("x", writerWidth-6) + "…",
	} {
		if got := writerName(strings.Fields(command)); got != want {
			t.Errorf("%s: %q, want %q", command, got, want)
		}
	}
}
