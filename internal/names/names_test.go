package names

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func touch(t *testing.T, path string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestJvmSourceRootsAreNamedByModuleAndSet(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	isUser = func(name string) bool { return name == "root" }
	t.Cleanup(func() { isUser = func(string) bool { return false } })
	touch(t, filepath.Join(base, "zenit/src/server/java/be/elevenways/zenit/server/Foo.java"))
	touch(t, filepath.Join(base, "zenit/src/server/java/be/elevenways/zenit/server/orm/Bar.java"))
	touch(t, filepath.Join(base, "protoblast/src/main/java/be/elevenways/protoblast/A.java"))
	// Too short a prefix to be worth a name.
	touch(t, filepath.Join(base, "x/src/main/java/A.java"))
	// Build output is never walked.
	touch(t, filepath.Join(base, "zenit/build/src/main/java/be/elevenways/generated/G.java"))
	table, notes := Load(base)
	if len(notes) != 0 {
		t.Fatalf("notes: %v", notes)
	}
	got := map[string]string{}
	for _, entry := range table.Entries {
		got[entry.Name], _ = filepath.Rel(base, entry.Directory)
	}
	want := map[string]string{"zenit-server": "zenit/src/server/java/be/elevenways/zenit/server", "protoblast": "protoblast/src/main/java/be/elevenways/protoblast"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for name, path := range want {
		if filepath.ToSlash(got[name]) != path {
			t.Fatalf("~%s = %q, want %q", name, got[name], path)
		}
	}
	file := filepath.Join(base, "zenit/src/server/java/be/elevenways/zenit/server/orm/Bar.java")
	if shown, ok := table.Display(file); !ok || shown != "~zenit-server/orm/Bar.java" {
		t.Fatalf("display %q", shown)
	}
	if expanded, ok := table.Expand("~zenit-server/orm/Bar.java"); !ok || expanded != file {
		t.Fatalf("expand %q", expanded)
	}
	if _, ok := table.Expand("~/x"); ok {
		t.Fatal("~/ is the home directory, not a name")
	}
	lines := table.Lines(1000)
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "~protoblast = protoblast/src/main/java/") {
		t.Fatalf("lines %v", lines)
	}
}

func TestTheSearchForSourceRootsIsBounded(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	// Sorts before the module, and holds more folders than the search may read.
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		mkdir(t, filepath.Join(base, "lanes", name, "deep/er"))
	}
	touch(t, filepath.Join(base, "zenit/src/main/java/be/elevenways/zenit/A.java"))
	later := time.Now().Add(time.Hour)
	// base, lanes, zenit, src and the four folders of the package: the nearest module is found before the lanes are searched.
	entries, whole := automatic(base, 8, later)
	if whole || len(entries) != 1 || entries[0].Name != "zenit" || entries[0].Directory != filepath.Join(base, "zenit/src/main/java/be/elevenways/zenit") {
		t.Fatalf("8 folders: %v, whole %v", entries, whole)
	}
	// The folders of a package count too, and a prefix cut short names nothing.
	if entries, whole := automatic(base, 7, later); whole || len(entries) != 0 {
		t.Fatalf("7 folders: %v, whole %v", entries, whole)
	}
	if entries, whole := automatic(base, 1000, later); !whole || len(entries) != 1 {
		t.Fatalf("no bound met: %v, whole %v", entries, whole)
	}
	if entries, whole := automatic(base, 1000, time.Now()); whole || len(entries) != 0 {
		t.Fatalf("past the deadline: %v, whole %v", entries, whole)
	}
}

func TestConfiguredNamesWinAndBadOnesAreNoted(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	isUser = func(name string) bool { return name == "root" }
	t.Cleanup(func() { isUser = func(string) bool { return false } })
	mkdir(t, filepath.Join(base, "a/very/long/path/to/the/orm/package"))
	config := `{"directories": {"orm_pkg": "a/very/long/path/to/the/orm/package", "root": "a", "Bad": "a", "gone": "nope"}, "autoDirectories": false}`
	if err := os.WriteFile(filepath.Join(base, "nib.json"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	table, notes := Load(base)
	if len(table.Entries) != 1 || table.Entries[0].Name != "orm_pkg" {
		t.Fatalf("entries %v", table.Entries)
	}
	joined := strings.Join(notes, "\n")
	for _, want := range []string{"~Bad skipped", "~root skipped: it is a user", "~gone skipped"} {
		if !strings.Contains(joined, want) {
			t.Errorf("notes lack %q: %s", want, joined)
		}
	}
	// Only the names that fit the instructions resolve.
	table.Keep(table.Lines(5))
	if len(table.Entries) != 0 {
		t.Fatal("a name the model was never told must not resolve")
	}
}
