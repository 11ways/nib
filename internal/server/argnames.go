package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/11ways/nib/internal/engine"
)

// taken are the arguments a tool takes, as its schema names them.
func taken(schema string) []string {
	var decoded struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal([]byte(schema), &decoded); err != nil {
		panic(err)
	}
	return slices.Sorted(maps.Keys(decoded.Properties))
}

// folded is an argument's name without what parts one tool's spelling from another's: case, dashes and underscores.
func folded(name string) string {
	return strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(name))
}

// The arguments a wrong name stands for beside those a tool takes: both of grep's context counts, and a line range on the one path read.
const (
	bothSides  = "before and after"
	rangeStart = "the first line"
	rangeCount = "the number of lines"
	rangeEnd   = "the last line"
)

var readNames = map[string]string{"path": "paths", "file": "paths", "files": "paths", "filepath": "paths", "filename": "paths",
	"offset": rangeStart, "limit": rangeCount, "startline": rangeStart, "endline": rangeEnd, "linestart": rangeStart, "lineend": rangeEnd}

// otherNames are what other tools call an argument of each tool's, folded: each has one meaning there.
var otherNames = map[string]map[string]string{
	"read":      readNames,
	engine.Skim: readNames,
	"grep": {"path": "paths", "file": "paths", "files": "paths", "filepath": "paths", "directory": "paths", "query": "pattern", "regex": "pattern",
		"include": "glob", "globs": "glob", "i": "ignoreCase", "caseinsensitive": "ignoreCase", "outputmode": "mode", "a": "after", "aftercontext": "after",
		"b": "before", "beforecontext": "before", "c": bothSides, "context": bothSides, "contextlines": bothSides, "fixedstrings": "literal", "replacement": "replace"},
	"find":   {"path": "paths", "directory": "paths", "pattern": "glob", "globs": "glob", "name": "glob"},
	"edit":   {"patch": "input"},
	"write":  {"filepath": "path", "file": "path", "filename": "path", "contents": "content", "text": "content", "filetext": "content"},
	"nibash": {"cmd": "command", "script": "command", "runinbackground": "background", "timeoutms": "timeout"},
}

// foreign is an argument other tools have and this one lacks: what to do instead, and whether the call does the same without it.
type foreign struct {
	instead string
	idle    bool
}

const (
	morePages = "a page holds 20 files, and skip gives the next"
	unread    = "no decision model or summarizer is set up to read it"
)

// foreigners are the arguments agents bring from other tools that no argument of the tool's stands for, folded.
var foreigners = map[string]map[string]foreign{
	"grep": {
		"type":         {instead: "use glob, like *.go"},
		"headlimit":    {instead: morePages},
		"limit":        {instead: morePages},
		"maxresults":   {instead: morePages},
		"offset":       {instead: morePages},
		"multiline":    {instead: "a pattern matches within one line"},
		"n":            {instead: "rows always carry their line numbers"},
		"linenumbers":  {instead: "rows always carry their line numbers"},
		"onlymatching": {instead: "nibash's grep -o prints the matches alone"},
	},
	"find": {"expect": {instead: unread}},
	"edit": {
		"path":        {"the patch names its files", true},
		"file":        {"the patch names its files", true},
		"filepath":    {"the patch names its files", true},
		"description": {"", true},
	},
	"write": {
		"description": {"", true},
		"overwrite":   {"give the file's current tag", false},
	},
	"nibash": {
		"cwd":                       {"begin the command with cd DIR &&", false},
		"workdir":                   {"begin the command with cd DIR &&", false},
		"workingdirectory":          {"begin the command with cd DIR &&", false},
		"directory":                 {"begin the command with cd DIR &&", false},
		"env":                       {"begin the command with NAME=value", false},
		"dangerouslydisablesandbox": {"", true},
		"expect":                    {unread, true},
		"memory":                    {"nothing limits a call's memory here", true},
	},
}

// acts are the tools whose calls change something, so an argument they lack refuses the call: it may have asked for less.
var acts = map[string]string{"edit": "nothing was changed", "write": "nothing was written", "nibash": "nothing ran", timerTool: "nothing was set"}

// nothing are the values that ask for nothing, whatever the argument.
var nothing = regexp.MustCompile(`^(?:false|""|\[\]|\{\}|0)$`)

// fit reads args for tool, which takes those named in takes: one sent under another name that can mean only one of them is renamed, with a
// note, and every other is named, in a note when the call does the same without it and else in a refusal, so none is ever dropped untold.
func fit(tool string, takes []string, args arguments, notes *[]string) error {
	var renamed, paths, ranged, empty []string
	left := map[string]foreign{}
	for _, name := range slices.Sorted(maps.Keys(args)) {
		if slices.Contains(takes, name) {
			continue
		}
		if !args.has(name) {
			delete(args, name)
			continue
		}
		target := otherNames[tool][folded(name)]
		if at := slices.IndexFunc(takes, func(own string) bool { return folded(own) == folded(name) }); at >= 0 {
			target = takes[at]
		}
		value := args[name]
		switch {
		case target == rangeStart || target == rangeCount || target == rangeEnd:
			ranged = append(ranged, name)
			continue
		case (target == "paths" || target == "glob") && nothing.Match(bytes.TrimSpace(value)):
			empty = append(empty, name)
		case target == bothSides:
			own := []string{"before", "after"}
			free := slices.DeleteFunc(slices.Clone(own), args.has)
			if len(free) == 0 {
				return fmt.Errorf("%s got before, after and %s; send before and after alone", tool, name)
			}
			for _, side := range free {
				args[side] = value
			}
			renamed = append(renamed, name+" as "+strings.Join(free, " and "))
		case target != "":
			if args.has(target) && !sameList(args[target], value) {
				return fmt.Errorf("%s got both %s and %s, which differ; %s is its name for it, so send that alone", tool, target, name, target)
			}
			args[target] = value
			if target == "paths" {
				paths = append(paths, name)
			} else {
				renamed = append(renamed, name+" as "+target)
			}
		default:
			f := foreigners[tool][folded(name)]
			f.idle = f.idle || nothing.Match(bytes.TrimSpace(value))
			left[name] = f
		}
		delete(args, name)
	}
	bounds := []string{rangeStart, rangeCount, rangeEnd}
	slices.SortStableFunc(ranged, func(a, b string) int {
		return slices.Index(bounds, readNames[folded(a)]) - slices.Index(bounds, readNames[folded(b)])
	})
	if err := fitRange(tool, args, append(paths, ranged...), ranged, notes); err != nil {
		return err
	}
	if len(paths) > 0 && len(ranged) == 0 && tool != "read" && tool != engine.Skim {
		list, _ := args.list("paths", &[]string{})
		*notes = append(*notes, fmt.Sprintf("[%s takes paths, a list like %s; %s read that way]", tool, quoteList(list), wasOrWere(paths)))
	}
	if len(renamed) > 0 {
		// The first of them carries the verb: ignore_case was read as ignoreCase, output_mode as mode.
		first, rest, _ := strings.Cut(renamed[0], " as ")
		renamed[0] = first + " was read as " + rest
		names := "nib's name for it"
		if len(renamed) > 1 {
			names = "nib's names for them"
		}
		*notes = append(*notes, fmt.Sprintf("[%s, %s]", strings.Join(renamed, ", "), names))
	}
	if len(empty) > 0 {
		*notes = append(*notes, fmt.Sprintf("[%s empty, so left out]", wasOrWere(empty)))
	}
	return leave(tool, takes, left, notes)
}

// leave tells of the arguments left, which the tool lacks: a note says they were left out, but one that may change what a call that acts was
// meant to do refuses it.
func leave(tool string, takes []string, left map[string]foreign, notes *[]string) error {
	if len(left) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(left))
	var idle, refused []string
	for _, name := range names {
		f, told := left[name], name
		if f.instead != "" {
			told += " (" + f.instead + ")"
		}
		if _, does := acts[tool]; !does || f.idle {
			idle = append(idle, told)
		} else {
			refused = append(refused, told)
		}
	}
	if len(refused) > 0 {
		return fmt.Errorf("%s takes no %s, so %s; it takes %s", tool, strings.Join(refused, " or "), acts[tool], strings.Join(takes, ", "))
	}
	*notes = append(*notes, fmt.Sprintf("[%s takes no %s: left out; it takes %s]", tool, strings.Join(idle, " or "), strings.Join(takes, ", ")))
	return nil
}

// selected matches a path that carries a selector or a tag, which a range beside it would contradict.
var selected = regexp.MustCompile(`[^/\\]:[^/\\]|#[0-9A-Fa-f]{4}$`)

// fitRange puts the line range names spell, as other read tools take one, on the one path read; used are the names a note tells it of.
func fitRange(tool string, args arguments, used, names []string, notes *[]string) error {
	if len(used) == 0 || (tool != "read" && tool != engine.Skim) {
		return nil
	}
	defer func() {
		for _, name := range names {
			delete(args, name)
		}
	}()
	bounds := map[string]*int{}
	for _, name := range names {
		bound := readNames[folded(name)]
		if bounds[bound] != nil {
			return fmt.Errorf("%s got %s, two names for one thing; put the range on the path, like a.ts:120-180", tool, strings.Join(names, ", "))
		}
		n, err := args.number(name, 0)
		if err != nil {
			return err
		}
		bounds[bound] = n
	}
	at := func(bound string) int {
		if n := bounds[bound]; n != nil {
			return *n
		}
		return 0
	}
	first, count, last := at(rangeStart), at(rangeCount), at(rangeEnd)
	list, err := args.list("paths", notes)
	if err != nil || len(list) == 0 {
		return err
	}
	selector := ""
	switch start := max(first, 1); {
	case count > 0 && last > 0:
		return fmt.Errorf("%s got both a number of lines and a last line (%s); put the range on the path, like a.ts:120-180", tool, strings.Join(names, ", "))
	case count > 0:
		selector = fmt.Sprintf(":%d+%d", start, count)
	case last > 0:
		selector = fmt.Sprintf(":%d-%d", start, last)
	case first > 0:
		selector = fmt.Sprintf(":%d-", start)
	}
	switch {
	case selector == "":
	case len(list) > 1:
		return fmt.Errorf(`%s got %s for %d paths, and a range belongs to one; put each path's own on it, like ["a.ts:120-180","b.ts:1+40"]`, tool, strings.Join(names, ", "), len(list))
	case selected.MatchString(strings.TrimPrefix(list[0], filepath.VolumeName(list[0]))):
		return fmt.Errorf("%s has a selector already, so %s cannot be its range; send one of the two", list[0], strings.Join(names, ", "))
	default:
		list = []string{list[0] + selector}
	}
	args["paths"], _ = json.Marshal(list)
	*notes = append(*notes, fmt.Sprintf("[%s takes paths, like %s; %s read that way]", tool, quoteList(list), wasOrWere(used)))
	return nil
}

func wasOrWere(names []string) string {
	if len(names) == 1 {
		return names[0] + " was"
	}
	return strings.Join(names, ", ") + " were"
}

// sameList is whether two values say the same, one string being the list of it.
func sameList(a, b json.RawMessage) bool {
	list := func(raw json.RawMessage) string {
		var one string
		if json.Unmarshal(raw, &one) == nil {
			raw, _ = json.Marshal([]string{one})
		}
		var value any
		_ = json.Unmarshal(raw, &value)
		text, _ := json.Marshal(value)
		return string(text)
	}
	return list(a) == list(b)
}
