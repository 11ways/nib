package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// REM of a link removes the link, as rm does, wherever it leads; MV of one is refused, and edits and CP go through it.
func TestRemovingALinkLeavesTheFileItLeadsTo(t *testing.T) {
	directory, _ := filepath.EvalSymlinks(t.TempDir())
	outside, _ := filepath.EvalSymlinks(t.TempDir())
	rules, shared := filepath.Join(directory, "AGENTS.md"), filepath.Join(outside, "shared.md")
	for _, path := range []string{rules, shared} {
		if err := os.WriteFile(path, []byte("one\ntwo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, to := range map[string]string{"CLAUDE.md": "AGENTS.md", "far.md": shared, "chain.md": "CLAUDE.md"} {
		if err := os.Symlink(to, filepath.Join(directory, name)); err != nil {
			t.Skip(err)
		}
	}
	e, ctx := New(), &Context{Ctx: context.Background(), Directory: directory, Session: "s"}
	tag := func(path string) string {
		t.Helper()
		read, err := e.Read(ctx, ReadArgs{Paths: []string{path}})
		if err != nil {
			t.Fatal(err)
		}
		at := strings.Index(read.Text, "#")
		return read.Text[at+1 : at+5]
	}
	there := func(names ...string) {
		t.Helper()
		for _, name := range []string{"AGENTS.md", "CLAUDE.md", "far.md", "chain.md"} {
			_, err := os.Lstat(filepath.Join(directory, name))
			if want := strings.Contains(strings.Join(names, " "), name); (err == nil) != want {
				t.Fatalf("%s there: %v, want %v", name, err == nil, want)
			}
		}
	}
	current := tag("CLAUDE.md")
	if _, err := e.Patch(ctx, "[CLAUDE.md#0000]\nREM"); err == nil || !strings.Contains(err.Error(), "was not issued") {
		t.Fatalf("a made-up tag: %v", err)
	}
	if _, err := e.Patch(ctx, fmt.Sprintf("[CLAUDE.md#%s]\nMV docs/CLAUDE.md", current)); err == nil || !strings.Contains(err.Error(), "CLAUDE.md is a link to AGENTS.md, so MV could mean either") {
		t.Fatalf("MV of a link: %v", err)
	}
	there("AGENTS.md", "CLAUDE.md", "far.md", "chain.md")
	// The link to a link goes first, leaving the link it led through; then that one, in one patch with an edit of the file.
	if out, err := e.Patch(ctx, fmt.Sprintf("[chain.md#%s]\nREM", current)); err != nil || !strings.HasPrefix(out.Text, "Moved chain.md to the trash, a link to AGENTS.md, which stays as it is; trash restore chain.md") {
		t.Fatalf("%v %s", err, out.Text)
	}
	there("AGENTS.md", "CLAUDE.md", "far.md")
	if _, err := e.Patch(ctx, fmt.Sprintf("[AGENTS.md#%s]\nPUT 1:\n+ONE\n[CLAUDE.md#%[1]s]\nREM", current)); err != nil {
		t.Fatal(err)
	}
	there("AGENTS.md", "far.md")
	if data, _ := os.ReadFile(rules); string(data) != "ONE\ntwo\n" {
		t.Fatalf("the file holds %q", data)
	}
	if _, err := e.Patch(ctx, fmt.Sprintf("[far.md#%s]\nREM", tag("far.md"))); err != nil {
		t.Fatal(err)
	}
	there("AGENTS.md")
	if data, err := os.ReadFile(shared); err != nil || string(data) != "one\ntwo\n" {
		t.Fatalf("the file outside: %q %v", data, err)
	}
	// A file under a linked folder is no link.
	real := filepath.Join(directory, "vendor", "lib.md")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("lib\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("vendor", filepath.Join(directory, "lib")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Patch(ctx, fmt.Sprintf("[lib/lib.md#%s]\nREM", tag("lib/lib.md"))); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(real); err == nil {
		t.Fatal("the file under the linked folder stayed")
	}
}
