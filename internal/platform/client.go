package platform

import "os"

// client is the pid of nib's client where a relay stands between the two, else 0.
var client int

// ServeClient tells nib that its parent is a relay (internal/relay), and pid the client it relays for. Call it before serving.
func ServeClient(pid int) { client = pid }

// Client is the pid of the process nib serves, such as Claude Code: what started nib, or what started its relay.
func Client() int {
	if client != 0 {
		return client
	}
	return os.Getppid()
}

// Relay is the pid of the relay between nib and its client, 0 for none.
func Relay() int {
	if client == 0 {
		return 0
	}
	return os.Getppid()
}
