package sqlitero

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func names(t *testing.T, folder string) []string {
	t.Helper()
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func count(t *testing.T, path string) int {
	t.Helper()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("select count(*) from t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("insert into t values (99)"); err == nil {
		t.Fatal("a write went through")
	}
	return n
}

func TestOpenReadsAWALDatabaseAWriterHoldsAndWritesNothingBesideOne(t *testing.T) {
	folder := t.TempDir()
	path := filepath.Join(folder, "state.db")
	writer, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{"pragma journal_mode=wal", "create table t (x)", "insert into t values (1)", "insert into t values (2)"} {
		if _, err := writer.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	held := names(t, folder)
	if got := count(t, path); got != 2 {
		t.Fatalf("read %d rows while the writer holds it", got)
	}
	if after := names(t, folder); !slices.Equal(after, held) {
		t.Fatalf("files beside the database changed from %v to %v", held, after)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	closed := names(t, folder)
	if got := count(t, path); got != 2 {
		t.Fatalf("read %d rows after the writer closed", got)
	}
	if after := names(t, folder); !slices.Equal(after, closed) {
		t.Fatalf("files beside the closed database changed from %v to %v", closed, after)
	}
}

// copyBeside is a copy of a database whose changes are still in its -wal, without the -shm that is only of use to those who hold the original.
func copyBeside(t *testing.T) (path string) {
	t.Helper()
	original := filepath.Join(t.TempDir(), "state.db")
	writer, err := sql.Open("sqlite", "file:"+original)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writer.Close() })
	writer.SetMaxOpenConns(1)
	for _, statement := range []string{"pragma journal_mode=wal", "create table t (x)", "insert into t values (1)", "pragma wal_checkpoint(truncate)", "insert into t values (2)", "insert into t values (3)"} {
		if _, err := writer.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	path = filepath.Join(t.TempDir(), "copy.db")
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(original + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+suffix, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestOpenReadsWhatACopiedDatabaseHasInItsWALAndLeavesItAsItWas(t *testing.T) {
	path := copyBeside(t)
	temporary := t.TempDir()
	t.Setenv("TMPDIR", temporary)
	state := func() (string, []string) {
		data, _ := os.ReadFile(path)
		wal, _ := os.ReadFile(path + "-wal")
		return string(data) + string(wal), names(t, filepath.Dir(path))
	}
	before, held := state()
	if got := count(t, path); got != 3 {
		t.Fatalf("read %d rows of 3", got)
	}
	if after, now := state(); after != before || !slices.Equal(now, held) {
		t.Fatalf("the files changed from %v to %v, their bytes: %v", held, now, after != before)
	}
	if left := names(t, temporary); len(left) != 0 {
		t.Fatalf("%v left in the temporary folder", left)
	}
	// Past what nib copies, a read says so rather than give the rows of before.
	defer func(most int64) { copyLimit = most }(copyLimit)
	copyLimit = 1024
	if db, err := Open(path); err == nil {
		db.Close()
		t.Fatal("a database too large to copy opened")
	} else if !strings.Contains(err.Error(), "copy.db-wal holds changes") {
		t.Fatal(err)
	}
	// An empty -wal holds nothing.
	if err := os.Truncate(path+"-wal", 0); err != nil {
		t.Fatal(err)
	}
	if got := count(t, path); got != 1 {
		t.Fatalf("read %d rows of 1", got)
	}
}
