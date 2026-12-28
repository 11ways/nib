package engine

import (
	"bufio"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/11ways/nib/internal/platform"
	"github.com/11ways/nib/internal/snapshots"
)

// Source is a file opened for nibash's own commands: its lines with their origin when nib can hold it as one version, else streamed plain.
type Source struct {
	Canonical string
	// display is how the path prints; Display asks it.
	display func() string
	// View is the version the lines come from; nil when the file is over the text limit, binary, still changing or not UTF-8.
	View *snapshots.View
	// Size is the file's size when it was opened.
	Size int64
	// BOM is set when the file starts with a byte order mark, which View's first line leaves out but a program reading the file sees.
	BOM  bool
	path string
	// exact is the held file's text as the file has it, when its line breaks or byte order mark make it differ from View's; ended is whether
	// its last line has a line break.
	exact string
	ended bool
	// stream is what a Source of OpenStream reads, once; nil once spent, when spent says so.
	stream io.ReadCloser
	spent  bool
}

// Display is how the source's path prints, worked out the first time it is asked. Asking counts the path as one the agent is shown, by which
// folders get names, so only a path that prints may be asked for.
func (s *Source) Display() string { return s.display() }

// ErrDirectory is returned by OpenSource for a directory, which the shell commands report the way GNU tools do.
var ErrDirectory = errors.New("Is a directory")

// OpenSource opens an absolute path the way read does (sandbox, links, named directories) and records its version, with no line seen yet. A
// pipe or device is refused with ErrNotRegular, unopened, for OpenStream.
func (e *Engine) OpenSource(ctx *Context, path string) (*Source, error) {
	return e.openSource(ctx, path, true)
}

// openSource is OpenSource, which records the version only when told to.
func (e *Engine) openSource(ctx *Context, path string, record bool) (*Source, error) {
	t, err := locateTarget(path, ctx, false)
	if err != nil {
		return nil, err
	}
	return serialized(t.canonical, ctx, func() (*Source, error) {
		if err := readable(t.canonical); err != nil {
			return nil, err
		}
		file, err := os.OpenFile(t.canonical, os.O_RDONLY|nonblock, 0)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		if err := confined(ctx, file, t.canonical); err != nil {
			return nil, err
		}
		info, err := file.Stat()
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			return nil, ErrDirectory
		}
		source := &Source{Canonical: t.canonical, display: sync.OnceValue(func() string { return ctx.display(t.canonical) }), Size: info.Size(), path: t.canonical}
		if info.Size() > TextLimit {
			return source, nil
		}
		current, err := snapshot(file, TextLimit)
		if err != nil {
			var changed changedWhileReading
			if errors.As(err, &changed) {
				return source, nil
			}
			return nil, err
		}
		decoded, err := decodeText(current.bytes)
		if err != nil {
			return source, nil
		}
		view := viewOf(decoded)
		if record {
			e.Store.Record(ctx.Session, t.canonical, view, []int{}, nil)
		}
		source.View = &view
		source.BOM = decoded.bom != ""
		source.ended = strings.HasSuffix(decoded.decoded, "\n")
		if decoded.decoded != view.Key {
			source.exact = decoded.decoded
		}
		return source, nil
	})
}

// Open opens the file the source was opened from, for a command that needs its bytes as they are; a stream has no file to open again.
func (s *Source) Open() (*os.File, error) {
	if s.Streamed() {
		return nil, errSpent
	}
	return os.Open(s.path)
}

// Streamed says whether the source is one of OpenStream's, which has no size and is read once.
func (s *Source) Streamed() bool { return s.stream != nil || s.spent }

// Reader is the source's bytes as they are, which the caller closes; a stream's are given once.
func (s *Source) Reader() (io.ReadCloser, error) {
	if s.Streamed() {
		stream := s.stream
		s.stream, s.spent = nil, true
		if stream == nil {
			return nil, errSpent
		}
		return stream, nil
	}
	return os.Open(s.path)
}

// Lines calls each with every line of the source, numbered from 1, until it returns false: text as nib shows it, invalid UTF-8 replaced and
// without its line break, raw as the file has it, with a carriage return before the newline and the first line's byte order mark, and ended
// false for a last line without a line break.
func (s *Source) Lines(each func(line int, text, raw string, ended bool) bool) error {
	if s.View != nil {
		// An empty file holds one empty line as a version, but no line to print.
		if s.View.Key == "" && s.exact == "" {
			return nil
		}
		rest := s.exact
		for i, text := range s.View.Lines {
			raw, ended := text, s.ended || i < len(s.View.Lines)-1
			if s.exact != "" {
				raw, rest, _ = strings.Cut(rest, "\n")
			}
			if !each(i+1, text, raw, ended) {
				return nil
			}
		}
		return nil
	}
	file, err := s.Reader()
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 1<<16)
	for line := 1; ; line++ {
		raw, err := reader.ReadString('\n')
		if raw == "" && err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		raw, ended := strings.CutSuffix(raw, "\n")
		if !each(line, strings.ToValidUTF8(strings.TrimSuffix(raw, "\r"), "\uFFFD"), raw, ended) || err != nil {
			return nil
		}
	}
}

// Row is how a line prints: an N:TEXT anchor row, or a bracketed row that is never an anchor, as read prints them.
func Row(line int, content string, limit int) (text string, anchor bool) {
	r := lineRow(line, content, limit)
	return r.text, r.anchor
}

// RowShaped matches text that reads like an anchor or row-map row, which output nib does not vouch for must never pass as.
var RowShaped = regexp.MustCompile(`^\*?\d+[:~]`)

// Latest is the newest version of canonical this session holds.
func (e *Engine) Latest(ctx *Context, canonical string) *snapshots.Version {
	versions := e.Store.Versions(ctx.Session, canonical)
	if len(versions) == 0 {
		return nil
	}
	return versions[0]
}

// Seen records lines of a version as displayed whole; known records lines the agent wrote.
func (e *Engine) Seen(ctx *Context, canonical string, view snapshots.View, seen, known []int) {
	ctx.Touched.add(canonical)
	e.Store.Record(ctx.Session, canonical, view, nonNil(seen), known)
}

// Display is how nib prints a canonical path.
func (ctx *Context) Display(canonical string) string { return ctx.display(canonical) }

// Preview counts paths an answer is about to print toward the names of their folders, so a name they earn holds for every one of them.
func (ctx *Context) Preview(canonicals []string) { ctx.preview(canonicals) }

// Resolve is an input path made absolute against the server's directory, with ~ and ~name/ expanded.
func (ctx *Context) Resolve(input string) string { return ctx.resolve(input) }

// Refused says why the sandbox refuses a path, or "" when it allows it or is off.
func (ctx *Context) Refused(path string) (string, error) { return outsideSandbox(ctx, path) }

// Roots are the workspace roots, canonicalized.
func (ctx *Context) WorkspaceRoots() ([]string, error) { return workspaceRoots(ctx) }

// Facts is the size and modification and change times of a file, for noticing that a command changed it.
type Facts struct {
	Size  int64
	MTime int64
	CTime int64
}

// Stat is a file's facts; ok is false when it is not a regular file.
func Stat(path string) (Facts, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return Facts{}, false
	}
	return Facts{info.Size(), info.ModTime().UnixNano(), platform.ChangeTime(info)}, true
}

// Snapshot reads a file nib can hold as one version and records it; known lines are those the agent wrote, all of them when every is set.
func (e *Engine) Snapshot(ctx *Context, canonical string, every bool) (snapshots.View, bool) {
	file, err := os.OpenFile(canonical, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return snapshots.View{}, false
	}
	defer file.Close()
	current, err := snapshot(file, TextLimit)
	if err != nil {
		return snapshots.View{}, false
	}
	decoded, err := decodeText(current.bytes)
	if err != nil {
		return snapshots.View{}, false
	}
	view := viewOf(decoded)
	var known []int
	if every {
		known = allLines(len(view.Lines))
		ctx.Touched.add(canonical)
	}
	e.Store.Record(ctx.Session, canonical, view, []int{}, known)
	return view, true
}

// Drifted says whether a file now differs from the newest version the session holds of it, as when a program the agent does not run writes
// it; it reads the file only when it was modified after the session first held that version.
func (e *Engine) Drifted(ctx *Context, canonical string, facts Facts) bool {
	latest := e.Latest(ctx, canonical)
	if latest == nil || !time.Unix(0, facts.MTime).After(latest.At()) {
		return false
	}
	file, err := os.OpenFile(canonical, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	// A file being written as it is read, or grown past what nib holds, is not that version either.
	current, err := snapshot(file, TextLimit)
	if err != nil {
		return true
	}
	decoded, err := decodeText(current.bytes)
	return err != nil || viewOf(decoded).Key != latest.Key
}

// Held are the paths this session holds versions of.
func (e *Engine) Held(ctx *Context) []string { return e.Store.Paths(ctx.Session) }
