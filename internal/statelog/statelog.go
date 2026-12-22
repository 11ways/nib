// Package statelog is how nib keeps a log in its state folder: one JSON line per event, appended to by every nib process at once and rolled
// over past a limit, so it holds the latest one to two limits' worth and never grows without end.
package statelog

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/11ways/nib/internal/platform"
)

// rolled is what the name of the log rolled over from ends in; one roll replaces the one before.
const rolled = ".1"

// lineLimit bounds a line read back.
const lineLimit = 16 << 20

// Path is the log variable names: unset, file in nib's state folder, "" without a home; "off", none.
func Path(getenv func(string) string, variable, file string) string {
	switch name := getenv(variable); name {
	case "off":
		return ""
	case "":
		if state := platform.StateHome(getenv); state != "" {
			return filepath.Join(state, "nib", file)
		}
		return ""
	default:
		return name
	}
}

// Append adds events to the log at path, "" for none, after rolling over one past limit bytes; a log that cannot be written is skipped, as
// it must never fail a call.
func Append[E any](path string, limit int64, events ...E) {
	var data []byte
	for _, e := range events {
		if line, err := json.Marshal(e); err == nil {
			data = append(append(data, line...), '\n')
		}
	}
	if path == "" || len(data) == 0 || os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	if info, err := os.Stat(path); err == nil && info.Size() > limit {
		roll(path, limit)
	}
	add(path, data)
}

// add appends data in one write, which keeps lines whole when several nib processes append at once.
func add(path string, data []byte) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	_, _ = file.Write(data)
	_ = file.Close()
}

// rolls parts the names this process moves logs aside under.
var rolls atomic.Int64

// roll moves the log at path aside. Another process may do so between this one's look at the size and the move, which then took the log
// begun since: that one is told by its size and added back, rather than put over the full one.
func roll(path string, limit int64) {
	taken := fmt.Sprintf("%s.roll-%d-%d", path, os.Getpid(), rolls.Add(1))
	if os.Rename(path, taken) != nil {
		return
	}
	if info, err := os.Stat(taken); err == nil && info.Size() <= limit {
		if data, err := os.ReadFile(taken); err == nil {
			add(path, data)
		}
		_ = os.Remove(taken)
		return
	}
	_ = os.Rename(taken, path+rolled)
}

// Read is every event keep takes in the log at path and the one rolled over from it, oldest first; missing files have none, and a line that
// is no event is skipped.
func Read[E any](path string, keep func(E) bool) ([]E, error) {
	var events []E
	for _, name := range []string{path + rolled, path} {
		file, err := os.Open(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		events, err = parse(events, file, keep)
		file.Close()
		if err != nil {
			return nil, err
		}
	}
	return events, nil
}

// Tail is the events keep takes in the last size bytes of the log at path, going on into the one rolled over from it; none when it cannot
// be read.
func Tail[E any](path string, size int64, keep func(E) bool) []E {
	var parts [][]byte
	for _, name := range []string{path, path + rolled} {
		if size <= 0 {
			break
		}
		part := end(name, size)
		size -= int64(len(part))
		parts = append(parts, part)
	}
	var events []E
	for i := len(parts) - 1; i >= 0; i-- {
		// The line the cut went through is no event, and skipped as such.
		events, _ = parse(events, bytes.NewReader(parts[i]), keep)
	}
	return events
}

// end is the last size bytes of the file name, all of a shorter one.
func end(name string, size int64) []byte {
	file, err := os.Open(name)
	if err != nil {
		return nil
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || info.Size() > size {
		if _, err := file.Seek(-size, io.SeekEnd); err != nil {
			return nil
		}
	}
	data, _ := io.ReadAll(io.LimitReader(file, size))
	return data
}

func parse[E any](events []E, from io.Reader, keep func(E) bool) ([]E, error) {
	lines := bufio.NewScanner(from)
	lines.Buffer(make([]byte, 0, 64*1024), lineLimit)
	for lines.Scan() {
		var e E
		if json.Unmarshal(lines.Bytes(), &e) == nil && keep(e) {
			events = append(events, e)
		}
	}
	return events, lines.Err()
}

// Size is how many bytes the log at path and the one rolled over from it hold.
func Size(path string) int64 {
	var size int64
	for _, name := range []string{path, path + rolled} {
		if info, err := os.Stat(name); err == nil {
			size += info.Size()
		}
	}
	return size
}
