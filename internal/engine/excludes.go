package engine

import (
	"path/filepath"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"

	"github.com/11ways/nib/internal/sh/expand"
)

// excluding reports whether one of globs matches one of the absolute paths a file goes by, as Claude Code matches its claudeMdExcludes: with
// picomatch, hidden files included. A glob it cannot read, as one with a !(...) group, matches nothing.
func excluding(globs []string) func(paths ...string) bool {
	type glob struct {
		any    []*regexp.Regexp
		negate bool
	}
	var compiled []glob
	for _, text := range globs {
		var g glob
		text = filepath.ToSlash(text)
		for strings.HasPrefix(text, "!") && !strings.HasPrefix(text, "!(") {
			text, g.negate = text[1:], !g.negate
		}
		// picomatch negates a class with ^ alone.
		word := &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: strings.ReplaceAll(text, "[!", `[\!`)}}}
		syntax.SplitBraces(word)
		for alternative, err := range expand.BracesSeq(nil, word) {
			if err != nil {
				break
			}
			for _, spelled := range resolvedToo(alternative.Lit()) {
				expression, err := pattern.Regexp(spelled, pattern.Filenames|pattern.EntireString|pattern.GlobLeadingDot|pattern.ExtendedOperators)
				if err != nil {
					continue
				}
				if matcher, err := regexp.Compile(expression); err == nil {
					g.any = append(g.any, matcher)
				}
			}
		}
		if len(g.any) > 0 {
			compiled = append(compiled, g)
		}
	}
	return func(paths ...string) bool {
		for _, path := range paths {
			path = filepath.ToSlash(path)
			for _, g := range compiled {
				matched := false
				for _, matcher := range g.any {
					matched = matched || matcher.MatchString(path)
				}
				if matched != g.negate {
					return true
				}
			}
		}
		return false
	}
}

// resolvedToo is glob, and glob with the links in the folders before its first wildcard resolved where that makes another one, since the paths
// it is held against have theirs resolved.
func resolvedToo(glob string) []string {
	fixed := glob
	if at := strings.IndexAny(glob, "*?["); at >= 0 {
		fixed = glob[:at]
	}
	folder := fixed[:max(strings.LastIndexByte(fixed, '/'), 0)]
	if real, err := realpath(folder); filepath.IsAbs(folder) && err == nil && filepath.ToSlash(real) != folder {
		return []string{glob, filepath.ToSlash(real) + glob[len(folder):]}
	}
	return []string{glob}
}
