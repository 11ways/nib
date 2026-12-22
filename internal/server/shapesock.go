package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/11ways/nib/internal/contact"
	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/hookstate"
	"github.com/11ways/nib/internal/platform"
)

const (
	// shapeRequestLimit bounds a request; a log's path, purpose and command fit many times over.
	shapeRequestLimit = 64 * 1024
	// shapeAgent is how the token report names what nib shape requests returned, as no agent is known to have asked.
	shapeAgent = "nib shape"
)

// Alert is contact's, for the shell, which has alerts of its own.
type Alert = contact.Alert

// contact.RuntimeDirectory is contact's, for the shell, whose logs are there.
func RuntimeDirectory() string { return contact.RuntimeDirectory() }

// ListenShape listens on the socket known by key; nil when the runtime folder is not private or another live server holds the socket
// already, the first one keeping it. A socket a dead server left is replaced.
func ListenShape(key string) (net.Listener, error) {
	if !hookstate.Private(contact.RuntimeDirectory(), true) {
		return nil, nil
	}
	path := contact.SocketPath(key)
	if conn, err := net.DialTimeout("unix", path, time.Second); err == nil {
		conn.Close()
		return nil, nil
	}
	_ = os.Remove(path)
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := platform.RestrictSocket(path); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

// ServeShape answers nib shape requests on listener until ctx ends, closing it then, which removes the socket.
func (s *Server) ServeShape(ctx context.Context, listener net.Listener) {
	go func() {
		<-ctx.Done()
		listener.Close()
	}()
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go s.answerShape(ctx, conn)
	}
}

// answerShape reads one request from conn and writes its answer.
func (s *Server) answerShape(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := bufio.NewReader(io.LimitReader(conn, shapeRequestLimit)).ReadBytes('\n')
	var request contact.Request
	if err == nil {
		err = json.Unmarshal(line, &request)
	}
	if err == nil && request.Mentioned == nil && request.Event == "" && !request.About && !filepath.IsAbs(request.Log) {
		err = fmt.Errorf("the log %q is not an absolute path", request.Log)
	}
	answer := contact.Answer{Status: 2}
	switch {
	case err != nil:
		answer.Error = err.Error()
	case request.About:
		answer = contact.Answer{About: s.about()}
	case request.Event != "":
		s.activity.told(request.Event, request.Agent)
		answer = contact.Answer{}
	case request.Mentioned != nil:
		answer = s.promptAnswer(request)
	default:
		answer = s.shapeAnswer(ctx, request)
	}
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_ = json.NewEncoder(conn).Encode(answer)
}

// shapeAnswer shapes the log a request names with this server's shell, judging its path as a read is judged; what it returns counts in the
// token report under shapeAgent.
func (s *Server) shapeAnswer(ctx context.Context, request contact.Request) contact.Answer {
	if s.options.Shell == nil {
		return contact.Answer{Status: 2, Error: "this nib server offers no nibash"}
	}
	arguments, _ := json.Marshal(request)
	end := s.shapes.begin(shapeAgent, "shape", false, arguments)
	tools := &engine.Context{
		Ctx:       ctx,
		Directory: s.options.Directory,
		Session:   s.engineSession(shapeAgent),
		Sandbox:   s.options.Sandbox,
		Authorize: func(context.Context, string, string) error { return nil },
		Names:     s.options.Names.For(s.defined, s.engineSession(shapeAgent)),
	}
	if s.options.Sandbox {
		roots, err := s.knownRoots()
		if err != nil {
			end(nil)
			return contact.Answer{Status: 2, Error: err.Error()}
		}
		tools.Roots = func(context.Context) ([]string, error) { return roots, nil }
	}
	text, err := s.options.Shell.Shape(ctx, request.Log, request.Command, request.Purpose, request.Exit, tools)
	if err != nil {
		end(nil)
		return contact.Answer{Status: 2, Error: err.Error()}
	}
	end(&mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}})
	return contact.Answer{Text: text}
}

// promptAnswer is what the main agent must be told of the named directories a message the user sent uses, one line each, after its context
// was dropped at the moment the request names, which the server applies now as its next call would.
func (s *Server) promptAnswer(request contact.Request) contact.Answer {
	main := s.engineSession("")
	s.seeding.Lock()
	defer s.seeding.Unlock()
	if request.Dropped > 0 {
		if moment := time.Unix(0, request.Dropped); s.engine.Store.Forget(main, moment) {
			s.defined.Forget(main, moment)
		}
	}
	return contact.Answer{Text: strings.Join(s.options.Names.For(s.defined, main).Prompted(request.Mentioned), "\n")}
}

// knownRoots are the roots the sandbox confines a nib shape request to: the client's, as last listed for one of its calls, or the server's
// directory for a client that has none; with neither known yet the sandbox allows nothing, as for a call.
func (s *Server) knownRoots() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, state := range s.sessions {
		params := key.InitializeParams()
		if params == nil || params.Capabilities == nil || params.Capabilities.RootsV2 == nil {
			return []string{s.options.Directory}, nil
		}
		state.mu.Lock()
		roots := state.roots
		state.mu.Unlock()
		if roots != nil {
			return roots, nil
		}
	}
	return nil, errors.New("the client's roots are not known yet, so the sandbox allows nothing")
}
