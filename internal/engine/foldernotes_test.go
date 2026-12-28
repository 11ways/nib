package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// notesOf runs one call in f's folder as the project and gives what its answer adds after itself.
func (f *fixture) notesOf(run func(ctx *Context) error) string {
	f.t.Helper()
	ctx := *f.ctx
	ctx.Project, ctx.Touched = f.directory, &Touched{}
	if err := run(&ctx); err != nil {
		f.t.Fatal(err)
	}
	return f.engine.FolderNotes(&ctx, 50_000)
}

func (f *fixture) reading(paths ...string) string {
	f.t.Helper()
	return f.notesOf(func(ctx *Context) error {
		_, err := f.engine.Read(ctx, ReadArgs{Paths: paths})
		return err
	})
}

func (f *fixture) grepping(paths ...string) string {
	f.t.Helper()
	return f.notesOf(func(ctx *Context) error {
		_, err := f.engine.Grep(ctx, GrepArgs{Pattern: "code", Paths: paths})
		return err
	})
}

func (f *fixture) same(what, got, want string) {
	f.t.Helper()
	if got != want {
		f.t.Fatalf("%s:\n%s\nwant:\n%s", what, got, want)
	}
}

const (
	rootNote = "general rules\n"
	srcNote  = "[src/CLAUDE.md] 1 line, plain: the project's instructions for src/\nsrc rules"
	uiNote   = "[src/ui/CLAUDE.md] 2 lines, plain: the project's instructions for src/ui/\nui rules\nmore"
	muxNote  = "[src/mux/CLAUDE.md] 1 line, plain: the project's instructions for src/mux/\nmux rules"
)

// added is what an answer adds with parts, at least the first of them instructions.
func added(parts ...string) string {
	return strings.Join(append([]string{notesLead}, parts...), "\n\n")
}

func notesFixture(t *testing.T) *fixture {
	f := newFixture(t)
	f.put("CLAUDE.md", rootNote)
	f.put("src/CLAUDE.md", "src rules\n")
	f.put("src/ui/CLAUDE.md", "ui rules\nmore\n")
	f.put("src/mux/CLAUDE.md", "mux rules\n")
	f.put("main.go", "code\n")
	f.put("src/a.go", "code\n")
	f.put("src/ui/a.go", "code\n")
	f.put("src/ui/deep/b.go", "code\n")
	f.put("src/mux/a.go", "code\n")
	return f
}

func TestAReadAddsTheInstructionsOfItsFoldersOnceTheOutermostFirst(t *testing.T) {
	f := notesFixture(t)
	f.same("the project's own instructions are known", f.reading("main.go"), "")
	f.same("the facts of a file are no work in its folder", f.notesOf(func(ctx *Context) error {
		_, err := f.engine.Read(ctx, ReadArgs{Paths: []string{"src/ui/a.go"}, Info: true})
		return err
	}), "")
	f.same("nor is a listing of the folder", f.reading("src/ui"), "")
	f.same("a file two folders down", f.reading("src/ui/deep/b.go"), added(srcNote, uiNote))
	f.same("a second file there", f.reading("src/ui/a.go"), "")
	f.same("a folder beside it", f.reading("src/mux/a.go", "src/a.go"), added(muxNote))
	f.put("src/ui/CLAUDE.md", "ui rules\nother\n")
	f.same("instructions that changed", f.reading("src/ui/a.go"), added(strings.Replace(uiNote, "more", "other", 1)))
}

func TestAReadOfFilesInSeveralFoldersAddsTheInstructionsOfEach(t *testing.T) {
	f := notesFixture(t)
	f.same("both folders", f.reading("src/ui/a.go", "src/mux/a.go"), added(srcNote, muxNote, uiNote))
}

func TestInstructionsTheAgentReadOrWroteItselfAreNotAdded(t *testing.T) {
	f := notesFixture(t)
	f.same("the instructions themselves need only those above them", f.reading("src/ui/CLAUDE.md"), added(srcNote))
	f.same("read whole before", f.reading("src/ui/a.go"), "")
	f.same("a part of them", f.reading("src/mux/CLAUDE.md:1"), "")
	f.put("src/web/a.go", "code\n")
	f.notesOf(func(ctx *Context) error {
		_, err := f.engine.Write(ctx, "src/web/CLAUDE.md", "web rules\n", "")
		return err
	})
	f.same("written by the agent", f.reading("src/web/a.go"), "")
}

func TestAnEditAndAWriteAddTheInstructionsOfTheFoldersTheyChange(t *testing.T) {
	f := notesFixture(t)
	_, tag := f.read("src/ui/a.go")
	f.same("an edit", f.notesOf(func(ctx *Context) error {
		_, err := f.engine.Patch(ctx, "[src/ui/a.go#"+tag+"]\nPUT 1:\n+new")
		return err
	}), added(srcNote, uiNote))
	f.same("a write of a new file", f.notesOf(func(ctx *Context) error {
		_, err := f.engine.Write(ctx, "src/mux/new/c.go", "x\n", "")
		return err
	}), added(muxNote))

	g := notesFixture(t)
	_, tag = g.read("main.go")
	g.same("a move into a folder", g.notesOf(func(ctx *Context) error {
		_, err := g.engine.Patch(ctx, "[main.go#"+tag+"]\nMV src/mux/main.go")
		return err
	}), added(srcNote, muxNote))

	h := notesFixture(t)
	_, tag = h.read("src/ui/a.go:1")
	h.put("src/ui/a.go", "one\ntwo\n")
	ctx := *h.ctx
	ctx.Project, ctx.Touched = h.directory, &Touched{}
	if _, err := h.engine.Patch(&ctx, "[src/ui/a.go#"+tag+"]\nPUT 1:\n+new"); err == nil {
		t.Fatal("the edit of a changed line must be refused")
	}
	h.same("a refused edit", h.engine.FolderNotes(&ctx, 50_000), added(srcNote, uiNote))
}

func TestAGrepAddsTheInstructionsOfTheFolderItsFilesAreAllInAndNamesOthersOnce(t *testing.T) {
	f := notesFixture(t)
	f.same("a grep that lists paths", f.notesOf(func(ctx *Context) error {
		_, err := f.engine.Grep(ctx, GrepArgs{Pattern: "code", Mode: "files"})
		return err
	}), "")
	named := "[folders of these files have instructions of their own, which nib adds to your first read or edit of a file there: src/mux/CLAUDE.md (10 bytes), src/ui/CLAUDE.md (14 bytes)]"
	f.same("a grep over src", f.grepping("src"), added(srcNote, named))
	f.same("the same grep again", f.grepping("src"), "")
	f.same("a grep in one folder", f.grepping("src/ui"), added(uiNote))
	f.same("a read there after it was only named", f.reading("src/mux/a.go"), added(muxNote))
}

func TestInstructionsTooLongToAddAreNamedOnceWithTheirSize(t *testing.T) {
	f := newFixture(t)
	f.put("web/a.go", "code\n")
	f.put("web/CLAUDE.md", "@more.md\n"+strings.Repeat("a rule of the web folder\n", 1100))
	f.put("web/more.md", "more\n")
	f.same("a long file", f.reading("web/a.go"), "[web/CLAUDE.md: the project's instructions for web/, not added as this answer would get too long (1101 lines, 26.9 KiB); read it before you change files there, and follow it]")
	f.same("told once", f.reading("web/a.go"), "")

	// Two that fit alone and not together: the second comes with the next call.
	for _, name := range []string{"a", "b"} {
		f.put(name+"/x.go", "code\n")
		f.put(name+"/CLAUDE.md", strings.Repeat("rule "+name+"\n", 2000))
	}
	first := f.reading("a/x.go", "b/x.go")
	if !strings.HasPrefix(first, notesLead+"\n\n[a/CLAUDE.md] 2000 lines, plain: ") || strings.Contains(first, "rule b") || !strings.HasSuffix(first, "(2000 lines, 13.7 KiB); read it before you change files there, and follow it]") {
		t.Fatalf("both at once: %.200s ... %s", first, first[max(0, len(first)-200):])
	}
	if second := f.reading("b/x.go"); !strings.HasPrefix(second, notesLead+"\n\n[b/CLAUDE.md] 2000 lines, plain: ") {
		t.Fatalf("the second: %.200s", second)
	}
}

func TestImportsOfInstructionsAreAddedAfterThem(t *testing.T) {
	f := newFixture(t)
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.put("CLAUDE.md", "general, see @docs/shared.md\n")
	f.put("docs/shared.md", "shared\n")
	f.put("ui/a.go", "code\n")
	f.put("ui/CLAUDE.md", strings.Join([]string{
		"@style.md and @../docs/shared.md, ask @someone, or `@span.md`",
		"```", "@fenced.md", "```",
		"@" + filepath.ToSlash(outside),
		`@with\ space.md#part`, "",
	}, "\n"))
	f.put("ui/style.md", "style\n@deeper/one.md\n")
	f.put("ui/deeper/one.md", "one\n@../CLAUDE.md\n")
	for _, name := range []string{"span.md", "fenced.md", "with space.md"} {
		f.put("ui/"+name, name+"\n")
	}
	got := f.reading("ui/a.go")
	var heads []string
	for _, line := range strings.Split(got, "\n") {
		if strings.Contains(line, ", plain: ") {
			heads = append(heads, line)
		}
	}
	want := []string{
		"[ui/CLAUDE.md] 6 lines, plain: the project's instructions for ui/",
		"[ui/style.md] 2 lines, plain: imported by ui/CLAUDE.md",
		"[ui/deeper/one.md] 2 lines, plain: imported by ui/style.md",
		"[ui/with space.md] 1 line, plain: imported by ui/CLAUDE.md",
	}
	if !slices.Equal(heads, want) || strings.Contains(got, "\noutside") {
		t.Fatalf("got:\n%s", got)
	}
}

func TestWithoutCodeLeavesWhatIsOutsideCodeSpans(t *testing.T) {
	for line, want := range map[string]string{
		"plain @a.md":         "plain @a.md",
		"`@a.md` @b.md":       "` @b.md",
		"``x ` @a.md`` @b.md": "` @b.md",
		"an open ` @a.md":     "an open ` @a.md",
		"`a` `` ` `` @c":      "` ` @c",
		"```x`":               "`x`",
		"":                    "",
	} {
		if got := withoutCode(line); got != want {
			t.Errorf("%q: got %q, want %q", line, got, want)
		}
	}
}

func TestTheFilesOfInstructionsAreThoseClaudeCodeReads(t *testing.T) {
	f := newFixture(t)
	f.put("ui/a.go", "code\n")
	f.put("ui/AGENTS.md", "agents\n")
	f.put("mux/a.go", "code\n")
	f.put("mux/AGENTS.md", "agents beside\n")
	f.put("mux/CLAUDE.local.md", "local\n")
	f.put("mux/.claude/CLAUDE.md", "hidden\n")
	f.put("mux/CLAUDE.md", "own\n")
	f.same("AGENTS.md in a project without a CLAUDE.md", f.reading("ui/a.go"), added("[ui/AGENTS.md] 1 line, plain: the project's instructions for ui/\nagents"))
	f.same("the others in their order", f.reading("mux/a.go"), added(
		"[mux/CLAUDE.md] 1 line, plain: the project's instructions for mux/\nown",
		"[mux/.claude/CLAUDE.md] 1 line, plain: the project's instructions for mux/\nhidden",
		"[mux/CLAUDE.local.md] 1 line, plain: the project's instructions for mux/\nlocal",
	))

	g := newFixture(t)
	g.put("CLAUDE.md", rootNote)
	g.put("ui/a.go", "code\n")
	g.put("ui/AGENTS.md", "agents\n")
	g.same("AGENTS.md beside the project's CLAUDE.md", g.reading("ui/a.go"), "")
	g.put("ui/empty/CLAUDE.md", "\n")
	g.put("ui/empty/a.go", "code\n")
	g.same("an empty file", g.reading("ui/empty/a.go"), "")
}

func TestInstructionsTheAgentHasFromTheProjectAreNotAddedAgain(t *testing.T) {
	f := newFixture(t)
	f.put("CLAUDE.md", "@ui/CLAUDE.md\n")
	f.put("ui/CLAUDE.md", "ui rules\n")
	f.put("ui/a.go", "code\n")
	f.same("imported by the project's own", f.reading("ui/a.go"), "")
	// A worktree below the project, which has the project's files again.
	f.put(".claude/worktrees/w/CLAUDE.md", "@ui/CLAUDE.md\n")
	f.put(".claude/worktrees/w/a.go", "code\n")
	f.same("the same text in a worktree", f.reading(".claude/worktrees/w/a.go"), "")
}

func TestInstructionsOutsideTheProjectAreNotAdded(t *testing.T) {
	f := notesFixture(t)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"CLAUDE.md": "other rules\n", "a.go": "code\n"} {
		if err := os.WriteFile(filepath.Join(outside, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.same("a file of another project", f.reading(filepath.Join(outside, "a.go")), "")
	if err := os.Remove(f.path("src/ui/CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "CLAUDE.md"), f.path("src/ui/CLAUDE.md")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	f.same("instructions that are a link out of the project", f.reading("src/ui/a.go"), added(srcNote))
}

func TestExcludedInstructionsAreNeitherAddedNorNamed(t *testing.T) {
	f := notesFixture(t)
	var globs []string
	f.ctx.Excludes = func() []string { return globs }
	globs = []string{"**/ui/CLAUDE.md"}
	f.same("one excluded of two", f.reading("src/ui/a.go"), added(srcNote))
	f.same("a grep over both folders", f.grepping("src"), "[folders of these files have instructions of their own, which nib adds to your first read or edit of a file there: src/mux/CLAUDE.md (10 bytes)]")
	f.put("src/ui/CLAUDE.md", strings.Repeat("a long rule of the folder\n", 1100))
	f.same("a long one", f.reading("src/ui/a.go"), "")
	f.put("src/ui/CLAUDE.md", "ui rules\nmore\n")
	globs = nil
	f.same("no longer excluded", f.reading("src/ui/a.go"), added(uiNote))

	g := newFixture(t)
	g.ctx.Excludes = func() []string { return []string{g.directory + "/CLAUDE.md", "**/one/CLAUDE.md", "**/secret.md"} }
	g.put("CLAUDE.md", "@two/CLAUDE.md\n")
	for _, name := range []string{"one", "two"} {
		g.put(name+"/a.go", "code\n")
		g.put(name+"/CLAUDE.md", "rules of "+name+"\n@part.md @secret.md\n")
		g.put(name+"/part.md", "part of "+name+"\n")
		g.put(name+"/secret.md", "secret\n")
	}
	g.put("one/AGENTS.md", "agents\n")
	g.same("the imports of an excluded file, and its folder's AGENTS.md", g.reading("one/a.go"), "")
	// The project's own is excluded too, so the agent has not had what it imports.
	g.same("an excluded import", g.reading("two/a.go"), added(
		"[two/CLAUDE.md] 2 lines, plain: the project's instructions for two/\nrules of two\n@part.md @secret.md",
		"[two/part.md] 1 line, plain: imported by two/CLAUDE.md\npart of two"))
}

func TestInstructionsAreExcludedByEitherPathOfALink(t *testing.T) {
	f := notesFixture(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(f.directory, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	f.ctx.Excludes = func() []string { return []string{filepath.ToSlash(link) + "/src/ui/**", link + "/src/CLAUDE.md"} }
	f.same("globs that go by a link to the project", f.reading("src/ui/a.go"), "")

	g := notesFixture(t)
	g.put("shared/rules.md", "shared\n")
	if err := os.Remove(g.path("src/ui/CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(g.path("shared/rules.md"), g.path("src/ui/CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	g.ctx.Excludes = func() []string { return []string{"**/shared/**"} }
	g.same("instructions that are a link to an excluded file", g.reading("src/ui/a.go"), added(srcNote))
}
