package engine

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// fixture is an engine and one agent's session in a folder of its own.
type fixture struct {
	t         *testing.T
	directory string
	engine    *Engine
	ctx       *Context
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t, directory, New(), &Context{Ctx: context.Background(), Directory: directory, Session: "s"}}
}

func (f *fixture) path(name string) string {
	return filepath.Join(f.directory, filepath.FromSlash(name))
}

func (f *fixture) put(name, content string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(name)), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path(name), []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// get is what the file holds, or "missing".
func (f *fixture) get(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(f.path(name))
	if os.IsNotExist(err) {
		return "missing"
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

var issuedTag = regexp.MustCompile(`#([0-9A-F]{4})\]`)

// tag is the first tag text gives.
func (f *fixture) tag(text string) string {
	f.t.Helper()
	found := issuedTag.FindStringSubmatch(text)
	if found == nil {
		f.t.Fatalf("no tag in %q", text)
	}
	return found[1]
}

// read reads path, which may carry a selector, and gives the text and the file's tag.
func (f *fixture) read(path string) (text, tag string) {
	f.t.Helper()
	result, err := f.engine.Read(f.ctx, ReadArgs{Paths: []string{path}})
	if err != nil {
		f.t.Fatal(err)
	}
	return result.Text, f.tag(result.Text)
}

// edit reads name whole, sends hunks for it, and gives the response.
func (f *fixture) edit(name, hunks string) string {
	f.t.Helper()
	_, tag := f.read(name + ":1-")
	result, err := f.engine.Patch(f.ctx, "["+name+"#"+tag+"]\n"+hunks)
	if err != nil {
		f.t.Fatal(err)
	}
	return result.Text
}

// refused sends a patch that must be refused, and gives the refusal.
func (f *fixture) refused(patch string) string {
	f.t.Helper()
	result, err := f.engine.Patch(f.ctx, patch)
	if err == nil {
		f.t.Fatalf("the patch applied: %s", result.Text)
	}
	return err.Error()
}
