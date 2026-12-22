package server

import (
	"context"
	"errors"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrEnding is the cause of the context of each call that runs when the server is told to end, for a shell that must end its programs
// before whoever ends nib loses patience and kills it.
var ErrEnding = errors.New("nib is ending")

// endWait bounds how long an ending server waits for its calls: longer than nibash gives a program that ignores SIGTERM.
var endWait = 6 * time.Second

// Run serves t until its client goes or ctx ends. The SDK waits for every call that runs and tells none, so ctx's end ends them here; one
// deaf to that holds the server for endWait at most.
func (s *Server) Run(ctx context.Context, t mcp.Transport) error {
	served := make(chan error, 1)
	go func() { served <- s.Server.Run(ctx, t) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	s.end()
	select {
	case err := <-served:
		return err
	case <-time.After(endWait):
		return ctx.Err()
	}
}

// untilEnding is ctx, ended with ErrEnding as its cause when the server ends; call done once the call it is for returned.
func (s *Server) untilEnding(ctx context.Context) (call context.Context, done func()) {
	call, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(s.ending, func() { cancel(ErrEnding) })
	return call, func() {
		stop()
		cancel(nil)
	}
}
