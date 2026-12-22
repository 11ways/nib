package platform

import (
	"bufio"
	"bytes"
	"context"
	"net"
)

// AskSocket sends request on the Unix socket at path and gives the line it is answered with; reached is false when nothing listens there.
func AskSocket(ctx context.Context, path string, request []byte) (answer []byte, reached bool, err error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, false, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	if _, err := conn.Write(request); err != nil {
		return nil, true, err
	}
	answer, err = bufio.NewReader(conn).ReadBytes('\n')
	return bytes.TrimSuffix(answer, []byte("\n")), true, err
}
