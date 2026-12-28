package engine

import (
	"slices"
	"testing"
)

// The matches are picomatch 4's own, with its option dot, as Claude Code asks it.
func TestExcludesMatchAsPicomatchDoes(t *testing.T) {
	const (
		root   = "/home/u/p/CLAUDE.md"
		ui     = "/home/u/p/ui/CLAUDE.md"
		local  = "/home/u/p/ui/CLAUDE.local.md"
		hidden = "/home/u/p/ui/.claude/CLAUDE.md"
		deep   = "/home/u/p/ui/deep/CLAUDE.md"
		mux    = "/home/u/p/mux/CLAUDE.md"
		u2     = "/home/u/p/u2/CLAUDE.md"
		vendor = "/home/u/p/vendor/a/b/CLAUDE.md"
		dotted = "/home/u/p/.hidden/ui/CLAUDE.md"
	)
	paths := []string{root, ui, local, hidden, deep, mux, u2, vendor, dotted}
	for glob, want := range map[string][]string{
		ui:                             {ui},
		"**/ui/CLAUDE.md":              {ui, dotted},
		"**/ui/**":                     {ui, local, hidden, deep, dotted},
		"**/ui":                        nil,
		"/home/u/p/ui/":                nil,
		"**/vendor/**/CLAUDE.md":       {vendor},
		"**/.claude/**":                {hidden},
		"/home/u/p/*/CLAUDE.md":        {ui, mux, u2},
		"/home/u/p*/CLAUDE.md":         {root},
		"/home/**ui/CLAUDE.md":         nil,
		"**/{ui,mux}/CLAUDE.md":        {ui, mux, dotted},
		"**/ui/CLAUDE.{md,local.md}":   {ui, local, dotted},
		"**/u{1..3}/CLAUDE.md":         {u2},
		"**/u?/CLAUDE.md":              {ui, u2, dotted},
		"**/[um]*/CLAUDE.md":           {ui, mux, u2, dotted},
		"**/[^u]*/CLAUDE.md":           {root, hidden, deep, mux, vendor},
		"**/[!u]*/CLAUDE.md":           {ui, u2, dotted},
		"**/@(ui|mux)/CLAUDE.md":       {ui, mux, dotted},
		"!**/CLAUDE.md":                {local},
		"!!**/mux/CLAUDE.md":           {mux},
		"**/UI/CLAUDE.md":              nil,
		"CLAUDE.md":                    nil,
		"ui/CLAUDE.md":                 nil,
		"~/p/ui/CLAUDE.md":             nil,
		"":                             nil,
		"**/!(ui)/CLAUDE.md and [open": nil,
	} {
		excluded := excluding([]string{glob})
		var got []string
		for _, path := range paths {
			if excluded(path) {
				got = append(got, path)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q matches %v, want %v", glob, got, want)
		}
	}
	if excluded := excluding([]string{"**/mux/**", "**/ui/**"}); !excluded(ui) || !excluded(mux) || excluded(root) || !excluded(root, ui) {
		t.Error("any glob and any path of a file excludes it")
	}
}
