// Package sqlitero opens SQLite databases strictly read-only, the one way nib opens a database it does not own.
package sqlitero

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"modernc.org/sqlite"
)

// Magic starts every SQLite 3 database file.
var Magic = []byte("SQLite format 3\x00")

// copyLimit is the most of a database and its -wal Open copies, to a folder that may be in memory.
var copyLimit int64 = 256 << 20

// Open opens path read-only with writes refused by the connection too. Even a read-only connection to a WAL database creates its -wal and
// -shm files when no other connection has them, so a WAL database nobody holds open is opened immutable, which creates nothing; a writer
// that starts during that read can make it fail, never change the file. Immutable ignores a -wal, so one that holds changes no -shm goes
// with, as beside a copied database, is read from a copy of both, where SQLite may make what files it likes; Close removes it.
func Open(path string) (*sql.DB, error) {
	query := "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(2000)"
	if wal(path) && !exists(path+"-shm") {
		if info, err := os.Stat(path + "-wal"); err == nil && info.Size() > 0 {
			return openCopy(path, query)
		}
		query = "immutable=1&" + query
	}
	return sql.Open("sqlite", location(path, query))
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// location is path as a file URI, which holds it with slashes and a leading one, so a Windows path C:\x reads file:///C:/x.
func location(path, query string) string {
	slashed := filepath.ToSlash(path)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed, RawQuery: query}).String()
}

// copied is a database in a folder of its own that goes when the database is closed.
type copied struct {
	driver.Connector
	folder string
}

func (c copied) Close() error { return os.RemoveAll(c.folder) }

// openCopy opens a copy of the database at path and its -wal.
func openCopy(path, query string) (*sql.DB, error) {
	before, err := sizes(path)
	if err != nil {
		return nil, err
	}
	if total := before[0].size + before[1].size; total > copyLimit {
		return nil, fmt.Errorf("%s-wal holds changes the database lacks and there is no %[1]s-shm to read them by, as beside a copied database; nib reads such a one from a copy, and at %d MiB it is over the %d MiB nib copies. To read it, open a copy of it with sqlite3 once, which puts the changes in",
			filepath.Base(path), total>>20, copyLimit>>20)
	}
	folder, err := os.MkdirTemp("", "nib-sqlite-")
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*sql.DB, error) {
		os.RemoveAll(folder)
		return nil, err
	}
	target := filepath.Join(folder, "copy.db")
	for _, suffix := range suffixes {
		if err := copyFile(path+suffix, target+suffix); err != nil {
			return fail(err)
		}
	}
	// A writer that took the database up meanwhile may have moved changes from one file to the other between the two copies.
	if after, err := sizes(path); err != nil || after != before {
		return fail(fmt.Errorf("%s changed while it was read; read it again", filepath.Base(path)))
	}
	connector, err := sqlite.NewConnector(location(target, query))
	if err != nil {
		return fail(err)
	}
	return sql.OpenDB(copied{connector, folder}), nil
}

// suffixes are the files a database nobody holds is in.
var suffixes = [2]string{"", "-wal"}

type state struct{ size, modified int64 }

func sizes(path string) (found [2]state, err error) {
	for i, suffix := range suffixes {
		info, err := os.Stat(path + suffix)
		if err != nil {
			return found, err
		}
		found[i] = state{info.Size(), info.ModTime().UnixNano()}
	}
	return found, nil
}

func copyFile(from, to string) error {
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(target, source); err != nil {
		target.Close()
		return err
	}
	return target.Close()
}

// wal reports whether the database's header says it is in WAL mode: its read and write versions are 2.
func wal(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	header := make([]byte, 20)
	if _, err := io.ReadFull(file, header); err != nil {
		return false
	}
	return bytes.HasPrefix(header, Magic) && (header[18] == 2 || header[19] == 2)
}
