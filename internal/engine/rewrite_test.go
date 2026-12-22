package engine

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// TestRewriteReplacesAPlainFileAndLeavesAnyOtherAlone edits files in place as a program would.
func TestRewriteReplacesAPlainFileAndLeavesAnyOtherAlone(t *testing.T) {
	f := newFixture(t)
	for name, content := range map[string]string{"a.txt": "\xef\xbb\xbfone\r\ntwo", "bin": "one\x00", "latin1": "caf\xe9", "named": "one\n", "linked": "one\n", "big": strings.Repeat("x", TextLimit+1)} {
		f.put(name, content)
	}
	if err := os.Chmod(f.path("a.txt"), 0o640); err != nil {
		t.Fatal(err)
	}
	upper := func(text string) (string, error) { return strings.ToUpper(text), nil }
	was, err := f.engine.Rewrite(f.ctx, f.path("a.txt"), upper)
	if err != nil || f.get("a.txt") != "\xef\xbb\xbfONE\r\nTWO" {
		t.Fatalf("%v, %q", err, f.get("a.txt"))
	}
	if info, err := os.Stat(f.path("a.txt")); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("the mode became %v, %v", info.Mode(), err)
	}
	// The version it read can be asked about, though no line of it was shown.
	if versions := f.engine.Store.Versions(f.ctx.Session, f.path("a.txt")); len(versions) != 1 || versions[0].Tag != was || len(versions[0].Seen) != 0 {
		t.Errorf("versions held: %d, was %s", len(versions), was)
	}
	if err := os.Link(f.path("named"), f.path("other")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink("linked", f.path("link")); err != nil {
		t.Skip(err)
	}
	for _, name := range []string{"bin", "latin1", "named", "link", "big", "."} {
		if _, err := f.engine.Rewrite(f.ctx, f.path(name), upper); !errors.Is(err, ErrNotPlain) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := f.engine.Rewrite(f.ctx, f.path("missing"), upper); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
	// A change that fails, and a file written meanwhile, leave what is there.
	failed := errors.New("failed")
	if _, err := f.engine.Rewrite(f.ctx, f.path("linked"), func(string) (string, error) { return "", failed }); !errors.Is(err, failed) {
		t.Errorf("a failed change: %v", err)
	}
	if _, err := f.engine.Rewrite(f.ctx, f.path("linked"), func(string) (string, error) { f.put("linked", "someone else's\n"); return "mine\n", nil }); err == nil {
		t.Error("a file written meanwhile was replaced")
	}
	if f.get("linked") != "someone else's\n" || f.get("named") != "one\n" {
		t.Errorf("left with %q and %q", f.get("linked"), f.get("named"))
	}
	entries, _ := os.ReadDir(f.directory)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".nib-") {
			t.Errorf("a stage stayed: %s", entry.Name())
		}
	}
}
