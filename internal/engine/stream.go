package engine

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/11ways/nib/internal/platform"
)

// ErrNotRegular is returned for a pipe, a device or a socket where only a regular file can be read: it is told before the file is opened,
// since opening a pipe and closing it again would end the program that writes it. OpenStream reads those that can be read once.
var ErrNotRegular = errors.New("Only regular files are supported")

// ErrDevice is returned by OpenStream for a device or socket other than the null device: it may never end, or be the user's terminal.
var ErrDevice = errors.New("is a device or socket, which nib does not read")

// errSpent is returned for a stream read a second time.
var errSpent = errors.New("a stream can be read only once")

// Streams is what OpenStream asks of the shell whose command opens a stream; a nil function knows nothing.
type Streams struct {
	// Descriptor is what /dev/fd/n, or /dev/stdin and its like, reads in the shell: its own descriptor n, nil when that is not open. The
	// path itself would open one of nib's, the client's connection among them.
	Descriptor func(n int) io.Reader
	// Own says whether path is one the shell made for its own use, as the pipe of a <(...), which the sandbox lets through.
	Own func(path string) bool
}

// OpenStream opens a file OpenSource refuses with ErrNotRegular, or one of the shell's descriptors by its /dev/fd path, that is safe to read
// once from start to end: a pipe, waiting for a program to open its other end until ctx is done, or the null device. The Source has no View
// and one use: Lines, Raw or Reader, whichever comes first. ErrDevice, ErrDirectory or a *NotFound says why there is none.
func (e *Engine) OpenStream(ctx *Context, path string, shell Streams) (*Source, error) {
	requested := ctx.resolve(path)
	if n, ok := descriptorOf(requested); ok {
		if shell.Descriptor != nil {
			if reader := shell.Descriptor(n); reader != nil {
				return &Source{Canonical: requested, display: func() string { return path }, stream: io.NopCloser(reader)}, nil
			}
		}
		return nil, &NotFound{path + " does not exist"}
	}
	canonical, err := realpath(requested)
	if err != nil {
		if missing(err) {
			return nil, &NotFound{path + " does not exist"}
		}
		return nil, err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return nil, err
	}
	null := isNull(info)
	if !null && (shell.Own == nil || !shell.Own(requested)) {
		refused, err := outsideSandbox(ctx, path)
		if err != nil {
			return nil, err
		}
		if refused != "" {
			return nil, &Outside{refused}
		}
	}
	var file *os.File
	switch {
	case info.IsDir():
		return nil, ErrDirectory
	case info.Mode().IsRegular(), null:
		file, err = os.Open(canonical)
	case info.Mode()&os.ModeNamedPipe != 0:
		file, err = openPipe(ctx, canonical)
	default:
		return nil, ErrDevice
	}
	if err != nil {
		return nil, err
	}
	if now, err := file.Stat(); err != nil || !os.SameFile(now, info) {
		file.Close()
		return nil, errors.New("Path changed during operation; read again")
	}
	// A cancelled call closes the file, which ends a read that waits.
	stop := context.AfterFunc(ctx.Ctx, func() { file.Close() })
	return &Source{Canonical: canonical, display: sync.OnceValue(func() string { return ctx.display(canonical) }), stream: &streamed{file, stop}}, nil
}

// streamed is an open file its call's end closes too.
type streamed struct {
	*os.File
	stop func() bool
}

func (s *streamed) Close() error {
	s.stop()
	return s.File.Close()
}

// isNull says whether info is the null device's, which reads as an empty file.
func isNull(info os.FileInfo) bool {
	null, err := os.Stat(os.DevNull)
	return err == nil && os.SameFile(info, null)
}

// openPipe opens the named pipe at path for reading, which waits for a writer: opened without waiting, a pipe whose writer comes a moment
// later reads as empty.
func openPipe(ctx *Context, path string) (*os.File, error) {
	type opened struct {
		file *os.File
		err  error
	}
	done := make(chan opened, 1)
	go func() {
		file, err := os.OpenFile(path, os.O_RDONLY, 0)
		done <- opened{file, err}
	}()
	select {
	case o := <-done:
		return o.file, o.err
	case <-ctx.Ctx.Done():
	}
	// A writer of nib's own lets the open go; until the open is under way there is no reader for one, so it may take a few tries.
	go func() {
		for {
			if writer, err := os.OpenFile(path, os.O_WRONLY|platform.NonBlock, 0); err == nil {
				writer.Close()
			} else if missing(err) {
				return
			}
			select {
			case o := <-done:
				if o.file != nil {
					o.file.Close()
				}
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	return nil, ctx.Ctx.Err()
}

var (
	descriptorPath = regexp.MustCompile(`^/(?:dev/fd|proc/(?:self|thread-self|` + strconv.Itoa(os.Getpid()) + `)(?:/task/\d+)?/fd)/(\d+)$`)
	standardPaths  = map[string]int{"/dev/stdin": 0, "/dev/stdout": 1, "/dev/stderr": 2}
)

// descriptorOf is the descriptor of this process path names, directly or by links: /dev/fd/3, /dev/stdin, /proc/self/fd/3.
func descriptorOf(path string) (n int, ok bool) {
	for range 40 {
		path = filepath.ToSlash(filepath.Clean(path))
		if n, ok := standardPaths[path]; ok {
			return n, true
		}
		if found := descriptorPath.FindStringSubmatch(path); found != nil {
			n, err := strconv.Atoi(found[1])
			return n, err == nil
		}
		if real, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil && real != filepath.Dir(path) {
			path = filepath.Join(real, filepath.Base(path))
			continue
		}
		to, err := os.Readlink(path)
		if err != nil {
			return 0, false
		}
		if !filepath.IsAbs(to) {
			to = filepath.Join(filepath.Dir(path), to)
		}
		path = to
	}
	return 0, false
}
