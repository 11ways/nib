//go:build unix

package platform

import (
	"bytes"
	"context"
	"errors"
	"syscall"
	"time"
)

// askSlice is how long one wait on a socket lasts before the context is looked at again.
const askSlice = 200 * time.Millisecond

// AskSocket sends request on the Unix socket at path and gives the line it is answered with; reached is false when nothing listens there.
// It makes the system calls itself: nib's hook, which starts twice for every tool call, asks before package net and all that waits for it
// is set up (package hookmain).
func AskSocket(ctx context.Context, path string, request []byte) (answer []byte, reached bool, err error) {
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, false, err
	}
	defer syscall.Close(fd)
	syscall.CloseOnExec(fd)
	slice := syscall.NsecToTimeval(int64(askSlice))
	for _, option := range []int{syscall.SO_SNDTIMEO, syscall.SO_RCVTIMEO} {
		if err := syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, option, &slice); err != nil {
			return nil, false, err
		}
	}
	// again runs a call until it is neither interrupted nor out of its slice of time.
	again := func(call func() error) error {
		for {
			err := call()
			if !errors.Is(err, syscall.EINTR) && !errors.Is(err, syscall.EAGAIN) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}
	err = again(func() error { return syscall.Connect(fd, &syscall.SockaddrUnix{Name: path}) })
	if err != nil && !errors.Is(err, syscall.EISCONN) {
		return nil, false, err
	}
	for len(request) > 0 {
		var n int
		if err := again(func() (err error) { n, err = syscall.Write(fd, request); return err }); err != nil {
			return nil, true, err
		}
		request = request[n:]
	}
	chunk := make([]byte, 4096)
	for {
		var n int
		if err := again(func() (err error) { n, err = syscall.Read(fd, chunk); return err }); err != nil {
			return nil, true, err
		}
		if n <= 0 {
			return nil, true, errors.New("the answer ended early")
		}
		answer = append(answer, chunk[:n]...)
		if end := bytes.IndexByte(chunk[:n], '\n'); end >= 0 {
			return answer[:len(answer)-n+end], true, nil
		}
		// A large answer is read in larger pieces.
		if n == len(chunk) && n < 1<<20 {
			chunk = make([]byte, 4*n)
		}
	}
}
