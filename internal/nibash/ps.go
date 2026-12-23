package nibash

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/11ways/nib/internal/engine"
	"github.com/11ways/nib/internal/platform"
)

// psPlan runs the real ps and marks each line that ends in a command line with its parts, so that where it reaches the model the terminal
// prints it short (processLine); a program, a file and the log get ps's own lines.
type psPlan struct {
	args []string
	// columns are those -o asks for, nil for one of ps's own formats, which its header names; headed is whether it prints a header.
	columns []string
	headed  bool
}

// psCommands are the columns that hold a whole command line.
var psCommands = []string{"args", "cmd", "command"}

// psWord is a column of one word; psDate is one that prints 16:42 or Dec 22.
const (
	psWord = `\S+`
	psDate = `(?:\d\S*|[^\s\d]\S* +\d{1,2}|\S+)`
)

// psColumns are the columns -o takes that nib knows how to pass over; one whose words it cannot count, as comm's, leaves ps's lines as
// they are.
var psColumns = func() map[string]string {
	columns := map[string]string{"lstart": `\S+ +\S+ +\d+ +[\d:]+ +\d{4}`, "start": psDate, "bsdstart": psDate}
	for _, name := range strings.Fields("pid ppid pgid pgrp sid sess session tpgid tid spid lwp nlwp thcount user euser ruser suser uid euid ruid group egroup rgroup " +
		"gid egid rgid tty tt tname stat state s etime etimes time cputime cputimes times bsdtime cp c pcpu %cpu pmem %mem rss rssize rsz vsz vsize " +
		"sz size drs trs pss uss ni nice pri priority rtprio cls class policy sched psr f flag flags maj_flt min_flt majflt minflt start_time " +
		"stime wchan nwchan addr esp eip ouid oom oomadj numa") {
		columns[name] = psWord
	}
	return columns
}()

// psHeaders are the names ps's own formats give the columns before the command, each of one word.
var psHeaders = strings.Fields("USER UID PID PPID PGID PGRP SID SESS TPGID LWP SPID NLWP TTY TT TIME STAT STATE S F C CP %CPU %MEM VSZ RSS SZ PRI NI ADDR WCHAN START " +
	"STARTED STIME CLS RTPRIO PSR")

// Of ps's options in its two styles, those whose value is the rest of the word or the next one, and those that print something else than a
// line for each process: a tree, whose shape the padding draws, the names it knows, its version.
const (
	psValues     = "CGUgopqstu"
	psOther      = "HOVZMn"
	psBareValues = "Uopqtk"
	psBareOther  = "fOLVZMN"
)

// psLong are ps's long options that keep its lines as they are, a trailing = for those with a value.
var psLong = []string{"format=", "sort=", "pid=", "ppid=", "quick-pid=", "user=", "User=", "group=", "Group=", "tty=", "sid=", "cols=", "columns=",
	"width=", "rows=", "lines=", "deselect", "no-headers", "no-headings", "no-heading", "noheaders", "noheadings", "noheading", "cumulative"}

func preparePs(_ string, args []string) (plan, error) {
	p := &psPlan{args: args, headed: true}
	var formats []string
	for i := 0; i < len(args); i++ {
		// value is what the option at letter k of word takes, which may be the next word.
		value := func(rest string) string {
			if rest == "" && i+1 < len(args) {
				i++
				return args[i]
			}
			return rest
		}
		word := args[i]
		switch {
		case strings.HasPrefix(word, "--"):
			name, given, has := strings.Cut(word[2:], "=")
			switch {
			case slices.Contains(psLong, name+"="):
				if !has {
					given = value("")
				}
				if name == "format" {
					formats = append(formats, given)
				}
			case !slices.Contains(psLong, name):
				return nil, errForeign
			case strings.HasPrefix(name, "no"):
				p.headed = false
			}
		case strings.HasPrefix(word, "-"):
			for k, letter := range word[1:] {
				if strings.ContainsRune(psOther, letter) {
					return nil, errForeign
				}
				if strings.ContainsRune(psValues, letter) {
					if given := value(word[k+2:]); letter == 'o' {
						formats = append(formats, given)
					}
					break
				}
			}
		case strings.Trim(word, "0123456789, ") == "":
			// Process ids.
		default:
			for k, letter := range word {
				if strings.ContainsRune(psBareOther, letter) {
					return nil, errForeign
				}
				if letter == 'h' {
					p.headed = false
				}
				if strings.ContainsRune(psBareValues, letter) {
					if given := value(word[k+1:]); letter == 'o' {
						formats = append(formats, given)
					}
					break
				}
			}
		}
	}
	if formats == nil {
		if !p.headed {
			// Without its header nothing names the columns of ps's own format.
			return nil, errForeign
		}
		return p, nil
	}
	named := false
	for _, format := range formats {
		for _, column := range strings.FieldsFunc(format, func(r rune) bool { return r == ',' || r == ' ' }) {
			name, header, renamed := strings.Cut(column, "=")
			if header != "" {
				return nil, errForeign
			}
			named = named || !renamed
			name, _, _ = strings.Cut(name, ":")
			p.columns = append(p.columns, strings.ToLower(name))
		}
	}
	p.headed = p.headed && named
	if psRow(p.columns) == nil {
		return nil, errForeign
	}
	return p, nil
}

// psRow matches a line of the columns: columns is their text, pid the process's number where they hold it, and command the rest; nil when nib
// does not know them all or the last is no command line.
func psRow(columns []string) *regexp.Regexp {
	if len(columns) == 0 || !slices.Contains(psCommands, columns[len(columns)-1]) {
		return nil
	}
	pattern, gap := "", ""
	for _, column := range columns[:len(columns)-1] {
		known, ok := psColumns[column]
		if !ok {
			return nil
		}
		if column == "pid" && !strings.Contains(pattern, "P<pid>") {
			known = `(?P<pid>\d+)`
		}
		pattern += gap + known
		gap = " +"
	}
	return regexp.MustCompile(`^ *(?P<columns>` + pattern + `)` + gap + `(?P<command>\S.*)$`)
}

func (p *psPlan) run(inv *invocation) int {
	reader := &psReader{plan: p, folders: !inv.call.tools.Sandbox}
	return streamed(inv, append([]string{"ps"}, p.args...), reader.read)
}

// psReader reads the lines of one ps in the order it prints them.
type psReader struct {
	plan *psPlan
	// folders is whether nib may tell where the processes work, which the sandbox hides from the programs in it.
	folders bool
	begun   bool
	row     *regexp.Regexp
}

func (r *psReader) read(line string) record {
	read := record{text: line}
	if !r.begun {
		r.begun = true
		columns, names := r.plan.columns, strings.Fields(line)
		if columns == nil {
			columns = psFormat(names)
		}
		r.row = psRow(columns)
		if r.plan.headed {
			if r.row != nil {
				read.process = &processLine{text: line, before: strings.Join(names, " ")}
			}
			return read
		}
	}
	if r.row == nil || engine.PlainText(line) != line {
		return read
	}
	m := r.row.FindStringSubmatchIndex(line)
	if m == nil {
		return read
	}
	group := func(name string) (from, to int) {
		at := 2 * r.row.SubexpIndex(name)
		if at < 0 {
			return 0, 0
		}
		return m[at], m[at+1]
	}
	from, to := group("columns")
	at, end := group("command")
	p := &processLine{text: line, before: strings.Join(strings.Fields(line[from:to]), " "), at: at}
	var words []string
	from, to = group("pid")
	if pid, err := strconv.Atoi(line[from:to]); err == nil {
		words = platform.CommandLine(pid)
		if r.folders {
			p.folder = platform.WorkingFolder(pid)
		}
	}
	p.command = readCommand(line[at:end], words)
	read.process = p
	return read
}

// psFormat is the columns a header of one of ps's own formats names, as -o would, every one but the process's number as any of one word; nil
// when nib does not know them all.
func psFormat(names []string) []string {
	if len(names) == 0 || names[len(names)-1] != "COMMAND" && names[len(names)-1] != "CMD" {
		return nil
	}
	var columns []string
	for _, name := range names[:len(names)-1] {
		switch {
		case !slices.Contains(psHeaders, name):
			return nil
		case name == "PID":
			columns = append(columns, "pid")
		default:
			columns = append(columns, "tty")
		}
	}
	return append(columns, "args")
}
