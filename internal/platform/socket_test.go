package platform

import (
	"bufio"
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// listening answers each request on a socket of its own with what answer gives, "" for silence, and returns the socket's path.
func listening(t *testing.T, answer func(request string) string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Skip("no Unix sockets here: ", err)
	}
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended); listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				request, _ := bufio.NewReaderSize(conn, 1<<20).ReadString('\n')
				text := answer(request)
				if text == "" {
					<-ended
				}
				conn.Write([]byte(text))
			}()
		}
	}()
	return path
}

func TestAskSocketSendsALineAndReadsOneBack(t *testing.T) {
	path := listening(t, func(request string) string { return "got " + request })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, size := range []int{1, 5000, 700_000} {
		sent := strings.Repeat("x", size)
		if answer, reached, err := AskSocket(ctx, path, []byte(sent+"\n")); string(answer) != "got "+sent || !reached || err != nil {
			t.Errorf("%d bytes came back as %d, %v, %v", size, len(answer), reached, err)
		}
	}
}

func TestAskSocketTellsNoListenerFromOneThatDoesNotAnswer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, reached, err := AskSocket(ctx, filepath.Join(t.TempDir(), "none"), []byte("x\n")); reached || err == nil {
		t.Errorf("no socket: %v %v", reached, err)
	}
	started := time.Now()
	_, reached, err := AskSocket(ctx, listening(t, func(string) string { return "" }), []byte("x\n"))
	if !reached || err == nil || time.Since(started) > 5*time.Second {
		t.Errorf("a silent one: %v %v after %s", reached, err, time.Since(started))
	}
	if _, reached, err := AskSocket(context.Background(), listening(t, func(string) string { return "half" }), []byte("x\n")); !reached || err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("an answer that ends early: %v %v", reached, err)
	}
}
