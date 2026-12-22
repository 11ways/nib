package refusal

import (
	_ "embed"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// words are those nib's own messages are made of, one per line, which TestWords writes from the messages in the sources.
//
//go:embed words.txt
var words string

var vocabulary = sync.OnceValue(func() map[string]bool {
	known := map[string]bool{}
	for _, word := range strings.Fields(words) {
		known[word] = true
	}
	return known
})

const (
	// gap stands for what was left out.
	gap = "..."
	// reasonWords and formParts cap a reason and a form.
	reasonWords = 30
	formParts   = 8
)

// quoted is text a message quotes, which is a caller's or a file's.
var quoted = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile("\"(?:[^\"\\\\]|\\\\.)*\"|`[^`]*`") })

// Reason is a refusal's first line as far as nib worded it: a word its own messages lack, a number, a path, a tag and anything quoted are
// left out as ..., so refusals for one cause read the same and tell nothing of the file or the call.
func Reason(message string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(message), "\n")
	line = quoted().ReplaceAllString(line, " "+gap+" ")
	var out []string
	for _, token := range strings.Fields(line) {
		core := strings.Trim(token, "([{.,;:!?)]}")
		if core == "" || !vocabulary()[core] {
			token = gap
		}
		if token == gap && len(out) > 0 && out[len(out)-1] == gap {
			continue
		}
		if len(out) == reasonWords {
			break
		}
		out = append(out, token)
	}
	return strings.Join(out, " ")
}

// Form is a call's shape: for each argument its name, a flag's value with it, the selector of each path (path:N-N, path#TAG) and the
// operations of a patch (PUT N.=M), each kind once.
func Form(raw json.RawMessage) string {
	args := map[string]json.RawMessage{}
	if json.Unmarshal(raw, &args) != nil {
		return "no object"
	}
	var parts []string
	for _, name := range slices.Sorted(maps.Keys(args)) {
		shown := name
		if !argumentName().MatchString(name) {
			shown = gap
		}
		value := args[name]
		var flag bool
		var text string
		var list []string
		switch {
		case json.Unmarshal(value, &flag) == nil && string(value) != "null":
			parts = append(parts, shown+"="+string(value))
			continue
		case json.Unmarshal(value, &text) == nil:
			list = []string{text}
		case json.Unmarshal(value, &list) != nil:
			list = nil
		}
		var shapes []string
		if strings.HasPrefix(name, "path") || strings.HasPrefix(name, "file") {
			for _, path := range list {
				shapes = append(shapes, pathShape(path))
			}
		} else if name == "input" || name == "patch" {
			shapes = patchShapes(text)
		}
		if len(shapes) == 0 {
			parts = append(parts, shown)
			continue
		}
		parts = append(parts, shown+"["+strings.Join(once(shapes), ", ")+"]")
	}
	return strings.Join(parts, " ")
}

// argumentName is the shape of an argument's name; an agent's may be anything.
var argumentName = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z][A-Za-z_-]{0,29}$`) })

// once is each of shapes in the order first met, at most formParts.
func once(shapes []string) []string {
	var out []string
	for _, shape := range shapes {
		if slices.Contains(out, shape) {
			continue
		}
		if len(out) == formParts {
			return append(out, gap)
		}
		out = append(out, shape)
	}
	return out
}

var (
	numbers  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\d+`) })
	tagged   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`#[0-9A-Fa-f]{4}$`) })
	lineSpan = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`:[-0-9][-+,:0-9]*$`) })
	revision = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`@[^/@]+$`) })
	// spot is where a patch operation applies: numbers and the signs around them.
	spot = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[<>]?[$\d][\d.=*:-]*`) })
)

// pathShape is a path argument with its text left out and its selector's kind kept.
func pathShape(path string) string {
	shape := "path"
	if tagged().MatchString(path) {
		return shape + "#TAG"
	}
	span := lineSpan().FindString(path)
	path = strings.TrimSuffix(path, span)
	if at := revision().FindString(path); at != "" {
		shape += "@REV"
	} else if at := strings.LastIndexByte(path, ':'); at > 1 && !strings.ContainsAny(path[at:], `/\`) {
		shape += ":NAME"
	}
	return shape + numbers().ReplaceAllString(span, "N")
}

// operations are the patch language's, the only words of a patch a form keeps.
var operations = []string{"PUT", "CUT", "SUB", "REM", "MV", "CP", "IMPORT", "REAPPLY"}

// patchShapes are the shapes of a patch's lines but its + rows: PUT N.=M, [path#TAG], ~TEXT for a check, and what no patch holds by how it
// begins, such as a - row.
func patchShapes(patch string) []string {
	var shapes []string
	for line := range strings.Lines(patch) {
		line = strings.TrimSpace(line)
		operation, rest, _ := strings.Cut(line, " ")
		switch {
		case line == "" || strings.HasPrefix(line, "+"):
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			shapes = append(shapes, "["+pathShape(strings.TrimSuffix(line[1:], "]"))+"]")
		case slices.Contains(operations, operation):
			at := numbers().ReplaceAllString(strings.TrimRight(spot().FindString(strings.TrimSpace(rest)), ":"), "N")
			shapes = append(shapes, strings.TrimSpace(operation+" "+at))
		case strings.HasPrefix(line, "~"):
			shapes = append(shapes, "~TEXT")
		case strings.HasPrefix(line, "*** "):
			shapes = append(shapes, "***")
		case strings.HasPrefix(line, "-"):
			shapes = append(shapes, "- row")
		default:
			shapes = append(shapes, "other row")
		}
	}
	return shapes
}

// Changed is what of a call its successor changed: for a patch its "files", "tags", "lines" (the numbers it names) and "text", for other
// calls the names of the arguments that differ; none for the same call.
func Changed(before, after json.RawMessage) []string {
	a, b := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	if json.Unmarshal(before, &a) != nil || json.Unmarshal(after, &b) != nil {
		return []string{gap}
	}
	var changed []string
	names := maps.Clone(a)
	maps.Copy(names, b)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if string(a[name]) == string(b[name]) {
			continue
		}
		var one, other string
		if name == "input" && json.Unmarshal(a[name], &one) == nil && json.Unmarshal(b[name], &other) == nil {
			changed = append(changed, patchChanges(one, other)...)
			continue
		}
		if !argumentName().MatchString(name) {
			name = gap
		}
		changed = append(changed, name)
	}
	return changed
}

// patchChanges is Changed for two patches.
func patchChanges(before, after string) []string {
	parts := func(patch string) map[string]string {
		found := map[string]string{}
		for line := range strings.Lines(patch) {
			line = strings.TrimSpace(line)
			operation, rest, _ := strings.Cut(line, " ")
			at := strings.TrimRight(spot().FindString(rest), ":")
			switch {
			case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
				file := strings.TrimSuffix(line[1:], "]")
				tag := tagged().FindString(file)
				found["files"] += strings.TrimSuffix(file, tag) + "\n"
				found["tags"] += tag + "\n"
			case slices.Contains(operations, operation) && at != "":
				found["lines"] += at + "\n"
				found["text"] += operation + strings.TrimPrefix(strings.TrimPrefix(rest, at), ":") + "\n"
			default:
				found["text"] += line + "\n"
			}
		}
		return found
	}
	one, other := parts(before), parts(after)
	var changed []string
	for _, part := range []string{"files", "tags", "lines", "text"} {
		if one[part] != other[part] {
			changed = append(changed, part)
		}
	}
	return changed
}
