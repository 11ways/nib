package nibash

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/names"
)

// disposableFolders reads nib.json's "disposable": folders whose content a program makes again, a bare name standing for each folder of that
// name below the file and a path for that one folder.
func disposableFolders(entries []string) ([]string, error) {
	folders := make([]string, len(entries))
	for i, entry := range entries {
		folder := path.Clean(entry)
		if entry == "" || folder == "." || folder == ".." || strings.HasPrefix(folder, "../") || path.IsAbs(folder) || filepath.IsAbs(folder) || strings.ContainsAny(folder, `*?[\`) {
			return nil, fmt.Errorf("\"disposable\" names folders, as \"build\" for each of that name or \"site/dist\" for the one below this file, not %q", entry)
		}
		folders[i] = folder
	}
	return folders, nil
}

// disposes is the innermost folder of f's disposable ones that path, below f's own folder, is or lies in; "" when none is.
func (f *ruleFile) disposes(path string) string {
	root := filepath.Dir(f.path)
	for p := path; p != root && filepath.Dir(p) != p; p = filepath.Dir(p) {
		below, err := filepath.Rel(root, p)
		if err != nil || !slices.Contains(f.disposable, filepath.ToSlash(below)) && !slices.Contains(f.disposable, filepath.Base(p)) {
			continue
		}
		if info, err := os.Lstat(p); err == nil && info.IsDir() {
			return p
		}
	}
	return ""
}

// disposable is whether a delete of path, absolute, is final since the nearest nib.json with "disposable" says a program makes it again. The
// word of that file is not enough, as a wrong rm cannot be taken back: git must ignore the folder and track nothing in it, where it is in a
// repository, and what goes must neither be in a repository inside the folder nor hold one, as work not pushed lives in worktrees under build
// folders too. What fails that goes to the trash: folder is then the disposable one it was in and why the reason.
func (c *call) disposable(path string) (final bool, folder, why string) {
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return false, "", ""
	}
	path = filepath.Join(parent, filepath.Base(path))
	file := nearest(parent, c.tools, func(f *ruleFile) bool { return len(f.disposable) > 0 })
	if file == nil {
		return false, "", ""
	}
	if folder = file.disposes(path); folder == "" {
		return false, "", ""
	}
	if why = c.worthKeeping(folder); why == "" {
		why = c.repositoryAt(folder, path)
	}
	return why == "", folder, why
}

// keptNotes tell an agent, once for each folder, why what it deleted in a disposable one is in the trash all the same: the first path of each
// call stands for the others. The caller holds c.mu.
func (c *call) keptNotes() []string {
	var notes []string
	for _, folder := range slices.Sorted(maps.Keys(c.keptFor)) {
		if c.engine.Store.Teach(c.tools.Session, "kept in the trash: "+folder) {
			kept := c.keptFor[folder]
			notes = append(notes, fmt.Sprintf("[%s went to the trash, though %s calls %s disposable: %s]", c.tools.Display(kept.path), names.ConfigFile, c.tools.Display(folder), kept.why))
		}
	}
	return notes
}

// kept is a path of a disposable folder that went to the trash, and why.
type kept struct{ path, why string }

// worthKeeping is what in git speaks against folder being made again by a program, "" for nothing; asked once a call for each folder, as a find
// may delete thousands of files in it.
func (c *call) worthKeeping(folder string) string {
	c.mu.Lock()
	why, known := c.judged[folder]
	c.mu.Unlock()
	if known {
		return why
	}
	if engine.RepositoryOf(folder) != "" {
		switch {
		case engine.Tracked(folder):
			why = "git tracks files in it"
		case engine.RepositoryOf(folder) != folder && !engine.Ignored(folder):
			why = "git does not ignore it"
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.judged == nil {
		c.judged = map[string]string{}
	}
	c.judged[folder] = why
	return why
}

// repositoryAt says which repository or worktree at or below folder holds path or is held by it, "" for none.
func (c *call) repositoryAt(folder, path string) string {
	if repository := engine.RepositoryOf(path); repository == folder || strings.HasPrefix(repository, folder+string(filepath.Separator)) {
		return "it is in the git repository " + c.tools.Display(repository)
	}
	found := ""
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" {
			found = filepath.Dir(p)
			return filepath.SkipAll
		}
		return nil
	})
	switch {
	case found != "":
		return "it holds the git repository " + c.tools.Display(found)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return "nib could not read all of it"
	}
	return ""
}
