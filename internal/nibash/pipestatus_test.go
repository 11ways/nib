package nibash

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/11ways/nib/internal/server"
)

// Each prints what bash's own PIPESTATUS holds there, checked against the bash on PATH when there is one.
var pipeStatusScripts = []string{
	`echo "start: ${PIPESTATUS[*]}"`,
	`false | true; echo "$? ${PIPESTATUS[*]}"`,
	`(exit 3) | (exit 4) | true; echo "$? ${PIPESTATUS[*]} ${#PIPESTATUS[@]}"`,
	`false | true; x=1; echo "${PIPESTATUS[*]}"; false | true; x=$(exit 3); echo "${PIPESTATUS[*]}"`,
	`false | true; [[ a == b ]]; echo "${PIPESTATUS[*]}"; false | true; ((0)); echo "${PIPESTATUS[*]}"; false | true; let 0; echo "${PIPESTATUS[*]}"`,
	`false | true; (exit 4); echo "${PIPESTATUS[*]}"; false | true; { :; }; echo "${PIPESTATUS[*]}"; false | true; > /dev/null; echo "${PIPESTATUS[*]}"`,
	`false | true; if false; then :; fi; echo "${PIPESTATUS[*]}"; if (exit 3) | true; then echo "${PIPESTATUS[*]}"; fi`,
	`false | true; for i in; do :; done; echo "${PIPESTATUS[*]}"; false | true; case x in y) ;; esac; echo "${PIPESTATUS[*]}"`,
	`false | true; f() { return 5; }; echo "${PIPESTATUS[*]}"; f; echo "${PIPESTATUS[*]}"; g() { (exit 6) | true; }; g; echo "${PIPESTATUS[*]}"`,
	`! false | true; echo "$? ${PIPESTATUS[*]}"; ! false; echo "$? ${PIPESTATUS[*]}"`,
	`false | true; true & echo "${PIPESTATUS[*]}"; wait; echo "${PIPESTATUS[*]}"`,
	`false | true; echo "$(echo "${PIPESTATUS[*]}")"; false | true; (echo "${PIPESTATUS[*]}")`,
	`false | true && echo "${PIPESTATUS[*]}"; true | false || echo "${PIPESTATUS[*]}"`,
	`set -o pipefail; (exit 3) | true; echo "$? ${PIPESTATUS[*]}"`,
	`false | true; s=("${PIPESTATUS[@]}"); echo "${s[*]} then ${PIPESTATUS[*]}"; false | true; r=${PIPESTATUS[0]}; echo "$r"`,
	`false | { true | (exit 9); }; echo "${PIPESTATUS[*]}"; while (exit 8) | false; do :; done; echo "${PIPESTATUS[*]}"`,
	`{ echo a; exit 3; } | cat; echo "${PIPESTATUS[*]}"; { (exit 5); echo b; } | cat; echo "${PIPESTATUS[*]}"; (echo c; exit 7) | cat; echo "${PIPESTATUS[*]}"`,
	`for i in 1 2; do (exit $i) | true; echo "${PIPESTATUS[0]}"; done; echo "${PIPESTATUS[*]}"`,
	`f() { (exit $1) | sleep 0.0$1; echo "$1 ${PIPESTATUS[*]}"; }; f 3 | cat; a=$(f 1); b=$(f 2); echo "$a, $b"`,
	`build() { echo "error: boom"; return 2; }; build | tee /dev/null; if [[ ${PIPESTATUS[0]} -ne 0 ]]; then echo FAILED; else echo PASSED; fi`,
	`sh -c 'echo x; exit 6' 2>&1 | tail -1; exit ${PIPESTATUS[0]}`,
	`yes | head -1; echo "${PIPESTATUS[*]}"`,
	`printf 'a\nb\n' | grep b | head -1; echo "${PIPESTATUS[*]}"; printf 'a\n' | grep b | cat; echo "$? ${PIPESTATUS[*]}"`,
	`false |& true; echo "${PIPESTATUS[*]}"; echo hi >/dev/null | false; echo "${PIPESTATUS[*]}"`,
}

func TestPipeStatusIsBashs(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	f := newFixture(t, nil)
	for _, script := range pipeStatusScripts {
		cmd := exec.Command(bash, "-c", script)
		cmd.Dir = f.directory
		out, runErr := cmd.Output()
		want := strings.TrimSuffix(string(out), "\n")
		if runErr != nil {
			want += "\n[exit " + strings.TrimPrefix(runErr.Error(), "exit status ") + "]"
		}
		if got := withoutNotes(f.quiet(script)); got != want {
			t.Errorf("%s\ngot:\n%s\nwant:\n%s", script, got, want)
		}
	}
	// A command run as a job sets it too.
	f = newFixture(t, nil)
	started := f.call(server.ShellCall{Command: `(exit 3) | true; echo "${PIPESTATUS[*]}"; { false | true; echo "${PIPESTATUS[*]}"; } & wait`, Background: true})
	log := strings.TrimSuffix(started[strings.Index(started, "output: ")+len("output: "):], "]")
	expect(t, f.quiet("wait %1; cat "+log), "3 0\n1 0")
}

// withoutNotes is a call's text without the notes nibash closes it with, its exit status kept bare.
func withoutNotes(text string) string {
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "[exit ") {
			line, _, _ = strings.Cut(strings.TrimSuffix(line, "]"), ":")
			line += "]"
		} else if strings.HasPrefix(line, "[") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}
