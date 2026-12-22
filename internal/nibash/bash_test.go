package nibash

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/11ways/nib/internal/server"
)

// The scripts in testdata/bash run in bash and in nibash, each in a folder of its own that setup.sh fills, and must print the same standard
// output and exit alike; nibash's is the text its commands wrote, before it is laid out as rows. Standard error is left out, since each shell
// words its own errors, unless a script sends it to standard output. A script under a "# differs: REASON" line is one nibash is known to run
// otherwise: it must go on differing, so one that is fixed loses the line. A script under "# bash 5.3" needs that version.
const bashScripts = "testdata/bash"

type bashScript struct {
	text, differs string
	version       string
}

func readBashScripts(t *testing.T, name string) []bashScript {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(bashScripts, name))
	if err != nil {
		t.Fatal(err)
	}
	var scripts []bashScript
	for _, block := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n###\n") {
		var s bashScript
		for {
			line, rest, more := strings.Cut(block, "\n")
			if reason, ok := strings.CutPrefix(line, "# differs: "); ok && more {
				s.differs, block = reason, rest
			} else if version, ok := strings.CutPrefix(line, "# bash "); ok && more {
				s.version, block = version, rest
			} else {
				break
			}
		}
		s.text = block
		scripts = append(scripts, s)
	}
	return scripts
}

// sameGround begins every script: names sort by the locale in bash and by their bytes in nibash, and a commit's hash holds its time.
const sameGround = "export LC_ALL=C.UTF-8 GIT_CONFIG_GLOBAL=/dev/null GIT_AUTHOR_DATE='1760000000 +0000' GIT_COMMITTER_DATE='1760000000 +0000'; "

// ran is what a script printed to standard output and its exit status.
type ran struct {
	out    string
	status int
}

func (r ran) String() string { return "[" + strconv.Itoa(r.status) + "]\n" + r.out }

// lineEnds are the carriage returns before a line's break, which nib's rows do not show; a script that is about them prints through od.
var lineEnds = regexp.MustCompile(`\r+(\n|$)`)

// inFolder replaces a run's own folder by a name both runs share, and drops the line breaks at the end, and what else nib shows otherwise.
func (r ran) inFolder(dir string) ran {
	out := lineEnds.ReplaceAllString(strings.ToValidUTF8(strings.ReplaceAll(r.out, dir, "/DIR"), "\uFFFD"), "$1")
	return ran{strings.TrimRight(out, "\n"), r.status}
}

func runInBash(t *testing.T, bash, script string) ran {
	t.Helper()
	dir := bashFolder(t, bash)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bash, "-c", sameGround+script)
	cmd.Dir = dir
	cmd.Env = environment(os.Environ())
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	status := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status = exit.ExitCode(); status < 0 {
			status = exitStatusOf(err)
		}
	}
	return ran{out.String(), status}.inFolder(dir)
}

func runInNibash(t *testing.T, bash, script string) ran {
	t.Helper()
	f := newFixture(t, nil)
	setUpBashFolder(t, bash, f.directory)
	var mu sync.Mutex
	printed := ""
	f.shell.printed = func(text string) {
		mu.Lock()
		defer mu.Unlock()
		printed = text
	}
	timeout := 30_000
	text := f.call(server.ShellCall{Command: sameGround + "{ " + script + "\n} 2>/dev/null", Timeout: &timeout})
	status := 0
	if m := regexp.MustCompile(`(?m)^\[exit (\d+)[^\n]*\]`).FindAllStringSubmatch(text, -1); m != nil {
		status, _ = strconv.Atoi(m[len(m)-1][1])
	}
	mu.Lock()
	defer mu.Unlock()
	return ran{printed, status}.inFolder(f.directory)
}

func bashFolder(t *testing.T, bash string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	setUpBashFolder(t, bash, dir)
	return dir
}

func setUpBashFolder(t *testing.T, bash, dir string) {
	t.Helper()
	setup, _ := filepath.Abs(filepath.Join(bashScripts, "setup.sh"))
	cmd := exec.Command(bash, setup)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("setup.sh: %v\n%s", err, out)
	}
	// One file cannot be read; it must be again for the folder to go.
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "d", "secret"), 0o600) })
}

func TestNibashRunsScriptsAsBashDoes(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the scripts expect GNU's programs")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	version, err := exec.Command(bash, "-c", `echo ${BASH_VERSINFO[0]}.${BASH_VERSINFO[1]}`).Output()
	if err != nil || version[0] < '5' {
		t.Skipf("bash %s is older than the bash nibash follows", version)
	}
	for _, name := range []string{"shell.txt", "commands.txt", "forms.txt"} {
		for _, s := range readBashScripts(t, name) {
			t.Run(name+"/"+s.text[:min(len(s.text), 60)], func(t *testing.T) {
				t.Parallel()
				if s.version != "" && s.version > strings.TrimSpace(string(version)) {
					t.Skipf("needs bash %s", s.version)
				}
				want, got := runInBash(t, bash, s.text), runInNibash(t, bash, s.text)
				switch {
				case s.differs == "" && got != want:
					t.Errorf("%s\n--- bash %v\n--- nibash %v", s.text, want, got)
				case s.differs != "" && got == want:
					t.Errorf("%s\nruns as in bash now; take out its line \"# differs: %s\"", s.text, s.differs)
				}
			})
		}
	}
}
