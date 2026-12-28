package nibash

import (
	"context"
	"strings"
	"testing"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/server"
)

func TestNibsOwnCommandsAddTheInstructionsOfTheFoldersTheyShowOrChange(t *testing.T) {
	const added = "[This project's instructions for folders this call touched, added once. Follow them in all work there as you do the project's own CLAUDE.md, and check what you already changed there against them.]\n\n[ui/CLAUDE.md] 1 line, plain: the project's instructions for ui/\nui rules"
	for command, want := range map[string]string{
		"cat ui/a.txt":                       added,
		"head -1 ui/a.txt":                   added,
		"grep -n needle ui/a.txt":            added,
		"sed -i s/one/ONE/ ui/a.txt":         added,
		"cat > ui/new.txt <<'EOF'\nnew\nEOF": added,
		// What reaches a program or a count is not shown, and a name is no look into the file.
		"wc -l ui/a.txt":    "",
		"ls ui":             "",
		"grep -rl needle .": "",
		"cat a.txt":         "",
		"grep -rn needle .": "[folders of these files have instructions of their own, which nib adds to your first read or edit of a file there: ui/CLAUDE.md (9 bytes)]",
	} {
		f := newFixture(t, map[string]string{"CLAUDE.md": "general\n", "a.txt": numbers, "ui/a.txt": numbers, "ui/CLAUDE.md": "ui rules\n"})
		tools := f.tools()
		tools.Project, tools.Touched = f.directory, &engine.Touched{}
		result, err := f.shell.Run(context.Background(), "session", server.ShellCall{Command: command}, tools)
		if err != nil {
			t.Fatalf("%q: %v", command, err)
		}
		if got := f.engine.FolderNotes(tools, 50_000); got != want {
			t.Errorf("%q adds:\n%s\nwant:\n%s\nafter:\n%s", command, got, want, strings.TrimSpace(result.Text))
		}
	}
}
