package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/relay"
)

// runWorktree is nib worktree add, for programs that run git themselves: git worktree add with the same words, output and exit status, whose
// new worktree shares its files' data on disk with the one it runs in where it can.
func runWorktree(args []string) int {
	if len(args) == 0 || args[0] != "add" {
		fmt.Fprintln(os.Stderr, "nib worktree: only nib worktree add ARGS, which takes git worktree add's; git does the rest")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), relay.Endings()...)
	defer stop()
	git := func(words ...string) error {
		cmd := exec.CommandContext(ctx, "git", words...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		// git takes back a worktree it is making when it is told to end.
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		return cmd.Run()
	}
	// git takes a path from the folder it is in, whatever links the shell went through to get there.
	directory, err := os.Getwd()
	if err == nil {
		directory, err = filepath.EvalSymlinks(directory)
	}
	handled := false
	if err == nil && !engine.GitElsewhere(os.LookupEnv) {
		handled, err = engine.AddWorktree(ctx, directory, args[1:], git)
	}
	if !handled {
		err = git(append([]string{"worktree"}, args...)...)
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		return exit.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "nib worktree:", err)
	return 1
}
