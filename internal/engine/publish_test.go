package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// flaky is cancelled once its Err was asked left times, as a client's cancel lands at any moment of a call.
type flaky struct {
	context.Context
	left int
}

func (c *flaky) Err() error {
	if c.left--; c.left < 0 {
		return context.Canceled
	}
	return nil
}

// left are the files nib leaves behind in a folder: its stages, none of which may outlive a call.
func (f *fixture) left() []string {
	f.t.Helper()
	var found []string
	err := filepath.Walk(f.directory, func(path string, _ os.FileInfo, err error) error {
		if strings.HasPrefix(filepath.Base(path), ".nib-") {
			found = append(found, path)
		}
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return found
}

func TestACancelledPatchWritesEveryFileOrNone(t *testing.T) {
	landed, kept := 0, 0
	for checks := 0; checks < 80; checks += 2 {
		f := newFixture(t)
		patch := "*** Add File: new/d.txt\n+A\n"
		for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
			f.put(name, "a\n")
			_, tag := f.read(name)
			patch += "[" + name + "#" + tag + "]\nPUT 1:\n+A\n"
		}
		f.put("gone.txt", "a\n")
		_, tag := f.read("gone.txt")
		patch += "[gone.txt#" + tag + "]\nREM"
		f.ctx.Ctx = &flaky{context.Background(), checks}
		_, err := f.engine.Patch(f.ctx, patch)
		state := f.get("new/d.txt") + f.get("a.txt") + f.get("b.txt") + f.get("c.txt") + f.get("gone.txt")
		switch {
		case err == nil && state == "A\nA\nA\nA\nmissing":
			landed++
		case err != nil && state == "missinga\na\na\na\n":
			kept++
			if _, err := os.Stat(f.path("new")); err == nil {
				t.Errorf("cancelled after %d checks, the patch left the folder it made", checks)
			}
		default:
			t.Errorf("cancelled after %d checks: %q, %v", checks, state, err)
		}
		if left := f.left(); left != nil {
			t.Errorf("cancelled after %d checks: %v left", checks, left)
		}
	}
	if landed == 0 || kept == 0 {
		t.Fatalf("%d patches landed, %d did not: the checks do not span the call", landed, kept)
	}
}

func TestAPatchThatCannotWriteOneFileWritesNone(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes in any folder")
	}
	for name, last := range map[string]string{"edit": "PUT 1:\n+B", "delete": "REM", "move out": "MV out/b.txt", "move in": "MV locked/c.txt"} {
		f := newFixture(t)
		f.put("a.txt", "a\n")
		f.put("locked/b.txt", "b\n")
		f.put("open/b.txt", "b\n")
		_, a := f.read("a.txt")
		_, b := f.read("locked/b.txt")
		if err := os.Chmod(f.path("locked"), 0o555); err != nil {
			t.Fatal(err)
		}
		from := "locked/b.txt"
		if name == "move in" {
			from = "open/b.txt"
			f.read(from)
		}
		message := f.refused("[a.txt#" + a + "]\nPUT 1:\n+A\n[" + from + "#" + b + "]\n" + last)
		if err := os.Chmod(f.path("locked"), 0o755); err != nil {
			t.Fatal(err)
		}
		if f.get("a.txt") != "a\n" || f.get(from) != "b\n" || f.get("out/b.txt") != "missing" || f.get("locked/c.txt") != "missing" || f.left() != nil {
			t.Errorf("%s: a %q, %s %q, out %q, left %v", name, f.get("a.txt"), from, f.get(from), f.get("out/b.txt"), f.left())
		}
		if !strings.Contains(message, "permission denied") || !strings.Contains(message, "locked") || !strings.Contains(message, "othing was written") {
			t.Errorf("%s: %s", name, message)
		}
	}
}

// What fails once files have landed, as when another program takes a name at the last moment, says what did and gives its new tags.
func TestAPatchThatLandsInPartGivesTheTagsOfWhatLanded(t *testing.T) {
	f := newFixture(t)
	f.put("a.txt", "a\nb\n")
	_, a := f.read("a.txt")
	_, tag := f.read("a.txt")
	f.engine.landing = func(path string) {
		if filepath.Base(path) == "z.txt" {
			f.put("z.txt", "theirs\n")
		}
	}
	message := f.refused("[a.txt#" + a + "]\nPUT 1:\n+A\n*** Add File: z.txt\n+z")
	next := f.tag(message)
	if next == tag || !strings.Contains(message, "a.txt was written") || !strings.Contains(message, "z.txt was not") {
		t.Fatal(message)
	}
	if f.get("z.txt") != "theirs\n" {
		t.Fatalf("z.txt holds %q", f.get("z.txt"))
	}
	f.engine.landing = nil
	if _, err := f.engine.Patch(f.ctx, "[a.txt#"+next+"]\nPUT 1:\n+AA"); err != nil {
		t.Fatal(err)
	}
}

func TestNoFolderIsMadeForAWriteTheUserRefuses(t *testing.T) {
	f := newFixture(t)
	outside, _ := filepath.EvalSymlinks(t.TempDir())
	if err := os.Symlink(outside, f.path("link")); err != nil {
		t.Skip(err)
	}
	var asked []string
	declined := errors.New("the user declined")
	f.ctx.Authorize = func(_ context.Context, canonical, action string) error {
		if entries, _ := os.ReadDir(outside); len(entries) > 0 {
			t.Errorf("asked to %s %s with %s made already", action, canonical, entries[0].Name())
		}
		asked = append(asked, canonical)
		return declined
	}
	if _, err := f.engine.Write(f.ctx, "link/new/deep/f.txt", "x\n", ""); !errors.Is(err, declined) {
		t.Fatal(err)
	}
	if want := filepath.Join(outside, "new", "deep", "f.txt"); len(asked) != 1 || asked[0] != want {
		t.Fatalf("asked about %v, want %s", asked, want)
	}
	f.put("a.txt", "a\n")
	_, tag := f.read("a.txt")
	if _, err := f.engine.Patch(f.ctx, "[a.txt#"+tag+"]\nMV link/new/a.txt"); !errors.Is(err, declined) {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) > 0 {
		t.Fatalf("%s was made", entries[0].Name())
	}
	// Allowed, it is asked about once.
	asked = nil
	f.ctx.Authorize = func(_ context.Context, canonical, _ string) error { asked = append(asked, canonical); return nil }
	if _, err := f.engine.Write(f.ctx, "link/new/deep/f.txt", "x\n", ""); err != nil || len(asked) != 1 {
		t.Fatalf("%v, asked %v", err, asked)
	}
}

func TestARefusedPatchLeavesNoFolderBehind(t *testing.T) {
	f := newFixture(t)
	f.put("a.txt", "a\n")
	f.put("kept/b.txt", "b\n")
	f.refused("*** Add File: x/y/z.txt\n+z\n*** Add File: kept/w/z.txt\n+z\n[a.txt#0000]\nCUT 1")
	for _, name := range []string{"x", "kept/w"} {
		if _, err := os.Stat(f.path(name)); err == nil {
			t.Errorf("%s stayed", name)
		}
	}
	if f.get("kept/b.txt") != "b\n" {
		t.Error("a folder that was there went")
	}
}
