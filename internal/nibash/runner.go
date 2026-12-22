package nibash

import (
	"context"

	"github.com/11ways/nib/internal/sh/interp"
)

// runnerOf is the interpreter a handler runs in: the call's own, or a copy of it for a subshell, a $(...), or a pipeline stage but the last.
func runnerOf(ctx context.Context) *interp.Runner { return interp.HandlerCtx(ctx).Runner() }

// inShell says whether a handler runs in the call's own interpreter, the shell bash's $$ names, rather than in a subshell's copy of it.
func (c *call) inShell(ctx context.Context) bool {
	return c.runner != nil && runnerOf(ctx) == c.runner
}
