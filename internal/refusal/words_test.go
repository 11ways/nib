package refusal

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// messageWords are the words of the messages in the sources of the packages whose errors reach an agent as a refusal: those of each text of
// three words or more.
func messageWords(t *testing.T) []string {
	t.Helper()
	word := regexp.MustCompile(`^[A-Za-z][A-Za-z'-]*$`)
	found := map[string]bool{}
	for _, name := range []string{"engine", "patch", "server", "snapshots", "names", "sqlitero"} {
		files, err := filepath.Glob(filepath.Join("..", name, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no sources of %s: %v", name, err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(node ast.Node) bool {
				literal, ok := node.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				text, _ := strconv.Unquote(literal.Value)
				if strings.HasPrefix(text, "{") || len(strings.Fields(text)) < 3 {
					return true
				}
				for _, token := range strings.Fields(text) {
					if core := strings.Trim(token, "([{.,;:!?)]}"); word.MatchString(core) {
						found[core] = true
					}
				}
				return true
			})
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// TestWords holds words.txt to the messages in the sources, but lets a few new words wait: until NIB_WORDS_WRITE=1 writes it again they only
// print as gaps in a reason.
func TestWords(t *testing.T) {
	now := messageWords(t)
	if os.Getenv("NIB_WORDS_WRITE") == "1" {
		if err := os.WriteFile("words.txt", []byte(strings.Join(now, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	var missing []string
	for _, word := range now {
		if !vocabulary()[word] {
			missing = append(missing, word)
		}
	}
	if len(missing) > len(now)/20 {
		t.Fatalf("%d of the %d words of nib's messages are not in words.txt; run NIB_WORDS_WRITE=1 go test ./internal/refusal -run TestWords\n%s", len(missing), len(now), strings.Join(missing, " "))
	}
}
