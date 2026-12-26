package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/11ways/nib/internal/contact"
	"github.com/11ways/nib/internal/decider"
	"github.com/11ways/nib/internal/providers/providertest"
	"github.com/11ways/nib/internal/server"
	"github.com/11ways/nib/internal/setup"
)

// serveEnv set to "1" makes this test binary run as nib itself.
const serveEnv = "NIB_TEST_SERVE"

func TestMain(m *testing.M) {
	providertest.Serve()
	if os.Getenv(serveEnv) == "1" {
		os.Unsetenv(serveEnv)
		main()
		return
	}
	os.Exit(m.Run())
}

// patient is a machine of its own for nib doctor: a home folder where nib is set up for the user as nib setup does it, and a PATH holding
// this test binary as nib and stubs of the programs nib needs.
type patient struct {
	t                             *testing.T
	root, home, bin, project, run string
}

func newPatient(t *testing.T) *patient {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stubs are shell scripts")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := &patient{t, root, filepath.Join(root, "home"), filepath.Join(root, "bin"), filepath.Join(root, "work", "project"), filepath.Join(root, "run")}
	for _, dir := range []string{p.home, p.bin, p.project, filepath.Join(root, "tmp")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(p.run, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range os.Environ() {
		if name, _, _ := strings.Cut(name, "="); strings.HasPrefix(name, "NIB_") || strings.HasPrefix(name, "XDG_") || strings.HasPrefix(name, "CLAUDE") || name == "OPENROUTER_API_KEY" || name == "OPENCODE_CONFIG_DIR" {
			t.Setenv(name, "")
			os.Unsetenv(name)
		}
	}
	t.Setenv("HOME", p.home)
	t.Setenv("XDG_RUNTIME_DIR", p.run)
	t.Setenv("TMPDIR", filepath.Join(root, "tmp"))
	t.Setenv("PATH", p.bin)
	for _, name := range []string{"rg", "git", "claude"} {
		p.write(filepath.Join(p.bin, name), "#!/bin/sh\n", 0o755)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(p.bin, "nib")); err != nil {
		t.Fatal(err)
	}
	p.register(`{"command": "nib", "args": []}`)
	for _, line := range setup.Setup(setup.Options{Directory: p.project, User: true, Claude: func(string, []string) (int, string) { return 1, "not in a test" }}) {
		if strings.Contains(line, "could not") || strings.Contains(line, "failed") {
			t.Fatal(line)
		}
	}
	return p
}

func (p *patient) write(path, content string, mode os.FileMode) {
	p.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		p.t.Fatal(err)
	}
}

// register makes entry the user's nib registration.
func (p *patient) register(entry string) {
	p.write(filepath.Join(p.home, ".claude.json"), `{"mcpServers": {"nib": `+entry+`}}`, 0o644)
}

// doctor examines the patient, whose system limits its programs' memory.
func (p *patient) doctor() *doctor {
	return &doctor{directory: p.project, home: p.home, env: os.Getenv, budgets: func() error { return nil }}
}

// examined is what doctor finds but for its ok lines, each as "level: text", and the exit status. A .git of the real temporary folder,
// above the patient's own, is not its.
func (p *patient) examined() (found []string, status int) {
	p.t.Helper()
	d := p.doctor()
	d.examine(context.Background())
	d.findings = slices.DeleteFunc(d.findings, func(f finding) bool {
		return strings.Contains(f.text, "/.git is no") && !strings.HasPrefix(f.text, p.root)
	})
	for _, f := range d.findings {
		if f.level != levelOK {
			found = append(found, f.level+": "+f.text)
		}
	}
	return found, d.report(io.Discard)
}

// finds fails the test unless doctor finds exactly one thing for each of want, which it begins with, in order.
func (p *patient) finds(status int, want ...string) {
	p.t.Helper()
	found, got := p.examined()
	same := len(found) == len(want)
	for i := 0; same && i < len(want); i++ {
		same = strings.HasPrefix(found[i], want[i])
	}
	if !same || got != status {
		p.t.Fatalf("exit %d, not %d; found:\n%s\nwant:\n%s", got, status, strings.Join(found, "\n"), strings.Join(want, "\n"))
	}
}

func TestDoctorFindsNothingWrongWhereNibSetupRan(t *testing.T) {
	p := newPatient(t)
	p.finds(0)
	d := p.doctor()
	d.program()
	d.registration()
	var out strings.Builder
	if status := d.report(&out); status != 0 {
		t.Fatalf("exit %d", status)
	}
	want := fmt.Sprintf(`ok    nib %s at %s/nib, the one PATH finds
ok    registered for this user in ~/.claude.json
ok    nib setup --user finds nothing missing (config folder ~/.claude)

nib works
`, version(), p.bin)
	if out.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", out.String(), want)
	}
}

func TestDoctorTellsHowClaudeCodeWouldNotStartNib(t *testing.T) {
	p := newPatient(t)
	p.register(`{"command": "/gone/nib", "args": []}`)
	p.finds(1, "fail: Claude Code starts nib for this user by /gone/nib (~/.claude.json), which cannot run", "warn: claude mcp: would replace the stale nib registration for this user (/gone/nib)")
	p.register(`{"command": "nib", "args": [], "alwaysLoad": true}`)
	p.finds(0, "warn: claude mcp: would replace the nib registration for this user, so hosted tools load when used")
	p.register("null")
	p.finds(1, "fail: Claude Code has no nib registered for this folder (config folder ~/.claude)")
	// A project's own registration is checked by its own files, not the user's.
	p.write(filepath.Join(p.project, ".mcp.json"), `{"mcpServers": {"nib": {"command": "nib", "args": []}}}`, 0o644)
	p.finds(0, "warn: .claude/settings.local.json: would add approval of the nib server")
}

func TestDoctorTellsWhichProgramsAreMissing(t *testing.T) {
	p := newPatient(t)
	os.Remove(filepath.Join(p.bin, "rg"))
	os.Remove(filepath.Join(p.bin, "git"))
	p.finds(1, "fail: rg (ripgrep) is not on PATH", "warn: git is not on PATH")
	p.register(`{"command": "nib", "args": [], "env": {"NIB_SANDBOX": "1"}}`)
	p.finds(1, "fail: rg", "warn: git", "fail: NIB_SANDBOX=1 needs bwrap")
	os.Remove(filepath.Join(p.bin, "nib"))
	p.write(filepath.Join(p.bin, "nib"), "#!/bin/sh\n", 0o755)
	if found, _ := p.examined(); !strings.HasPrefix(found[0], "warn: nib ") || !strings.Contains(found[0], ", but PATH finds another copy at "+p.bin+"/nib") {
		t.Fatalf("%q", found)
	}
}

func TestDoctorTellsWhereNothingLimitsACallsMemory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("nib limits memory on Linux only")
	}
	d := newPatient(t).doctor()
	for _, step := range []struct {
		value string
		why   error
		want  finding
	}{
		{"", nil, finding{levelOK, "a nibash call's programs share 2G of memory", ""}},
		{"512M", nil, finding{levelOK, "a nibash call's programs share 512M of memory", ""}},
		{"", errors.New("no busctl"), finding{levelWarn, "nibash's programs run without a memory limit: no busctl", ""}},
		{"off", nil, finding{levelWarn, "NIB_MEMORY=off leaves nibash's programs without a memory limit, so one can take all of this machine's", "unset NIB_MEMORY"}},
		{"lots", nil, finding{levelFail, "NIB_MEMORY=lots is neither a size like 2G nor off, so nib does not start", "set NIB_MEMORY to a size like 2G, or unset it"}},
	} {
		t.Setenv("NIB_MEMORY", step.value)
		d.findings, d.budgets = nil, func() error { return step.why }
		d.memory()
		if len(d.findings) != 1 || d.findings[0] != step.want {
			t.Errorf("NIB_MEMORY=%q, %v: %+v", step.value, step.why, d.findings)
		}
	}
}

func TestDoctorTellsWhetherASessionThatWearsTheDiskIsTold(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("nib counts writes on Linux only")
	}
	d := newPatient(t).doctor()
	for value, want := range map[string]finding{
		"":     {levelOK, "a session whose programs write 100G to disk in a day raises an alert", ""},
		"1.5G": {levelOK, "a session whose programs write 1.5G to disk in a day raises an alert", ""},
		"off":  {levelWarn, "NIB_WRITES=off leaves nobody told of a session whose programs write hundreds of gigabytes to the disk", "unset NIB_WRITES"},
		"lots": {levelFail, "NIB_WRITES=lots is neither a size like 100G nor off, so nib does not start", "set NIB_WRITES to a size like 100G, or unset it"},
	} {
		t.Setenv("NIB_WRITES", value)
		d.findings = nil
		d.writes()
		if len(d.findings) != 1 || d.findings[0] != want {
			t.Errorf("NIB_WRITES=%q: %+v", value, d.findings)
		}
	}
}

func TestDoctorTellsWhatAGatewayOffersNibsKey(t *testing.T) {
	p := newPatient(t)
	status, body := 200, `{"data": [{"id": "openrouter/typesafe/jev-1.14"}]}`
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("%s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer gateway.Close()
	host := strings.TrimPrefix(gateway.URL, "http://")
	t.Setenv("MY_KEY", "k")
	p.register(`{"command": "nib", "args": [], "env": {"NIB_DECIDER": "openrouter", "NIB_DECIDER_KEY": "${MY_KEY}", "NIB_DECIDER_MODEL": "openrouter/typesafe/jev-1.14", "NIB_DECIDER_GATEWAY": "` + gateway.URL + `/v1"}}`)
	p.finds(0)
	body = `{"data": [], "straight_from": [{"prefix": "openrouter/"}]}`
	p.finds(0, "warn: "+host+" takes nib's key; not listed there and never answered yet: openrouter/typesafe/jev-1.14. ")
	answered, _ := json.Marshal(decider.Event{Time: time.Now(), Call: decider.CallRules, Asked: []string{"openrouter/typesafe/jev-1.14"}, Who: "openrouter/typesafe/jev-1.14"})
	p.write(filepath.Join(p.home, ".local", "state", "nib", decider.LedgerFile), string(answered)+"\n", 0o600)
	p.finds(0)
	body = `{"data": []}`
	p.finds(1, "fail: "+host+" does not offer nib's key openrouter/typesafe/jev-1.14")
	status, body = 401, `{"error": {"message": "Unknown key."}}`
	p.finds(1, "fail: "+host+" refuses nib's key: "+host+" 401: Unknown key")
	status = 502
	p.finds(0, "warn: "+host+" was not asked about nib's key: "+host+" 502")
}

func TestDoctorTellsWhatOpenRouterSaysOfTheKeyAndHowLongNoModelAnswered(t *testing.T) {
	p := newPatient(t)
	status, body := 200, ""
	openRouter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/key" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("%s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer openRouter.Close()
	t.Setenv("MY_KEY", "k")
	p.register(`{"command": "nib", "args": [], "env": {"NIB_DECIDER": "openrouter", "NIB_DECIDER_KEY": "${MY_KEY}", "NIB_DECIDER_URL": "` + openRouter.URL + `/api/alpha/decisions"}}`)
	body = `{"data": {"usage": 80, "limit": 50, "limit_remaining": 0, "limit_reset": null}}`
	p.finds(1, "fail: nib's OpenRouter key has spent its $50.00 limit, so no model on OpenRouter answers")
	body = `{"data": {"usage": 80, "limit": 50, "limit_remaining": 4.5, "limit_reset": "weekly"}}`
	p.finds(0, "warn: nib's OpenRouter key has $4.50 left of its $50.00 weekly limit")
	body = `{"data": {"usage": 80, "limit": null, "limit_remaining": null}}`
	p.finds(0)
	status, body = 401, `{"error": {"message": "User not found."}}`
	p.finds(1, "fail: OpenRouter refuses nib's key: OpenRouter 401: User not found")
	status = 503
	p.finds(0, "warn: OpenRouter was not asked about nib's key: OpenRouter 503")

	status, body = 200, `{"data": {"usage": 1}}`
	var ledger strings.Builder
	record := func(e decider.Event) {
		data, _ := json.Marshal(e)
		ledger.Write(append(data, '\n'))
	}
	since := time.Date(2026, 11, 22, 3, 56, 0, 0, time.Local)
	for i := range quietFrom {
		if i == quietFrom-1 {
			// One question short of silence may be chance.
			p.write(filepath.Join(p.home, ".local", "state", "nib", decider.LedgerFile), ledger.String(), 0o600)
			p.finds(0)
		}
		record(decider.Event{Time: since.Add(time.Duration(i) * time.Minute), Call: decider.CallDecider, Asked: []string{"m"}, Failure: "OpenRouter 403"})
	}
	p.write(filepath.Join(p.home, ".local", "state", "nib", decider.LedgerFile), ledger.String(), 0o600)
	p.finds(0, "warn: no decision model has answered since 2026-11-22 03:56, the last 5 questions in a row; the last failure: OpenRouter 403")

	p.register(`{"command": "nib", "args": [], "env": {"NIB_DECIDER": "openrouter"}}`)
	p.finds(1, "fail: nib does not start with this decider: NIB_DECIDER=openrouter needs an OpenRouter key")
	// A program nibash started was not given the key a session has.
	t.Setenv(contact.SocketEnv, "/run/nib.sock")
	p.finds(0, "warn: nib doctor runs inside nibash, which keeps nib's key from programs")
}

func TestDoctorStartsEachProvider(t *testing.T) {
	p := newPatient(t)
	t.Setenv(providertest.Env, "1")
	entry := func(program string) string {
		return `{"command": "nib", "args": ["--provider", "fake=` + program + `"]}`
	}
	p.register(entry("nib"))
	d := p.doctor()
	d.providers(context.Background(), d.registration())
	if !slices.ContainsFunc(d.findings, func(f finding) bool {
		return f.level == levelOK && strings.HasPrefix(f.text, "the provider fake starts and offers ")
	}) {
		t.Fatalf("%+v", d.findings)
	}
	p.register(entry("/gone/fake"))
	if found, status := p.examined(); status != 1 || !slices.ContainsFunc(found, func(f string) bool { return strings.HasPrefix(f, "fail: the provider fake: ") }) {
		t.Fatalf("exit %d, %q", status, found)
	}
}

func TestDoctorFindsFoldersNibCannotTrustAndStrayRepositories(t *testing.T) {
	p := newPatient(t)
	if err := os.Mkdir(contact.RuntimeDirectory(), 0o755); err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(p.root, "work", ".git")
	if err := os.Mkdir(stray, 0o755); err != nil {
		t.Fatal(err)
	}
	// A real repository's .git, or a worktree's file, is what it should be.
	p.write(filepath.Join(p.project, ".git", "HEAD"), "ref: refs/heads/master\n", 0o644)
	p.write(filepath.Join(p.root, ".git"), "gitdir: /elsewhere\n", 0o644)
	p.write(filepath.Join(p.project, "nib.json"), "{", 0o644)
	p.finds(1, "warn: nib.json is not valid JSON", "fail: "+contact.RuntimeDirectory()+" is not a folder only you may enter", "warn: "+stray+" is no git repository")
	d := p.doctor()
	d.repositories()
	if d.findings[0].fix != "rmdir "+stray {
		t.Fatalf("%+v", d.findings[0])
	}
	p.write(filepath.Join(stray, "config"), "", 0o644)
	d.findings = nil
	if d.repositories(); d.findings[0].fix != "see what is in it" {
		t.Fatalf("a folder that holds something is not to be removed unseen: %+v", d.findings[0])
	}
}

func TestDoctorTellsWhichRunningServersAreAnotherNib(t *testing.T) {
	p := newPatient(t)
	hook := contact.Alert{ID: "hook", Text: "the hook is silent"}
	refused := contact.Alert{ID: server.AlertModel + "x", Text: "refused"}
	about := func(key string, a contact.About) {
		session(t, key, func(contact.Request) contact.Answer { return contact.Answer{About: &a} })
	}
	about("claude-a", contact.About{Pid: 1, Version: version(), Directory: p.project, Alerts: []contact.Alert{hook, refused}})
	p.finds(0, "warn: "+p.project+": the hook is silent")
	about("claude-b", contact.About{Pid: 2, Version: "v0.1.0", Directory: filepath.Join(p.home, "one"), Alerts: []contact.Alert{hook}})
	about("claude-c", contact.About{Pid: 3, Version: version(), Directory: filepath.Join(p.home, "two"), Replaced: true})
	session(t, "claude-pid-4", func(contact.Request) contact.Answer {
		return contact.Answer{Status: 2, Error: "not an absolute path"}
	})
	p.finds(0, "warn: 2 running servers are another nib than this one: ~/one, ~/two", "warn: 1 running server is an older nib, from before nib doctor", "warn: ~/one: the hook is silent (and in 1 more)")
}

func TestDoctorTakesNoOptions(t *testing.T) {
	stderr := os.Stderr
	defer func() { os.Stderr = stderr }()
	os.Stderr, _ = os.Open(os.DevNull)
	if status := runDoctor([]string{"--fix"}); status != 2 {
		t.Fatalf("exit %d", status)
	}
}

func TestCountsAreGroupedByThousands(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567"} {
		if got := grouped(n); got != want {
			t.Errorf("%d is %q, not %q", n, got, want)
		}
	}
}
