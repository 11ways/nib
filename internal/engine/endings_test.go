package engine

import "testing"

// New rows end as most of the file's lines do, and a line replaced by one keeps its own ending, so one stray CRLF stays the only one.
func TestNewRowsEndAsTheFilesLinesDo(t *testing.T) {
	for _, c := range []struct{ name, content, hunks, want string }{
		{"one stray CRLF", "one\ntwo\r\nthree\n", "PUT 1:\n+ONE\nPUT >3:\n+four\n+five", "ONE\ntwo\r\nthree\nfour\nfive\n"},
		{"the stray line itself", "one\ntwo\r\nthree\n", "SUB 2: tw\n+TW", "one\nTWo\r\nthree\n"},
		{"the stray line grown", "one\ntwo\r\nthree\n", "PUT 2:\n+2\n+2b", "one\n2\n2b\nthree\n"},
		{"one stray LF", "one\r\ntwo\nthree\r\n", "PUT >3:\n+four", "one\r\ntwo\nthree\r\nfour\r\n"},
		{"as many of each", "one\r\ntwo\n", "PUT >1:\n+new", "one\r\nnew\r\ntwo\n"},
		{"all CRLF", "one\r\ntwo", "PUT >2:\n+three", "one\r\ntwo\r\nthree"},
	} {
		f := newFixture(t)
		f.put("a.txt", c.content)
		f.edit("a.txt", c.hunks)
		if got := f.get("a.txt"); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestAppendedLinesEndAsTheFilesLinesDo(t *testing.T) {
	for _, c := range []struct{ content, appended, want string }{
		{"a\r\nb\r\n", "c\r\nd\r\n", "a\r\nb\r\nc\r\nd\r\n"},
		{"a\r\nb\r\n", "c\nd\n", "a\r\nb\r\nc\r\nd\r\n"},
		{"a\nb\n", "c\r\nd\r\n", "a\nb\nc\nd\n"},
		// An empty file has no style and no final newline of its own to keep.
		{"", "c\r\nd\r\n", "c\r\nd\r\n"},
		{"", "one\n", "one\n"},
	} {
		f := newFixture(t)
		f.put("a.txt", c.content)
		if _, err := f.engine.Append(f.ctx, "a.txt", c.appended); err != nil {
			t.Fatal(err)
		}
		if got := f.get("a.txt"); got != c.want {
			t.Errorf("%q with %q appended: %q, want %q", c.content, c.appended, got, c.want)
		}
	}
}
