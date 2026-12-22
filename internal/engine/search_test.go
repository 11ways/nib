package engine

import (
	"os"
	"strings"
	"testing"
)

func (f *fixture) grep(args GrepArgs) string {
	f.t.Helper()
	result, err := f.engine.Grep(f.ctx, args)
	if err != nil {
		f.t.Fatal(err)
	}
	return result.Text
}

// ripgrep leaves a file it meets in a folder at its first NUL byte without a word: text with a stray one is searched whole all the same,
// and a binary file that matches is named.
func TestGrepFindsWhatStandsPastANULByte(t *testing.T) {
	f := newFixture(t)
	f.put("a.log", "start\n\x00\nneedle one\nneedle two\n")
	f.put("b.log", "needle zero\n\x00\x00\x00\x00needle one\nneedle two\n")
	f.put("data.bin", strings.Repeat("\x00\x01a", 3000)+"\nneedle\n")
	text := f.grep(GrepArgs{Pattern: "needle"})
	for _, want := range []string{
		"5 matches in 2 files", "[a.log] (not anchorable)", "*3:needle one\n*4:needle two", "*1:needle zero", "*3:needle two",
		"[1 binary file matches too, past a NUL byte where a search of a folder stops: data.bin; name a file in paths to search all of it]",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	if text := f.grep(GrepArgs{Pattern: "needle", Paths: []string{"data.bin"}}); !strings.Contains(text, "1 matches in 1 files") || !strings.Contains(text, "*2:needle") {
		t.Errorf("a named file:\n%s", text)
	}
	for mode, want := range map[string]string{"files": "a.log\nb.log", "count": "2 a.log\n3 b.log"} {
		if text := f.grep(GrepArgs{Pattern: "needle", Mode: mode}); !strings.Contains(text, want) || !strings.Contains(text, "data.bin") {
			t.Errorf("%s:\n%s", mode, text)
		}
	}
	if err := os.Remove(f.path("a.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.path("b.log")); err != nil {
		t.Fatal(err)
	}
	if text := f.grep(GrepArgs{Pattern: "needle"}); !strings.HasPrefix(text, "No matches found\n\n[1 binary file matches too") {
		t.Errorf("only a binary file:\n%s", text)
	}
}

func TestGrepAndFindSayWhatTheyCouldNotRead(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	f := newFixture(t)
	f.put("open.txt", "needle\n")
	f.put("shut.txt", "needle\n")
	f.put("shut/in.txt", "needle\n")
	for name, mode := range map[string]os.FileMode{"shut.txt": 0, "shut": 0} {
		if err := os.Chmod(f.path(name), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { os.Chmod(f.path("shut"), 0o755) })
	const both = "[ripgrep could not search 2 paths: shut.txt: Permission denied, shut: Permission denied]"
	if text := f.grep(GrepArgs{Pattern: "needle"}); !strings.Contains(text, "*1:needle") || !strings.Contains(text, both) {
		t.Errorf("with a match:\n%s", text)
	}
	if text := f.grep(GrepArgs{Pattern: "nowhere"}); text != "No matches found\n\n"+both {
		t.Errorf("without one:\n%s", text)
	}
	found, err := f.engine.Find(f.ctx, FindArgs{})
	if err != nil || !strings.Contains(found.Text, "open.txt") || !strings.Contains(found.Text, "[ripgrep could not search 1 path: shut: Permission denied]") {
		t.Errorf("find: %v\n%s", err, found.Text)
	}
}

func TestAWideGlobLeavesTheGitFolderOut(t *testing.T) {
	f := newFixture(t)
	f.put(".git/HEAD", "ref: refs/heads/needle\n")
	f.put(".git/config", "needle\n")
	f.put(".env", "needle\n")
	f.put("a.txt", "needle\n")
	for _, glob := range []string{"*", "**", ".*", "**/*"} {
		text := f.grep(GrepArgs{Pattern: "needle", Glob: []string{glob}})
		found, err := f.engine.Find(f.ctx, FindArgs{Glob: []string{glob}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, ".git/") || strings.Contains(found.Text, ".git/") || !strings.Contains(text, ".env") {
			t.Errorf("glob %s:\n%s\n%s", glob, text, found.Text)
		}
	}
	// Asked for by name it is searched.
	if text := f.grep(GrepArgs{Pattern: "needle", Glob: []string{".git/**"}}); !strings.Contains(text, ".git/config") || strings.Contains(text, "a.txt") {
		t.Errorf("glob .git/**:\n%s", text)
	}
}
