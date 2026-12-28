package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/11ways/nib/internal/js"
)

const (
	// notesLimit bounds the instructions one answer adds. A file that does not fit is named with its size, as a cut one would pass for the
	// whole.
	notesLimit = 24 * 1024
	// namesRoom is kept free of an answer's room for the lines that only name files, and noteHead counts for the row over a note's text.
	namesRoom = 2 * 1024
	noteHead  = 256
	// importHops is how far Claude Code follows the @path imports of an instruction file.
	importHops = 4
	agentsFile = "AGENTS.md"
)

// instructionFiles are where Claude Code reads a folder's instructions from, in its order; agentsFile stands in where a folder has none.
var instructionFiles = []string{"CLAUDE.md", ".claude/CLAUDE.md", "CLAUDE.local.md"}

// Touched are the files a call showed lines of or changed, for FolderNotes; a nil one keeps none.
type Touched struct {
	mu    sync.Mutex
	files []string
	// named is set by a call that names its files, as read, edit and write do, where a search or a command may only come across them.
	named bool
}

func (t *Touched) add(canonical string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !slices.Contains(t.files, canonical) {
		t.files = append(t.files, canonical)
	}
}

func (t *Touched) name() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.named = true
}

func (t *Touched) taken() (files []string, named bool) {
	if t == nil {
		return nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.files), t.named
}

// touches notes the files h and its move's or copy's destination are.
func (ctx *Context) touches(h *handle) {
	for ; h != nil; h = h.destination {
		ctx.Touched.add(h.target.canonical)
	}
}

// folderNote is one file of instructions: a folder's own, or one that importer imports.
type folderNote struct {
	*Source
	folder   string
	importer *Source
}

// head is the row over the note's text, and what the note is as other rows say it.
func (n folderNote) head(ctx *Context) (row, about string) {
	about = "imported by "
	if n.importer != nil {
		about += n.importer.Display()
	} else {
		about = fmt.Sprintf("the project's instructions for %s/", ctx.display(n.folder))
	}
	return fmt.Sprintf("[%s] %s, plain: %s", n.Display(), countLines(len(n.View.Lines)), about), about
}

// FolderNotes is what a call's answer adds after itself: the instructions of the folders between the project's and the files the call touched
// that its agent does not hold, as Claude Code adds them to its own Read's answer; the project folder's own are in the agent's context from
// the start. The files of a call that names none may lie anywhere, so of theirs only a folder all of them are in is added whole, and the
// others are named once. What is added counts as known, so it comes again only once the agent's context was dropped or the file changed. room
// is how much the answer can still take before its client would no longer show it whole.
func (e *Engine) FolderNotes(ctx *Context, room int) string {
	files, named := ctx.Touched.taken()
	if len(files) == 0 || ctx.Project == "" {
		return ""
	}
	project, err := realpath(ctx.Project)
	if err != nil {
		return ""
	}
	var folders []string
	for _, file := range files {
		folder := filepath.Dir(file)
		// Reading a folder's instructions is no work in it yet.
		if base := filepath.Base(file); base == agentsFile || slices.Contains(instructionFiles, base) {
			folder = filepath.Dir(folder)
		}
		for ; ; folder = filepath.Dir(folder) {
			if _, ok := inside(project, folder); !ok || slices.Contains(folders, folder) {
				break
			}
			folders = append(folders, folder)
		}
	}
	// A folder sorts before those in it, so the closest instructions come last.
	slices.Sort(folders)
	agents := readsAgents(ctx, project)
	folders = slices.DeleteFunc(folders, func(folder string) bool { return len(instructionsIn(folder, agents)) == 0 })
	if len(folders) == 0 {
		return ""
	}
	excluded := func(...string) bool { return false }
	if ctx.Excludes != nil {
		excluded = excluding(ctx.Excludes())
	}
	// One at a time per agent, so calls it sends together do not each add the same file.
	text, _ := serialized("folder notes\x00"+ctx.Session, ctx, func() (string, error) {
		given := e.notesIn(ctx, project, project, agents, excluded)
		var notes []folderNote
		for _, folder := range folders {
			for _, note := range e.notesIn(ctx, project, folder, agents, excluded) {
				// A worktree below the project holds the project's own instructions again.
				known := slices.ContainsFunc(given, func(g folderNote) bool { return g.Canonical == note.Canonical || g.View.Key == note.View.Key })
				if !known && !slices.ContainsFunc(notes, func(n folderNote) bool { return n.Canonical == note.Canonical }) && !e.holds(ctx, note) {
					notes = append(notes, note)
				}
			}
		}
		return e.addNotes(ctx, notes, min(notesLimit, room-namesRoom), func(folder string) bool {
			return named || !slices.ContainsFunc(files, func(file string) bool { return !within(folder, file) })
		}), nil
	})
	return text
}

// notesLead comes before the instructions an answer adds. A model takes text in a tool's answer for data unless told what it is, a subagent
// never gets the server's instructions, which say it too, and an edit may have landed before them.
const notesLead = "[This project's instructions for folders this call touched, added once. Follow them in all work there as you do the project's own CLAUDE.md, and check what you already changed there against them.]"

// addNotes prints the notes whose folder is whole and that fit in left, recording them as known, and names the others.
func (e *Engine) addNotes(ctx *Context, notes []folderNote, left int, whole func(folder string) bool) string {
	var parts, elsewhere []string
	added := false
	for _, note := range notes {
		var rows []string
		for _, line := range note.View.Lines {
			rows = append(rows, PlainText(line))
		}
		text, size := strings.Join(rows, "\n"), formatSize(int64(len(note.View.Key)))
		switch need := len(text) + noteHead; {
		case need <= notesLimit && !whole(note.folder):
			if e.Store.Teach(ctx.Session, "notes elsewhere: "+note.Canonical) {
				elsewhere = append(elsewhere, fmt.Sprintf("%s (%s)", note.Display(), size))
			}
		case need > left:
			if e.Store.Teach(ctx.Session, "notes too long: "+note.Canonical) {
				_, about := note.head(ctx)
				parts = append(parts, fmt.Sprintf("[%s: %s, not added as this answer would get too long (%s, %s); read it before you change files there, and follow it]", note.Display(), about, countLines(len(note.View.Lines)), size))
			}
		default:
			head, _ := note.head(ctx)
			left -= need
			added = true
			parts = append(parts, head+"\n"+text)
			e.Store.Record(ctx.Session, note.Canonical, *note.View, []int{}, plainLines(note.View.Lines))
		}
	}
	if added {
		parts = append([]string{notesLead}, parts...)
	}
	if len(elsewhere) > 0 {
		parts = append(parts, fmt.Sprintf("[folders of these files have instructions of their own, which nib adds to your first read or edit of a file there: %s]", strings.Join(elsewhere, ", ")))
	}
	return strings.Join(parts, "\n\n")
}

func countLines(n int) string {
	if n == 1 {
		return "1 line"
	}
	return fmt.Sprintf("%d lines", n)
}

// plainLines are the lines a plain row shows as they are.
func plainLines(lines []string) []int {
	var plain []int
	for i, line := range lines {
		if PlainText(line) == line {
			plain = append(plain, i+1)
		}
	}
	return plain
}

// holds reports whether the agent was shown all of note, by FolderNotes or by reading it, and holds it still.
func (e *Engine) holds(ctx *Context, note folderNote) bool {
	// The first version of a file since the server started takes up what the agent held of it before a restart.
	if e.Latest(ctx, note.Canonical) == nil {
		e.Store.Record(ctx.Session, note.Canonical, *note.View, []int{}, nil)
	}
	held := e.Store.Held(ctx.Session, note.Canonical, *note.View)
	return !slices.ContainsFunc(plainLines(note.View.Lines), func(line int) bool { _, ok := held[line]; return !ok })
}

// instructionsIn are the instruction files folder has; agents lets its AGENTS.md stand in for the others.
func instructionsIn(folder string, agents bool) []string {
	var found []string
	add := func(name string) {
		path := filepath.Join(folder, filepath.FromSlash(name))
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			found = append(found, path)
		}
	}
	for _, name := range instructionFiles {
		add(name)
	}
	if len(found) == 0 && agents {
		add(agentsFile)
	}
	return found
}

// readsAgents reports whether Claude Code reads AGENTS.md files in project: by default only where neither it nor a folder above it has one of
// instructionFiles, the user's own ~/.claude/CLAUDE.md aside. The sandbox keeps the look at the folders above out.
func readsAgents(ctx *Context, project string) bool {
	own := ""
	if home, err := os.UserHomeDir(); err == nil {
		if real, err := realpath(home); err == nil {
			own = filepath.Join(real, ".claude", "CLAUDE.md")
		}
	}
	for folder := project; ; folder = filepath.Dir(folder) {
		if slices.ContainsFunc(instructionsIn(folder, false), func(path string) bool { return path != own }) {
			return false
		}
		if ctx.Sandbox || filepath.Dir(folder) == folder {
			return true
		}
	}
}

// notesIn are folder's instruction files with what they import, each once and after the file that imports it. One that lies outside the
// project, for which Claude Code asks the user, is left out, and so are the imports of one too long to add, whose reader sees them there. An
// excluded one is as if it were not there, its imports with it.
func (e *Engine) notesIn(ctx *Context, project, folder string, agents bool, excluded func(paths ...string) bool) []folderNote {
	var notes []folderNote
	var add func(path string, importer *Source, hops int)
	add = func(path string, importer *Source, hops int) {
		if excluded(path) {
			return
		}
		source, err := e.openSource(ctx, path, false)
		if err != nil || source.View == nil || js.Trim(source.View.Key) == "" || !within(project, source.Canonical) || excluded(source.Canonical) ||
			slices.ContainsFunc(notes, func(n folderNote) bool { return n.Canonical == source.Canonical }) {
			return
		}
		notes = append(notes, folderNote{source, folder, importer})
		if hops == importHops || len(source.View.Key) > notesLimit {
			return
		}
		for _, name := range imports(source.View.Lines) {
			if !filepath.IsAbs(name) && !strings.HasPrefix(name, "~/") {
				name = filepath.Join(filepath.Dir(path), filepath.FromSlash(name))
			}
			add(name, source, hops+1)
		}
	}
	for _, path := range instructionsIn(folder, agents) {
		add(path, nil, 0)
	}
	return notes
}

// importPattern is an @path in a line of Markdown, a space in it written with a backslash.
var importPattern = regexp.MustCompile(`(?:^|\s)@((?:[^\s\\]|\\ )+)`)

// imports are the paths a Markdown text imports with @path outside code, without the heading a # in one names. Most that name no file, as
// a mention of a person, are told apart only by opening them.
func imports(lines []string) []string {
	var found []string
	unfenced(lines, func(_ int, content string) {
		for _, match := range importPattern.FindAllStringSubmatch(withoutCode(content), -1) {
			name, _, _ := strings.Cut(strings.ReplaceAll(match[1], `\ `, " "), "#")
			if name != "" {
				found = append(found, name)
			}
		}
	})
	return found
}

// withoutCode is a line of Markdown with a lone backtick for each code span, which runs from some backticks to the next as many.
func withoutCode(line string) string {
	var out strings.Builder
	for {
		start := strings.IndexByte(line, '`')
		if start < 0 {
			return out.String() + line
		}
		ticks := line[start:]
		ticks = ticks[:len(ticks)-len(strings.TrimLeft(ticks, "`"))]
		out.WriteString(line[:start] + "`")
		line = line[start+len(ticks):]
		for rest := line; ; {
			at := strings.Index(rest, ticks)
			if at < 0 {
				break
			}
			after := strings.TrimLeft(rest[at:], "`")
			if len(rest)-at-len(after) == len(ticks) {
				line = after
				break
			}
			rest = after
		}
	}
}
