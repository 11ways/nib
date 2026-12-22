package engine

import (
	"strings"
	"testing"
)

// A closing line, or any line a file repeats, written once more than the file has it is an insertion: taking the kept one below into the
// range would undo it.
func TestAddingALineLikeTheKeptOneBesideItIsNoSlip(t *testing.T) {
	for _, c := range []struct{ name, content, hunks, want string }{
		{"a.rb", "class A\n  def b\n    if c\n      d\n  end\nend\n", "PUT 5:\n+    end\n+  end", "class A\n  def b\n    if c\n      d\n    end\n  end\nend\n"},
		{"x.sh", "for f in *; do\n  for g in *; do\n    echo\n  done\ndone\n", "PUT 4:\n+  done\n+done", "for f in *; do\n  for g in *; do\n    echo\n  done\ndone\ndone\n"},
		{"i.html", "<div>\n<div>\n  <div>\n    <p>x</p>\n  </div>\n</div>\n", "PUT 5:\n+  </div>\n+</div>", "<div>\n<div>\n  <div>\n    <p>x</p>\n  </div>\n</div>\n</div>\n"},
		{"s.html", "<section>\n  <p>one</p>\n</section>\n", "PUT 1.=2:\n+<section>\n+  <p>two</p>\n+</section>", "<section>\n  <p>two</p>\n</section>\n</section>\n"},
		{"list.py", "x = [\n    None,\n    None,\n]\n", "PUT 2:\n+    None,\n+    None,", "x = [\n    None,\n    None,\n    None,\n]\n"},
		{"s.sql", "insert into t values (0);\ninsert into t values (0);\n", "PUT 1:\n+insert into t values (0);\n+insert into t values (0);", "insert into t values (0);\ninsert into t values (0);\ninsert into t values (0);\n"},
		{"one.py", "def f():\n    first_step()\n    second_step()\n", "PUT 2:\n+    first_step()\n+    second_step()", "def f():\n    first_step()\n    second_step()\n    second_step()\n"},
	} {
		f := newFixture(t)
		f.put(c.name, c.content)
		text := f.edit(c.name, c.hunks)
		if got := f.get(c.name); got != c.want {
			t.Errorf("%s holds %q, want %q\n%s", c.name, got, c.want, text)
		}
		if strings.Contains(text, "so the range ended one line early") || strings.Contains(text, "No changes") {
			t.Errorf("%s: %s", c.name, text)
		}
	}
}

func TestAnEditThatChangesNothingStillSaysWhatNibReadDifferently(t *testing.T) {
	f := newFixture(t)
	f.put("a.txt", "one\ntwo\nthree\n")
	if text := f.edit("a.txt", "PUT 1:=2:\n+one\n+two"); !strings.Contains(text, "No changes") || !strings.Contains(text, "PUT 1:=2: was read as PUT 1.=2:") {
		t.Fatal(text)
	}
}
