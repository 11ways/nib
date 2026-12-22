package server

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/11ways/nib/internal/hookstate"
)

func TestStatusTellsWhatIsWrongWithNib(t *testing.T) {
	directory := t.TempDir()
	log := filepath.Join(directory, "a.txt")
	file(t, log, "a\n")
	provider, model := Alert{"provider:zemble", "the provider zemble: gone"}, Alert{AlertModel + "x", "Key limit exceeded"}
	c := connect(t, Options{Directory: directory, Shell: &fakeShell{alerts: []Alert{model}}, Alerts: []Alert{provider}, Hooked: true}, nil, nil, false)
	ids := func() (ids []string) {
		listed, _ := c.status(t, &mcp.CallToolParams{Name: "nibash_status"})["alerts"].([]any)
		for _, a := range listed {
			ids = append(ids, a.(map[string]any)["id"].(string))
		}
		return ids
	}
	if got := ids(); !reflect.DeepEqual(got, []string{model.ID, provider.ID}) {
		t.Fatalf("alerts %v", got)
	}
	if got := text(c.call(t, &mcp.CallToolParams{Name: "nibash_status"})); got != "alert: Key limit exceeded\nalert: the provider zemble: gone" {
		t.Fatalf("as text: %s", got)
	}
	// Claude Code's hook tells of every call; after some without a word it is missing, until it tells one.
	for range unhookedAfter {
		c.call(t, &mcp.CallToolParams{Name: "read", Arguments: map[string]any{"paths": log}})
	}
	if got := ids(); len(got) != 3 || got[2] != "hook" {
		t.Fatalf("a hook that says nothing is alerted to: %v", got)
	}
	c.server.activity.told(hookstate.EventTool, "")
	if got := ids(); len(got) != 2 {
		t.Fatalf("a hook that told something is there: %v", got)
	}
}

func TestDoctorAsksEachRunningServerOnceWhatItIs(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	if servers, older, silent := Running(context.Background()); len(servers)+older+silent != 0 {
		t.Fatalf("with no folder of sockets nothing runs: %v %d %d", servers, older, silent)
	}
	directory := t.TempDir()
	s := New(Options{Directory: directory, Version: "v9", Shell: &fakeShell{alerts: []Alert{{"model:x", "refused"}}}, Alerts: []Alert{{"provider:z", "gone"}}})
	// Under Claude Code a server listens by session and by process.
	serving(t, s, "claude-s1")
	serving(t, s, "claude-pid-1")
	// answering listens like a server of another make: one that refuses the question as a nib from before it did, and one that hangs.
	answering := func(key string, answer func(net.Conn)) {
		listener, err := ListenShape(key)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { listener.Close() })
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				go answer(conn)
			}
		}()
	}
	old := func(conn net.Conn) {
		_ = json.NewDecoder(conn).Decode(&ShapeRequest{})
		_ = json.NewEncoder(conn).Encode(ShapeAnswer{Status: 2, Error: `the log "" is not an absolute path`})
		conn.Close()
	}
	answering("claude-s2", old)
	answering("claude-pid-2", old)
	answering("nib-3", func(conn net.Conn) { conn.Close() })
	file(t, SocketPath("dead"), "")
	servers, older, silent := Running(context.Background())
	want := []About{{Pid: os.Getpid(), Version: "v9", Directory: directory, Alerts: []Alert{{"model:x", "refused"}, {"provider:z", "gone"}}}}
	if !reflect.DeepEqual(servers, want) || older != 1 || silent != 1 {
		t.Fatalf("got %+v, %d older, %d silent", servers, older, silent)
	}
}

func TestAServerKnowsItsProgramWasReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nib")
	file(t, path, "one")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	program := executable{path, info}
	if program.replaced() {
		t.Fatal("the same file is no other program")
	}
	next := path + ".new"
	file(t, next, "two")
	if err := os.Chtimes(next, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	if !program.replaced() {
		t.Fatal("another file stands there now, even of the same size and time")
	}
	os.Remove(path)
	if !program.replaced() {
		t.Fatal("the file is gone")
	}
	if (executable{}).replaced() {
		t.Fatal("a program never known is not called replaced")
	}
}

func TestAnExchangeEndsWithItsContext(t *testing.T) {
	here, there := net.Pipe()
	defer there.Close()
	go func() { _ = json.NewDecoder(there).Decode(&ShapeRequest{}) }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, ok := exchange(ctx, here, ShapeRequest{About: true}); ok || time.Since(started) > 5*time.Second {
		t.Fatalf("ok %v after %s", ok, time.Since(started))
	}
}
