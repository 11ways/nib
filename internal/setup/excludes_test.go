package setup

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestInstructionExcludesAreThoseOfEverySettingsFile(t *testing.T) {
	home, managed, project := t.TempDir(), t.TempDir(), t.TempDir()
	excludes := func(env map[string]string) []string {
		return InstructionExcludes(project, home, managed, func(name string) string { return env[name] })
	}
	if got := excludes(nil); got != nil {
		t.Fatalf("without settings: %q", got)
	}
	writeFile(t, filepath.Join(home, ".claude/settings.json"), "\ufeff"+`{"model": "x", "claudeMdExcludes": ["user"]}`)
	writeFile(t, filepath.Join(home, "other/settings.json"), `{"claudeMdExcludes": ["other"]}`)
	writeFile(t, filepath.Join(project, ".claude/settings.json"), `{"claudeMdExcludes": ["shared", "too"]}`)
	writeFile(t, filepath.Join(project, ".claude/settings.local.json"), `{"claudeMdExcludes": ["local"]}`)
	writeFile(t, filepath.Join(managed, "managed-settings.json"), `{"claudeMdExcludes": ["managed"]}`)
	writeFile(t, filepath.Join(managed, "managed-settings.d/b.json"), `{"claudeMdExcludes": ["b"]}`)
	writeFile(t, filepath.Join(managed, "managed-settings.d/a.json"), `{"claudeMdExcludes": ["a"]}`)
	writeFile(t, filepath.Join(managed, "managed-settings.d/.c.json"), `{"claudeMdExcludes": ["hidden"]}`)
	equal(t, excludes(nil), []string{"managed", "a", "b", "local", "shared", "too", "user"})
	equal(t, excludes(map[string]string{"CLAUDE_CONFIG_DIR": filepath.Join(home, "other")}), []string{"managed", "a", "b", "local", "shared", "too", "other"})
	// A broken file, or one that says something else there, takes nothing from the others.
	writeFile(t, filepath.Join(project, ".claude/settings.json"), `{"claudeMdExcludes": [`)
	writeFile(t, filepath.Join(managed, "managed-settings.json"), `{"claudeMdExcludes": "managed"}`)
	equal(t, excludes(nil), []string{"a", "b", "local", "user"})
}

func TestLocalExcludesAreThoseOfTheRepositorysMainCheckout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Claude Code reads the folder's own there")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	of := func(directory string) []string {
		return InstructionExcludes(directory, home, filepath.Join(home, "none"), func(string) string { return "" })
	}
	local := func(folder, glob string) {
		writeFile(t, filepath.Join(folder, ".claude/settings.local.json"), `{"claudeMdExcludes": ["`+glob+`"]}`)
	}
	repository, worktree := filepath.Join(home, "repository"), filepath.Join(home, "worktree")
	writeFile(t, filepath.Join(repository, ".git/HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(repository, ".git/worktrees/w/commondir"), "../..\n")
	writeFile(t, filepath.Join(worktree, ".git"), "gitdir: "+filepath.Join(repository, ".git/worktrees/w")+"\n")
	local(repository, "main checkout")
	local(filepath.Join(repository, "sub"), "sub")
	local(worktree, "worktree")
	equal(t, of(repository), []string{"main checkout"})
	equal(t, of(filepath.Join(repository, "sub")), []string{"main checkout"})
	equal(t, of(worktree), []string{"main checkout"})
	// A home folder kept in git is no project of its folders.
	writeFile(t, filepath.Join(home, ".git/HEAD"), "ref: refs/heads/main\n")
	local(filepath.Join(home, "plain"), "plain")
	equal(t, of(filepath.Join(home, "plain")), []string{"plain"})
}
