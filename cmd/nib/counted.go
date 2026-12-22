package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// countedLog is a log of what nib met that nib stats NAME counts by reason, this machine's and other hosts' together.
type countedLog[E any] struct {
	name string
	// variable names the log or turns it off, and path is the log it names now, "" for none.
	variable, path string
	read           func(path string) ([]E, error)
	at             func(E) time.Time
	report         func(w io.Writer, sources []string, events []hosted[E], limit int)
}

// hosted is an event with the machine whose log it came from, "" for this one.
type hosted[E any] struct {
	event E
	host  string
}

// countedRequest is what nib stats NAME is asked: events from since on, how many reasons to list, the hosts whose logs join this one's over
// ssh, and whether to print the events as JSON lines instead, as a host asked over ssh does.
type countedRequest struct {
	since time.Time
	limit int
	hosts []string
	json  bool
}

// countedFlags reads --since, --limit, --host (repeatable) and --json, each value as --name VALUE or --name=VALUE.
func countedFlags(args []string, now time.Time) (countedRequest, error) {
	r := countedRequest{limit: 30}
	for i := 0; i < len(args); i++ {
		name, value, inline := strings.Cut(args[i], "=")
		switch name {
		case "--json":
			r.json = true
			continue
		case "--since", "--limit", "--host":
		default:
			return r, fmt.Errorf("unknown option %s", args[i])
		}
		if !inline {
			if i+1 == len(args) {
				return r, fmt.Errorf("%s needs a value", name)
			}
			i++
			value = args[i]
		}
		switch name {
		case "--limit":
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return r, fmt.Errorf("--limit takes a number, not %q", value)
			}
			r.limit = n
		case "--host":
			r.hosts = append(r.hosts, value)
		default:
			since, err := sinceTime(value, now)
			if err != nil {
				return r, err
			}
			r.since = since
		}
	}
	return r, nil
}

// run answers nib stats NAME with args and gives the exit status.
func (l countedLog[E]) run(args []string) int {
	complain := func(err error) { fmt.Fprintf(os.Stderr, "nib stats %s: %v\n", l.name, err) }
	r, err := countedFlags(args, time.Now())
	if err != nil {
		complain(err)
		return 2
	}
	if l.path == "" {
		complain(fmt.Errorf("%s is off, or there is no home folder to keep the log in", l.variable))
		return 1
	}
	local, err := l.read(l.path)
	if err != nil {
		complain(err)
		return 1
	}
	var events []hosted[E]
	for _, e := range local {
		if !l.at(e).Before(r.since) {
			events = append(events, hosted[E]{e, ""})
		}
	}
	if r.json {
		out := json.NewEncoder(os.Stdout)
		for _, e := range events {
			out.Encode(e.event)
		}
		return 0
	}
	sources := []string{l.path}
	status := 0
	for _, host := range r.hosts {
		remote, err := l.on(host, r.since)
		if err != nil {
			complain(fmt.Errorf("%s: %w", host, err))
			status = 1
			continue
		}
		sources = append(sources, host)
		events = append(events, remote...)
	}
	l.report(os.Stdout, sources, events, r.limit)
	return status
}

// on is host's log from since on, read by the nib in its ~/.local/bin or on its PATH, over ssh.
func (l countedLog[E]) on(host string, since time.Time) ([]hosted[E], error) {
	command := `sh -c 'PATH="$HOME/.local/bin:$HOME/go/bin:$PATH" exec nib stats ` + l.name + ` --json`
	if !since.IsZero() {
		command += " --since " + since.Format(time.RFC3339)
	}
	command += `'`
	var stderr bytes.Buffer
	cmd := exec.Command("ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", host, command)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
	}
	var events []hosted[E]
	for line := range bytes.Lines(out) {
		var e E
		if json.Unmarshal(line, &e) == nil && !l.at(e).IsZero() {
			events = append(events, hosted[E]{e, host})
		}
	}
	return events, nil
}

// span is when the first and the last of events were.
func span[E any](events []hosted[E], at func(E) time.Time) (first, last time.Time) {
	for i, e := range events {
		moment := at(e.event)
		if i == 0 || moment.Before(first) {
			first = moment
		}
		if moment.After(last) {
			last = moment
		}
	}
	return first, last
}

// listForms writes the three commonest of forms with their counts, and how many more there are.
func listForms(w io.Writer, forms map[string]int) {
	names := sortedKeys(forms)
	slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(forms[b], forms[a]) })
	for i, form := range names {
		if i == 3 {
			fmt.Fprintf(w, "%16s %d more forms\n", "...", len(names)-3)
			break
		}
		fmt.Fprintf(w, "%16d  %s\n", forms[form], form)
	}
}
