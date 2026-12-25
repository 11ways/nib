package nibash

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/sh/interp"
)

// worktreeAdd runs git worktree add so that the new worktree shares its files' data on disk with the one the command runs in, where the
// filesystem can (engine.AddWorktree); handled is false where git is to do it all.
func (c *call) worktreeAdd(ctx context.Context, name string, args []string) (handled bool, err error) {
	if filepath.Base(name) != "git" || c.tools.Sandbox {
		return false, nil
	}
	globals, dirs, subcommand, rest, ok := gitArgs(args)
	if !ok || subcommand != "worktree" || len(rest) == 0 || rest[0] != "add" || len(globals) != 2*len(dirs) {
		return false, nil
	}
	hc := interp.HandlerCtx(ctx)
	variables := func(name string) (string, bool) {
		v := hc.Env.Get(name)
		return v.String(), v.IsSet()
	}
	if programSetup(hc) != "" || engine.GitElsewhere(variables) {
		return false, nil
	}
	directory := hc.Dir
	for _, d := range dirs {
		directory = absolute(directory, d)
	}
	if directory, err = filepath.EvalSymlinks(directory); err != nil {
		return false, nil
	}
	// git's own words, up to its subcommand.
	git := args[:len(args)-len(rest)-1]
	return engine.AddWorktree(ctx, directory, rest[1:], func(words ...string) error {
		return c.runReal(ctx, append(slices.Clone(git), words...))
	})
}
