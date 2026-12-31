// Package relay is what a client starts as nib: a small process that passes messages between the client and the server, which is nib again in
// a process of its own, and starts another server when that one dies. An interactive Claude Code session whose server was killed loses its
// tools until the user reconnects it, though Claude Code itself may have started it again; a relay's connection never ends.
//
// Every session keeps a relay beside its server, so it must stay small. As nib's hook does, it runs in its package's init, before the
// packages only the server uses are set up, and so it imports few.
package relay

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func init() {
	if Serves(os.Args[1:]) {
		os.Exit(run(os.Args[1:]))
	}
}

// The flags a relay starts its server with, before the client's own. A relay may start a newer nib than itself, as after an install, so what
// they mean must not change.
const (
	// clientFlag is the pid of the client, which is not the server's parent.
	clientFlag = "--relayed="
	// afterFlag is what became of the server before this one.
	afterFlag = "--after="
)

const (
	// settled is how long a server runs before its end is no failed start, after which the next one starts at once.
	settled = 30 * time.Second
	// firstPause and longestPause bound the wait before the next server after one that ended sooner, doubled each time.
	firstPause, longestPause = 250 * time.Millisecond, 30 * time.Second
	// mutest is how many servers in a row may end without a word to what they were asked before the relay gives up, half a minute in all.
	mutest = 8
	// sends is how many servers a request may be sent to: one that ends each of them must not go on doing so.
	sends = 2
	// drain is how long the last words of a server that ended are waited for, should something hold its output open.
	drain = 2 * time.Second
)

// Serves says whether nib was started as a client starts it, with nothing but the server's own flags, and so runs as a relay.
func Serves(args []string) bool { return len(args) == 0 || strings.HasPrefix(args[0], "--provider") }

// Started reads the flags of a server a relay started: the client's pid, what became of the server before it, "" for the first, and the
// client's own flags; ok is false for a nib no relay started.
func Started(args []string) (client int, after string, rest []string, ok bool) {
	if len(args) == 0 {
		return 0, "", args, false
	}
	value, relayed := strings.CutPrefix(args[0], clientFlag)
	client, err := strconv.Atoi(value)
	if !relayed || err != nil {
		return 0, "", args, false
	}
	rest = args[1:]
	if len(rest) > 0 {
		if text, ok := strings.CutPrefix(rest[0], afterFlag); ok {
			after, rest = text, rest[1:]
		}
	}
	return client, after, rest, true
}

// Endings are the signals that end nib after the programs it runs, which a signal nib does not take would leave running. The end of the
// terminal is one, but for a nib whose parent had it ignored, as nohup does.
func Endings() []os.Signal {
	signals := []os.Signal{syscall.SIGTERM, syscall.SIGINT}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	return signals
}

func run(args []string) int {
	program, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "nib:", err)
		return 1
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, Endings()...)
	return newRelay(program, args, os.Getppid(), os.Stdout, signals).run(os.Stdin)
}

// message is one line between client and server.
type message struct {
	line []byte
	// id is a request's or an answer's, as JSON; method is "" for an answer.
	id, method string
	// sent is how many servers it was sent to, and unread that the last of them ended before it had all of it.
	sent   int
	unread bool
	// silent marks a request of the relay's own, whose answer is not for the client.
	silent bool
}

func (m message) request() bool { return m.id != "" && m.method != "" }
func (m message) answer() bool  { return m.id != "" && m.method == "" }

type relay struct {
	program string
	args    []string
	client  int
	signals chan os.Signal
	// pause is firstPause, but in tests.
	pause time.Duration
	// left is closed once the client sends no more.
	left chan struct{}
	// out is written by one goroutine at a time: the one that reads the server, and between two servers the main one.
	out io.Writer

	mu     sync.Mutex
	change *sync.Cond
	// queue is what no server was sent yet, and open the requests the server has not answered, both oldest first.
	queue, open []message
	// hello and ready are the client's side of the handshake, which each later server is sent again; greeted and readied that the first
	// server answered the one and was sent the other.
	hello, ready     message
	greeted, readied bool
	// round numbers the servers, spoke is whether this one said anything, over that it ended, and closed that the client sends no more.
	round               int
	spoke, over, closed bool
}

func newRelay(program string, args []string, client int, out io.Writer, signals chan os.Signal) *relay {
	r := &relay{program: program, args: args, client: client, out: out, signals: signals, pause: firstPause, left: make(chan struct{}), round: 1}
	r.change = sync.NewCond(&r.mu)
	return r
}

// run keeps a server running until the client leaves, a signal ends nib or no server starts, and returns nib's exit status.
func (r *relay) run(client io.Reader) int {
	go r.listen(client)
	after, quick, mute := "", 0, 0
	for {
		began := time.Now()
		state, ended, err := r.serve(after)
		status := 1
		if state != nil && state.ExitCode() >= 0 {
			status = state.ExitCode()
		}
		r.mu.Lock()
		spoke, closed, asked := r.spoke, r.closed, len(r.open)+len(r.queue) > 0
		r.mu.Unlock()
		if ended || closed {
			return status
		}
		why := fmt.Sprintf("nib's server ended at %s (%s)", time.Now().Format("15:04"), how(state, err))
		if r.round == 1 && !spoke && (state == nil || state.Exited()) {
			// It refused its flags or settings and said why, which another would do too.
			if err != nil {
				fmt.Fprintln(os.Stderr, "nib:", err)
			}
			return status
		}
		fmt.Fprintln(os.Stderr, "nib: "+why)
		if quick++; time.Since(began) >= settled {
			quick = 0
		}
		for _, m := range r.settle(quick > 0) {
			r.fail(m, why+" while this call ran. Another one takes its place, so nib works and you can go on. If the call only reads, send it again now. If it changes or runs something, first check what it already did, as that stays done and programs it started may still run; then send again what is still needed.")
		}
		if spoke || !asked {
			mute = 0
		} else if mute++; mute == mutest {
			r.giveUp(why)
			return 1
		}
		if quick > 0 {
			select {
			case <-time.After(min(r.pause<<min(quick-1, 16), longestPause)):
			case <-r.signals:
				return 0
			case <-r.left:
				return 0
			}
		}
		after = why + ", and this one took its place, so nib works and you can go on. The jobs and timers it had are gone: start again those still needed, but first check for programs of theirs that still run"
	}
}

// how is how a server ended, or why it did not start.
func how(state *os.ProcessState, err error) string {
	if state == nil {
		return err.Error()
	}
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGKILL {
		return state.String() + "; a system that runs out of memory does that"
	}
	return state.String()
}

// serve runs one server until it ends; ended is whether a signal told nib to end, which it passed on.
func (r *relay) serve(after string) (state *os.ProcessState, ended bool, err error) {
	r.mu.Lock()
	r.spoke, r.over = false, false
	r.mu.Unlock()
	in, toServer, err := os.Pipe()
	if err != nil {
		return nil, false, err
	}
	fromServer, out, err := os.Pipe()
	if err != nil {
		in.Close()
		toServer.Close()
		return nil, false, err
	}
	args := []string{clientFlag + strconv.Itoa(r.client)}
	if after != "" {
		args = append(args, afterFlag+after)
	}
	cmd := exec.Command(r.program, append(args, r.args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, os.Stderr
	err = cmd.Start()
	in.Close()
	out.Close()
	if err != nil {
		toServer.Close()
		fromServer.Close()
		return nil, false, err
	}
	sent, read, gone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(sent)
		r.send(toServer)
	}()
	go func() {
		defer close(read)
		r.receive(fromServer)
	}()
	go func() {
		defer close(gone)
		_ = cmd.Wait()
	}()
	for running := true; running; {
		select {
		case sig := <-r.signals:
			ended = true
			if cmd.Process.Signal(sig) != nil {
				// Windows sends no such signal; a server whose client leaves ends too.
				toServer.Close()
			}
		case <-gone:
			running = false
		}
	}
	select {
	case <-r.signals:
		// One sent to the server too, as to their whole process group.
		ended = true
	default:
	}
	select {
	case <-read:
	case <-time.After(drain):
	}
	fromServer.Close()
	<-read
	r.mu.Lock()
	r.over = true
	r.change.Broadcast()
	r.mu.Unlock()
	toServer.Close()
	<-sent
	return cmd.ProcessState, ended, nil
}

// listen queues what the client sends until it sends no more.
func (r *relay) listen(client io.Reader) {
	lines := bufio.NewReader(client)
	for {
		line, err := lines.ReadBytes('\n')
		if len(line) > 0 {
			if err != nil {
				line = append(line, '\n')
			}
			r.fromClient(line)
		}
		if err != nil {
			break
		}
	}
	r.mu.Lock()
	r.closed = true
	r.change.Broadcast()
	r.mu.Unlock()
	close(r.left)
}

// send writes the queue to a server, and closes its input once the client left and all it sent is written.
func (r *relay) send(server io.WriteCloser) {
	defer server.Close()
	for {
		m, ok := r.next()
		if !ok {
			return
		}
		if _, err := server.Write(m.line); err != nil {
			r.mu.Lock()
			if i := r.asked(m.id); m.request() && i >= 0 {
				r.open[i].unread = true
			}
			r.mu.Unlock()
			return
		}
	}
}

// next takes the next message for the server from the queue, waiting for one; ok is false once there will be none.
func (r *relay) next() (m message, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for len(r.queue) == 0 && !r.over && !r.closed {
		r.change.Wait()
	}
	if r.over || len(r.queue) == 0 {
		return m, false
	}
	m, r.queue = r.queue[0], r.queue[1:]
	switch {
	case m.request():
		m.sent++
		r.open = append(r.open, m)
	case m.method == methodReady:
		r.readied = true
	}
	return m, true
}

// receive passes what a server writes on to the client. A line it did not finish is no message.
func (r *relay) receive(server io.Reader) {
	lines := bufio.NewReader(server)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return
		}
		if line = r.fromServer(line); line != nil {
			_, _ = r.out.Write(line)
		}
	}
}

// The methods the relay acts on; every other message only passes through.
const (
	methodHello     = "initialize"
	methodReady     = "notifications/initialized"
	methodCancelled = "notifications/cancelled"
	methodCall      = "tools/call"
	methodTools     = "notifications/tools/list_changed"
)

// parse reads what the relay needs of a line, and the id of the request a cancellation names; a line that is no message passes as it is.
func parse(line []byte) (m message, cancels string) {
	var read struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	m.line = line
	if json.Unmarshal(line, &read) != nil {
		return m, ""
	}
	m.id, m.method = identifier(read.ID), read.Method
	if m.method == methodCancelled {
		var params struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		_ = json.Unmarshal(read.Params, &params)
		cancels = identifier(params.RequestID)
	}
	return m, cancels
}

// identifier is a JSON id written one way, as client and server may escape a string differently; "" for none.
func identifier(raw json.RawMessage) string {
	var text string
	switch {
	case string(raw) == "null":
		return ""
	case json.Unmarshal(raw, &text) == nil:
		return quoted(text)
	}
	return string(raw)
}

func quoted(text string) string {
	data, _ := json.Marshal(text)
	return string(data)
}

// with is the JSON object line with value where keys lead, each naming an object in the one before.
func with(line []byte, value string, keys ...string) []byte {
	var object map[string]json.RawMessage
	if json.Unmarshal(line, &object) != nil || object == nil {
		return line
	}
	if len(keys) > 1 {
		value = string(with(object[keys[0]], value, keys[1:]...))
	}
	object[keys[0]] = json.RawMessage(value)
	data, err := json.Marshal(object)
	if err != nil {
		return line
	}
	return append(data, '\n')
}

// Each server numbers its requests from 1, so the client gets them under ids that name the server too: an answer to one that ended must not
// pass for the answer to another's.
func (r *relay) prefix() string { return fmt.Sprintf("nib-%d-", r.round) }

// asked is where the request id is in open, -1 when it is not. The caller holds mu.
func (r *relay) asked(id string) int {
	return slices.IndexFunc(r.open, func(m message) bool { return m.id == id })
}

// fromClient queues a line of the client's for the server.
func (r *relay) fromClient(line []byte) {
	m, cancels := parse(line)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case m.answer():
		var name string
		_ = json.Unmarshal([]byte(m.id), &name)
		id, current := strings.CutPrefix(name, r.prefix())
		if !current {
			return
		}
		m.line = with(line, id, "id")
	case m.method == methodHello:
		r.hello = m
	case m.method == methodReady:
		r.ready = m
	case cancels != "":
		// The client waits for no answer any more, so none is made up should the server end.
		if i := r.asked(cancels); i >= 0 {
			r.open = slices.Delete(r.open, i, i+1)
		}
	}
	r.queue = append(r.queue, m)
	r.change.Broadcast()
}

// fromServer is what the client gets for a line of the server's, nil for nothing.
func (r *relay) fromServer(line []byte) []byte {
	m, cancels := parse(line)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spoke = true
	switch {
	case m.answer():
		i := r.asked(m.id)
		if i < 0 {
			return line
		}
		request := r.open[i]
		r.open = slices.Delete(r.open, i, i+1)
		r.greeted = r.greeted || request.method == methodHello
		if request.silent {
			if !r.readied {
				return nil
			}
			// This server may be another nib than the last, or offer a provider's tools the last did not.
			return []byte(`{"jsonrpc":"2.0","method":"` + methodTools + `"}` + "\n")
		}
	case m.request():
		return with(line, quoted(r.prefix()+m.id), "id")
	case cancels != "":
		return with(line, quoted(r.prefix()+cancels), "params", "requestId")
	}
	return line
}

// settle readies the queue for the next server after one ended, soon after it started or not: the handshake again, then the requests the last
// one left unanswered, but for those it returns. A tool call may have done its work, so only one the server never had goes to another.
func (r *relay) settle(soon bool) (lost []message) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var again []message
	if r.greeted {
		hello := r.hello
		hello.silent = true
		again = append(again, hello)
	}
	for _, m := range r.open {
		if !soon {
			// It is not what ended the server, or not at once.
			m.sent = 1
		}
		switch {
		case m.silent:
		case m.unread:
			m.sent, m.unread = m.sent-1, false
			again = append(again, m)
		case m.method == methodCall || m.sent >= sends && m.method != methodHello:
			lost = append(lost, m)
		default:
			again = append(again, m)
		}
	}
	if r.readied {
		// Right after the hello, which is first whether it is the client's own or the relay's.
		again = slices.Insert(again, min(1, len(again)), r.ready)
	}
	// Answers still queued are to the server that ended.
	r.queue = append(again, slices.DeleteFunc(r.queue, message.answer)...)
	r.open = nil
	r.round++
	return lost
}

// giveUp answers all the client waits for once no server starts.
func (r *relay) giveUp(why string) {
	why += fmt.Sprintf(", as the %d before it did, without a word. nib is not available until you reconnect it (/mcp in Claude Code); nib doctor may tell what is wrong.", mutest-1)
	fmt.Fprintln(os.Stderr, "nib: "+why)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.queue {
		if m.request() && !m.silent {
			r.fail(m, why)
		}
	}
}

// fail answers the request m with an error.
func (r *relay) fail(m message, why string) {
	fmt.Fprintf(r.out, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":%s}}`+"\n", m.id, quoted(why))
}
