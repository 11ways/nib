package nibash

import (
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/11ways/nib/internal/engine"
)

// longColumns are the columns ls -l prints before a name, each as ls printed it, without the padding that lines them up. A column the
// command line left out is empty.
type longColumns struct{ mode, links, owner, size, day, time string }

// lsRow is a line of ls -l after its mode and link count, by how many columns name its owner and group: the size (two numbers for a device),
// the date in one of the styles nib knows, and the name, which starts one space after it. A date in any other style leaves the line alone.
var lsRow = [3]*regexp.Regexp{lsRowWith(``), lsRowWith(`(\S+) +`), lsRowWith(`(\S+ +\S+) +`)}

func lsRowWith(owner string) *regexp.Regexp {
	if owner == "" {
		owner = "()"
	}
	return regexp.MustCompile(`^([-dlcbps][-rwxsStT]{9}[.+@]?) +(\d+) +` + owner + `([\d.,]+[KMGTPE]?|\d+, +\d+) +(?:` +
		// Dec 22 16:42, 22 dec 16:42 or 22. Dez 2025: the day and the month in the locale's order.
		`((?:\d{1,2}\.?) +[^\s\d]\S*|\S+ +\d{1,2}) +(\d{1,2}:\d\d|\d{4})` +
		// 2026-12-22 16:42, or --full-time's with seconds and zone.
		`|(\d{4}-\d\d-\d\d) (\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?: [-+]\d{4})?)) (.+)$`)
}

var spaces = regexp.MustCompile(` +`)

// longParser reads the lines of one ls -l, in the order it prints them.
type longParser struct {
	dir string
	row *regexp.Regexp
	// group says the one name a row has for its owner and group is the group's.
	group bool
	// folders are where a bare name may lie: the directories the command line names, until a heading names the one whose entries follow.
	folders []string
}

func newLongParser(dir string, args []string) *longParser {
	p := &longParser{dir: dir}
	owners, author, operands := 2, false, false
	noOwner, noGroup := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case operands || !strings.HasPrefix(a, "-") || a == "-":
			p.folders = append(p.folders, absolute(dir, a))
		case a == "--":
			operands = true
		case strings.HasPrefix(a, "--"):
			noGroup = noGroup || a == "--no-group"
			author = author || a == "--author"
		default:
			for k, c := range a[1:] {
				noOwner = noOwner || c == 'g'
				// BSD's -G asks for colors.
				noGroup = noGroup || c == 'o' || c == 'G' && runtime.GOOS != "darwin"
				if strings.ContainsRune("IwT", c) {
					// The rest of the word, or else the next one, is the option's value.
					if k == len(a)-2 {
						i++
					}
					break
				}
			}
		}
	}
	if noOwner {
		owners--
	}
	if noGroup {
		owners--
	}
	p.group = noOwner
	if !author {
		p.row = lsRow[owners]
	}
	return p
}

// line reads a line of ls -l whose name is a file that is there.
func (p *longParser) line(line string) (listed, bool) {
	if p.row == nil {
		return listed{}, false
	}
	m := p.row.FindStringSubmatch(line)
	if m == nil {
		if folder, ok := strings.CutSuffix(line, ":"); ok && existing(p.dir, folder) {
			p.folders = []string{absolute(p.dir, folder)}
		}
		return listed{}, false
	}
	name := m[9]
	path, after, ok := p.named(name, m[1][0] == 'l')
	if !ok {
		return listed{}, false
	}
	columns := &longColumns{mode: m[1], links: m[2], size: spaces.ReplaceAllString(m[4], " "), day: spaces.ReplaceAllString(m[5]+m[7], " "), time: m[6] + m[8]}
	// As chown takes them, so neither a name nor a number is ever read as anything else.
	if user, group, two := strings.Cut(m[3], " "); two {
		columns.owner = user + ":" + strings.TrimLeft(group, " ")
	} else if p.group && user != "" {
		columns.owner = ":" + user
	} else if user != "" {
		columns.owner = user + ":"
	}
	if !strings.Contains(columns.time, ":") {
		// An old file's date has its year where a new one's has its time.
		columns.day, columns.time = columns.day+" "+columns.time, ""
	}
	return listed{before: line[:len(line)-len(name)], path: path, after: after, long: columns}, true
}

// named splits what follows the date into the name of a file that is there and what ls adds to it: a symlink's target, or -F's mark.
func (p *longParser) named(text string, symlink bool) (path, after string, ok bool) {
	there := func(name string) bool {
		return existing(p.dir, name) || slices.ContainsFunc(p.folders, func(folder string) bool { return existing(folder, name) })
	}
	if symlink {
		for at := 0; ; at++ {
			next := strings.Index(text[at:], " -> ")
			if next < 0 {
				return "", "", false
			}
			if at += next; at > 0 && there(text[:at]) {
				return text[:at], text[at:], true
			}
		}
	}
	if there(text) {
		return text, "", true
	}
	if at := len(text) - 1; at > 0 && strings.IndexByte("*=|", text[at]) >= 0 && there(text[:at]) {
		return text[:at], text[at:], true
	}
	return "", "", false
}

// sharedColumns are what a header says of the ls -l rows under it, so a row prints only where it differs: the modes of files, folders and
// symlinks, the owner and group, and the day; an empty one is said on every row.
type sharedColumns struct {
	modes      [len(sharedTypes)]string
	owner, day string
}

// sharedTypes are the types of file a row shows without its mode: a folder's name ends in / and a symlink's has its target. Any other type
// but a file keeps its mode, the only place that tells it. typeNames are what a header calls them.
const sharedTypes = "-dl"

var typeNames = [len(sharedTypes)]string{"files", "folders", "symlinks"}

// anyLink is the mode of every symlink on Linux, which says nothing of it, so it never prints.
const anyLink = "lrwxrwxrwx"

// shareColumns takes for each column the value most rows have, when more than one has it.
func shareColumns(rows []listed) sharedColumns {
	var s sharedColumns
	for i := range sharedTypes {
		s.modes[i] = mostShared(rows, func(c *longColumns) string {
			if c.mode[0] != sharedTypes[i] || c.mode == anyLink {
				return ""
			}
			return c.mode
		})
	}
	s.owner = mostShared(rows, func(c *longColumns) string { return c.owner })
	s.day = mostShared(rows, func(c *longColumns) string { return c.day })
	return s
}

// mostShared is the value of a column that most rows have, the first of several, "" when no two rows share one.
func mostShared(rows []listed, column func(*longColumns) string) string {
	counts := map[string]int{}
	for _, r := range rows {
		if value := column(r.long); value != "" {
			counts[value]++
		}
	}
	best, most := "", 1
	for _, r := range rows {
		if value := column(r.long); counts[value] > most {
			best, most = value, counts[value]
		}
	}
	return best
}

// header is the row above the rows that leave out what it says, which also names the columns they keep; "" when they share nothing.
func (s sharedColumns) header() string {
	var said []string
	add := func(what, value string) {
		if value != "" {
			said = append(said, what+" "+value)
		}
	}
	for i, mode := range s.modes {
		add(typeNames[i], mode)
	}
	add("owner", s.owner)
	add("date", s.day)
	if said == nil {
		return ""
	}
	return "[size time name; unless shown: " + strings.Join(said, ", ") + "]"
}

// before is what a row prints before its name under the header.
func (s sharedColumns) before(c *longColumns) string {
	var b strings.Builder
	add := func(text string) {
		if text != "" {
			b.WriteString(text)
			b.WriteByte(' ')
		}
	}
	if at := strings.IndexByte(sharedTypes, c.mode[0]); c.mode != anyLink && (at < 0 || s.modes[at] != c.mode) {
		add(c.mode)
	}
	// A folder's count says at most how many folders it holds, and on many file systems nothing.
	if c.links != "1" && c.mode[0] != 'd' {
		add(c.links + " links")
	}
	if c.owner != s.owner {
		add(c.owner)
	}
	add(c.size)
	if c.day != s.day {
		add(c.day)
	}
	add(c.time)
	return b.String()
}

// lay lays the rows out under the header, each folder of their paths once too.
func (s sharedColumns) lay(rows []listed) []engine.TreeLine {
	before, paths, after := make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows))
	for i, r := range rows {
		before[i], paths[i], after[i] = s.before(r.long), r.path, r.after
		if r.long.mode[0] == 'd' && !strings.HasSuffix(r.path, "/") {
			after[i] = "/" + r.after
		}
	}
	return engine.Tree(before, paths, after, folderRow)
}

// layoutLong is the shortest layout of a run of ls -l rows with what most of them share said once: under a header of their own, or under the
// header above them, nil where none is near. It is nil when it would not save listingSaves characters on the lines as ls printed them.
func layoutLong(rows []listed, above *sharedColumns) ([]engine.TreeLine, *sharedColumns) {
	raw := 0
	for _, r := range rows {
		raw += len(r.before+r.path+r.after) + 1
	}
	own := shareColumns(rows)
	lines := own.lay(rows)
	if header := own.header(); header != "" {
		lines = append([]engine.TreeLine{{Text: header, Row: -1}}, lines...)
	}
	under := &own
	if above != nil {
		if again := above.lay(rows); treeSize(again) <= treeSize(lines) {
			lines, under = again, above
		}
	}
	if treeSize(lines) > raw-listingSaves {
		return nil, nil
	}
	return lines, under
}

func treeSize(lines []engine.TreeLine) int {
	size := 0
	for _, line := range lines {
		size += len(line.Text) + 1
	}
	return size
}
