package nibash

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/11ways/nib/internal/platform"
)

// cloning is a folder on a filesystem whose files can share their data.
func cloning(t *testing.T) string {
	t.Helper()
	folder := diskFolder(t)
	if folder, err := filepath.EvalSymlinks(folder); err != nil || !platform.MayClone(folder) {
		t.Skip("no folder whose files can share their data on disk")
	} else {
		return folder
	}
	return ""
}

// stock is git run without nib, and what it printed.
func stock(t *testing.T, directory string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = directory
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// checkout is a repository with every kind of file git checks out in its own way, whose worktree differs from its commits in each way one can.
func checkout(t *testing.T, folder string) string {
	t.Helper()
	repository := filepath.Join(folder, "main")
	stock(t, folder, "init", "-q", "-b", "main", "main")
	for _, setting := range [][]string{{"user.name", "t"}, {"user.email", "t@t"}, {"filter.shout.smudge", "tr a-z A-Z"}, {"filter.shout.clean", "tr A-Z a-z"}} {
		stock(t, repository, "config", setting[0], setting[1])
	}
	big := strings.Repeat("a line of a file that fills some blocks\n", 5000)
	write := func(name, content string, mode fs.FileMode) {
		path := filepath.Join(repository, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		os.Chmod(path, mode)
	}
	write(".gitattributes", "*.crlf eol=crlf\n*.id ident\n*.loud filter=shout\n*.bin -text\n", 0o644)
	// Under 1 MB git makes the worktree alone.
	write("ballast", strings.Repeat("enough to share\n", 300_000), 0o644)
	write("same.txt", big, 0o644)
	write("deep/er/same.txt", big+"deep\n", 0o644)
	write("a name\nwith 'all' \"of\" it\t.txt", big+"named\n", 0o644)
	write("run.sh", "#!/bin/sh\n"+big, 0o755)
	write("empty", "", 0o644)
	write("x.bin", "\x00\x01"+big, 0o644)
	write("lines.crlf", "one\r\ntwo\r\n", 0o644)
	write("version.id", "$Id$\n", 0o644)
	write("speech.loud", "hello\n", 0o644)
	write("edited.txt", big+"as committed\n", 0o644)
	write("staged.txt", big+"as committed too\n", 0o644)
	write("gone.txt", big+"deleted here\n", 0o644)
	write("becomes-a-folder", big, 0o644)
	if err := os.Symlink("same.txt", filepath.Join(repository, "link")); err != nil {
		t.Fatal(err)
	}
	stock(t, repository, "add", ".")
	stock(t, repository, "commit", "-qm", "one")
	stock(t, repository, "branch", "old")
	write("later.txt", big+"later\n", 0o644)
	write("same.txt", big+"changed since\n", 0o644)
	stock(t, repository, "add", ".")
	stock(t, repository, "commit", "-qm", "two")
	write("edited.txt", big+"not committed\n", 0o644)
	write("staged.txt", big+"staged\n", 0o644)
	stock(t, repository, "add", "staged.txt")
	write("untracked.txt", "mine\n", 0o644)
	os.Remove(filepath.Join(repository, "gone.txt"))
	os.Remove(filepath.Join(repository, "becomes-a-folder"))
	write("becomes-a-folder/file", "x\n", 0o644)
	return repository
}

// contents is each file below folder with its mode and content, git's own left out.
func contents(t *testing.T, folder string) string {
	t.Helper()
	var all []string
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == folder || d.Name() == ".git" {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		content := ""
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			content, _ = os.Readlink(path)
		case info.Mode().IsRegular():
			data, _ := os.ReadFile(path)
			content = string(data)
		}
		all = append(all, fmt.Sprintf("%q %s %q", strings.TrimPrefix(path, folder), info.Mode(), content))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(all, "\n")
}

// sharing says whether the data of the file at path is another file's as well.
func sharing(t *testing.T, path string) bool {
	t.Helper()
	out, err := exec.Command("filefrag", "-v", path).CombinedOutput()
	if err != nil {
		t.Skip("no filefrag to tell shared data by")
	}
	return strings.Contains(string(out), "shared")
}

func TestANewWorktreeSharesItsFilesDataAndIsWhatGitMakes(t *testing.T) {
	folder := cloning(t)
	repository := checkout(t, folder)
	f := newFixture(t, nil)
	for i, step := range []struct {
		words  string
		shared []string
	}{
		{"-b BRANCH PATH", []string{"same.txt", "deep/er/same.txt", "run.sh", "x.bin", "later.txt", "a name\nwith 'all' \"of\" it\t.txt"}},
		{"-q -b BRANCH PATH main", []string{"same.txt", "later.txt"}},
		{"--detach PATH old", []string{"deep/er/same.txt", "run.sh"}},
		{"-fqB BRANCH -- PATH old", []string{"deep/er/same.txt"}},
		{"--lock --reason 'a disk that comes and goes' -bBRANCH PATH", []string{"same.txt"}},
	} {
		words := func(who string) string {
			return strings.NewReplacer("BRANCH", fmt.Sprintf("%s%d", who, i), "PATH", fmt.Sprintf("'../%s %d'", who, i)).Replace(step.words)
		}
		theirs, ours := filepath.Join(folder, fmt.Sprintf("git %d", i)), filepath.Join(folder, fmt.Sprintf("nib %d", i))
		cmd := exec.Command("sh", "-c", "git worktree add "+words("git"))
		cmd.Dir = repository
		want, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", step.words, err, want)
		}
		got := f.run("cd " + repository + " && command git worktree add " + words("nib") + " 2>&1 | cat")
		if want := strings.ReplaceAll(strings.TrimSuffix(string(want), "\n"), "git"+fmt.Sprint(i), "nib"+fmt.Sprint(i)); got != want && !(want == "" && got == "(no output)") {
			t.Errorf("%s printed:\n%s\nwant:\n%s", step.words, got, want)
		}
		if got, want := contents(t, ours), contents(t, theirs); got != want {
			t.Errorf("%s made another worktree than git:\n%.2000s\nwant:\n%.2000s", step.words, got, want)
		}
		if got := stock(t, ours, "status", "--porcelain"); got != "" {
			t.Errorf("%s: a new worktree with changes:\n%s", step.words, got)
		}
		if got, want := stock(t, ours, "ls-files", "-s"), stock(t, theirs, "ls-files", "-s"); got != want {
			t.Errorf("%s: its index:\n%s\nwant:\n%s", step.words, got, want)
		}
		if got, want := stock(t, ours, "reflog", "--format=%H %gs"), stock(t, theirs, "reflog", "--format=%H %gs"); got != want {
			t.Errorf("%s: its log of HEAD:\n%s\nwant:\n%s", step.words, got, want)
		}
		for _, name := range step.shared {
			if !sharing(t, filepath.Join(ours, name)) {
				t.Errorf("%s: %q has data of its own", step.words, name)
			}
		}
		// What the worktree it was cloned from holds otherwise, or not at all, comes from git.
		for _, name := range []string{"edited.txt", "staged.txt", "gone.txt"} {
			if sharing(t, filepath.Join(ours, name)) {
				t.Errorf("%s: %s was cloned", step.words, name)
			}
		}
		// Writing to a clone leaves the file it came from as it was.
		os.WriteFile(filepath.Join(ours, "run.sh"), []byte("changed\n"), 0o755)
		if data, _ := os.ReadFile(filepath.Join(repository, "run.sh")); !strings.HasPrefix(string(data), "#!/bin/sh\n") {
			t.Fatal("a write to the new worktree changed the old one")
		}
	}
	if got := stock(t, repository, "worktree", "list", "--porcelain"); !strings.Contains(got, "nib 4\n") || !strings.Contains(got, "locked a disk that comes and goes") {
		t.Errorf("the worktrees: %s", got)
	}
}

func TestAWorktreeWhoseCheckoutARepositoryHasASayInIsGitsOwn(t *testing.T) {
	folder := cloning(t)
	repository := checkout(t, folder)
	f := newFixture(t, nil)
	add := func(name, before string) (output, worktree string) {
		worktree = filepath.Join(folder, name)
		return f.run("cd " + repository + "; " + before + "git worktree add -q --detach ../" + name), worktree
	}
	alone := func(name, before string) {
		t.Helper()
		output, worktree := add(name, before)
		if sharing(t, filepath.Join(worktree, "x.bin")) {
			t.Errorf("%s: nib cloned files: %s", name, output)
		}
		if got := stock(t, worktree, "status", "--porcelain"); got != "" {
			t.Errorf("%s: %s", name, got)
		}
	}
	if _, worktree := add("plain", ""); !sharing(t, filepath.Join(worktree, "x.bin")) {
		t.Error("nothing asks for git alone, and nib cloned nothing")
	}
	alone("umask", "umask 077; ")
	alone("variable", "export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.autocrlf GIT_CONFIG_VALUE_0=true; ")
	stock(t, repository, "config", "core.autocrlf", "true")
	alone("autocrlf", "")
	stock(t, repository, "config", "--unset", "core.autocrlf")
	hook := filepath.Join(repository, ".git/hooks/post-checkout")
	os.MkdirAll(filepath.Dir(hook), 0o755)
	os.WriteFile(hook, []byte("#!/bin/sh\necho hooked $3 >&2\n"), 0o755)
	if output, _ := add("hook-output", ""); !strings.Contains(output, "hooked 1") {
		t.Errorf("the hook did not run: %s", output)
	}
	alone("hook", "")
	os.Remove(hook)

	// A small repository has nothing to gain from it.
	small := filepath.Join(folder, "small")
	stock(t, folder, "init", "-q", "small")
	os.WriteFile(filepath.Join(small, "x.bin"), []byte(strings.Repeat("little\n", 5000)), 0o644)
	stock(t, small, "add", ".")
	stock(t, small, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "one")
	f.run("cd " + small + "; git worktree add -q --detach ../small-too")
	if sharing(t, filepath.Join(folder, "small-too/x.bin")) {
		t.Error("nib cloned the one file of a small repository")
	}

	// What fails for git fails as git's.
	if got := f.run("cd " + repository + "; git worktree add -q ../plain"); !strings.Contains(got, "already exists") || !strings.Contains(got, "[exit 128") {
		t.Errorf("a path that is taken: %s", got)
	}
	if got := f.run("cd " + repository + "; git worktree add -q --no-checkout --detach ../bare; ls -A ../bare"); strings.Contains(got, "same.txt") {
		t.Errorf("--no-checkout: %s", got)
	}
}
