package nibash

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/11ways/nib/internal/trash"
)

// notes are the lines nibash adds at an output's end: its closing notes and the files a command changed.
var notes = regexp.MustCompile(`(?m)^\[(in the trash|moved to the trash|changed by this command|exit )[^\n]*\]\n?`)

// tree lists what a directory holds, one relative path a line, a directory with a slash.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var paths []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == dir {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			rel += "/"
		}
		paths = append(paths, rel)
		return nil
	})
	return strings.Join(paths, "\n")
}

// rmScene makes the same files in dir each time: plain, empty, a directory tree, an empty directory and links.
func rmScene(t *testing.T, dir string) {
	t.Helper()
	for name, content := range map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n", "d.txt": "d\n", "tree/x/y.txt": "y\n", "tree/z.txt": "z\n", "full/f.txt": "f\n", "it's": "q\n", "a b": "s\n"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"empty"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "zero"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	os.Symlink("tree", filepath.Join(dir, "dirlink"))
	os.Symlink("a.txt", filepath.Join(dir, "filelink"))
	os.Symlink("nowhere", filepath.Join(dir, "dangling"))
}

// TestRmSaysAndDoesWhatCoreutilsRmDoesWithItsFilesInTheTrash runs each command under bash with the system rm and under nibash in the same
// scene, and compares what each printed, its exit status and what was left.
func TestRmSaysAndDoesWhatCoreutilsRmDoesWithItsFilesInTheTrash(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	if out, err := exec.Command("rm", "--version").Output(); err != nil || !strings.Contains(string(out), "GNU coreutils") {
		t.Skip("rm is not coreutils' rm")
	}
	commands := []string{
		"rm a.txt", "rm missing", "rm -f missing", "rm", "rm -f", "rm tree", "rm -d empty", "rm -d full", "rm -dv empty",
		"rm -r .", "rm -r ..", "rm -r tree/..", "rm .", "rm -r /", "rm -x a.txt", "rm --bogus a.txt", "rm --ver a.txt", "rm --force=1 a.txt",
		"rm --interactive=bad a.txt", "rm -i a.txt </dev/null", "rm -i zero </dev/null", "rm -I a.txt b.txt c.txt d.txt </dev/null",
		"rm -I a.txt b.txt c.txt", "rm -rI tree </dev/null", "rm -rv tree", "rm -v a.txt b.txt", "rm a.txt/", "rm -r dirlink/",
		"rm dirlink", "rm -v filelink dangling", "rm \"it's\" 'a b' 'q\"x'", "rm -- -x", "rm a.txt -v", "rm --rec --verb tree",
		"rm --interactive=never -r tree", "yes | rm -i a.txt b.txt", "rm -v a.txt | cat", "rm -ri tree </dev/null", "rm --preserve-root=all -r tree",
		"rm --preserve-root=x a.txt", "rm --one-file-system -rv tree",
	}
	for _, command := range commands {
		real, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		rmScene(t, real)
		cmd := exec.Command("bash", "-c", command+" 2>&1; echo \"status=$?\"")
		cmd.Dir = real
		want, _ := cmd.CombinedOutput()

		f := newFixture(t, nil)
		rmScene(t, f.directory)
		got := notes.ReplaceAllString(f.run(command+" 2>&1; echo \"status=$?\""), "")
		if strings.TrimRight(got, "\n") != strings.TrimRight(string(want), "\n") && !sameLines(got, string(want)) {
			t.Errorf("%s:\ngot:\n%s\nwant:\n%s", command, got, want)
		}
		if g, w := tree(t, f.directory), tree(t, real); g != w {
			t.Errorf("%s left:\n%s\nwant:\n%s", command, g, w)
		}
	}
}

func trashed(t *testing.T) []string {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Join(trash.Home(), "info"))
	var names []string
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(trash.Home(), "info", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if path, ok := strings.CutPrefix(line, "Path="); ok {
				names = append(names, path)
			}
		}
	}
	slices.Sort(names)
	return names
}

func TestWhatAMemoryFilesystemHoldsIsDeletedNotTrashed(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	f := newFixture(t, map[string]string{"ram/a.txt": "a\n", "ram/tree/b.txt": "b\n", "ram/c.txt": "c\n", "disk.txt": "d\n"})
	ram := filepath.Join(f.directory, "ram")
	before := trash.Memory
	trash.Memory = func(dir string) bool { return dir == ram }
	t.Cleanup(func() { trash.Memory = before })
	out := f.run("rm -rv ram/a.txt ram/tree disk.txt")
	for _, want := range []string{"removed 'ram/a.txt'", "[moved to the trash, not deleted: disk.txt;", "[deleted, not in the trash, as a memory filesystem held it: ram/a.txt, ram/tree]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("no %q in:\n%s", want, out)
		}
	}
	if got, want := trashed(t), []string{escapeForTest(filepath.Join(f.directory, "disk.txt"))}; !slices.Equal(got, want) {
		t.Fatalf("trash holds %v, want %v", got, want)
	}
	if got := tree(t, ram); got != "c.txt" {
		t.Fatalf("left in ram: %s", got)
	}
	if list := f.run("trash list"); strings.Contains(list, "ram") {
		t.Fatalf("list: %s", list)
	}
	// The lesson is told once.
	if out := f.run("rm ram/c.txt"); !strings.Contains(out, "[deleted: ram/c.txt]") {
		t.Fatalf("got %s", out)
	}
}

func TestDeletedFilesGoToTheTrashAndComeBack(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	f := newFixture(t, map[string]string{"keep/a.txt": "a\n", "keep/b.txt": "b\n", "it's here.txt": "c\n"})
	out := f.run("rm -r keep \"it's here.txt\"")
	if !strings.Contains(out, "[moved to the trash, not deleted: keep, it's here.txt; trash list shows what this session trashed, trash restore PATH puts one back]") {
		t.Fatalf("got %s", out)
	}
	want := []string{escapeForTest(filepath.Join(f.directory, "it's here.txt")), escapeForTest(filepath.Join(f.directory, "keep"))}
	if got := trashed(t); !slices.Equal(got, want) {
		t.Fatalf("trash holds %v, want %v", got, want)
	}
	if data, err := os.ReadFile(filepath.Join(trash.Home(), "files", "keep", "a.txt")); err != nil || string(data) != "a\n" {
		t.Fatalf("the directory went to the trash whole: %q %v", data, err)
	}
	list := f.run("trash list")
	if !strings.Contains(list, "  keep (directory)") || !strings.Contains(list, "  it's here.txt") {
		t.Fatalf("list: %s", list)
	}
	f.write("keep", "new\n")
	if out := f.run("trash restore keep"); !strings.Contains(out, "a file is there now; trash restore -f moves it to the trash first") || !strings.Contains(out, "[exit 1]") {
		t.Fatalf("restore over a file: %s", out)
	}
	if out := f.run("trash restore -f keep"); !strings.HasPrefix(out, "restored 'keep'") {
		t.Fatalf("forced restore: %s", out)
	}
	if data, err := os.ReadFile(filepath.Join(f.directory, "keep", "b.txt")); err != nil || string(data) != "b\n" {
		t.Fatalf("restored: %q %v", data, err)
	}
	if !strings.Contains(f.run("trash list"), "  keep\n") && !strings.HasSuffix(f.run("trash list"), "  keep") {
		t.Fatalf("the file the restore replaced went to the trash: %s", f.run("trash list"))
	}
	if out := f.run("trash restore nothing.txt"); !strings.Contains(out, "this session did not move it to the trash") {
		t.Fatalf("got %s", out)
	}
	// A later note is the short one.
	f.write("x.txt", "x\n")
	if out := f.run("rm x.txt"); out != "[in the trash: x.txt; trash restore PATH]" {
		t.Fatalf("got %q", out)
	}
	if out := f.run("trash restore x.txt && cat x.txt"); !strings.Contains(out, "restored 'x.txt'") || !strings.Contains(out, "1:x") {
		t.Fatalf("got %s", out)
	}
}

func escapeForTest(path string) string {
	return strings.NewReplacer("'", "%27", " ", "%20").Replace(path)
}

func TestALinkGoesToTheTrashNotWhatItPointsAt(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	f := newFixture(t, map[string]string{"target/a.txt": "a\n"})
	os.Symlink("target", filepath.Join(f.directory, "link"))
	f.run("rm link")
	if _, err := os.Stat(filepath.Join(f.directory, "target", "a.txt")); err != nil {
		t.Fatal("the link's target went too")
	}
	if info, err := os.Lstat(filepath.Join(trash.Home(), "files", "link")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the trash holds no link: %v", err)
	}
}

func TestUnlinkGoesToTheTrash(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	f := newFixture(t, map[string]string{"a.txt": "a\n", "d/b.txt": "b\n"})
	expect(t, notes.ReplaceAllString(f.run("unlink a.txt; unlink d 2>&1; unlink 2>&1; unlink a b 2>&1"), ""),
		"unlink: cannot unlink 'd': Is a directory\nunlink: missing operand\nTry 'unlink --help' for more information.\nunlink: extra operand 'b'\nTry 'unlink --help' for more information.\n")
	if got := trashed(t); len(got) != 1 || !strings.HasSuffix(got[0], "/a.txt") {
		t.Fatalf("trash holds %v", got)
	}
}

// gnuFind is whether the machine's find is GNU's, whose -delete differs from a BSD one's.
func gnuFind() bool { return exec.Command("find", "--version").Run() == nil }

func TestFindDeleteSendsWhatItWouldDeleteToTheTrash(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	f := newFixture(t, map[string]string{"a/b/c.log": "c\n", "a/x.log": "x\n", "a/keep.txt": "k\n"})
	out := notes.ReplaceAllString(f.run("find a -name '*.log' -print -delete; find a -name b -delete 2>&1; echo status=$?"), "")
	// find prints in the order the directory lists its entries, which differs by filesystem.
	printed := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(printed) == 3 {
		slices.Sort(printed[:2])
	}
	expect(t, strings.Join(printed, "\n")+"\n", "a/b/c.log\na/x.log\nstatus=0\n")
	if tree(t, filepath.Join(f.directory, "a")) != "keep.txt" {
		t.Fatalf("left %s", tree(t, filepath.Join(f.directory, "a")))
	}
	if got := trashed(t); len(got) != 3 {
		t.Fatalf("trash holds %v", got)
	}
	f.write("a/full/z.txt", "z\n")
	if !gnuFind() {
		return
	}
	if out := f.run("find a -name full -delete"); !strings.Contains(out, "find: cannot delete \u2018a/full\u2019: Directory not empty") && !strings.Contains(out, "find: cannot delete 'a/full': Directory not empty") {
		t.Fatalf("got %s", out)
	}
	if out := f.run("find a -name z.txt -prune -delete"); !strings.Contains(out, "-prune does nothing when -depth is in effect") {
		t.Fatalf("got %s", out)
	}
}

func TestABSDFindsDeleteGoesToTheTrashByItsOwnRules(t *testing.T) {
	if gnuFind() {
		t.Skip("the machine's find is GNU's")
	}
	for _, c := range []struct{ command, prints, trashes, leaves string }{
		{"find a -name full -delete", "status=0", "", "b/c.log full/z.txt x.log"},
		{"find a -name z.txt -prune -delete", "status=0", "a/full/z.txt", "b/c.log x.log"},
		{`find -E a -regex '.*\.(txt|none)' -print -delete`, "a/full/z.txt\nstatus=0", "a/full/z.txt", "b/c.log x.log"},
		{"find -f a -- -name x.log -delete", "status=0", "a/x.log", "b/c.log full/z.txt"},
		{"find a -name x.log -delete -quit", "status=0", "a/x.log", "b/c.log full/z.txt"},
		{`find a \( -type d -delete \) -o \( -type f -delete \)`, "status=0", "a a/b a/b/c.log a/full a/full/z.txt a/x.log", ""},
		{"find -L a -name x.log -delete", "find: -delete: forbidden when symlinks are followed\nstatus=1", "", "b/c.log full/z.txt x.log"},
		{"find -L -P a -name x.log -delete", "status=0", "a/x.log", "b/c.log full/z.txt"},
	} {
		t.Run(c.command, func(t *testing.T) {
			t.Setenv("XDG_DATA_HOME", t.TempDir())
			f := newFixture(t, map[string]string{"a/b/c.log": "c\n", "a/x.log": "x\n", "a/full/z.txt": "z\n"})
			expect(t, strings.TrimSpace(notes.ReplaceAllString(f.run(c.command+" 2>&1; echo status=$?"), "")), c.prints)
			var went []string
			for _, path := range trashed(t) {
				went = append(went, path[strings.LastIndex(path, "/a")+1:])
			}
			expect(t, strings.Join(went, " "), c.trashes)
			var left []string
			_ = filepath.WalkDir(filepath.Join(f.directory, "a"), func(path string, entry os.DirEntry, err error) error {
				if err == nil && !entry.IsDir() {
					left = append(left, strings.TrimPrefix(path, filepath.Join(f.directory, "a")+"/"))
				}
				return nil
			})
			expect(t, strings.Join(left, " "), c.leaves)
		})
	}
}

func TestGitRmAndCleanSendTheirFilesToTheTrash(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	f := gitFixture(t, map[string]string{"d/e/f.txt": "f\n", "d/g.txt": "g\n", "top.txt": "t\n"})
	f.write("d/untracked.txt", "u\n")
	expect(t, notes.ReplaceAllString(f.run("git rm -r -q d && git status --short"), ""), "D  d/e/f.txt\nD  d/g.txt\n?? d/\n")
	if tree(t, filepath.Join(f.directory, "d")) != "untracked.txt" {
		t.Fatalf("left %s", tree(t, filepath.Join(f.directory, "d")))
	}
	if got := trashed(t); len(got) != 2 {
		t.Fatalf("trash holds %v", got)
	}
	f.write("top.txt", "changed\n")
	if out := f.run("git rm top.txt"); !strings.Contains(out, "error: the following file has local modifications:") || !strings.Contains(out, "[exit 1]") {
		t.Fatalf("got %s", out)
	}
	if _, err := os.Stat(filepath.Join(f.directory, "top.txt")); err != nil {
		t.Fatal("a refused git rm removed the file")
	}
	f.write("junk/a.tmp", "j\n")
	if out := f.run("git clean -n -d"); !strings.Contains(out, "Would remove junk/") {
		t.Fatalf("a dry run is git's own: %s", out)
	}
	if out := f.run("git clean -d"); !strings.Contains(out, "refusing to clean") {
		t.Fatalf("without -f git refuses: %s", out)
	}
	expect(t, notes.ReplaceAllString(f.run("git clean -fd"), ""), "Removing d/\nRemoving junk/\n")
	if got := trashed(t); len(got) != 4 {
		t.Fatalf("trash holds %v", got)
	}
	if out := f.run("git clean -fi"); !strings.Contains(out, "cannot ask -i's questions") {
		t.Fatalf("got %s", out)
	}
}

func TestRmRefusesPathsOutsideTheSandbox(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	f := newFixture(t, map[string]string{"a.txt": "a\n"})
	f.sandbox = true
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := f.run("rm " + outside + "/b.txt"); !strings.Contains(out, "rm: cannot remove") || !strings.Contains(out, "[exit 1]") {
		t.Fatalf("got %s", out)
	}
	if _, err := os.Stat(filepath.Join(outside, "b.txt")); err != nil {
		t.Fatal("rm left the sandbox")
	}
	f.run("rm a.txt")
	if got := trashed(t); len(got) != 1 {
		t.Fatalf("trash holds %v", got)
	}
}

// sameLines says whether two outputs hold the same lines in any order, which is how a verbose rm of a tree may differ: it names what it removes
// in the order the directory lists them, and two directories made alike on one filesystem do not always list alike.
func sameLines(a, b string) bool {
	lines := func(text string) []string {
		l := strings.Split(strings.TrimRight(text, "\n"), "\n")
		slices.Sort(l)
		return l
	}
	return slices.Equal(lines(a), lines(b))
}

// TestWhatXargsAndFindDeleteWithRmGoesToTheTrash runs rm through the two programs that mostly run it on a command line, and forms that only
// the system's rm sees, which the closing note names.
func TestWhatXargsAndFindDeleteWithRmGoesToTheTrash(t *testing.T) {
	files := map[string]string{}
	for _, name := range []string{"a.o", "b.o", "c d.o", "e.o", "sub/f.o", "sub/g.o", "keep.c", "x/y/z.tmp", "n1", "n2", "n3", "w1", "w2", "w3"} {
		files[name] = name + "\n"
	}
	f := newFixture(t, files)
	gone := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if _, err := os.Lstat(filepath.Join(f.directory, name)); err == nil {
				t.Errorf("%s is still there", name)
			}
		}
	}
	trashed := func(command string, names ...string) {
		t.Helper()
		out := f.run(command)
		if !strings.Contains(out, "trash restore") {
			t.Errorf("%s: %q", command, out)
		}
		gone(names...)
		for _, name := range names {
			if back := f.run("trash restore '" + name + "'"); !strings.HasPrefix(back, "restored ") {
				t.Errorf("%s: %s is not in the trash: %q", command, name, back)
			}
		}
	}
	trashed("ls *.o | grep -v ' ' | xargs rm -f", "a.o", "b.o", "e.o")
	trashed("find . -name '*.o' -print0 | xargs -0 -n 1 rm", "a.o", "b.o", "c d.o", "e.o", "sub/f.o", "sub/g.o")
	trashed("ls a.o b.o | xargs -I{} -P4 rm ./{}", "a.o", "b.o")
	trashed("find sub -name '*.o' -exec rm {} +", "sub/f.o", "sub/g.o")
	trashed("find . -name '*.o' -exec rm -f {} ';'", "a.o", "b.o", "c d.o", "e.o", "sub/f.o", "sub/g.o")
	trashed("find x -type d -name y -exec rm -rf {} +", "x/y")
	notes := regexp.MustCompile(`\n\[(in the trash|moved to|exit).*`)
	expect(t, notes.ReplaceAllString(f.run("printf 'n1 missing n2' | xargs rm; echo $?"), ""), "rm: cannot remove 'missing': No such file or directory\n123")
	expect(t, notes.ReplaceAllString(f.run("printf 'n3' | xargs rm -v; echo $?; true | xargs -r rm; echo $?"), ""), "removed 'n3'\n0\n0")
	gone("n1", "n2", "n3")
	note := "[a program ran the system's rm: what that deleted is gone, not in the trash; nibash's own rm, on the command line itself, moves files there]"
	expect(t, f.run("bash -c 'cd . && rm w1'"), note)
	expect(t, f.run("timeout 5 rm w2"), note)
	expect(t, f.run("echo w3 | xargs -t rm 2>/dev/null"), note)
	gone("w1", "w2", "w3")
	if out := f.run("bash -c 'echo rm x'; echo keep.c | xargs grep keep"); strings.Contains(out, "system's rm") {
		t.Errorf("nothing was deleted: %q", out)
	}
}

func TestFindDeletesTheFoldersItsDeletesLeaveEmpty(t *testing.T) {
	f := newFixture(t, map[string]string{"t/full/x": "x\n"})
	if err := os.MkdirAll(filepath.Join(f.directory, "t/a/b/c"), 0o755); err != nil {
		t.Fatal(err)
	}
	notes := regexp.MustCompile(`\n\[(in the trash|moved to).*`)
	expect(t, notes.ReplaceAllString(f.run("find t -mindepth 1 -type d -empty -print -delete; find t | sort"), ""), "t/a/b/c\nt/a/b\nt/a\nt\nt/full\nt/full/x")
}

func TestGitCleanReadsThePatternOfItsExcludeOption(t *testing.T) {
	f := newFixture(t, map[string]string{"nose": "n\n", "quiet": "q\n", "junk": "j\n"})
	f.git("init", "-q")
	out := f.run("git clean -fdx -enose -e quiet; git clean -fdxqenose")
	if !strings.HasPrefix(out, "Removing junk\n[") || !strings.Contains(out, "trash") {
		t.Fatalf("got %q", out)
	}
	if out := f.run("trash restore junk quiet; ls"); out != "restored 'junk'\nrestored 'quiet'\njunk\nnose\nquiet" {
		t.Fatalf("got %q", out)
	}
}
