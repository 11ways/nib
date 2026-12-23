package nibash

import (
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/11ways/nib/internal/decider"
)

// How the command line of a process prints to the model, in ps's rows and busy's: what tells which program it is comes first, since the
// options before a Java program's class fill any width a line is cut to, all alike.

// systemFolders are where the programs any shell finds by their name lie, which say nothing of one.
var systemFolders = []string{"/usr/bin/", "/usr/sbin/", "/bin/", "/sbin/", "/usr/local/bin/"}

// javaValues are java's options whose value is the next word.
var javaValues = []string{"-cp", "-classpath", "--class-path", "-p", "--module-path", "--upgrade-module-path", "--add-opens", "--add-exports",
	"--add-modules", "--add-reads", "--limit-modules", "--patch-module", "--enable-native-access", "--source"}

// commandLine is a process's command line as ps prints it, its words joined by spaces, of which the terminal prints the program from name to
// end and all from rest on; what lies between is options of the Java virtual machine.
type commandLine struct {
	text            string
	name, end, rest int
}

// readCommand reads a command line; words are the process's own where nib knows them, since a word may hold spaces itself. Without them such
// a word of java's can only make more of the line print.
func readCommand(text string, words []string) commandLine {
	if !printsAs(strings.Join(words, " "), text) {
		words = strings.Split(text, " ")
	}
	c := commandLine{text: text, end: len(words[0]), rest: len(words[0])}
	at := strings.LastIndexByte(words[0], '/') + 1
	java := words[0][at:] == "java"
	if java || slices.Contains(systemFolders, words[0][:at]) {
		c.name = at
	}
	if java {
		for _, option := range words[1:javaProgram(words)] {
			c.rest += 1 + len(option)
		}
	}
	return c
}

// printsAs says whether text is how ps prints command: a line break or another control character in it prints as something else.
func printsAs(command, text string) bool {
	if len(command) != len(text) {
		return false
	}
	for i := range len(command) {
		if command[i] != text[i] && command[i] >= ' ' && command[i] != 0x7f {
			return false
		}
	}
	return true
}

// javaProgram is which of java's words is the first that says what it runs: the class, -jar or -m; 1 when none does.
func javaProgram(words []string) int {
	for i := 1; i < len(words); i++ {
		switch word := words[i]; {
		case word == "-jar" || word == "-m" || word == "--module":
			return i
		case slices.Contains(javaValues, word):
			i++
		case word != "" && word[0] != '-' && word[0] != '@':
			return i
		}
	}
	return 1
}

// foundColumns is how much of a word around what a grep matched in it prints on both sides, when the grep matched only words left out.
const foundColumns = 40

// short is the command line with its program by name and … for the options left out, or what found names among them, when it is not
// empty; the user's home folder prints as ~.
func (c commandLine) short(found [2]int) string {
	var b strings.Builder
	b.WriteString(homely(c.text[c.name:c.end]))
	switch {
	case found[0] < found[1]:
		b.WriteString(" " + foundAmong(c.text, found))
	case c.rest > c.end:
		b.WriteString(" …")
	}
	rest := c.text[c.rest:]
	if home := homeFolder(); home != "" {
		rest = strings.ReplaceAll(rest, " "+home+"/", " ~/")
	}
	b.WriteString(rest)
	return b.String()
}

// foundAmong is found and what of its word or folder's name is around it, between the marks of what else is left out.
func foundAmong(command string, found [2]int) string {
	parts := func(c byte) bool { return strings.IndexByte(" /:,;", c) >= 0 }
	from, to := found[0], found[1]
	for from > 0 && !parts(command[from-1]) && found[0]-from < foundColumns {
		from--
	}
	for to < len(command) && !parts(command[to]) && to-found[1] < foundColumns {
		to++
	}
	before, after := "…", "…"
	if from == 0 || command[from-1] == ' ' {
		before = "… "
	}
	if to == len(command) || command[to] == ' ' {
		after = " …"
	}
	return before + strings.ToValidUTF8(command[from:to], "") + after
}

// homeFolder is the user's home folder, "" for none a path can lie below.
func homeFolder() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "/" {
		return ""
	}
	return strings.TrimSuffix(home, "/")
}

// homely is a path with the user's home folder as ~, which every tool of nib's and the shell take.
func homely(path string) string {
	home := homeFolder()
	if home == "" || path != home && !strings.HasPrefix(path, home+"/") {
		return path
	}
	return "~" + path[len(home):]
}

// processLine is a line of ps that ends in a process's command line, which the terminal prints short; ps's header is one without a command.
type processLine struct {
	// text is the line, or what a cut left of it; changed any other way, as grep -n changes one, a line prints as it is.
	text string
	// before is the columns before the command without the padding that lines them up, and command starts at at in ps's line.
	before  string
	command commandLine
	at      int
	// folder is where the process works, "" when it cannot be told.
	folder string
	// found is what a grep matched among the words the terminal leaves out, and width how many characters a cut left, 0 for all.
	found [2]int
	width int
}

// isProcess says whether r is a line of ps still as it was read, or cut to a width.
func (r *record) isProcess() bool { return r.process != nil && r.process.text == r.text }

// matched is p after a grep that matched its text at spans: when nothing it matched prints, the first of them does too.
func (p processLine) matched(spans [][]int) *processLine {
	c := p.command
	p.found = [2]int{}
	for _, span := range spans {
		if span[0] < p.at {
			// The columns all print.
			p.found = [2]int{}
			break
		}
		from, to := span[0]-p.at, min(span[1]-p.at, len(c.text))
		if from >= to {
			continue
		}
		if from < c.end && to > c.name || to > c.rest {
			p.found = [2]int{}
			break
		}
		if p.found[1] == 0 {
			p.found = [2]int{from, to}
		}
	}
	return &p
}

// cut is p as a cut -c1-width that left text of its line passes it on.
func (p processLine) cut(text string, width int) *processLine {
	p.text = text
	if p.width == 0 || width < p.width {
		p.width = width
	}
	return &p
}

// shown is the line at the terminal, within the width a cut left it; apart holds the commands several lines show for processes working in
// other folders, which then name theirs.
func (p *processLine) shown(apart map[string]bool) string {
	line, folder := p.before, ""
	if p.command.text != "" {
		if line != "" {
			line += " "
		}
		line += decider.Redact(p.command.short(p.found))
		if p.folder != "" && apart[p.command.short([2]int{})] {
			folder = homely(p.folder)
		}
	}
	switch {
	case p.width == 0 && folder == "":
		return line
	case p.width == 0:
		return line + "  (in " + folder + ")"
	case folder != "":
		in := folderWithin(folder, p.width-utf8.RuneCountInString(line))
		if room := p.width - utf8.RuneCountInString(in); room >= utf8.RuneCountInString(p.before)+leastCommand {
			return firstRunes(line, room) + in
		}
	}
	return firstRunes(line, p.width)
}

// leastCommand is how many characters of a line's command must fit beside its folder for the folder to print.
const leastCommand = 10

// folderWithin is what a line says of its folder in room characters: a folder too long loses its first parts, as its end tells most, but
// keeps the last, for which the command then gives way.
func folderWithin(folder string, room int) string {
	in := "  (in " + folder + ")"
	for rest, more := strings.TrimPrefix(folder, "/"), true; utf8.RuneCountInString(in) > room; {
		if _, rest, more = strings.Cut(rest, "/"); !more {
			break
		}
		in = "  (in …/" + rest + ")"
	}
	return in
}

func firstRunes(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n])
}

// processesApart are the commands that several of the lines of ps among entries print alike, for processes working in different folders.
func processesApart(entries []entry) map[string]bool {
	folders, apart := map[string]string{}, map[string]bool{}
	for _, en := range entries {
		if en.record == nil || !en.record.isProcess() || en.record.process.folder == "" {
			continue
		}
		p := en.record.process
		command := p.command.short([2]int{})
		if folder, seen := folders[command]; !seen {
			folders[command] = p.folder
		} else if folder != p.folder {
			apart[command] = true
		}
	}
	return apart
}
