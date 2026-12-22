package statelog

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type event struct {
	N   int    `json:"n"`
	Pad string `json:"pad,omitempty"`
}

func kept(e event) bool { return e.N > 0 }

// ns are the numbers of events.
func ns(events []event) string {
	var out []string
	for _, e := range events {
		out = append(out, fmt.Sprint(e.N))
	}
	return strings.Join(out, " ")
}

func TestALogRollsOverPastItsLimitAndReadsAsOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "log.jsonl")
	if events, err := Read(path, kept); len(events) != 0 || err != nil {
		t.Fatalf("no log: %v %v", events, err)
	}
	pad := strings.Repeat("x", 100)
	for n := 1; n <= 7; n++ {
		Append(path, 250, event{n, pad})
	}
	// Three lines pass 250 bytes, so the log holds the lines since the last roll and the three before it.
	events, err := Read(path, kept)
	if got := ns(events); got != "4 5 6 7" || err != nil {
		t.Fatalf("read %q %v", got, err)
	}
	if size := Size(path); size != 4*int64(len(`{"n":1,"pad":""}`)+len(pad)+1) {
		t.Errorf("size %d", size)
	}
	for _, name := range []string{path, path + ".1"} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s must be the user's own: %v %v", name, info, err)
		}
	}
	line := Size(path) / 4
	for size, want := range map[int64]string{line: "7", line + 5: "7", 2*line + 5: "6 7", 3 * line: "5 6 7", 100 * line: "4 5 6 7"} {
		if got := ns(Tail(path, size, kept)); got != want {
			t.Errorf("the last %d bytes hold %q, want %q", size, got, want)
		}
	}
	// What is no event is passed over.
	if err := os.WriteFile(path, []byte("not json\n{\"n\":0}\n{\"n\":8}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if events, _ := Read(path, kept); ns(events) != "4 5 6 8" {
		t.Errorf("read %q", ns(events))
	}
	Append(filepath.Join(path, "below a file"), 250, event{N: 1})
	Append("", 250, event{N: 1})
}

func TestARollThatAnotherProcessWasFirstToLosesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.jsonl")
	pad := strings.Repeat("x", 300)
	Append(path, 250, event{1, pad})
	// Another process rolled the full log and began a new one after this one looked.
	Append(path, 250, event{N: 2})
	roll(path, 250)
	if events, err := Read(path, kept); ns(events) != "1 2" || err != nil {
		t.Fatalf("read %q %v", ns(events), err)
	}
	if left, _ := filepath.Glob(path + ".roll-*"); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestAppendsAtOnceKeepEveryLineWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.jsonl")
	var wait sync.WaitGroup
	for n := range 50 {
		wait.Go(func() { Append(path, 1<<20, event{n + 1, strings.Repeat("y", 2000)}) })
	}
	wait.Wait()
	if events, err := Read(path, kept); len(events) != 50 || err != nil {
		t.Fatalf("%d events, %v", len(events), err)
	}
}

func TestPathIsTheStateFolderUnlessTurnedOffOrNamed(t *testing.T) {
	for value, want := range map[string]string{"": filepath.Join("/s", "nib", "log.jsonl"), "off": "", "/x/log.jsonl": "/x/log.jsonl"} {
		getenv := func(name string) string { return map[string]string{"XDG_STATE_HOME": "/s", "NIB_LOG": value}[name] }
		if got := Path(getenv, "NIB_LOG", "log.jsonl"); got != want {
			t.Errorf("%q: %q, want %q", value, got, want)
		}
	}
}
