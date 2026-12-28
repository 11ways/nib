//go:build unix

package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// pipe makes a named pipe and a program that writes text to it once someone reads it, whose end write tells.
func (f *fixture) pipe(name, text string) (write chan error) {
	f.t.Helper()
	if err := unix.Mkfifo(f.path(name), 0o600); err != nil {
		f.t.Skip(err)
	}
	write = make(chan error, 1)
	go func() {
		file, err := os.OpenFile(f.path(name), os.O_WRONLY, 0)
		if err == nil {
			_, err = file.WriteString(text)
			file.Close()
		}
		write <- err
	}()
	return write
}

// TestLinesTellTheBytesOfALineAndWhetherItEnds reads files whose lines nib shows otherwise than they are.
func TestLinesTellTheBytesOfALineAndWhetherItEnds(t *testing.T) {
	f := newFixture(t)
	for name, content := range map[string]string{"plain": "a\nb\n", "open": "a\nb", "crlf": "\xef\xbb\xbfa\r\nb\r\n\r\nc", "latin1": "a\xe9\r\nb", "empty": "", "bom": "\xef\xbb\xbf"} {
		f.put(name, content)
	}
	for name, want := range map[string]string{
		"plain":  `1 "a" "a" true;2 "b" "b" true;`,
		"open":   `1 "a" "a" true;2 "b" "b" false;`,
		"crlf":   `1 "a" "\ufeffa\r" true;2 "b" "b\r" true;3 "" "\r" true;4 "c" "c" false;`,
		"latin1": "1 \"a\ufffd\"" + ` "a\xe9\r" true;2 "b" "b" false;`,
		"empty":  "",
		"bom":    `1 "" "\ufeff" false;`,
	} {
		source, err := f.engine.OpenSource(f.ctx, f.path(name))
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		_ = source.Lines(func(line int, text, raw string, ended bool) bool {
			got += fmt.Sprintf("%d %q %q %v;", line, text, raw, ended)
			return true
		})
		if got != want {
			t.Errorf("%s: got %s\nwant %s", name, got, want)
		}
	}
}

func linesOf(t *testing.T, source *Source) []string {
	t.Helper()
	var lines []string
	if err := source.Lines(func(_ int, text, _ string, _ bool) bool { lines = append(lines, text); return true }); err != nil {
		t.Fatal(err)
	}
	return lines
}

func TestAPipeIsReadOnceByTheOneWhoAsksForAStream(t *testing.T) {
	f := newFixture(t)
	written := f.pipe("p", "one\ntwo")
	time.Sleep(20 * time.Millisecond)
	// No tool that wants a file opens the pipe, which would end its writer.
	if _, err := f.engine.OpenSource(f.ctx, f.path("p")); !errors.Is(err, ErrNotRegular) {
		t.Fatal(err)
	}
	for _, path := range []string{"p", "p:1-2", "p:table", "p:select 1"} {
		if _, err := f.engine.Read(f.ctx, ReadArgs{Paths: []string{path}}); err == nil {
			t.Fatalf("read of %s went through", path)
		}
	}
	if _, err := f.engine.Read(f.ctx, ReadArgs{Paths: []string{"p"}, Plain: true}); err == nil || err.Error() != "p: Only regular files are supported" {
		t.Fatal(err)
	}
	if _, err := f.engine.Grep(f.ctx, GrepArgs{Pattern: "one", Paths: []string{"p"}}); err == nil {
		t.Fatal("grep went through")
	}
	select {
	case err := <-written:
		t.Fatalf("the writer ended with %v before anyone read it", err)
	default:
	}
	source, err := f.engine.OpenStream(f.ctx, f.path("p"), Streams{})
	if err != nil {
		t.Fatal(err)
	}
	if !source.Streamed() || source.View != nil || source.Display() != "p" {
		t.Fatalf("%+v", source)
	}
	if got := linesOf(t, source); !slices.Equal(got, []string{"one", "two"}) {
		t.Fatalf("read %q", got)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if err := source.Lines(func(int, string, string, bool) bool { return true }); err == nil {
		t.Fatal("a stream was read twice")
	}
}

func TestAStreamsWriterMayComeLateAndACancelEndsTheWait(t *testing.T) {
	f := newFixture(t)
	if err := unix.Mkfifo(f.path("late"), 0o600); err != nil {
		t.Skip(err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = os.WriteFile(f.path("late"), []byte("late\n"), 0)
	}()
	source, err := f.engine.OpenStream(f.ctx, f.path("late"), Streams{})
	if err != nil {
		t.Fatal(err)
	}
	if got := linesOf(t, source); !slices.Equal(got, []string{"late"}) {
		t.Fatalf("read %q", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	waiting := *f.ctx
	waiting.Ctx = ctx
	started := time.Now()
	if _, err := f.engine.OpenStream(&waiting, f.path("late"), Streams{}); !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > time.Second {
		t.Fatalf("%v after %s", err, time.Since(started))
	}
	// A read that waits ends too, its writer there but silent.
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	waiting.Ctx = ctx
	go func() {
		if file, err := os.OpenFile(f.path("late"), os.O_WRONLY, 0); err == nil {
			defer file.Close()
			<-ctx.Done()
			time.Sleep(time.Second)
		}
	}()
	if source, err = f.engine.OpenStream(&waiting, f.path("late"), Streams{}); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, cancel)
	started = time.Now()
	if err := source.Lines(func(int, string, string, bool) bool { return true }); err == nil || time.Since(started) > 700*time.Millisecond {
		t.Fatalf("%v after %s", err, time.Since(started))
	}
}

func TestOnlyStreamsThatAreSafeToReadOpen(t *testing.T) {
	f := newFixture(t)
	null, err := f.engine.OpenStream(f.ctx, "/dev/null", Streams{})
	if err != nil {
		t.Fatal(err)
	}
	if got := linesOf(t, null); len(got) != 0 {
		t.Fatalf("/dev/null holds %q", got)
	}
	if _, err := os.Stat("/dev/zero"); err == nil {
		if _, err := f.engine.OpenStream(f.ctx, "/dev/zero", Streams{}); !errors.Is(err, ErrDevice) {
			t.Fatal(err)
		}
	}
	if _, err := f.engine.OpenStream(f.ctx, f.directory, Streams{}); !errors.Is(err, ErrDirectory) {
		t.Fatal(err)
	}
	// A descriptor's path is the shell's descriptor, never nib's own, however it is named.
	if err := os.Symlink("/dev/stdin", f.path("in")); err != nil {
		t.Fatal(err)
	}
	shell := Streams{Descriptor: func(n int) io.Reader {
		if n == 0 || n == 7 {
			return strings.NewReader("descriptor " + itoa(n))
		}
		return nil
	}}
	for path, want := range map[string]string{"/dev/stdin": "descriptor 0", "/dev/fd/7": "descriptor 7", "/proc/self/fd/7": "descriptor 7", f.path("in"): "descriptor 0"} {
		source, err := f.engine.OpenStream(f.ctx, path, shell)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if got := linesOf(t, source); !slices.Equal(got, []string{want}) {
			t.Errorf("%s: %q", path, got)
		}
		var missing *NotFound
		if _, err := f.engine.OpenStream(f.ctx, path, Streams{}); !errors.As(err, &missing) {
			t.Errorf("%s without a shell: %v", path, err)
		}
	}
	var missing *NotFound
	if _, err := f.engine.OpenStream(f.ctx, "/dev/fd/9", shell); !errors.As(err, &missing) {
		t.Fatal(err)
	}
}

func TestTheSandboxLetsThroughOnlyTheShellsOwnPipes(t *testing.T) {
	f := newFixture(t)
	outside, _ := filepath.EvalSymlinks(t.TempDir())
	pipe := filepath.Join(outside, "p")
	if err := unix.Mkfifo(pipe, 0o600); err != nil {
		t.Skip(err)
	}
	f.ctx.Sandbox = true
	var refused *Outside
	if _, err := f.engine.OpenStream(f.ctx, pipe, Streams{}); !errors.As(err, &refused) {
		t.Fatal(err)
	}
	go func() { _ = os.WriteFile(pipe, []byte("own\n"), 0) }()
	source, err := f.engine.OpenStream(f.ctx, pipe, Streams{Own: func(path string) bool { return path == pipe }})
	if err != nil {
		t.Fatal(err)
	}
	if got := linesOf(t, source); !slices.Equal(got, []string{"own"}) {
		t.Fatalf("read %q", got)
	}
	if source, err := f.engine.OpenStream(f.ctx, "/dev/null", Streams{}); err != nil || len(linesOf(t, source)) != 0 {
		t.Fatal(err)
	}
}
