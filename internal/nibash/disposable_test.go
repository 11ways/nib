package nibash

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/11ways/nib/internal/trash"
)

// buildFixture is a repository whose nib.json calls build folders and site/dist disposable, which git ignores, with a source folder named
// build that it tracks.
func buildFixture(t *testing.T) *fixture {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	f := newFixture(t, map[string]string{
		"nib.json":               `{"disposable": ["build/", "site/dist"]}`,
		".gitignore":             "/build/\n/app/build/\ndist/\n",
		"build/a.o":              "a\n",
		"build/b.o":              "b\n",
		"build/deep/c.o":         "c\n",
		"build/deep/d.o":         "d\n",
		"app/build/e.o":          "e\n",
		"site/dist/index.html":   "f\n",
		"other/dist/index.html":  "g\n",
		"src/build/Builder.java": "class Builder {}\n",
		"new/build/Fresh.java":   "class Fresh {}\n",
		"plain.txt":              "h\n",
	})
	f.git("init", "-q")
	f.git("add", ".gitignore", "src")
	return f
}

// inTrash are the paths in the trash, below the fixture's folder.
func (f *fixture) inTrash() []string {
	var paths []string
	for _, path := range trashed(f.t) {
		paths = append(paths, strings.TrimPrefix(path, escapeForTest(f.directory)+"/"))
	}
	return paths
}

func (f *fixture) left(path string) bool {
	_, err := os.Lstat(filepath.Join(f.directory, path))
	return err == nil
}

func TestWhatNibJSONCallsDisposableIsDeletedNotTrashed(t *testing.T) {
	f := buildFixture(t)
	// Every command that deletes, and what each tells: the reason once.
	if got, want := f.run("rm -v build/a.o plain.txt"), "removed 'build/a.o'\nremoved 'plain.txt'\n"+
		"[moved to the trash, not deleted: plain.txt; trash list shows what this session trashed, trash restore PATH puts one back]\n"+
		"[deleted, not in the trash, as nib.json calls it disposable: build/a.o]"; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	expect(t, f.run("find build/deep -name c.o -delete"), "[deleted: build/deep/c.o]")
	expect(t, f.run("ls build/deep/*.o | xargs rm"), "[deleted: build/deep/d.o]")
	expect(t, f.run("cd app && rm -rf build"), "[deleted: app/build]")
	expect(t, f.run("rm -rf site/dist"), "[deleted: site/dist]")
	expect(t, f.run("git clean -qfdx build"), "[deleted: build]")
	if got := f.inTrash(); !slices.Equal(got, []string{"plain.txt"}) {
		t.Errorf("in the trash: %v", got)
	}
	for _, path := range []string{"build", "app/build", "site/dist"} {
		if f.left(path) {
			t.Errorf("%s is still there", path)
		}
	}
	// A path in the list is that one folder, not each of its last name.
	f.run("rm -rf other/dist")
	if got := f.inTrash(); !slices.Equal(got, []string{"other/dist", "plain.txt"}) {
		t.Errorf("in the trash: %v", got)
	}
}

func TestWhatADisposableFolderMayNotMakeAgainGoesToTheTrash(t *testing.T) {
	f := buildFixture(t)
	f.git("-c", "user.name=a", "-c", "user.email=a@b", "commit", "-qm", "one")
	f.git("worktree", "add", "-q", "build/work/feature")
	os.WriteFile(filepath.Join(f.directory, "build/work/feature/unsaved.txt"), []byte("work\n"), 0o644)
	why := func(path, folder, reason string) string {
		return "[" + path + " went to the trash, though nib.json calls " + folder + " disposable: " + reason + "]"
	}
	for _, step := range []struct{ command, want string }{
		{"rm src/build/Builder.java", why("src/build/Builder.java", "src/build", "git tracks files in it")},
		{"rm -r new/build", why("new/build", "new/build", "git does not ignore it")},
		{"rm build/work/feature/unsaved.txt", why("build/work/feature/unsaved.txt", "build", "it is in the git repository build/work/feature")},
		// The reason of one folder is told once.
		{"rm -rf build/work", ""},
	} {
		got := f.run(step.command)
		if step.want != "" && !strings.Contains(got, step.want) || strings.Contains(got, "[deleted") || step.want == "" && strings.Contains(got, "though") {
			t.Errorf("%s: %s", step.command, got)
		}
	}
	if got, want := f.inTrash(), []string{"build/work", "build/work/feature/unsaved.txt", "new/build", "src/build/Builder.java"}; !slices.Equal(got, want) {
		t.Errorf("in the trash: %v, want %v", got, want)
	}
	// What is beside the worktree in the same folder still goes for good.
	expect(t, f.run("rm build/a.o"), "[deleted, not in the trash, as nib.json calls it disposable: build/a.o]")

	// A folder that holds a repository says which.
	f = buildFixture(t)
	f.git("init", "-q", "build/deep/clone")
	if got := f.run("rm -rf build"); !strings.Contains(got, why("build", "build", "it holds the git repository build/deep/clone")) || !slices.Equal(f.inTrash(), []string{"build"}) {
		t.Errorf("%s\nin the trash: %v", got, f.inTrash())
	}
}

func TestDisposableIsAFolderNotALinkOrAFileOfItsName(t *testing.T) {
	f := newFixture(t, map[string]string{"p/nib.json": `{"disposable": ["build"]}`, "p/tools/build": "#!/bin/sh\n", "elsewhere/x.txt": "x\n", "p/sub/build/y.txt": "y\n"})
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	if err := os.Symlink("../elsewhere", filepath.Join(f.directory, "p/build")); err != nil {
		t.Skip(err)
	}
	f.run("rm p/tools/build p/build/x.txt p/build")
	if got := f.inTrash(); !slices.Equal(got, []string{"p/build", "p/build/x.txt", "p/tools/build"}) {
		t.Errorf("in the trash: %v", got)
	}
	// Outside a repository nib.json alone decides.
	expect(t, f.run("rm -r p/sub/build"), "[deleted, not in the trash, as nib.json calls it disposable: p/sub/build]")
	if _, err := os.Stat(filepath.Join(trash.Home(), "files", "build.2")); err == nil {
		t.Error("the folder is in the trash too")
	}
}

func TestDisposableNamesFoldersAlone(t *testing.T) {
	for _, entry := range []string{"", ".", "..", "../x", "/tmp/x", "*", "a/*.o"} {
		if folders, err := disposableFolders([]string{"build", entry}); err == nil {
			t.Errorf("%q is read as %q", entry, folders)
		}
	}
	if folders, err := disposableFolders([]string{"build/", "./site//dist"}); err != nil || !slices.Equal(folders, []string{"build", "site/dist"}) {
		t.Errorf("%q, %v", folders, err)
	}
	f := newFixture(t, map[string]string{"nib.json": `{"disposable": ["/build"]}`, "a.txt": "a\n"})
	if got := f.run("rm a.txt"); !strings.Contains(got, "nothing ran: ") || !strings.Contains(got, `"disposable" names folders`) || !f.left("a.txt") {
		t.Errorf("a list nib cannot read: %s", got)
	}
}
