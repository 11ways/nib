package nibash

import (
	"fmt"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// unrunnable names the bash of a command line that nibash does not run, for a refusal before any of it ran: halfway a script such a part
// would have failed alone, with what stands around it run. "" when there is none.
func unrunnable(file *syntax.File, command string) string {
	var found []string
	note := func(what string) {
		if !slices.Contains(found, what) {
			found = append(found, what)
		}
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.CoprocClause:
			note("coproc")
		case *syntax.CallExpr:
			var words []string
			for _, w := range n.Args {
				words = append(words, w.Lit())
			}
			if len(words) < 3 || words[0] != "trap" || words[1] == "-" || words[1] == "-p" || words[1] == "-P" {
				break
			}
			for _, spec := range words[2:] {
				if name := strings.TrimPrefix(strings.ToUpper(spec), "SIG"); name == "DEBUG" || name == "RETURN" {
					note(name + " traps")
				}
			}
		}
		return true
	})
	if len(found) == 0 {
		return ""
	}
	how := "run it in bash, with bash -c"
	if strings.Contains(command, "'") || strings.Contains(command, "\n") {
		how = "run it in bash, as a script or with bash <<'EOF'"
	}
	return fmt.Sprintf("[nothing ran: nibash has no %s; %s]", strings.Join(found, " and no "), how)
}

// bashsOwn are what builtins of bash's that nibash lacks become, since a command line given to bash answers them without a terminal, a
// history or completions: words to run in their place, nil for any other command.
func bashsOwn(args []string) []string {
	switch args[0] {
	case "history", "fc", "complete", "compopt", "enable", "bind":
		return []string{"true"}
	case "logout":
		return []string{"eval", "echo 'logout: not login shell: use `exit'\\''' >&2; false"}
	case "compgen":
		words := "compgen"
		for _, a := range args[1:] {
			words += " " + singleQuote(a)
		}
		return []string{"bash", "-c", words}
	case "exec":
		if len(args) > 3 && args[1] == "-a" {
			return append([]string{"exec", "bash", "-c", `exec -a "$0" "$@"`, args[2]}, args[3:]...)
		}
	}
	return nil
}
