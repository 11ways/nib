package engine

import (
	"os"
	"strings"
	"testing"
)

func TestAFileThatCannotBeReadIsNamedAndKeepsNoOtherFromBeingRead(t *testing.T) {
	f := newFixture(t)
	f.put("a.txt", "one\ntwo\n")
	f.put("blob.bin", "\x00\x01\x02")
	f.put("latin.txt", "caf\xe9\n")
	f.put("shut.txt", "x\n")
	if err := os.Chmod(f.path("shut.txt"), 0); err != nil {
		t.Fatal(err)
	}
	problems := map[string]string{
		"blob.bin":     "[blob.bin: Binary files are not supported]",
		"latin.txt":    "[latin.txt: The encoded data was not valid for encoding utf-8]",
		"a.txt:9":      "[a.txt:9: Line 9 is beyond the end of the file (2 lines)]",
		"a.txt:3-1":    "[Range 3-1 in a.txt:3-1 is reversed]",
		"a.txt#ABCD:1": "[a.txt#ABCD:1: path#TAG shows what changed since that tag, so it takes no line selector, info or plain]",
		"gone.txt":     "[gone.txt does not exist]",
	}
	if os.Getuid() != 0 {
		problems["shut.txt"] = "[shut.txt: permission denied]"
	}
	for path, note := range problems {
		result, err := f.engine.Read(f.ctx, ReadArgs{Paths: []string{"a.txt:1", path, "a.txt:2"}})
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if !strings.Contains(result.Text, "\n1:one\n") || !strings.Contains(result.Text, "\n2:two\n") || !strings.Contains(result.Text, note) {
			t.Errorf("%s:\n%s", path, result.Text)
		}
		if _, err := f.engine.Read(f.ctx, ReadArgs{Paths: []string{path}}); err == nil || "["+err.Error()+"]" != note {
			t.Errorf("%s alone: %v, want %s", path, err, note)
		}
	}
}

func TestAGrepPathThatSaysNothingKeepsNoOtherFromBeingSearched(t *testing.T) {
	f := newFixture(t)
	f.put("src/a.txt", "one\ntwo\n")
	for path, note := range map[string]string{
		"src/a.txt:3-1": "[Range 3-1 in src/a.txt:3-1 is reversed; searched the other paths]",
		"src:1-2":       "[src:1-2: line selectors need a file, not a directory; searched the other paths]",
		"src/a.txt:foo": "[src/a.txt:foo: grep takes line ranges after a path, not a symbol; read the symbol, or grep its file; searched the other paths]",
	} {
		if text := f.grep(GrepArgs{Pattern: "two", Paths: []string{path, "src"}}); !strings.HasPrefix(text, note+"\n\n") || !strings.Contains(text, "*2:two") {
			t.Errorf("%s:\n%s", path, text)
		}
		if _, err := f.engine.Grep(f.ctx, GrepArgs{Pattern: "two", Paths: []string{path}}); err == nil {
			t.Errorf("%s alone: no error", path)
		}
	}
}
