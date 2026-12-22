package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/11ways/nib/internal/engine"
)

// stuckShell runs calls that end only when they are told to, or with deaf when the test ends.
type stuckShell struct {
	fakeShell
	deaf    chan struct{}
	started chan struct{}
	cause   chan error
}

func (f *stuckShell) Run(ctx context.Context, key any, call ShellCall, tools *engine.Context) (engine.Result, error) {
	f.fakeShell.Run(ctx, key, call, tools)
	close(f.started)
	<-ctx.Done()
	f.cause <- context.Cause(ctx)
	if f.deaf != nil {
		<-f.deaf
	}
	return engine.Result{}, ctx.Err()
}

// ends serves one client whose nibash call runs, ends the server's context, and says how long Run took to return.
func ends(t *testing.T, shell *stuckShell) time.Duration {
	t.Helper()
	shell.started, shell.cause = make(chan struct{}), make(chan error, 1)
	s := New(Options{Directory: t.TempDir(), Shell: shell})
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, end := context.WithCancel(context.Background())
	defer end()
	served := make(chan error, 1)
	go func() { served <- s.Run(ctx, serverTransport) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if shell.deaf != nil {
		defer close(shell.deaf)
	}
	go session.CallTool(context.Background(), &mcp.CallToolParams{Name: "nibash", Arguments: map[string]any{"command": "sleep 100"}})
	<-shell.started
	start := time.Now()
	end()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the server waits for the call that runs")
	}
	if cause := <-shell.cause; !errors.Is(cause, ErrEnding) {
		t.Errorf("the call ended for %v, which does not tell that the server ends", cause)
	}
	took := time.Since(start)
	s.Close()
	if agents := shell.closedAgents(); len(agents) != 1 {
		t.Errorf("the shells closed are %v, want the main agent's", agents)
	}
	return took
}

func TestTheServerEndingEndsTheCallsThatRun(t *testing.T) {
	if took := ends(t, &stuckShell{}); took > time.Second {
		t.Errorf("a call that ends when told held the server for %s", took)
	}
}

func TestACallThatNeverEndsHoldsAnEndingServerOnlySoLong(t *testing.T) {
	before := endWait
	endWait = 200 * time.Millisecond
	defer func() { endWait = before }()
	if took := ends(t, &stuckShell{deaf: make(chan struct{})}); took > 5*time.Second {
		t.Errorf("a call deaf to its end held the server for %s", took)
	}
}

// slowShell takes its time to close.
type slowShell struct {
	fakeShell
	closing chan struct{}
}

func (f *slowShell) Close(key any) {
	close(f.closing)
	time.Sleep(200 * time.Millisecond)
	f.fakeShell.Close(key)
}

// A client's going forgets it on its own; the process ends once Close returned, so that must have ended the client's programs by then.
func TestCloseWaitsForAClientBeingForgotten(t *testing.T) {
	shell := &slowShell{closing: make(chan struct{})}
	c := connect(t, Options{Directory: t.TempDir(), Shell: shell}, nil, nil, false)
	c.call(t, &mcp.CallToolParams{Name: "nibash", Arguments: map[string]any{"command": "true"}})
	c.session.Close()
	<-shell.closing
	c.server.Close()
	if agents := shell.closedAgents(); len(agents) != 1 {
		t.Fatalf("Close returned with the shells of %v closed, want the main agent's", agents)
	}
}
