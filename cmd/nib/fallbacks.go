package main

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/11ways/nib/internal/fallback"
)

// runFallbacks prints what nib's own commands handed to a real program, by reason and form, from this machine's log and the hosts asked.
func runFallbacks(args []string) int {
	return countedLog[fallback.Event]{
		name: "fallbacks", variable: "NIB_FALLBACK_LOG", path: fallback.Default(os.Getenv), read: fallback.Read,
		at:     func(e fallback.Event) time.Time { return e.Time },
		report: reportFallbacks,
	}.run(args)
}

// fallbackGroup is one reason a command was handed to a real program: its count, the forms it came in, and the hosts it came from.
type fallbackGroup struct {
	command, kind, reason string
	count                 int
	forms                 map[string]int
	hosts                 map[string]bool
}

// fallbackKinds are the kinds in the order the report lists them, what nib lacks first.
var fallbackKinds = []string{fallback.Missing, fallback.Machine, fallback.Error}

// fallbackKindTitles say what each kind's section counts.
var fallbackKindTitles = map[string]string{
	fallback.Missing: "forms nib's own lacks",
	fallback.Machine: "forms whose output follows the locale or the machine",
	fallback.Error:   "forms bash or the system program reports as errors",
}

// reportFallbacks writes the totals, then per kind the reasons by count with their commonest forms, up to limit reasons each.
func reportFallbacks(w io.Writer, sources []string, events []hosted[fallback.Event], limit int) {
	fmt.Fprintf(w, "fallbacks from %s\n", strings.Join(sources, ", "))
	if len(events) == 0 {
		fmt.Fprintln(w, "none recorded")
		return
	}
	groups := map[[3]string]*fallbackGroup{}
	total := 0
	for _, h := range events {
		e := h.event
		key := [3]string{e.Command, e.Kind, e.Reason}
		g := groups[key]
		if g == nil {
			g = &fallbackGroup{command: e.Command, kind: e.Kind, reason: e.Reason, forms: map[string]int{}, hosts: map[string]bool{}}
			groups[key] = g
		}
		count := max(e.Count, 1)
		g.count += count
		g.forms[e.Form] += count
		g.hosts[cmp.Or(h.host, "local")] = true
		total += count
	}
	first, last := span(events, func(e fallback.Event) time.Time { return e.Time })
	fmt.Fprintf(w, "%d fallbacks, %s to %s\n", total, stamp(first), stamp(last))
	for _, kind := range fallbackKinds {
		var list []*fallbackGroup
		sum := 0
		for _, g := range groups {
			if g.kind == kind {
				list = append(list, g)
				sum += g.count
			}
		}
		if len(list) == 0 {
			continue
		}
		slices.SortFunc(list, func(a, b *fallbackGroup) int {
			return cmp.Or(cmp.Compare(b.count, a.count), cmp.Compare(a.command, b.command), cmp.Compare(a.reason, b.reason))
		})
		fmt.Fprintf(w, "\n%s (%s): %d\n", kind, fallbackKindTitles[kind], sum)
		for i, g := range list {
			if i == limit {
				fmt.Fprintf(w, "  ... %d more reasons\n", len(list)-limit)
				break
			}
			hosts := slices.Sorted(maps.Keys(g.hosts))
			fmt.Fprintf(w, "%7d  %-7s %s  [%s]\n", g.count, g.command, g.reason, strings.Join(hosts, ", "))
			listForms(w, g.forms)
		}
	}
}
