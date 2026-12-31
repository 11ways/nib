package relay

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// This test binary is the server of its relays: run with a relay's flags it plays the script its last argument names.
func TestMain(m *testing.M) {
	if client, after, rest, ok := Started(os.Args[1:]); ok {
		os.Exit(serveScript(client, after, rest))
	}
	os.Exit(m.Run())
}

// serveScript is a server that answers a request with its method, its own number (how many servers the script's folder saw start) and what it
// was started with. The methods die, ask and cancel do what they say, and tools/call never answers; the script "refuses" exits at once, and
// "mute" is killed at its first message.
func serveScript(client int, after string, rest []string) int {
	script, folder := rest[0], rest[1]
	number := 1
	for ; ; number++ {
		if file, err := os.OpenFile(filepath.Join(folder, strconv.Itoa(number)), os.O_CREATE|os.O_EXCL, 0o600); err == nil {
			file.Close()
			break
		}
	}
	if script == "refuses" {
		return 2
	}
	die := func() {
		self, _ := os.FindProcess(os.Getpid())
		_ = self.Kill()
		select {}
	}
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		if script == "mute" {
			die()
		}
		var m struct {
			ID     json.RawMessage
			Method string
			Result json.RawMessage
		}
		if err := json.Unmarshal(lines.Bytes(), &m); err != nil {
			return 1
		}
		switch {
		case m.Method == "die":
			// Half a line is no message.
			fmt.Print(`{"jsonrpc":"2.0","id":`)
			die()
		case m.Method == "ask":
			// Every server numbers its own requests from 1.
			fmt.Println(`{"jsonrpc":"2.0","id":1,"method":"roots/list"}`)
		case m.Method == "cancel":
			fmt.Println(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1,"reason":"over"}}`)
		case m.Method == "":
			fmt.Printf(`{"jsonrpc":"2.0","method":"heard","params":{"server":%d,"id":%s,"result":%s}}`+"\n", number, m.ID, m.Result)
		case m.Method == "tools/call":
			fmt.Printf(`{"jsonrpc":"2.0","method":"calling","params":{"server":%d}}`+"\n", number)
		case m.ID == nil:
			fmt.Printf(`{"jsonrpc":"2.0","method":"noted","params":{"server":%d,"method":%q}}`+"\n", number, m.Method)
		default:
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":{"server":%d,"method":%q,"client":%d,"after":%q}}`+"\n", m.ID, number, m.Method, client, after)
		}
	}
	return 7
}

// client is a relay's client in a test.
type client struct {
	t      *testing.T
	in     *io.PipeWriter
	lines  chan string
	status chan int
	folder string
	relay  *relay
}

func start(t *testing.T, script string) *client {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := &client{t: t, lines: make(chan string, 100), status: make(chan int, 1), folder: t.TempDir()}
	in, toRelay := io.Pipe()
	fromRelay, out := io.Pipe()
	c.in = toRelay
	c.relay = newRelay(self, []string{script, c.folder}, 4242, out, make(chan os.Signal, 1))
	c.relay.pause = time.Millisecond
	go func() {
		c.status <- c.relay.run(in)
		out.Close()
	}()
	go func() {
		defer close(c.lines)
		for lines := bufio.NewScanner(fromRelay); lines.Scan(); {
			c.lines <- lines.Text()
		}
	}()
	t.Cleanup(func() {
		toRelay.Close()
		for range c.lines {
		}
	})
	return c
}

func (c *client) send(lines ...string) {
	c.t.Helper()
	for _, line := range lines {
		if _, err := io.WriteString(c.in, line+"\n"); err != nil {
			c.t.Fatal(err)
		}
	}
}

// next is the next line the client gets.
func (c *client) next() string {
	c.t.Helper()
	select {
	case line, ok := <-c.lines:
		if !ok {
			c.t.Fatal("the relay ended")
		}
		return line
	case <-time.After(20 * time.Second):
		c.t.Fatal("no line came")
	}
	return ""
}

// expect fails unless the next line holds every part.
func (c *client) expect(parts ...string) string {
	c.t.Helper()
	line := c.next()
	for _, part := range parts {
		if !strings.Contains(line, part) {
			c.t.Fatalf("got %s, want it to hold %s", line, part)
		}
	}
	return line
}

func (c *client) ended() int {
	c.t.Helper()
	select {
	case status := <-c.status:
		return status
	case <-time.After(20 * time.Second):
		c.t.Fatal("the relay runs on")
	}
	return 0
}

func (c *client) servers() int {
	entries, _ := os.ReadDir(c.folder)
	return len(entries)
}

const (
	hello = `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`
	ready = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
)

// greet does the handshake with the first server.
func (c *client) greet() {
	c.t.Helper()
	c.send(hello, ready)
	c.expect(`"id":0`, `"server":1`, `"method":"initialize"`, `"client":4242`, `"after":""`)
	c.expect(`"noted"`, `"notifications/initialized"`)
}

// readied is what a server tells of the end of the handshake, which the relay sent it again.
func readied(server int) []string {
	return []string{`"method":"noted"`, fmt.Sprintf(`"server":%d`, server), `"notifications/initialized"`}
}

func TestANewServerTakesTheHandshakeAndTheCallsTheLastOneLeft(t *testing.T) {
	c := start(t, "plain")
	c.greet()
	c.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write"}}`)
	c.expect(`"calling"`, `"server":1`)
	c.send(`{"jsonrpc":"2.0","method":"die"}`, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	// The call may have done its work, so no other server gets it.
	c.expect(`"id":1`, `"error"`, "signal: killed", "while this call ran", "you can go on", "send it again now", "first check what it already did")
	// The client gave the handshake once and gets one answer to it.
	c.expect(`"method":"notifications/tools/list_changed"`)
	c.expect(readied(2)...)
	c.expect(`"id":2`, `"server":2`, `"method":"ping"`, `"client":4242`, "signal: killed", "took its place")
	c.in.Close()
	if status := c.ended(); status != 7 || c.servers() != 2 {
		t.Errorf("ended with %d after %d servers", status, c.servers())
	}
}

func TestARequestThatEndsEachServerIsNotSentToAThird(t *testing.T) {
	c := start(t, "plain")
	c.greet()
	c.send(`{"jsonrpc":"2.0","id":"a<b","method":"die"}`)
	c.expect(`list_changed`)
	c.expect(readied(2)...)
	c.expect(`"error"`, `"id":"a\u003cb"`)
	c.expect(`list_changed`)
	c.expect(readied(3)...)
	c.send(`{"jsonrpc":"2.0","id":5,"method":"ping"}`)
	c.expect(`"id":5`, `"server":3`)
}

func TestACancelledCallIsNotAnsweredWhenItsServerEnds(t *testing.T) {
	c := start(t, "plain")
	c.greet()
	c.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`)
	c.expect(`"calling"`)
	c.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	c.expect(`"noted"`, `"notifications/cancelled"`)
	c.send(`{"jsonrpc":"2.0","method":"die"}`)
	c.expect(`list_changed`)
}

func TestAnAnswerReachesOnlyTheServerThatAsked(t *testing.T) {
	c := start(t, "plain")
	c.greet()
	asked := func() string {
		t.Helper()
		c.send(`{"jsonrpc":"2.0","method":"ask"}`)
		var request struct{ ID json.RawMessage }
		if err := json.Unmarshal([]byte(c.expect(`"method":"roots/list"`)), &request); err != nil {
			t.Fatal(err)
		}
		return string(request.ID)
	}
	first := asked()
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":"one"}`, first))
	c.expect(`"heard"`, `"server":1`, `"id":1,`, `"result":"one"`)
	c.send(`{"jsonrpc":"2.0","method":"cancel"}`)
	c.expect(`"notifications/cancelled"`, `"requestId":`+first, `"reason":"over"`)
	c.send(`{"jsonrpc":"2.0","method":"die"}`)
	c.expect(`list_changed`)
	c.expect(readied(2)...)
	second := asked()
	if first == second {
		t.Fatalf("both servers' requests are %s", first)
	}
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":"late"}`, first), fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":"two"}`, second))
	c.expect(`"heard"`, `"server":2`, `"id":1,`, `"result":"two"`)
}

func TestAClientWithoutAHandshakeGetsNothingUnasked(t *testing.T) {
	// From protocol 2026-07-28 on each request brings what the handshake told, and a server sends no notification unasked.
	c := start(t, "plain")
	c.send(`{"jsonrpc":"2.0","id":1,"method":"server/discover"}`)
	c.expect(`"id":1`, `"server":1`)
	c.send(`{"jsonrpc":"2.0","method":"die"}`, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	c.expect(`"id":2`, `"server":2`)
}

func TestAServerThatRefusesItsSettingsEndsNib(t *testing.T) {
	c := start(t, "refuses")
	if status := c.ended(); status != 2 || c.servers() != 1 {
		t.Errorf("ended with %d after %d servers", status, c.servers())
	}
}

func TestTheRelayGivesUpOnServersThatNeverSayAWord(t *testing.T) {
	c := start(t, "mute")
	c.send(hello)
	c.expect(`"id":0`, `"error"`, "/mcp")
	if status := c.ended(); status != 1 || c.servers() != mutest {
		t.Errorf("ended with %d after %d servers", status, c.servers())
	}
}

func TestWhatTheClientSentBeforeItLeftIsAnswered(t *testing.T) {
	c := start(t, "plain")
	c.send(hello, ready, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	// The last line need not end.
	if _, err := io.WriteString(c.in, `{"jsonrpc":"2.0","id":2,"method":"ping"}`); err != nil {
		t.Fatal(err)
	}
	c.in.Close()
	var got []string
	for line := range c.lines {
		got = append(got, line)
	}
	if len(got) != 4 || !strings.Contains(got[3], `"id":2`) {
		t.Errorf("got %q", got)
	}
}

func TestASignalEndsNibBetweenTwoServers(t *testing.T) {
	c := start(t, "plain")
	c.relay.pause = time.Minute
	c.greet()
	c.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`)
	c.expect(`"calling"`)
	c.send(`{"jsonrpc":"2.0","method":"die"}`)
	c.expect(`"id":1`, `"error"`)
	c.relay.signals <- syscall.SIGTERM
	if status := c.ended(); status != 0 || c.servers() != 1 {
		t.Errorf("ended with %d after %d servers", status, c.servers())
	}
}

func TestStartedReadsWhatARelayPasses(t *testing.T) {
	own := []string{"--provider", "zemble=zemble"}
	for _, c := range []struct {
		args   []string
		client int
		after  string
		rest   []string
		ok     bool
	}{
		{nil, 0, "", nil, false},
		{own, 0, "", own, false},
		{[]string{"--relayed=x"}, 0, "", []string{"--relayed=x"}, false},
		{append([]string{"--relayed=12"}, own...), 12, "", own, true},
		{append([]string{"--relayed=12", "--after=it ended"}, own...), 12, "it ended", own, true},
	} {
		client, after, rest, ok := Started(c.args)
		if client != c.client || after != c.after || !slices.Equal(rest, c.rest) || ok != c.ok {
			t.Errorf("%q: %d, %q, %q, %v", c.args, client, after, rest, ok)
		}
	}
	for args, want := range map[string]bool{"": true, "--provider zemble=zemble": true, "--provider=a=b": true, "hook": false, "doctor": false, "--version": false, "--relayed=12": false} {
		if got := Serves(strings.Fields(args)); got != want {
			t.Errorf("Serves(%q) is %v", args, got)
		}
	}
}
