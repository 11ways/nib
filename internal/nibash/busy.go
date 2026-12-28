package nibash

import (
	"cmp"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/11ways/nib/internal/decider"
	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/platform"
)

// busyName is the name of nibash's command that shows what uses the machine, by the folder it works in; no system program has it, and one
// that does wins.
const busyName = "busy"

const (
	// busySample is how long busy watches the processes to tell what each uses now.
	busySample = 500 * time.Millisecond
	// A folder that holds one part in busyParts of all that is used gets a row; what others use counts for the folder above them.
	busyParts = 12
	// busyMain is the most programs a folder's row names, and busyLeast the part of what the folder uses, of 100, one must use to be named.
	busyMain  = 3
	busyLeast = 10
	// busyRows is the most processes of a folder that print, and busyColumns the most characters of a command.
	busyRows    = 40
	busyColumns = 160
	// busyWaits is from which share of the last ten seconds, of 100, busy tells that programs waited for the disk or for memory.
	busyWaits = 10
)

// busyPlan shows what uses the machine's processors and memory now: by the folders processes work in, or the processes at or below each of
// folders.
type busyPlan struct{ folders []string }

func prepareBusy(_ string, args []string) (plan, error) {
	if _, err := exec.LookPath(busyName); err == nil || !platform.SeesProcesses {
		return nil, errForeign
	}
	return &busyPlan{folders: args}, nil
}

// user is a process and what it uses: cpu of a core, 100 for a whole one, and weight of the whole machine, processors and memory each
// counting for 1.
type user struct {
	platform.Process
	cpu, weight float64
	// folder is where it works, "" when that is not to be seen.
	folder string
	words  []string
}

func (p *busyPlan) run(inv *invocation) int {
	if slices.ContainsFunc(p.folders, func(a string) bool { return strings.HasPrefix(a, "-") }) {
		inv.fail("usage: busy (what uses the machine now, by the folder it works in) or busy FOLDER... (the processes working there)")
		return 2
	}
	if inv.call.tools.Sandbox {
		inv.fail("tells where every process of the machine works, which the sandbox hides")
		return 1
	}
	status := 0
	var folders []string
	for _, folder := range p.folders {
		path, err := filepath.EvalSymlinks(inv.path(folder))
		if err != nil {
			inv.fail("%s: no such folder", folder)
			status = 1
			continue
		}
		folders = append(folders, path)
	}
	if folders == nil && status != 0 {
		return status
	}
	users, machine, busy, ok := measure(inv.ctx)
	if !ok {
		if inv.ctx.Err() == nil {
			inv.fail("the system does not tell what its processes use")
		}
		return 1
	}
	inv.out.emit(record{text: machineLine(machine, busy)})
	if folders == nil {
		inv.out.emit(record{text: "CPU% (100 is a core) MEM PROCESSES FOLDER: MAIN PROGRAMS"})
		for _, place := range placesOf(users) {
			inv.out.emit(record{text: place.line()})
		}
		if inv.out.sink != nil && inv.call.engine.Store.Teach(inv.call.tools.Session, busyName) {
			inv.call.closingNote("[busy FOLDER lists the processes of one, with their PIDs]")
		}
	}
	for _, folder := range folders {
		for _, line := range processesIn(folder, users, machine.Up) {
			inv.out.emit(record{text: line})
		}
	}
	return status
}

// measure watches the processes for busySample; busy is how much of all processors was in use, of 100.
func measure(ctx context.Context) (users []user, m platform.Machine, busy float64, ok bool) {
	began := time.Now()
	before, ok := platform.ReadMachine()
	if !ok {
		return nil, m, 0, false
	}
	earlier := map[int]platform.Process{}
	for _, p := range platform.Processes() {
		earlier[p.PID] = p
	}
	select {
	case <-time.After(busySample):
	case <-ctx.Done():
		return nil, m, 0, false
	}
	elapsed := time.Since(began)
	m, _ = platform.ReadMachine()
	of := func(used time.Duration) float64 { return 100 * float64(used) / float64(elapsed) }
	for _, p := range platform.Processes() {
		used := p.CPU
		if e, was := earlier[p.PID]; was && e.Started == p.Started {
			used -= e.CPU
		}
		u := user{Process: p, cpu: of(used), folder: platform.WorkingFolder(p.PID), words: platform.CommandLine(p.PID)}
		u.weight = u.cpu/float64(100*m.Cores) + float64(p.Memory)/float64(m.Memory)
		users = append(users, u)
	}
	return users, m, min(100, of(m.CPU-before.CPU)/float64(m.Cores)), true
}

// machineLine is what the whole machine does in one line.
func machineLine(m platform.Machine, busy float64) string {
	line := fmt.Sprintf("load %s on %d cores, %.0f%% busy now; %s of %s memory available", m.Load, m.Cores, busy, inMemory(m.Available), inMemory(m.Memory))
	if used := m.Swap - m.SwapFree; used >= 1<<20 {
		line += fmt.Sprintf(", %s of %s swap used", inMemory(used), inMemory(m.Swap))
	}
	for _, w := range []struct {
		what  string
		share float64
	}{{"the disk", m.WaitsForDisk}, {"memory", m.WaitsForMemory}} {
		if w.share >= busyWaits {
			line += fmt.Sprintf("; programs waited for %s %.0f%% of the last 10 s", w.what, w.share)
		}
	}
	return line + "; up " + age(m.Up)
}

// inMemory is an amount of memory in few digits: 312M, 4.6G, 61G.
func inMemory(n int64) string {
	switch gigabytes := float64(n) / (1 << 30); {
	case gigabytes >= 9.95:
		return fmt.Sprintf("%.0fG", gigabytes)
	case gigabytes >= 0.995:
		return fmt.Sprintf("%.1fG", gigabytes)
	case n > 0 && n < 1<<20:
		return "<1M"
	}
	return fmt.Sprintf("%.0fM", float64(n)/(1<<20))
}

// age is a time in its two largest units: 42s, 3m10s, 2h51m, 3d4h.
func age(d time.Duration) string {
	s := int(d / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm%ds", s/60, s%60)
	case s < 86400:
		return fmt.Sprintf("%dh%dm", s/3600, s%3600/60)
	}
	return fmt.Sprintf("%dd%dh", s/86400, s%86400/3600)
}

// place is a folder and the processes that work in it, or below it in folders without a row of their own.
type place struct {
	folder string
	users  []user
	weight float64
	// above is whether a folder below it has a row of its own.
	above bool
}

// placesOf gathers the processes by the repositories they work in, or the folders outside one, each folder that uses less than its part
// (busyParts) counting for the one above it; the one that uses most comes first.
func placesOf(users []user) []*place {
	places := map[string]*place{}
	in := func(folder string) *place {
		if places[folder] == nil {
			places[folder] = &place{folder: folder}
		}
		return places[folder]
	}
	total, deepest := 0.0, 0
	repositories := map[string]string{}
	for _, u := range users {
		folder := u.folder
		if folder == "" {
			folder = "/"
		}
		root, known := repositories[folder]
		if !known {
			if root = engine.RepositoryOf(folder); root == "" {
				root = folder
			}
			repositories[folder] = root
		}
		at := in(root)
		at.users, at.weight = append(at.users, u), at.weight+u.weight
		total += u.weight
		deepest = max(deepest, depth(root))
	}
	var found []*place
	for level := deepest; level >= 0; level-- {
		var here []string
		for folder := range places {
			if depth(folder) == level {
				here = append(here, folder)
			}
		}
		slices.Sort(here)
		for _, folder := range here {
			at := places[folder]
			if level > 0 && at.weight < total/busyParts {
				above := in(filepath.Dir(folder))
				above.users, above.weight, above.above = append(above.users, at.users...), above.weight+at.weight, above.above || at.above
				continue
			}
			found = append(found, at)
			if level > 0 {
				in(filepath.Dir(folder)).above = true
			}
		}
	}
	found = slices.DeleteFunc(found, func(p *place) bool { return len(p.users) == 0 })
	slices.SortStableFunc(found, func(a, b *place) int { return cmp.Compare(b.weight, a.weight) })
	return found
}

func depth(folder string) int {
	if folder == "/" {
		return 0
	}
	return strings.Count(folder, "/")
}

// line is the place's row: what its processes use together, how many they are, and the programs that use most of it.
func (p *place) line() string {
	cpu, memory := sums(p.users)
	return fmt.Sprintf("%.0f %s %d %s: %s", cpu, inMemory(memory), len(p.users), p.name(), strings.Join(mainOf(p.users), ", "))
}

func (p *place) name() string {
	switch {
	case p.folder == "/":
		return "elsewhere"
	case p.above:
		return "rest of " + homely(p.folder)
	}
	return homely(p.folder)
}

// sums is the processor time and memory users use together.
func sums(users []user) (cpu float64, memory int64) {
	for _, u := range users {
		cpu, memory = cpu+u.cpu, memory+u.Memory
	}
	return cpu, memory
}

// together tells the sums of users in words.
func together(users []user) string {
	cpu, memory := sums(users)
	many := "processes"
	if len(users) == 1 {
		many = "process"
	}
	return fmt.Sprintf("%d %s, %.0f%% CPU, %s", len(users), many, cpu, inMemory(memory))
}

// mainOf names the programs that use most of what users do, each with how many processes run it.
func mainOf(users []user) []string {
	type program struct {
		name   string
		count  int
		weight float64
	}
	byName := map[string]*program{}
	var programs []*program
	total := 0.0
	for _, u := range users {
		name := programName(u.words, u.Name)
		if byName[name] == nil {
			byName[name] = &program{name: name}
			programs = append(programs, byName[name])
		}
		byName[name].count++
		byName[name].weight += u.weight
		total += u.weight
	}
	slices.SortStableFunc(programs, func(a, b *program) int { return cmp.Compare(b.weight, a.weight) })
	var names []string
	for i, p := range programs {
		if i == busyMain || i > 0 && p.weight*100 < total*busyLeast {
			break
		}
		if p.count > 1 {
			p.name += fmt.Sprintf(" ×%d", p.count)
		}
		names = append(names, p.name)
	}
	return names
}

// scripted are the programs whose name says less than that of the script they run.
var scripted = []string{"node", "bun", "deno", "ruby", "perl", "php", "bash", "sh", "zsh", "fish", "dash"}

// programName is a process in a word or two: its program, and what an interpreter or java runs.
func programName(words []string, kernels string) string {
	if len(words) == 0 {
		return "[" + kernels + "]"
	}
	// A program that writes its own title puts it all in the first word, as "nginx: worker process".
	first, _, _ := strings.Cut(words[0], ": ")
	if len(words) == 1 {
		first, _, _ = strings.Cut(first, " ")
	}
	name := filepath.Base(first)
	runs := ""
	switch {
	case name == "java":
		if at := javaProgram(words); at < len(words) && !strings.HasPrefix(words[at], "-") {
			runs = words[at][strings.LastIndexByte(words[at], '.')+1:]
		} else if at+1 < len(words) && strings.HasPrefix(words[at], "-") && slices.Contains([]string{"-jar", "-m", "--module"}, words[at]) {
			runs = filepath.Base(words[at+1])
		}
	case slices.Contains(scripted, name) || strings.HasPrefix(name, "python"):
		for i := 1; i < len(words); i++ {
			if words[i] == "-m" && i+1 < len(words) {
				runs = words[i+1]
				break
			}
			if words[i] == "-c" || words[i] == "-e" {
				break
			}
			if !strings.HasPrefix(words[i], "-") {
				runs = filepath.Base(words[i])
				break
			}
		}
	}
	if runs == "" || strings.ContainsAny(runs, " \n") {
		return name
	}
	return name + " " + firstRunes(runs, 40)
}

// processesIn lists the processes that work at or below folder, the ones that use most first.
func processesIn(folder string, users []user, up time.Duration) []string {
	var here []user
	for _, u := range users {
		if u.folder == folder || strings.HasPrefix(u.folder, strings.TrimSuffix(folder, "/")+"/") {
			here = append(here, u)
		}
	}
	if here == nil {
		return []string{"no process works in " + homely(folder)}
	}
	slices.SortStableFunc(here, func(a, b user) int { return cmp.Compare(b.weight, a.weight) })
	lines := []string{fmt.Sprintf("%s: %s", homely(folder), together(here)), "PID CPU% MEM AGE COMMAND"}
	for i, u := range here {
		if i == busyRows {
			lines = append(lines, "["+together(here[i:])+" more]")
			break
		}
		command := "[" + u.Name + "]"
		if u.words != nil {
			command = decider.Redact(readCommand(strings.Join(u.words, " "), u.words).short([2]int{}))
		}
		command = engine.PlainText(strings.ReplaceAll(command, "\n", " "))
		if short := firstRunes(command, busyColumns); short != command {
			command = short + "…"
		}
		if below, err := filepath.Rel(folder, u.folder); err == nil && below != "." {
			command += "  (in " + below + ")"
		}
		lines = append(lines, fmt.Sprintf("%d %.0f %s %s %s", u.PID, u.cpu, inMemory(u.Memory), age(up-u.Started), command))
	}
	return lines
}
