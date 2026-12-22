package engine

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/11ways/nib/internal/snapshots"
)

// copyLines gives each PUT ... FROM of edits the lines it names as its content, as they are before the patch, with a lesson for lines found
// under other numbers. The lines are anchors like any other: their tag must hold or its lines be followed to where they are now, and the
// agent must have seen them whole. An edit whose lines cannot be copied is left out, with why.
func copyLines(ctx *Context, store *snapshots.Store, r *request, edits []snapshots.LineEdit) (resolved []snapshots.LineEdit, lessons []string, problems []*Refusal, err error) {
	for _, e := range edits {
		if e.From == nil {
			resolved = append(resolved, e)
			continue
		}
		from := *e.From
		if from.Path == "" {
			from.Path, from.Tag = r.filePath, *r.tag
		}
		c, err := copyFrom(ctx, store, from)
		if ctx.aborted() != nil {
			return nil, nil, nil, ctx.aborted()
		}
		var refusal *Refusal
		var outside *Outside
		switch {
		case errors.As(err, &refusal):
			problems = append(problems, refusal)
			continue
		case errors.As(err, &outside):
			return nil, nil, nil, err
		case err != nil:
			problems = append(problems, &Refusal{message: "FROM " + entryProblem(from.Path, err)})
			continue
		}
		if len(c.lines) == 0 {
			c.lines = []string{""}
		}
		e.Content, e.Unheld = c.lines, c.unheld
		e.From = &snapshots.Copied{Path: c.display, Tag: from.Tag, Ranges: c.ranges}
		resolved = append(resolved, e)
		if c.lesson != "" && !slices.Contains(lessons, c.lesson) {
			lessons = append(lessons, c.lesson)
		}
	}
	return resolved, lessons, problems, nil
}

// copiedLines are the lines a FROM names as the file has them: their text, the offsets of those the agent does not hold, and their ranges
// as they are now.
type copiedLines struct {
	display string
	lines   []string
	unheld  map[int]bool
	ranges  []snapshots.Range
	lesson  string
}

func copyFrom(ctx *Context, store *snapshots.Store, from snapshots.Copied) (*copiedLines, error) {
	t, err := resolveTarget(from.Path, ctx, false)
	if err != nil {
		return nil, err
	}
	source, err := textOf(ctx, t)
	if err != nil {
		return nil, err
	}
	live := viewOf(source)
	versions := store.Versions(ctx.Session, t.canonical)
	matches := tagMatches(versions, live, from.Tag)
	// basis is the version the numbers are of, nil for one the agent was given a tag of without nib showing it a line.
	var basis *snapshots.Version
	for _, v := range versions {
		if matches && v.Key == live.Key || !matches && v.Tag == from.Tag {
			basis = v
			break
		}
	}
	view := live
	if basis != nil {
		view = basis.View
	}
	named := fmt.Sprintf("FROM %s#%s", from.Path, from.Tag)
	edits := make([]snapshots.LineEdit, len(from.Ranges))
	var anchors []int
	for i, span := range from.Ranges {
		if (matches || basis != nil) && span.End > len(view.Lines) {
			return nil, &Refusal{message: fmt.Sprintf("%s: Line %d does not exist in %s (file has %d lines)", named, span.End, t.display, len(view.Lines))}
		}
		edits[i] = snapshots.LineEdit{Start: span.Start, End: span.End, Operation: snapshots.Replace, Block: span.Block}
		anchors = append(anchors, snapshots.AnchorLines(snapshots.LineEdit{Start: min(span.Start, len(live.Lines)), End: min(span.End, len(live.Lines))})...)
	}
	if !matches && basis == nil {
		return nil, mismatchError(store, ctx.Session, t, live, from.Tag, false, anchors, false)
	}
	if edits, err = resolveBlocks(ctx.Ctx, t.canonical, edits, view.Lines); err != nil {
		return nil, &Refusal{message: named + ": " + err.Error()}
	}
	c := &copiedLines{display: t.display, unheld: map[int]bool{}}
	held := func(line int) bool { return basis != nil && knownLine(basis, line) }
	now := edits
	if matches {
		if basis != nil {
			unseen := snapshots.Unverified(basis, edits)
			if len(unseen) > 0 {
				elsewhere := store.SeenAs(ctx.Session, live.Key, t.canonical)
				unseen = slices.DeleteFunc(unseen, func(line int) bool { return elsewhere[line] })
				own := held
				held = func(line int) bool { return own(line) || elsewhere[line] }
			}
			if len(unseen) > 0 {
				return nil, unseenError(store, ctx.Session, t, live, unseen, basis.Known)
			}
		}
	} else {
		moved, ok := false, false
		if len(snapshots.Unverified(basis, edits)) == 0 {
			moved, now, ok = snapshots.RemapEdits(basis, live.Lines, edits)
		}
		if !ok {
			return nil, mismatchError(store, ctx.Session, t, live, from.Tag, true, anchors, false)
		}
		if moved {
			c.lesson = fmt.Sprintf("%s: the file changed since that tag, and the lines named are now %s of [%s#%s]; those were copied.", named, spansText(now), t.display, live.Tag)
		}
	}
	for i, e := range now {
		c.ranges = append(c.ranges, snapshots.Range{Start: e.Start, End: e.End})
		for line := e.Start; line <= e.End; line++ {
			if !held(edits[i].Start + line - e.Start) {
				c.unheld[len(c.lines)] = true
			}
			c.lines = append(c.lines, live.Lines[line-1])
		}
	}
	return c, nil
}

// spansText is the lines edits replace as a selector: 10-60,80.
func spansText(edits []snapshots.LineEdit) string {
	parts := make([]string, len(edits))
	for i, e := range edits {
		parts[i] = spanText(e.Start, e.End)
	}
	return strings.Join(parts, ",")
}

// copiedFrom names the lines an edit copied, as a path with their selector.
func copiedFrom(from *snapshots.Copied) string {
	edits := make([]snapshots.LineEdit, len(from.Ranges))
	for i, span := range from.Ranges {
		edits[i] = snapshots.LineEdit{Start: span.Start, End: span.End}
	}
	return from.Path + ":" + spansText(edits)
}

// textOf is the file t names as text, read for an edit that only takes lines of it.
func textOf(ctx *Context, t *target) (*text, error) {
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
	current, err := snapshot(file, TextLimit)
	if err != nil {
		return nil, err
	}
	return decodeText(current.bytes)
}
