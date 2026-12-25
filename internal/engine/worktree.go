package engine

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/11ways/nib/internal/platform"
)

// git writes every file of a new worktree out again. On a filesystem whose files can share their data on disk, one that another worktree has
// already is cloned from there instead, which writes nothing but its name, and git itself then finds out by its content that it is right:
// what is not, git writes as it would have.

// AddWorktree is git worktree add with words after it, run in directory, a canonical path, for a worktree that shares its files' data with the
// one directory is in: git makes it without its files, nib clones those both have, and git's own reset, with which git worktree add ends
// too, checks them and writes the rest. run runs git with the words it gets, as the caller's own. handled is false, and nothing ran, where
// git is to do it all, as for words nib does not know.
func AddWorktree(ctx context.Context, directory string, words []string, run func(words ...string) error) (handled bool, err error) {
	path, quiet, ok := addedWorktree(words)
	if !ok {
		return false, nil
	}
	target := path
	if !filepath.IsAbs(target) {
		target = filepath.Join(directory, target)
	}
	source := worktreeSource(ctx, directory, target)
	if source == "" {
		return false, nil
	}
	index, err := gitIn(ctx, source, "ls-files", "-s", "-z").Output()
	held := entries(index, false)
	if err != nil || !worthSharing(source, held) {
		return false, nil
	}
	if err := run(append([]string{"worktree", "add", "--no-checkout"}, words...)...); err != nil {
		return true, err
	}
	fillWorktree(ctx, source, target, held)
	reset := []string{"-C", target, "reset", "--hard", "--no-recurse-submodules"}
	if quiet {
		reset = append(reset, "--quiet")
	}
	if err := run(reset...); err != nil {
		dropWorktree(source, target)
		return true, err
	}
	return true, nil
}

// GitElsewhere says whether the variables lookup knows have git read another repository, index or configuration than the git nib runs for
// itself, which goes without them.
func GitElsewhere(lookup func(name string) (value string, set bool)) bool {
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_NAMESPACE", "GIT_ATTR_SOURCE", "GIT_ATTR_NOSYSTEM", "GIT_CONFIG", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS"} {
		if _, set := lookup(name); set {
			return true
		}
	}
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME"} {
		if value, _ := lookup(name); value != os.Getenv(name) {
			return true
		}
	}
	return false
}

// addedWorktree is the path the words after git worktree add name, and whether they ask for quiet; ok is false for words that leave the
// worktree without files and for any nib does not know.
func addedWorktree(words []string) (path string, quiet, ok bool) {
	var places []string
	for i := 0; i < len(words); i++ {
		word := words[i]
		name, _, valued := strings.Cut(word, "=")
		switch {
		case word == "--":
			places = append(places, words[i+1:]...)
			i = len(words)
		case word == "-" || !strings.HasPrefix(word, "-"):
			places = append(places, word)
		case name == "--reason":
			if !valued {
				i++
			}
		case word == "--quiet":
			quiet = true
		case slices.Contains([]string{"--force", "--detach", "--checkout", "--lock", "--track", "--no-track", "--guess-remote", "--no-guess-remote", "--relative-paths", "--no-relative-paths"}, word):
		case strings.HasPrefix(word, "--"):
			return "", false, false
		default:
			for j := 1; j < len(word); j++ {
				switch word[j] {
				case 'q':
					quiet = true
				case 'f', 'd':
				case 'b', 'B':
					// The branch is the rest of the word, or the next one.
					if j == len(word)-1 {
						i++
					}
					j = len(word)
				default:
					return "", false, false
				}
			}
		}
	}
	if len(places) == 0 || len(places) > 2 || places[0] == "" {
		return "", false, false
	}
	return places[0], quiet, true
}

// worktreeSource is the working tree a git worktree add run in directory can clone files from for one at target; "" where git is to make it
// alone: on another filesystem, or in a repository whose settings or hooks have a say in what a checkout writes or does.
func worktreeSource(ctx context.Context, directory, target string) string {
	source := RepositoryOf(directory)
	if source == "" || !platform.MayClone(source) || !platform.MayClone(nearestFolder(target)) {
		return ""
	}
	settings, err := gitIn(ctx, source, "config", "-z", "--get-regexp", `^(core\.(sparsecheckout|autocrlf|eol|worktree|hookspath|attributesfile)|hook\..*\.event)$`).Output()
	if err != nil && len(settings) > 0 || ctx.Err() != nil {
		return ""
	}
	for _, setting := range strings.Split(string(settings), "\x00") {
		key, value, _ := strings.Cut(setting, "\n")
		switch value = strings.ToLower(value); {
		case key == "":
		case key == "core.autocrlf" && (value == "input" || value == "false"), key == "core.eol" && value != "crlf", key == "core.sparsecheckout" && value == "false":
		case strings.HasPrefix(key, "hook.") && value != "post-checkout" && value != "post-index-change":
		default:
			return ""
		}
	}
	for _, hook := range []string{"post-checkout", "post-index-change"} {
		if info, err := os.Stat(filepath.Join(commonDirectory(source), "hooks", hook)); err == nil && info.Mode()&0o111 != 0 {
			return ""
		}
	}
	return source
}

// nearestFolder is path, or the nearest folder above it that is there.
func nearestFolder(path string) string {
	for {
		if info, err := os.Stat(path); err == nil && info.IsDir() || filepath.Dir(path) == path {
			return path
		}
		path = filepath.Dir(path)
	}
}

// indexEntry is a regular file as a git index holds it: its mode and the id of its content.
type indexEntry struct{ mode, id string }

// A file costs its clone and git's reading of it some 0.3 ms, more where the disk is busy, whatever it holds; git writes a small one in less.
// Over the 54 repositories of one workspace, the files of more than smallFile bytes, a block of the disk, in those where such files hold
// sharedFrom bytes were 45% of the files and 80% of what they take. In a smaller repository starting git a few more times takes longer than
// the whole worktree.
const (
	smallFile  = 4 << 10
	sharedFrom = 1 << 20
)

// worthSharing leaves those of files, a worktree's at source, that are worth cloning, and says whether they are together.
func worthSharing(source string, files map[string]indexEntry) bool {
	var held int64
	for path := range files {
		info, err := os.Lstat(filepath.Join(source, filepath.FromSlash(path)))
		if err != nil || !info.Mode().IsRegular() || info.Size() <= smallFile {
			delete(files, path)
			continue
		}
		held += info.Size()
	}
	return held >= sharedFrom
}

// entries are the regular files git lists with facts before a tab and the path, by their slash paths: of an index (ls-files -s) or, whole, of
// a commit (ls-tree); those in conflict are left out.
func entries(output []byte, whole bool) map[string]indexEntry {
	files := map[string]indexEntry{}
	for _, entry := range strings.Split(string(output), "\x00") {
		facts, path, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(facts)
		if !ok || len(fields) != 3 || !strings.HasPrefix(fields[0], "100") || !filepath.IsLocal(filepath.FromSlash(path)) {
			continue
		}
		// A commit's are mode, type and id, an index's mode, id and stage.
		id := fields[1]
		if whole {
			id = fields[2]
		} else if fields[2] != "0" {
			continue
		}
		files[path] = indexEntry{fields[0], id}
	}
	return files
}

// converting are the attributes that have a checkout write other bytes than git stores, which are left to git.
var converting = []string{"filter", "ident", "working-tree-encoding", "eol"}

// fillWorktree clones into target, a worktree git made without its files, those that source holds as target's commit has them, and has git
// check each; held are the files of source's index. What it leaves out for any reason, git's reset --hard, which must follow, writes.
func fillWorktree(ctx context.Context, source, target string, held map[string]indexEntry) {
	var commit, changed []byte
	var failed [2]error
	var lists sync.WaitGroup
	lists.Go(func() { commit, failed[0] = gitIn(ctx, target, "ls-tree", "-r", "-z", "HEAD").Output() })
	lists.Go(func() {
		changed, failed[1] = gitIn(ctx, source, "diff-files", "-z", "--name-only", "--ignore-submodules=all").Output()
	})
	lists.Wait()
	if errors.Join(failed[:]...) != nil {
		return
	}
	wanted := entries(commit, true)
	for _, path := range strings.Split(string(changed), "\x00") {
		delete(held, path)
	}
	for path, file := range held {
		if wanted[path] != file {
			delete(held, path)
		}
	}
	if len(held) == 0 || hasAttributes(source, wanted) && !leaveConverted(ctx, target, held) {
		return
	}
	paths := make(chan string)
	var unable sync.Once
	stopped, stop := context.WithCancel(ctx)
	defer stop()
	var clones sync.WaitGroup
	for range cloners {
		clones.Go(func() {
			for path := range paths {
				if err := cloneFile(filepath.Join(source, filepath.FromSlash(path)), filepath.Join(target, filepath.FromSlash(path)), wanted[path].mode == "100755"); neverClones(err) {
					unable.Do(stop)
				}
			}
		})
	}
feed:
	for path := range held {
		select {
		case paths <- path:
		case <-stopped.Done():
			break feed
		}
	}
	close(paths)
	clones.Wait()
	// The index is written after the files, as git reads one twice that is no older than its index. The refresh reads each file there is to tell
	// which are as the commit says, and fails for the others. A reset without --hard would do both, and leave a line in the log of HEAD.
	if gitIn(ctx, target, "read-tree", "HEAD").Run() == nil {
		_ = gitIn(ctx, target, "update-index", "-q", "--refresh").Run()
	}
}

// hasAttributes says whether any file can give attributes to those of a commit, files, checked out beside the worktree at source.
func hasAttributes(source string, files map[string]indexEntry) bool {
	for path := range files {
		if path == ".gitattributes" || strings.HasSuffix(path, "/.gitattributes") {
			return true
		}
	}
	configuration := os.Getenv("XDG_CONFIG_HOME")
	if configuration == "" {
		configuration = filepath.Join(os.Getenv("HOME"), ".config")
	}
	for _, path := range []string{filepath.Join(commonDirectory(source), "info", "attributes"), filepath.Join(configuration, "git", "attributes"), "/etc/gitattributes"} {
		if exists(path) {
			return true
		}
	}
	return false
}

// leaveConverted takes the files out of held whose attributes have a checkout in the worktree at target convert them; false when git cannot
// tell.
func leaveConverted(ctx context.Context, target string, held map[string]indexEntry) bool {
	// The attributes are the commit's own, which git reads out of an index.
	if gitIn(ctx, target, "read-tree", "HEAD").Run() != nil {
		return false
	}
	check := gitIn(ctx, target, append([]string{"check-attr", "--cached", "-z", "--stdin"}, converting...)...)
	check.Stdin = strings.NewReader(strings.Join(slices.Collect(maps.Keys(held)), "\x00"))
	output, err := check.Output()
	if err != nil {
		return false
	}
	// Each is a path, an attribute and its value.
	facts := strings.Split(string(output), "\x00")
	for i := 0; i+2 < len(facts); i += 3 {
		if facts[i+2] != "unspecified" && facts[i+2] != "unset" {
			delete(held, facts[i])
		}
	}
	return true
}

// cloners is how many files are cloned at once: a filesystem takes its own time over each.
const cloners = 8

// neverClones says whether err is a filesystem's way to say that it clones no file from the one to the other, rather than this one.
func neverClones(err error) bool {
	for _, no := range []error{syscall.EOPNOTSUPP, syscall.EXDEV, syscall.ENOTTY, syscall.ENOSYS, syscall.ENOSPC, syscall.EDQUOT} {
		if err != nil && errors.Is(err, no) {
			return true
		}
	}
	return false
}

// cloneFile makes target a clone of the regular file source, with the mode git creates a file with; on an error there is no target.
func cloneFile(source, target string, executable bool) error {
	from, err := os.OpenFile(source, os.O_RDONLY|platform.NoFollow|nonblock, 0)
	if err != nil {
		return err
	}
	defer from.Close()
	if info, err := from.Stat(); err != nil || !info.Mode().IsRegular() {
		return fs.ErrInvalid
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		return err
	}
	mode := fs.FileMode(0o666)
	if executable {
		mode = 0o777
	}
	to, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if err = platform.Clone(to, from); err == nil {
		// git reads every clone next, one after the other.
		platform.ReadAhead(to)
	}
	if closed := to.Close(); err == nil {
		err = closed
	}
	if err != nil {
		os.Remove(target)
	}
	return err
}

// dropWorktree takes back a worktree git made whose files did not all come, as git does with one of its own.
func dropWorktree(source, target string) {
	_ = gitIn(context.Background(), source, "worktree", "remove", "--force", target).Run()
}
