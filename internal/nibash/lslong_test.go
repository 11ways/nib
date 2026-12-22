package nibash

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// lsFixture is a folder whose files have known modes and dates, with the owner and group ls names, as a header says them, and the day of the
// recent ones.
func lsFixture(t *testing.T) (f *fixture, owner, day string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("modes and symlinks are Unix's")
	}
	f = newFixture(t, map[string]string{
		"site/bold.woff2": "12345", "site/my notes.md": "123", "site/old.md": "1", "site/private.png": "12", "site/refs/x.png": "x", "site/run.sh": "1234",
		"site/twice.txt": "1234567", "more/one.txt": "1", "more/two.txt": "12", "more/three.txt": "123",
	})
	at := func(name string) string { return filepath.Join(f.directory, name) }
	recent := time.Now().Add(-72 * time.Hour)
	recent = time.Date(recent.Year(), recent.Month(), recent.Day(), 16, 42, 0, 0, time.Local)
	for _, err := range []error{
		os.Chmod(at("site/private.png"), 0o600), os.Chmod(at("site/run.sh"), 0o755), os.Chmod(at("site/refs"), 0o755), os.Link(at("site/twice.txt"), at("site/again.txt")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, pattern := range []string{"site/*", "more/*"} {
		names, _ := filepath.Glob(at(pattern))
		for _, name := range names {
			when := recent
			if strings.HasSuffix(name, "old.md") {
				when = time.Date(2020, 5, 3, 1, 2, 0, 0, time.Local)
			}
			if err := os.Chtimes(name, when, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	out, err := exec.Command("ls", "-ld", at("site/bold.woff2")).Output()
	if err != nil {
		t.Fatal(err)
	}
	columns := strings.Fields(string(out))
	return f, columns[2] + ":" + columns[3], recent.Format("Jan 2")
}

func TestLsLongSaysWhatItsRowsShareOnce(t *testing.T) {
	f, owner, day := lsFixture(t)
	folderSize := regexp.MustCompile(`\d+ 16:42 refs/`)
	header := "[size time name; unless shown: files -rw-r--r--, owner " + owner + ", date " + day + "]\n"
	rows := "2 links 7 16:42 again.txt\n5 16:42 bold.woff2\n3 16:42 my notes.md\n1 May 3 2020 old.md\n-rw------- 2 16:42 private.png\n" +
		"drwxr-xr-x N 16:42 refs/\n-rwxr-xr-x 4 16:42 run.sh\n2 links 7 16:42 twice.txt"
	for _, command := range []string{"LC_ALL=C ls -l site", "cd site && LC_ALL=C ls -l", "LC_ALL=C ls -l site | cut -c1-150", "LC_ALL=C ls -l site/ | cat"} {
		// Shown to the same agent again, the rows would fold.
		f, _, _ := lsFixture(t)
		_, out, _ := strings.Cut(f.run(command), "\n")
		expect(t, folderSize.ReplaceAllString(out, "N 16:42 refs/"), header+rows)
	}
	expect(t, f.run("LC_ALL=C ls -l site | grep -v -e refs -e total | head -4"),
		header+strings.Join(strings.Split(rows, "\n")[:4], "\n")+"\n[head: 4 of 7 matching lines shown]")
	// The folders of the paths print once too.
	expect(t, f.run("LC_ALL=C ls -l site/b* site/m* more/*"), header+
		"[more/]\n  1 16:42 one.txt\n  3 16:42 three.txt\n  2 16:42 two.txt\n5 16:42 site/bold.woff2\n3 16:42 site/my notes.md")
	// Whatever is no command of nib's gets ls's own lines, and a line cut short is none of them.
	real, err := exec.Command("ls", "-l", filepath.Join(f.directory, "more")).Output()
	if err != nil {
		t.Fatal(err)
	}
	expect(t, f.run("ls -l more | awk 1"), strings.TrimSuffix(string(real), "\n"))
	f.run("ls -l more > listing")
	if written, _ := os.ReadFile(filepath.Join(f.directory, "listing")); string(written) != string(real) {
		t.Errorf("ls -l into a file: %q", written)
	}
	if out := f.run("ls -l more | cut -c1-20"); strings.Contains(out, "unless") || !strings.Contains(out, "\n-rw-r--r-- 1 ") {
		t.Errorf("ls -l cut short: %q", out)
	}
}

func TestLsLongPrintsAHeaderAgainOnlyWhereItSaysAnotherThingOrIsFar(t *testing.T) {
	f, owner, day := lsFixture(t)
	header := "[size time name; unless shown: files -rw-r--r--, owner " + owner + ", date " + day + "]"
	out := f.run("LC_ALL=C ls -l more site")
	if strings.Count(out, "unless shown") != 1 || !strings.Contains(out, "\n"+header+"\n1 16:42 one.txt\n") || !strings.Contains(out, "\n5 16:42 bold.woff2\n") {
		t.Errorf("two folders: %s", out)
	}
	out = f.run("cd more; LC_ALL=C ls -l; printf '\\n\\n\\n\\n'; LC_ALL=C ls -l --reverse")
	if strings.Count(out, header) != 2 {
		t.Errorf("two listings far apart: %s", out)
	}
}

func TestLsLongLeavesAsTheyAreRowsAHeaderWouldNotShorten(t *testing.T) {
	f, _, _ := lsFixture(t)
	for _, options := range []string{"-ld site/refs", "-l site/run.sh site/refs/x.png", "-li more", "-l --author more", "-l --time-style=+%s more"} {
		if runtime.GOOS != "linux" && strings.Contains(options, "--") {
			continue
		}
		command := exec.Command("ls", strings.Fields(options)...)
		command.Dir, command.Env = f.directory, append(os.Environ(), "LC_ALL=C")
		real, err := command.Output()
		if err != nil {
			t.Fatal(err)
		}
		expect(t, f.run("LC_ALL=C ls "+options), strings.TrimSuffix(string(real), "\n"))
	}
}

func TestLsLongRepeatedFoldsIntoAMarkerNamingItsFirstFile(t *testing.T) {
	files := map[string]string{}
	for i := range 20 {
		files[fmt.Sprintf("many/file-%02d.txt", i)] = "x"
	}
	f := newFixture(t, files)
	if first := f.run("ls -l many/*"); strings.Contains(first, "the same") {
		t.Fatalf("the first call shows it all: %s", first)
	}
	m := foldMarkerRow.FindStringSubmatch(f.run("ls -l many/*"))
	if m == nil || m[1] != "20" || m[2] != "many/file-00.txt" {
		t.Errorf("got %q", m)
	}
	// Rows cut short print as they are, and a marker names them so.
	f.run("ls -l many/* | cut -c12-")
	m = foldMarkerRow.FindStringSubmatch(f.run("ls -l many/* | cut -c12-"))
	if m == nil || m[1] != "20" || !strings.HasPrefix(m[2], "1 ") {
		t.Errorf("rows cut short: %q", m)
	}
}

func TestLsLongReadsTheColumnsOfEveryStyle(t *testing.T) {
	f := newFixture(t, map[string]string{"a b": "", "2025 x": "", "run": "", "sub/inner": ""})
	if err := os.Symlink("a b", filepath.Join(f.directory, "link")); err != nil {
		t.Skip(err)
	}
	for _, c := range []struct{ args, line, want string }{
		{"-l", "-rw-r--r--  1 jelle  staff   512 Dec  2 16:42 a b", "-rw-r--r--|1|jelle:staff|512|Dec 2|16:42|a b|"},
		{"-l", "-rw-r--r-- 1 me me 512 22 dec 16:42 a b", "-rw-r--r--|1|me:me|512|22 dec|16:42|a b|"},
		{"-l", "-rw-r--r-- 1 me me 512 22. Dez  2025 a b", "-rw-r--r--|1|me:me|512|22. Dez 2025||a b|"},
		{"-l", "-rw-r--r-- 1 me me 512 12月 22 16:42 a b", "-rw-r--r--|1|me:me|512|12月 22|16:42|a b|"},
		{"-l", "-rw-r--r-- 1 me me 512 Dec 22 16:42 2025 x", "-rw-r--r--|1|me:me|512|Dec 22|16:42|2025 x|"},
		{"-lh", "-rw-r--r--+ 1 me me 1,7K 2026-12-22 16:42 a b", "-rw-r--r--+|1|me:me|1,7K|2026-12-22|16:42|a b|"},
		{"--full-time", "-rw-r--r-- 1 me me 5 2026-12-22 16:42:20.212719954 +0200 a b", "-rw-r--r--|1|me:me|5|2026-12-22|16:42:20.212719954 +0200|a b|"},
		{"-ln", "-rw-r--r-- 1 1000 1000 512 Dec 22 16:42 a b", "-rw-r--r--|1|1000:1000|512|Dec 22|16:42|a b|"},
		{"-gn", "-rw-r--r-- 1 1000 512 22 dec 16:42 a b", "-rw-r--r--|1|:1000|512|22 dec|16:42|a b|"},
		{"-lo", "-rw-r--r-- 1 me 512 22 dec 16:42 a b", "-rw-r--r--|1|me:|512|22 dec|16:42|a b|"},
		{"-go", "-rw-r--r-- 1 512 22 dec 16:42 a b", "-rw-r--r--|1||512|22 dec|16:42|a b|"},
		// The word after -I, or the rest of -I's own, is its value and no option.
		{"-l -I g", "-rw-r--r-- 1 me me 512 22 dec 16:42 a b", "-rw-r--r--|1|me:me|512|22 dec|16:42|a b|"},
		{"-lIgo", "-rw-r--r-- 1 me me 512 22 dec 16:42 a b", "-rw-r--r--|1|me:me|512|22 dec|16:42|a b|"},
		{"-l", "crw-rw-rw- 1 root tty 5,   0 Dec 22 16:42 a b", "crw-rw-rw-|1|root:tty|5, 0|Dec 22|16:42|a b|"},
		{"-l", "lrwxrwxrwx 1 me me 3 Dec 22 16:42 link -> a b", "lrwxrwxrwx|1|me:me|3|Dec 22|16:42|link| -> a b"},
		{"-lF", "-rwxr-xr-x 1 me me 3 Dec 22 16:42 run*", "-rwxr-xr-x|1|me:me|3|Dec 22|16:42|run|*"},
		{"-l sub", "-rw-r--r-- 1 me me 3 Dec 22 16:42 inner", "-rw-r--r--|1|me:me|3|Dec 22|16:42|inner|"},
		// No file of that name, a date nib does not know, one column fewer than the command line says, and BSD's seconds and year.
		{"-l", "-rw-r--r-- 1 me me 3 Dec 22 16:42 inner", ""},
		{"-l", "-rw-r--r-- 1 me me 3 1792334720 a b", ""},
		{"-l", "-rw-r--r-- 1 me 512 22 dec 16:42 a b", ""},
		{"-l", "-rw-r--r-- 1 me me 3 Dec 22 16:42:10 2026 a b", ""},
		{"-l --author", "-rw-r--r-- 1 me me me 3 Dec 22 16:42 a b", ""},
	} {
		got := ""
		if l, ok := newLongParser(f.directory, strings.Fields(c.args)).line(c.line); ok {
			got = strings.Join([]string{l.long.mode, l.long.links, l.long.owner, l.long.size, l.long.day, l.long.time, l.path, l.after}, "|")
			if l.before+l.path+l.after != c.line {
				t.Errorf("%s: %q read as %q", c.args, c.line, l.before+l.path+l.after)
			}
		}
		if got != c.want {
			t.Errorf("%s: %q\n got %q\nwant %q", c.args, c.line, got, c.want)
		}
	}
	// A heading says where the names under it lie.
	p := newLongParser(f.directory, []string{"-lR"})
	if _, ok := p.line("sub:"); ok {
		t.Error("a heading is no row")
	}
	if l, ok := p.line("-rw-r--r-- 1 me me 3 Dec 22 16:42 inner"); !ok || l.path != "inner" {
		t.Error("a name under its folder's heading")
	}
}
