package nibash

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/11ways/nib/internal/hookstate"
	"github.com/11ways/nib/internal/names"
	"github.com/11ways/nib/internal/server"
)

func TestHashDefinesListsAndRefusesNamedDirectories(t *testing.T) {
	directory := agentDirectory(t)
	for _, folder := range []string{"sub/inner", "static"} {
		if err := os.MkdirAll(filepath.Join(directory, folder), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(directory, "sub", "inner", "f.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	table := &names.Table{Entries: []names.Entry{{Name: "fixed", Directory: filepath.Join(directory, "static")}}, Base: directory}
	run := connectNamed(t, directory, table, func(string) hookstate.Agent { return hookstate.Agent{} })
	sub := filepath.Join(directory, "sub")
	// The path is taken from the shell's directory, and may start with a name already defined.
	expect(t, run("toolu_1", "cd sub && hash -d api=. && cd .."), "[~api now names "+sub+"]")
	expect(t, run("toolu_2", "hash -d deep=~api/inner"), "[~deep now names "+filepath.Join(sub, "inner")+"]")
	expect(t, run("toolu_3", "hash -d"), "api="+sub+"\ndeep="+filepath.Join(sub, "inner")+"\nfixed="+filepath.Join(directory, "static"))
	expect(t, run("toolu_4", "echo ~api/x ~deep '~api/x'"), sub+"/x "+filepath.Join(sub, "inner")+" ~api/x")
	// nib's own commands print paths under the caller's names, the deepest winning.
	if got := run("toolu_5", "cat sub/inner/f.txt"); !strings.HasPrefix(got, "[~deep/f.txt#") {
		t.Fatalf("a path under a defined name must display with it, got %q", got)
	}
	for command, reason := range map[string]string{
		"hash -d fixed=sub":            "one of nib's own named directories",
		"hash -d Bad=sub":              "lowercase letters",
		"hash -d root=sub":             "is a user on this machine",
		"hash -d gone=missing":         "does not exist",
		"hash -d odd=~nope/x":          "~nope names no directory",
		"hash -d file=sub/inner/f.txt": "is not a directory",
	} {
		if got := run("toolu_refused", command); !strings.Contains(got, reason) || !strings.Contains(got, "[exit 1]") {
			t.Errorf("%s: got %q, want a refusal with %q", command, got, reason)
		}
	}
	// Bash's own hash -d name keeps its meaning: it forgets a remembered command, and defines nothing.
	if got := run("toolu_bash", "hash -d ls; hash -d | grep -c ls"); strings.Contains(got, "now names") {
		t.Fatalf("bash's hash -d name must not define a name, got %q", got)
	}
}

func TestUnderscoreNamesExpandInCommandsAndNestedShells(t *testing.T) {
	directory := agentDirectory(t)
	sub := filepath.Join(directory, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := connectNamed(t, directory, nil, func(string) hookstate.Agent { return hookstate.Agent{} })
	expect(t, run("toolu_define", "hash -d claude_fix=sub"), "[~claude_fix now names "+sub+"]")
	expect(t, run("toolu_expand", "echo ~claude_fix/a '~claude_fix/a'"), sub+"/a ~claude_fix/a")
	expect(t, run("toolu_nested", `sh -c 'echo ~claude_fix/a'`), sub+"/a")
	if got := run("toolu_read", "cat ~claude_fix/a.txt"); !strings.Contains(got, "[~claude_fix/a.txt#") || !strings.Contains(got, "1:one") {
		t.Fatalf("named file view: %s", got)
	}
}

func TestADefinitionIsTheDefinersAndLaterSubagentsOnly(t *testing.T) {
	directory := agentDirectory(t)
	for _, folder := range []string{"early", "late", "mine", "sibling"} {
		if err := os.Mkdir(filepath.Join(directory, folder), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	agents := map[string]hookstate.Agent{}
	file := func(toolUse string, agent hookstate.Agent) {
		mu.Lock()
		defer mu.Unlock()
		agents[toolUse] = agent
	}
	run := connectNamed(t, directory, nil, func(toolUse string) hookstate.Agent {
		mu.Lock()
		defer mu.Unlock()
		return agents[toolUse]
	})
	sees := func(toolUse string) string { return run(toolUse, "hash -d") }
	moment := func() time.Time {
		at := time.Now()
		time.Sleep(time.Millisecond)
		return at
	}
	before := moment()
	run("toolu_m1", "hash -d early=early")
	afterEarly := moment()
	run("toolu_m2", "hash -d late=late")
	afterLate := moment()
	// a1 was spawned between the main agent's two definitions, a0 before both; a2 after both, with no moment known, and a fork after both.
	file("toolu_a1", hookstate.Agent{ID: "a1", Spawned: true, At: afterEarly})
	file("toolu_a0", hookstate.Agent{ID: "a0", Spawned: true, At: before})
	file("toolu_f1", hookstate.Agent{ID: "f1", Spawned: true, Forked: true, At: afterLate})
	file("toolu_u1", hookstate.Agent{ID: "u1"})
	expect(t, sees("toolu_a1"), "early="+filepath.Join(directory, "early"))
	expect(t, sees("toolu_a0"), "(no output)")
	expect(t, sees("toolu_f1"), "early="+filepath.Join(directory, "early")+"\nlate="+filepath.Join(directory, "late"))
	// An agent whose parent the hook could not tell inherits nothing.
	expect(t, sees("toolu_u1"), "(no output)")
	file("toolu_a1b", hookstate.Agent{ID: "a1"})
	run("toolu_a1b", "hash -d mine=mine")
	afterMine := moment()
	// The definer's parent and siblings never see its names; its own later subagents do, its earlier ones do not.
	expect(t, sees("toolu_m3"), "early="+filepath.Join(directory, "early")+"\nlate="+filepath.Join(directory, "late"))
	file("toolu_a2", hookstate.Agent{ID: "a2", Spawned: true})
	expect(t, sees("toolu_a2"), "early="+filepath.Join(directory, "early")+"\nlate="+filepath.Join(directory, "late"))
	file("toolu_c1", hookstate.Agent{ID: "c1", Spawned: true, Parent: "a1", At: afterMine})
	file("toolu_c0", hookstate.Agent{ID: "c0", Spawned: true, Parent: "a1", At: afterEarly})
	expect(t, sees("toolu_c1"), "early="+filepath.Join(directory, "early")+"\nmine="+filepath.Join(directory, "mine"))
	expect(t, sees("toolu_c0"), "early="+filepath.Join(directory, "early"))
	// A name defined later by the parent never reaches an agent already started, the main agent's included.
	run("toolu_m4", "hash -d sibling=sibling")
	file("toolu_a2b", hookstate.Agent{ID: "a2"})
	if got := sees("toolu_a2b"); strings.Contains(got, "sibling") {
		t.Fatalf("a name defined after an agent started must not reach it, got %q", got)
	}
}

func TestCdKeepPinsAnAgentsCallsAndItsLaterSubagents(t *testing.T) {
	directory := agentDirectory(t)
	lane := filepath.Join(directory, "lanes", "one")
	for _, folder := range []string{lane, filepath.Join(lane, "apps")} {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	agents := map[string]hookstate.Agent{}
	file := func(toolUse string, agent hookstate.Agent) {
		mu.Lock()
		defer mu.Unlock()
		agents[toolUse] = agent
	}
	run := connectRaw(t, directory, &names.Table{Base: directory}, func(toolUse string) hookstate.Agent {
		mu.Lock()
		defer mu.Unlock()
		return agents[toolUse]
	})
	// A builder keeps its lane: that call changes into it, and its later calls start there.
	file("toolu_b1", hookstate.Agent{ID: "b1", Spawned: true})
	file("toolu_b2", hookstate.Agent{ID: "b1"})
	file("toolu_b3", hookstate.Agent{ID: "b1"})
	out := run("toolu_b1", "cd --keep lanes/one && pwd")
	if !strings.Contains(out, "[from now on your nibash calls start in lanes/one and relative paths in every nib tool mean it, for you and the subagents you start]\n"+lane) {
		t.Fatalf("got %q", out)
	}
	if out := run("toolu_b2", "pwd; echo x > apps/made.txt; ls apps"); !strings.HasPrefix(strings.TrimSpace(out), lane+"\nmade.txt\n[changed by this command: apps/made.txt#") {
		t.Fatalf("got %q", out)
	}
	if _, err := os.Stat(filepath.Join(lane, "apps", "made.txt")); err != nil {
		t.Fatalf("the relative path must mean the lane: %v", err)
	}
	// The main agent, and a subagent of it, stay in the project directory; the builder's own subagent starts in the lane and is told.
	expect(t, strings.TrimSpace(run("toolu_m1", "pwd")), directory)
	file("toolu_c1", hookstate.Agent{ID: "c1", Spawned: true, Parent: "b1"})
	if out := run("toolu_c1", "pwd"); !strings.Contains(out, "You work in "+lane+", where the agent that started you keeps its calls") || !strings.HasSuffix(strings.TrimSpace(out), lane) {
		t.Fatalf("the builder's subagent: %q", out)
	}
	// What cannot be kept is refused, ends the call as a failed cd does, and changes nothing; the project directory takes the pin away.
	for command, want := range map[string]string{"cd --keep missing": "does not exist", "cd --keep apps/made.txt": "is not a directory", "cd --keep": "takes one directory", "cd --keep a b": "takes one directory"} {
		if out := run("toolu_b3", command+"; pwd"); !strings.Contains(out, "cd: --keep: ") || !strings.Contains(out, want) || !strings.Contains(out, "so nothing after it ran]") {
			t.Errorf("%s: %q", command, out)
		}
	}
	expect(t, strings.TrimSpace(run("toolu_b2", "pwd")), lane)
	// The rest of a call that takes the pin away prints paths as its later calls read them.
	out = run("toolu_b3", "cd --keep "+directory+" && rm "+filepath.Join(lane, "apps", "made.txt"))
	if !strings.Contains(out, "[your calls start in "+directory+" again, where they start without cd --keep]") || !strings.Contains(out, "[changed by this command: lanes/one/apps/made.txt (in the trash)]") {
		t.Fatalf("got %q", out)
	}
	expect(t, strings.TrimSpace(run("toolu_b2", "pwd")), directory)
}

func TestALongPathIsNamedOnItsSecondUseOrAtACd(t *testing.T) {
	f := newFixture(t, nil)
	skill := filepath.Join(t.TempDir(), "claude-1000", "bundled-skills", "2.1.302", "fc11d6128293e2a1c2935a66fffdd589", "plugin-authoring", "types")
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "api.d.ts"), []byte("export {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defined := names.NewDefined()
	defined.Automatic("", f.directory)
	f.names = (&names.Table{Base: f.directory}).For(defined, "s")
	// A real program's argument, which nib never prints, counts all the same, once a later call uses it again.
	f.run("/usr/bin/wc -l " + filepath.Join(skill, "api.d.ts"))
	if notes := defined.Announced("s"); len(notes) != 0 {
		t.Fatalf("named on its first use: %v", notes)
	}
	f.run("/usr/bin/wc -l " + filepath.Join(skill, "api.d.ts"))
	if notes := defined.Announced("s"); len(notes) != 1 || !strings.HasPrefix(notes[0], "[nib named ~bptypes = ") {
		t.Fatalf("notes %v", notes)
	}
	if got := f.run("cat ~bptypes/api.d.ts"); !strings.Contains(got, "1:export {}") {
		t.Fatalf("got %s", got)
	}
	// A directory the agent changes into is named at once, the cd given relative to where the shell is.
	other := filepath.Join(filepath.Dir(skill), "other-types")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	fresh := names.NewDefined()
	fresh.Automatic("", f.directory)
	f.names = (&names.Table{Base: f.directory}).For(fresh, "s")
	top := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(skill))))))
	relative, _ := filepath.Rel(top, other)
	f.run("cd " + top + " && cd " + relative + " && pwd >/dev/null")
	if notes := fresh.Announced("s"); len(notes) != 1 || !strings.Contains(notes[0], "/plugin-authoring/other-types, too long to print again") {
		t.Fatalf("notes %v", notes)
	}
}

func TestOnlyFilesWhoseRowsPrintCountTowardNames(t *testing.T) {
	const deep = "app/vendored/packages/effect-schema/src/internal"
	files := map[string]string{"src/a.ts": "needle\n"}
	for _, name := range strings.Split("abcdefghijkl", "") {
		files[deep+"/"+name+".ts"] = "needle\n"
	}
	f := newFixture(t, files)
	fresh := func() *names.Defined {
		defined := names.NewDefined()
		defined.Automatic("", f.directory)
		f.names = (&names.Table{Base: f.directory}).For(defined, "s")
		return defined
	}
	for _, command := range []string{
		"grep -rn needle . | grep -v vendored",
		"grep -rn needle . | wc -l",
		"grep -rq nothere .",
		"grep -rn needle app > found.txt",
		"grep -rn needle . | head -1 | grep -c x",
	} {
		defined := fresh()
		for range 3 {
			f.run(command)
			if notes := defined.Announced("s"); len(notes) != 0 {
				t.Errorf("%s: named a folder none of whose files printed: %v", command, notes)
			}
		}
	}
	// Where the rows print the folder is named, and every header of the answer has the name.
	defined := fresh()
	out := f.run("grep -rn needle app")
	if notes := defined.Announced("s"); len(notes) != 1 || strings.Contains(out, "["+deep) || strings.Count(out, "[~") != 12 {
		t.Fatalf("notes %v\n%s", notes, out)
	}
}

func TestOnlyCleanPathsACommandSpellsCountTowardNames(t *testing.T) {
	f := newFixture(t, nil)
	skill := filepath.Join(t.TempDir(), "claude-1000", "bundled-skills", "2.1.302", "fc11d6128293e2a1c2935a66fffdd589", "plugin-authoring", "types")
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	canonical, _ := filepath.EvalSymlinks(skill)
	defined := names.NewDefined()
	defined.Automatic("", f.directory)
	f.names = (&names.Table{Base: f.directory}).For(defined, "s")
	// A path after an expansion is a fragment of another path, and one that does not exist names nothing.
	// Two calls, so a path that counted would be named in the second.
	for range 2 {
		f.run("d=x; /usr/bin/true \"$d" + filepath.Join(skill, "api.d.ts") + "\" " + filepath.Join(t.TempDir(), "claude-1000", "bundled-skills", "2.1.302", "fc11d6128293e2a1c2935a66fffdd589", "missing", "x.txt"))
		if notes := defined.Announced("s"); len(notes) != 0 {
			t.Fatalf("notes %v", notes)
		}
	}
	// A path inside code given to another program counts up to where the path ends, and never names the file.
	code := "/usr/bin/true -c \"f='" + filepath.Join(skill, "api.d.ts") + "'\nimport json\nprint(sum(delta)/len(y))\""
	f.run(code)
	defined.Announced("s")
	f.run(code)
	notes := defined.Announced("s")
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "[nib named ~bptypes = ") {
		t.Fatalf("notes %v", notes)
	}
	if got, _ := f.names.Home("bptypes"); got != canonical {
		t.Fatalf("~bptypes is %q, want %q", got, canonical)
	}
}

func TestNamesExpandInBackgroundJobsAndPipelines(t *testing.T) {
	f := newFixture(t, map[string]string{"d/a.txt": "x\n"})
	f.names = (&names.Table{Base: f.directory}).For(names.NewDefined(), "s")
	expect(t, f.run("hash -d nm=d"), "[~nm now names "+filepath.Join(f.directory, "d")+"]")
	want := filepath.Join(f.directory, "d", "a.txt")
	expect(t, f.run("echo ~nm/a.txt | cat"), want)
	expect(t, f.run("echo ~nm/a.txt > amp.txt & wait; read v < amp.txt; echo $v"), want)
	f.call(server.ShellCall{Command: "echo ~nm/a.txt > job.txt", Background: true})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, _ := os.ReadFile(filepath.Join(f.directory, "job.txt")); len(data) > 0 {
			expect(t, strings.TrimSpace(string(data)), want)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the background job wrote nothing")
}

func TestASandboxedDefinitionStaysInsideTheRoots(t *testing.T) {
	f := newFixture(t, map[string]string{"d/a.txt": "x\n"})
	f.sandbox = true
	f.names = (&names.Table{Base: f.directory}).For(names.NewDefined(), "s")
	outside := t.TempDir()
	if got := f.run("hash -d out=" + outside); !strings.Contains(got, "hash: ~out:") || !strings.Contains(got, "[exit 1]") {
		t.Fatalf("a name for a directory outside the roots must be refused, got %q", got)
	}
	expect(t, f.run("hash -d in=d"), "[~in now names "+filepath.Join(f.directory, "d")+"]")
}
