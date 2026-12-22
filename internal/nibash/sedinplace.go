package nibash

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/sh/interp"
)

// inPlaceFiles is how many of sed -i's files nib looks at, and inPlaceBytes how large each may be.
const (
	inPlaceFiles = 64
	inPlaceBytes = engine.TextLimit
)

// sedFiles are the files a sed command line edits in place; nil for one without -i, or with an option nib does not know.
func sedFiles(args []string) []string {
	inPlace, scripted := false, false
	var operands []string
	for i := 1; i < len(args); i++ {
		word := args[i]
		switch {
		case word == "--":
			operands = append(operands, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(word, "--"):
			name, _, valued := strings.Cut(word, "=")
			switch name {
			case "--in-place":
				inPlace = true
			case "--expression", "--file":
				scripted = true
				if !valued {
					i++
				}
			case "--quiet", "--silent", "--regexp-extended", "--separate", "--null-data", "--unbuffered", "--posix":
			default:
				return nil
			}
		case len(word) > 1 && word[0] == '-':
		letters:
			for j := 1; j < len(word); j++ {
				switch word[j] {
				case 'i':
					inPlace = true
					break letters
				case 'e', 'f':
					scripted = true
					if j == len(word)-1 {
						i++
					}
					break letters
				case 'n', 'E', 'r', 's', 'z', 'u':
				default:
					return nil
				}
			}
		default:
			operands = append(operands, word)
		}
	}
	if !inPlace {
		return nil
	}
	if !scripted {
		operands = operands[min(1, len(operands)):]
	}
	return operands
}

// watchInPlace reads the files a sed -i is about to edit; what it returns says, once sed succeeded, which of them it left as they were, as a
// pattern that matches nothing does, which sed itself does not tell.
func (c *call) watchInPlace(ctx context.Context, args []string) (ended func(error)) {
	if filepath.Base(args[0]) != "sed" {
		return func(error) {}
	}
	directory := interp.HandlerCtx(ctx).Dir
	before := map[string][]byte{}
	var names []string
	for _, name := range sedFiles(args) {
		path := absolute(directory, name)
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > inPlaceBytes || len(names) == inPlaceFiles {
			// Of files nib does not see all of, it says nothing.
			return func(error) {}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return func(error) {}
		}
		before[path] = data
		names = append(names, path)
	}
	return func(err error) {
		if err != nil || len(names) == 0 {
			return
		}
		var same []string
		for _, path := range names {
			if now, err := os.ReadFile(path); err == nil && bytes.Equal(now, before[path]) {
				same = append(same, c.tools.Display(path))
			}
		}
		switch {
		case len(same) == 0:
		case len(same) > 3:
			c.closingNote(fmt.Sprintf("[sed -i left %d of its %d files as they were]", len(same), len(names)))
		case len(same) > 1:
			c.closingNote(fmt.Sprintf("[sed -i left %s as they were]", strings.Join(same, ", ")))
		default:
			c.closingNote(fmt.Sprintf("[sed -i left %s as it was]", same[0]))
		}
	}
}
