package engine

import (
	"strings"
	"testing"
)

// The block a line starts ends with the line that closes it, in languages nib has no grammar for too, and never with the next key of a data
// file that reads like such a line.
func TestABlockEndsWithTheLineThatClosesIt(t *testing.T) {
	for _, c := range []struct {
		name, content string
		line, end     int
	}{
		{"a.sh", "if a; then\n  b\nfi\nc\n", 1, 3},
		{"a.sh", "if a\nthen\n  b\nelif d; then\n  e\nelse\n  c\nfi\n", 1, 8},
		{"a.sh", "if a; then\n  b\nelif d; then\n  e\nfi\n", 3, 4},
		{"a.sh", "for f in *; do\n  echo $f\ndone < list\necho\n", 1, 3},
		{"a.sh", "ls | while read f; do\n  echo $f\ndone 2>&1 | sort\n", 1, 3},
		{"a.sh", "case $1 in\n  a) b ;;\nesac\nc\n", 1, 3},
		{"a.sh", "if a; then\n  b\ndone\n", 1, 2},
		{"a.html", "<ul>\n  <li>a</li>\n</ul>\n<p>\n", 1, 3},
		{"a.html", "<p>\n  text\n</div>\n", 1, 2},
		{"a.vue", "<button\n  type=\"button\"\n>\n  Go\n</button>\n<i/>\n", 1, 5},
		{"a.vue", "<my-input\n  v-model=\"x\"\n/>\n<i/>\n", 1, 3},
		{"a.hwk", "{% if (x) %}\n  a\n{% else %}\n  b\n{% /if %}\nc\n", 1, 5},
		{"a.jinja", "{% for x in y %}\n  a\n{% endfor %}\nc\n", 1, 3},
		{"a.rb", "def a\n  b\nrescue E\n  c\nend\nd\n", 1, 5},
		{"a.php", "if ($a):\n  b();\nendif;\nc();\n", 1, 3},
		{"a.cmake", "if(A)\n  b()\nendif()\n", 1, 3},
		{"a.yaml", "task:\n  a: 1\ndone: true\n", 1, 2},
		{"a.yaml", "range:\n  start: 1\nend: 5\n", 1, 2},
		{"a.yaml", "try:\n  - a\ncatch:\n  - b\n", 1, 2},
		{"a.conf", "range\n  start = 1\nend = 5\nendpoint = x\n", 1, 2},
	} {
		f := newFixture(t)
		f.put(c.name, c.content)
		lines := strings.Split(strings.TrimSuffix(c.content, "\n"), "\n")
		want := strings.Join(append(append([]string{}, lines[:c.line-1]...), lines[c.end:]...), "\n")
		if want != "" {
			want += "\n"
		}
		f.edit(c.name, "CUT "+itoa(c.line)+"*")
		if got := f.get(c.name); got != want {
			t.Errorf("CUT %d* of %q left %q, want %q", c.line, c.content, got, want)
		}
	}
}
