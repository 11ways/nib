package main

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/11ways/nib/internal/refusal"
)

// runRefusals prints which calls nib's own tools refused, by tool and reason, and how the agents went on, from this machine's log and the
// hosts asked.
func runRefusals(args []string) int {
	return countedLog[refusal.Event]{
		name: "tools", variable: "NIB_REFUSAL_LOG", path: refusal.Default(os.Getenv), read: refusal.Read,
		at:     func(e refusal.Event) time.Time { return e.Time },
		report: reportRefusals,
	}.run(args)
}

// refusalGroup is one reason a tool refused calls for: how many, their forms and hosts, and how the next call went.
type refusalGroup struct {
	reason                 string
	count                  int
	forms                  map[string]int
	hosts                  map[string]bool
	served, refused, again int
	// changed counts what the next call had changed, and between the tools called before it.
	changed, between map[string]int
}

// reportRefusals writes the totals, then per tool, the most refused first, the reasons by count with how the agents went on and their
// commonest forms, up to limit reasons each.
func reportRefusals(w io.Writer, sources []string, events []hosted[refusal.Event], limit int) {
	fmt.Fprintf(w, "refusals from %s\n", strings.Join(sources, ", "))
	if len(events) == 0 {
		fmt.Fprintln(w, "none recorded")
		return
	}
	totals := map[string]int{}
	groups := map[string]map[string]*refusalGroup{}
	for _, h := range events {
		e := h.event
		totals[e.Tool]++
		if groups[e.Tool] == nil {
			groups[e.Tool] = map[string]*refusalGroup{}
		}
		g := groups[e.Tool][e.Reason]
		if g == nil {
			g = &refusalGroup{reason: e.Reason, forms: map[string]int{}, hosts: map[string]bool{}, changed: map[string]int{}, between: map[string]int{}}
			groups[e.Tool][e.Reason] = g
		}
		g.count++
		g.forms[e.Form]++
		g.hosts[cmp.Or(h.host, "local")] = true
		switch e.Next {
		case refusal.Served:
			g.served++
		case refusal.Refused:
			g.refused++
		default:
			continue
		}
		if len(e.Changed) == 0 {
			g.again++
		}
		for _, part := range e.Changed {
			g.changed[part]++
		}
		for _, tool := range e.Between {
			g.between[tool]++
		}
	}
	first, last := span(events, func(e refusal.Event) time.Time { return e.Time })
	fmt.Fprintf(w, "%d refusals, %s to %s\n", len(events), stamp(first), stamp(last))
	tools := sortedKeys(totals)
	slices.SortStableFunc(tools, func(a, b string) int { return cmp.Compare(totals[b], totals[a]) })
	for _, tool := range tools {
		fmt.Fprintf(w, "\n%s: %d\n", tool, totals[tool])
		reasons := sortedKeys(groups[tool])
		slices.SortStableFunc(reasons, func(a, b string) int { return cmp.Compare(groups[tool][b].count, groups[tool][a].count) })
		for i, reason := range reasons {
			if i == limit {
				fmt.Fprintf(w, "  ... %d more reasons\n", len(reasons)-limit)
				break
			}
			g := groups[tool][reason]
			fmt.Fprintf(w, "%7d  %s  [%s]\n", g.count, g.reason, strings.Join(sortedKeys(g.hosts), ", "))
			fmt.Fprintf(w, "%9s%s\n", "", g.outcome())
			listForms(w, g.forms)
		}
	}
}

// outcome is how the next calls of a group's agents went, in one line.
func (g *refusalGroup) outcome() string {
	text := fmt.Sprintf("next call: %d served, %d refused, %d never came", g.served, g.refused, g.count-g.served-g.refused)
	if g.again > 0 {
		text += fmt.Sprintf("; sent again unchanged %d", g.again)
	}
	for _, part := range []struct {
		what   string
		counts map[string]int
	}{{"changed", g.changed}, {"after", g.between}} {
		names := sortedKeys(part.counts)
		slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(part.counts[b], part.counts[a]) })
		var shown []string
		for _, name := range names {
			shown = append(shown, fmt.Sprintf("%s %d", name, part.counts[name]))
		}
		if len(shown) > 0 {
			text += "; " + part.what + " " + strings.Join(shown, ", ")
		}
	}
	return text
}
