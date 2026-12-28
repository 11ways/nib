package engine

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/11ways/nib/internal/platform"
	"github.com/11ways/nib/internal/snapshots"
)

// workspaceRoots are the client's roots, or the server's directory, canonicalized.
func workspaceRoots(ctx *Context) ([]string, error) {
	roots := []string{ctx.Directory}
	if ctx.Roots != nil {
		listed, err := ctx.Roots(ctx.Ctx)
		if err != nil {
			return nil, err
		}
		roots = listed
	}
	canonical := make([]string, len(roots))
	for i, root := range roots {
		if real, err := filepath.EvalSymlinks(root); err == nil {
			canonical[i] = real
		} else {
			canonical[i] = root
		}
	}
	return canonical, nil
}

// realpath is fs.realpath: an absolute path with every link resolved.
func realpath(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(real)
}

// outsideSandbox says why the sandbox refuses input, if it is on and the path resolves outside every workspace root. Symlinks are followed,
// and a path that does not exist yet is judged by its nearest existing parent, so a link inside cannot lead a read or a new directory out.
func outsideSandbox(ctx *Context, input string) (string, error) {
	if !ctx.Sandbox {
		return "", nil
	}
	canonical := nearest(ctx.resolve(input))
	roots, err := workspaceRoots(ctx)
	if err != nil {
		return "", err
	}
	for _, root := range roots {
		if within(root, canonical) {
			return "", nil
		}
	}
	return fmt.Sprintf("%s is outside the sandbox, which allows only %s", input, strings.Join(roots, ", ")), nil
}

var pairSelector = regexp.MustCompile(`^(.*):([1-9]\d*):([1-9]\d*)$`)

// ColonRanges are the paths of a call, with each path:A:B that names a file only without its numbers turned into the range path:A-B, and a
// note on every one: models write a range that way, and never a line and a column to read. One whose numbers fall stays as it is, for
// missingPath to refuse.
func ColonRanges(ctx *Context, paths []string) (ranges, notes []string) {
	ranges = slices.Clone(paths)
	for i, entry := range paths {
		pair := pairSelector.FindStringSubmatch(entry)
		if pair == nil || exists(ctx.resolve(entry)) || exists(ctx.resolve(pair[1]+":"+pair[2])) || lineCount(pair[3]) < lineCount(pair[2]) {
			continue
		}
		if info, err := os.Stat(ctx.resolve(pair[1])); err != nil || info.IsDir() {
			continue
		}
		ranges[i] = pair[1] + ":" + pair[2] + "-" + pair[3]
		notes = append(notes, fmt.Sprintf("[%s was read as lines %s to %s; a range is written %s]", entry, pair[2], pair[3], ranges[i]))
	}
	return ranges, notes
}

// missingPath says why entry names nothing; path:A:B with falling numbers, which may be a line and a column, gets the form for each, and one
// written db:PATH:QUERY the database form, since a SQLite file takes its selector directly.
func missingPath(entry string, ctx *Context) string {
	if rest, ok := strings.CutPrefix(entry, "db:"); ok && rest != "" {
		return fmt.Sprintf("%s does not exist; for a SQLite file, name the file itself, as in %s", entry, rest)
	}
	pair := pairSelector.FindStringSubmatch(entry)
	if pair == nil {
		return entry + " does not exist"
	}
	if _, err := os.Stat(ctx.resolve(pair[1])); err != nil {
		return entry + " does not exist"
	}
	return fmt.Sprintf("%s does not exist; for line %s, write %s:%[2]s, and for %[4]s lines from it, %[3]s:%[2]s+%[4]s", entry, pair[2], pair[1], pair[3])
}

// target is a canonicalized path; still fails when it no longer resolves the same way, and check then or when the call was cancelled.
type target struct {
	canonical string
	display   string
	still     func() error
	check     func() error
	// rev is "@REV" for a file or commit as of a revision, whose rows are never anchors, else ""; commit is whether it is the commit.
	rev    string
	commit bool
}

// allowed is true when the sandbox is off, or canonical lies inside a workspace root.
func allowed(ctx *Context, canonical string) (bool, error) {
	if !ctx.Sandbox {
		return true, nil
	}
	roots, err := workspaceRoots(ctx)
	if err != nil {
		return false, err
	}
	for _, root := range roots {
		if within(root, canonical) {
			return true, nil
		}
	}
	return false, nil
}

// confined fails unless the open file lies inside the sandbox; the path it was opened by may have changed since it was judged, so it is
// resolved again and must still name the file that is open.
func confined(ctx *Context, file *os.File, opened string) error {
	if !ctx.Sandbox {
		return nil
	}
	real, err := realpath(opened)
	if err != nil {
		return err
	}
	at, err := os.Stat(real)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(at, info) {
		return errors.New("Path changed during operation; read again")
	}
	ok, err := allowed(ctx, real)
	if err != nil {
		return err
	}
	if !ok {
		return &Outside{opened + " resolves outside the sandbox"}
	}
	return nil
}

// resolveTarget is locateTarget with how the path prints, which counts it as one the answer shows.
func resolveTarget(input string, ctx *Context, create bool) (*target, error) {
	t, err := locateTarget(input, ctx, create)
	if err == nil {
		t.display = ctx.display(t.canonical)
	}
	return t, err
}

// locateTarget canonicalizes a path; create resolves the parent only, so a final symlink is the target itself rather than followed.
// The sandbox judges the canonical path this returns, so a link changed between the two resolutions cannot lead outside.
func locateTarget(input string, ctx *Context, create bool) (*target, error) {
	if err := ctx.checkAbort(); err != nil {
		return nil, err
	}
	refused, err := outsideSandbox(ctx, input)
	if err != nil {
		return nil, err
	}
	if refused != "" {
		return nil, &Outside{refused}
	}
	requested := ctx.resolve(input)
	locate := func() (string, error) {
		if create {
			parent, err := realpath(filepath.Dir(requested))
			if err != nil {
				return "", err
			}
			return filepath.Join(parent, filepath.Base(requested)), nil
		}
		return realpath(requested)
	}
	canonical, err := locate()
	if err != nil {
		if missing(err) {
			suffix := ""
			if create {
				suffix = " (parent directory missing)"
			}
			return nil, &NotFound{input + " does not exist" + suffix}
		}
		return nil, err
	}
	ok, err := allowed(ctx, canonical)
	if err != nil {
		return nil, err
	}
	if !ok {
		roots, _ := workspaceRoots(ctx)
		return nil, &Outside{fmt.Sprintf("%s resolves outside the sandbox, which allows only %s", input, strings.Join(roots, ", "))}
	}
	still := func() error {
		again, err := locate()
		parent, perr := realpath(filepath.Dir(canonical))
		if err != nil || perr != nil || again != canonical || parent != filepath.Dir(canonical) {
			return errors.New("Path changed during operation; read again")
		}
		return nil
	}
	return &target{canonical: canonical, still: still, check: func() error {
		if err := ctx.checkAbort(); err != nil {
			return err
		}
		return still()
	}}, nil
}

// landing is where the file at the absolute path requested would be made: its folder with every link resolved, by its nearest existing
// parent, so it is known before any folder is created. A final link is the file's own name, as in resolveTarget's create.
func landing(requested string) string {
	return filepath.Join(nearest(filepath.Dir(requested)), filepath.Base(requested))
}

// nearest is path with the links of its nearest existing parent resolved.
func nearest(path string) string {
	var rest []string
	existing := path
	real, err := realpath(existing)
	for err != nil && filepath.Dir(existing) != existing {
		rest = append([]string{filepath.Base(existing)}, rest...)
		existing = filepath.Dir(existing)
		real, err = realpath(existing)
	}
	if err != nil {
		real = existing
	}
	return filepath.Join(append([]string{real}, rest...)...)
}

// makeFolders creates directory and the parents it lacks, and gives those it made, the deepest first.
func makeFolders(directory string) (made []string, err error) {
	for path := directory; ; path = filepath.Dir(path) {
		if _, err := os.Stat(path); !missing(err) || filepath.Dir(path) == path {
			break
		}
		made = append(made, path)
	}
	return made, os.MkdirAll(directory, 0o777)
}

// authorizeWrite lets writes inside a workspace root proceed; anything else needs ctx.Authorize, and is refused without it.
func authorizeWrite(ctx *Context, canonical, action string) error {
	roots, err := workspaceRoots(ctx)
	if err != nil {
		return err
	}
	for _, root := range roots {
		if within(root, canonical) {
			return nil
		}
	}
	if ctx.Authorize == nil {
		return fmt.Errorf("%s is outside the workspace roots (%s); refusing to %s it", canonical, strings.Join(roots, ", "), action)
	}
	return ctx.Authorize(ctx.Ctx, canonical, action)
}

// parent is a target's directory pinned as an open root, so every operation on its entry, name ("." for the directory itself), happens in
// that directory even if the path to it changes; still fails once the path no longer names it, and check then or when the call was cancelled.
type parent struct {
	directory string
	root      *os.Root
	self      *os.File
	name      string
	still     func() error
	check     func() error
}

func inParent[T any](ctx *Context, t *target, run func(p *parent) (T, error)) (T, error) {
	var zero T
	directory := filepath.Dir(t.canonical)
	root, err := os.OpenRoot(directory)
	if err != nil {
		return zero, err
	}
	defer root.Close()
	self, err := root.Open(".")
	if err != nil {
		return zero, err
	}
	defer self.Close()
	info, err := self.Stat()
	if err != nil {
		return zero, err
	}
	name := filepath.Base(t.canonical)
	if t.canonical == directory {
		name = "."
	}
	still := func() error {
		if err := t.still(); err != nil {
			return err
		}
		current, err := os.Lstat(directory)
		if err != nil {
			return err
		}
		if !os.SameFile(current, info) {
			return errors.New("Parent directory changed; read again")
		}
		return nil
	}
	p := &parent{directory: directory, root: root, self: self, name: name, still: still, check: func() error {
		if err := ctx.checkAbort(); err != nil {
			return err
		}
		return still()
	}}
	if err := p.check(); err != nil {
		return zero, err
	}
	return run(p)
}

// readable fails with ErrNotRegular when the file at path is a pipe, a device or a socket.
func readable(path string) error {
	if info, err := os.Stat(path); err == nil && !info.IsDir() && !info.Mode().IsRegular() {
		return ErrNotRegular
	}
	return nil
}

// open opens the pinned entry for reading, unless it is a pipe or device, and without waiting on one that took its place since.
func (p *parent) open() (*os.File, error) {
	if info, err := p.root.Lstat(p.name); err == nil && !info.IsDir() && !info.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	return p.root.OpenFile(p.name, os.O_RDONLY|platform.NonBlock, 0)
}

// sync makes the pinned directory's entries durable.
func (p *parent) sync() error { return platform.SyncDirectory(p.self) }

// checkDescriptor fails unless the pinned entry name and the path canonical both still name the open file.
func checkDescriptor(file *os.File, p *parent, name, canonical string) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	pinned, err := p.root.Lstat(name)
	if err != nil {
		return err
	}
	current, err := os.Lstat(canonical)
	if err != nil || !os.SameFile(pinned, info) || !os.SameFile(current, info) {
		return errors.New("File descriptor path changed; read again")
	}
	return nil
}

// rawMode is a file's permission bits, setuid, setgid and sticky included, as chmod takes them.
func rawMode(info os.FileInfo) uint32 { return platform.RawMode(info) }

type publishOptions struct {
	replace  os.FileInfo
	mode     uint32
	hasMode  bool
	validate func() error
	// like is the open file whose access control list the new one gets, with a replacement's or mode's bits; a file made anew has none, and
	// gets the access any program's would.
	like *os.File
	// unsynced leaves it to the system when the file reaches the disk, as a program's write does.
	unsynced bool
	// release closes the caller's own handle on the file a replacement goes over, where an open file cannot be replaced (Windows).
	release func()
}

func randomName() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// stagedFile is a file written whole beside the one it becomes, under a name of nib's own: put gives it its name, drop removes it.
type stagedFile struct {
	parent    *parent
	canonical string
	name      string
	file      *os.File
	options   publishOptions
	// landed is whether the file has its name.
	landed bool
}

// stageName is a new stage's name. Stages are never swept by their pattern: only the name a call made itself is ever removed.
func stageName() string { return ".nib-" + randomName() + ".tmp" }

// stageFile writes data beside canonical, inside the pinned parent, with the owner, mode and access the file will have, synced to disk.
func stageFile(p *parent, canonical string, data []byte, ctx *Context, options publishOptions) (staged *stagedFile, err error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	// The final access is given once the bytes are there; a file made anew keeps what the umask or the folder's default list make of 0666.
	fresh := options.replace == nil && !options.hasMode
	create := os.FileMode(0o600)
	if fresh {
		create = 0o666
	}
	name := stageName()
	file, err := p.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, create)
	if err != nil {
		return nil, unwritable(p, err)
	}
	s := &stagedFile{parent: p, canonical: canonical, name: name, file: file, options: options}
	defer func() {
		if err != nil {
			if derr := s.drop(); derr != nil {
				err = &wrapped{fmt.Sprintf("%v; and its stage %s stayed: %v", err, name, derr), err}
			}
		}
	}()
	if err := s.own(); err != nil {
		return nil, err
	}
	for written := 0; written < len(data); {
		if err := ctx.checkAbort(); err != nil {
			return nil, err
		}
		n, err := file.WriteAt(data[written:min(len(data), written+64*1024)], int64(written))
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, errors.New("Staged write made no progress")
		}
		written += n
	}
	if options.replace != nil {
		info, err := file.Stat()
		if err != nil {
			return nil, err
		}
		if uid, gid, ok := platform.Owner(options.replace); ok {
			if have, haveGid, _ := platform.Owner(info); have != uid || haveGid != gid {
				if err := file.Chown(uid, gid); err != nil {
					return nil, err
				}
			}
		}
	}
	if options.like != nil {
		if err := platform.CopyAccess(options.like, file); err != nil {
			return nil, fmt.Errorf("its access control list could not be kept: %w", err)
		}
	}
	if !fresh {
		mode := options.mode
		if options.replace != nil {
			mode = rawMode(options.replace)
		}
		if err := file.Chmod(fileMode(mode)); err != nil {
			return nil, err
		}
	}
	if !options.unsynced {
		if err := file.Sync(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// own fails unless the stage's name still names the file nib made.
func (s *stagedFile) own() error {
	return checkDescriptor(s.file, s.parent, s.name, filepath.Join(filepath.Dir(s.canonical), s.name))
}

// put renames the staged file over the one it replaces or links it into place exclusively; neither is a sandbox or external CAS. It asks no
// cancelled context, so the files of one patch land together; the caller asks before the first.
func (s *stagedFile) put() (err error) {
	defer func() {
		derr := s.drop()
		switch {
		case !s.landed || err != nil:
		case derr != nil:
			err = &wrapped{"File was published, but stage cleanup failed", derr}
		case s.options.unsynced:
		default:
			if serr := s.parent.sync(); serr != nil {
				err = &wrapped{"File was published, but parent directory fsync failed", serr}
			}
		}
	}()
	if s.options.validate != nil {
		if err := s.options.validate(); err != nil {
			return err
		}
	}
	if err := s.parent.still(); err != nil {
		return err
	}
	if err := s.own(); err != nil {
		return err
	}
	if s.options.replace != nil {
		if s.options.release != nil && platform.OpenFilesBlockReplace {
			s.options.release()
		}
		err = s.parent.root.Rename(s.name, s.parent.name)
	} else {
		err = s.parent.root.Link(s.name, s.parent.name)
	}
	s.landed = err == nil
	return err
}

// drop removes the stage, unless its name went to the file or to something someone else put there; once dropped, again does nothing.
func (s *stagedFile) drop() error {
	if s.file == nil {
		return nil
	}
	file := s.file
	s.file = nil
	defer file.Close()
	current, err := s.parent.root.Lstat(s.name)
	if err != nil {
		if missing(err) {
			return nil
		}
		return err
	}
	owned, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(current, owned) {
		return nil
	}
	// Closed first, as Windows removes an open file only once its last handle is gone.
	file.Close()
	return s.parent.root.Remove(s.name)
}

// writable fails unless entries of the pinned directory can change, which removing one needs: it makes a file there and removes it.
func (p *parent) writable() error {
	name := stageName()
	file, err := p.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return unwritable(p, err)
	}
	file.Close()
	return p.root.Remove(name)
}

// unwritable is a failure to make a file in the pinned directory, naming the directory rather than the stage's name.
func unwritable(p *parent, err error) error {
	var path *os.PathError
	if errors.As(err, &path) {
		return &wrapped{fmt.Sprintf("cannot write in %s: %v", p.directory, path.Err), err}
	}
	return err
}

// fileMode turns raw permission bits, setuid, setgid and sticky included, into an os.FileMode.
func fileMode(bits uint32) os.FileMode { return platform.FileMode(bits) }

// changedWhileReading is a file that changed while it was read, such as a log still being written; grep falls back to ripgrep's rows for it.
type changedWhileReading struct{}

func (changedWhileReading) Error() string { return "File changed while reading; read again" }

type held struct {
	bytes []byte
	info  os.FileInfo
	links uint64
}

func snapshot(file *os.File, limit int) (*held, error) {
	before, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	if before.Size() > int64(limit) {
		return nil, fmt.Errorf("File exceeds %d byte size limit", limit)
	}
	buffer := make([]byte, before.Size()+1)
	length := 0
	for length < len(buffer) {
		n, rerr := file.ReadAt(buffer[length:], int64(length))
		length += n
		if n == 0 || rerr != nil {
			break
		}
	}
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if int64(length) != before.Size() || !before.ModTime().Equal(after.ModTime()) || platform.ChangeTime(before) != platform.ChangeTime(after) {
		return nil, changedWhileReading{}
	}
	links, err := platform.Links(file, after)
	if err != nil {
		return nil, err
	}
	return &held{bytes: buffer[:length], info: after, links: links}, nil
}

const bom = "\xef\xbb\xbf"

// text is a decoded file: BOM, body without it, raw lines with their line breaks, and the line ending edits write (usualEnding).
type text struct {
	decoded string
	bom     string
	body    string
	lines   []string
	ending  string
}

func decodeText(data []byte) (*text, error) {
	if len(data) > TextLimit {
		return nil, fmt.Errorf("Text exceeds %d byte size limit", TextLimit)
	}
	if mime(data) != "" {
		return nil, errors.New("Binary attachments cannot be edited as text")
	}
	// ESC stays allowed: terminal colors are common in logs, and rows show such lines with the codes stripped.
	for _, b := range data {
		if b < 9 || (b > 13 && b < 32 && b != 27) || b == 127 {
			return nil, errors.New("Binary files are not supported")
		}
	}
	if !utf8.Valid(data) {
		return nil, errors.New("The encoded data was not valid for encoding utf-8")
	}
	decoded := string(data)
	t := &text{decoded: decoded}
	if strings.HasPrefix(decoded, bom) {
		t.bom = bom
	}
	t.body = decoded[len(t.bom):]
	t.lines = rawLines(t.body)
	t.ending = usualEnding(t.lines)
	return t, nil
}

// usualEnding is the line break most of lines end with, or the first one's where as many end with each: a file holding one stray CRLF, as a
// program or a paste leaves, is still an LF file.
func usualEnding(lines []string) string {
	crlf, lf := 0, 0
	for _, line := range lines {
		switch {
		case strings.HasSuffix(line, "\r\n"):
			crlf++
		case strings.HasSuffix(line, "\n"):
			lf++
		}
	}
	if crlf > lf || crlf > 0 && crlf == lf && strings.HasSuffix(lines[0], "\r\n") {
		return "\r\n"
	}
	return "\n"
}

// rawLines is body.match(/[^\n]*\n|[^\n]+$/g) ?? [""]: lines with their line breaks.
func rawLines(body string) []string {
	if body == "" {
		return []string{""}
	}
	var lines []string
	for body != "" {
		at := strings.IndexByte(body, '\n')
		if at < 0 {
			lines = append(lines, body)
			break
		}
		lines = append(lines, body[:at+1])
		body = body[at+1:]
	}
	return lines
}

func mime(data []byte) string {
	if kind := imageKindOf(data); kind != nil {
		return kind.mime
	}
	if len(data) >= 5 && string(data[:5]) == "%PDF-" {
		return "application/pdf"
	}
	return ""
}

// lineContent is raw.replace(/\r?\n$/, ""): a lone trailing CR without a newline stays.
func lineContent(raw string) string {
	if strings.HasSuffix(raw, "\r\n") {
		return raw[:len(raw)-2]
	}
	return strings.TrimSuffix(raw, "\n")
}

func viewOf(source *text) snapshots.View {
	lines := make([]string, len(source.lines))
	for i, raw := range source.lines {
		lines[i] = lineContent(raw)
	}
	return snapshots.NewView(source.body, lines)
}

// wrapped is an error whose message is its own, with the cause kept for errors.Is and errors.As.
type wrapped struct {
	message string
	cause   error
}

func (e *wrapped) Error() string { return e.message }
func (e *wrapped) Unwrap() error { return e.cause }

const nonblock = platform.NonBlock
