package engine

import (
	"errors"
	"os"

	"github.com/11ways/nib/internal/platform"
)

// ErrNotPlain is returned by Rewrite for a file whose replacement is the program's own affair, before anything changed: a link, a file with
// other names, one that is no text, over the text limit, or changing as it is read.
var ErrNotPlain = errors.New("is no plain text file with one name")

// Rewrite replaces the text of the file at the absolute path by what change makes of it, whole or not at all, as a program's edit in place
// does: a new file under the name, with the old one's owner, mode and access, not waiting for the disk, which over a thousand files takes
// twenty seconds. It gives the tag of the version it read, which it records with
// no line seen. An error of change's, and any other, leaves the file as it was.
func (e *Engine) Rewrite(ctx *Context, path string, change func(text string) (string, error)) (was string, err error) {
	t, err := locateTarget(path, ctx, true)
	if err != nil {
		return "", err
	}
	return serialized(t.canonical, ctx, func() (string, error) {
		return inParent(ctx, t, func(p *parent) (string, error) {
			// The name itself must be the file: a link is what a program would replace, not what it leads to.
			named, err := p.root.Lstat(p.name)
			if err != nil {
				return "", err
			}
			if !named.Mode().IsRegular() {
				return "", ErrNotPlain
			}
			file, err := p.open()
			if err != nil {
				return "", err
			}
			defer file.Close()
			current, err := snapshot(file, TextLimit)
			if err != nil || hardlinked(current) || !os.SameFile(named, current.info) {
				return "", ErrNotPlain
			}
			decoded, err := decodeText(current.bytes)
			if err != nil {
				return "", ErrNotPlain
			}
			text, err := change(decoded.decoded)
			if err != nil {
				return "", err
			}
			still := func() error {
				now, err := p.root.Lstat(p.name)
				if err != nil {
					return err
				}
				if !os.SameFile(now, current.info) || now.Size() != current.info.Size() || !now.ModTime().Equal(current.info.ModTime()) ||
					platform.ChangeTime(now) != platform.ChangeTime(current.info) {
					return errors.New("File changed while it was edited")
				}
				return nil
			}
			stage, err := stageFile(p, t.canonical, []byte(text), ctx, publishOptions{replace: current.info, like: file, validate: still, unsynced: true, release: func() { file.Close() }})
			if err != nil {
				return "", err
			}
			if err := stage.put(); err != nil && !stage.landed {
				return "", err
			}
			view := viewOf(decoded)
			e.Store.Record(ctx.Session, t.canonical, view, []int{}, nil)
			ctx.Touched.add(t.canonical)
			return view.Tag, nil
		})
	})
}
