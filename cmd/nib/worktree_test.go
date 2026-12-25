package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/11ways/nib/internal/platform"
)

func TestWorktreeAddIsGitsWithClonedFiles(t *testing.T) {
	folder := t.TempDir()
	if !platform.MayClone(folder) {
		// The temporary folder may be in memory where another is on a disk whose files can share their data.
		if disk, err := os.MkdirTemp("/var/tmp", "nib-worktree-"); err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(disk) })
			folder = disk
		}
	}
	repository := filepath.Join(folder, "main")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repository, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	if err := os.MkdirAll(filepath.Join(repository, "below"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, "big.txt"), []byte(strings.Repeat("a line of it\n", 400_000)), 0o644); err != nil {
		t.Fatal(err)
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "one")

	// Run through a link, from a folder below the repository's own: git takes the path from where that really is.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(repository, "below"), link); err != nil {
		t.Skip(err)
	}
	t.Chdir(link)
	printed, err := os.Create(filepath.Join(t.TempDir(), "printed"))
	if err != nil {
		t.Fatal(err)
	}
	defer printed.Close()
	stdout, stderr := os.Stdout, os.Stderr
	run := func(args ...string) (int, string) {
		t.Helper()
		_ = printed.Truncate(0)
		_, _ = printed.Seek(0, 0)
		os.Stdout, os.Stderr = printed, printed
		defer func() { os.Stdout, os.Stderr = stdout, stderr }()
		status := runWorktree(args)
		text, _ := os.ReadFile(printed.Name())
		return status, string(text)
	}
	status, text := run("add", "-b", "side", "../../side")
	if status != 0 || !strings.HasPrefix(text, "Preparing worktree (new branch 'side')\nHEAD is now at ") {
		t.Fatalf("%d: %s", status, text)
	}
	side := filepath.Join(folder, "side")
	if got := git("-C", side, "status", "--porcelain", "--branch"); got != "## side\n" {
		t.Errorf("its status: %s", got)
	}
	if out, err := exec.Command("filefrag", "-v", filepath.Join(side, "big.txt")).CombinedOutput(); err == nil && platform.MayClone(folder) && !strings.Contains(string(out), "shared") {
		t.Errorf("its file has data of its own:\n%s", out)
	}
	// What git refuses, and what nib leaves to it, ends as git ends it.
	if status, text := run("add", "../../side"); status != 128 || !strings.Contains(text, "already exists") {
		t.Errorf("a path that is taken: %d: %s", status, text)
	}
	if status, text := run("add", "--no-such-option", "../../x"); status != 129 {
		t.Errorf("an option git has not: %d: %s", status, text)
	}
	if status, text := run("list"); status != 2 || !strings.Contains(text, "only nib worktree add") {
		t.Errorf("another subcommand: %d: %s", status, text)
	}
}
