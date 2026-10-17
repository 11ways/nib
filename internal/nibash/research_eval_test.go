package nibash

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/11ways/nib/internal/decider"
	"github.com/11ways/nib/internal/engine"
)

// evalCase is a capture of research/decider-eval/cases with where it came from.
type evalCase struct {
	capture
	Source string `json:"source"`
}

// evalRow is one decider's result on one case, one JSON line in NIB_EVAL_OUT.
type evalRow struct {
	Case     string     `json:"case"`
	Arm      string     `json:"arm"`
	Window   int        `json:"window"`
	Count    bool       `json:"count"`
	Lines    int        `json:"lines"`
	Needed   int        `json:"needed"`
	Kept     int        `json:"kept"`
	Lost     []int      `json:"lost"`
	Rows     int        `json:"rows"`
	Bytes    int        `json:"bytes"`
	Shown    [][2]int   `json:"shown"`
	Picks    []evalPick `json:"picks,omitempty"`
	Whole    float64    `json:"whole"`
	Requests int        `json:"requests"`
	Cached   int        `json:"cached"`
	Tokens   int        `json:"tokens"`
	Cost     float64    `json:"cost"`
	Millis   int64      `json:"ms"`
	Failure  string     `json:"failure,omitempty"`
	Unjudged int        `json:"unjudged"`
}

type evalPick struct {
	Start, End int
	Score      float64
}

// TestEval scores every case in NIB_EVAL_CASES with fixed, keywords and each model in NIB_EVAL_MODELS, at NIB_EVAL_WINDOW rows a window.
// Answers come from NIB_EVAL_ANSWERS; with NIB_EVAL_LIVE=1 and NIB_DECIDER_KEY missing ones are asked of OpenRouter. Research only.
func TestEval(t *testing.T) {
	dir := os.Getenv("NIB_EVAL_CASES")
	if dir == "" {
		t.Skip("NIB_EVAL_CASES is not set")
	}
	data, err := os.ReadFile(filepath.Join(dir, "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []evalCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	window := 25
	if w, err := strconv.Atoi(os.Getenv("NIB_EVAL_WINDOW")); err == nil {
		window = w
	}
	decider.SetWindowRows(window)
	defer decider.SetWindowRows(25)
	live := os.Getenv("NIB_EVAL_LIVE") == "1"
	answers, _ := filepath.Abs(os.Getenv("NIB_EVAL_ANSWERS"))
	arms := []arm{
		{"fixed", func() decider.Decider { return nil }},
		{"keywords", func() decider.Decider { return decider.Config{Kind: decider.Keywords}.New() }},
	}
	for _, model := range strings.Split(os.Getenv("NIB_EVAL_MODELS"), ",") {
		if model == "" {
			continue
		}
		c := decider.Config{Kind: decider.OpenRouter, Key: "offline", Model: model, URL: decider.DefaultURL, Timeout: 60 * time.Second, Cache: answers,
			Client: &http.Client{Transport: offline{}}}
		if live {
			c.Key, c.Client = os.Getenv("NIB_DECIDER_KEY"), nil
		}
		arms = append(arms, arm{model, func() decider.Decider { return c.New() }})
	}
	out, err := os.OpenFile(os.Getenv("NIB_EVAL_OUT"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	only := os.Getenv("NIB_EVAL_ONLY")
	for _, c := range cases {
		if only != "" && !strings.Contains(","+only+",", ","+c.Name+",") {
			continue
		}
		raw := readEvalCase(t, filepath.Join(dir, c.File))
		lines := strings.Count(string(raw), "\n")
		for _, a := range arms {
			var d decider.Decider
			var w *watched
			if made := a.make(); made != nil {
				w = &watched{Decider: made}
				d = w
			}
			start := time.Now()
			r, shownLines, all := evalScore(t, c.capture, raw, d)
			row := evalRow{Case: c.Name, Arm: a.name, Window: window, Count: c.Count, Lines: lines, Needed: r.needed, Kept: r.kept, Lost: r.lostLines,
				Rows: r.rows, Bytes: r.bytes, Shown: shownLines, Millis: time.Since(start).Milliseconds()}
			if w != nil && w.last != nil {
				ch := w.last
				row.Whole, row.Failure, row.Unjudged = ch.Whole, ch.Failure, len(ch.Unjudged)
				row.Requests, row.Cached, row.Tokens, row.Cost = ch.Usage.Requests, ch.Usage.Cached, ch.Usage.InputTokens, ch.Usage.Cost
				if ch.Usage.Requests > 0 {
					row.Millis = ch.Usage.Elapsed.Milliseconds()
				}
				if ch.Model {
					for _, p := range ch.Picks {
						// A pick indexes the middle rows the decider was given; name it by the log lines those rows stand for.
						from, to := all[decidedHead+p.Start], all[decidedHead+p.End-1]
						row.Picks = append(row.Picks, evalPick{from.first, to.last, p.Score})
					}
				}
			}
			line, _ := json.Marshal(row)
			out.Write(append(line, '\n'))
			t.Logf("%-20s %-36s kept %3d of %3d, %3d rows, %6d bytes, $%.5f, %dms %s", c.Name, a.name, r.kept, r.needed, r.rows, r.bytes, row.Cost, row.Millis, row.Failure)
		}
	}
}

// evalScore is score, and also the log lines shown as ranges and the rows the decider chose among.
func evalScore(t *testing.T, c capture, raw []byte, d decider.Decider) (scored, [][2]int, []row) {
	s := &sink{}
	// A pipe hands the sink at most 64 KiB a read; one huge Write renders differently, so feed it as a pipe would.
	for rest := raw; len(rest) > 0; {
		n := min(len(rest), 64*1024)
		s.Write(rest[:n])
		rest = rest[n:]
	}
	rows, text := s.collect(engine.New(), &engine.Context{Ctx: context.Background(), Session: "s"})
	shown, _ := fit(context.Background(), rows, text, &logDirectory{path: t.TempDir()}, decision{decider: d, command: c.Command, purpose: c.Purpose, exit: c.Exit})
	if os.Getenv("NIB_EVAL_DUMP") != "" && len(shown) < 3 {
		t.Logf("%d rows of the sink; shown %+v", len(rows), shown)
	}
	var patterns []*regexp.Regexp
	for _, need := range c.Needs {
		patterns = append(patterns, regexp.MustCompile(need))
	}
	r := scored{keptLines: map[int]bool{}, bytes: size(shown)}
	covered := map[int]bool{}
	var ranges [][2]int
	for _, row := range shown {
		if row.first == 0 {
			continue
		}
		r.rows++
		for n := row.first; n <= row.last; n++ {
			covered[n] = true
		}
		if n := len(ranges); n > 0 && ranges[n-1][1]+1 >= row.first {
			ranges[n-1][1] = max(ranges[n-1][1], row.last)
		} else {
			ranges = append(ranges, [2]int{row.first, row.last})
		}
	}
	for n, line := range strings.Split(text, "\n") {
		plain := engine.PlainText(line)
		for _, p := range patterns {
			if p.MatchString(plain) {
				r.needed++
				if covered[n+1] {
					r.kept++
					r.keptLines[n+1] = true
				} else if len(r.lostLines) < 20 {
					r.lostLines = append(r.lostLines, n+1)
				}
				break
			}
		}
	}
	return r, ranges, rows
}

func readEvalCase(t *testing.T, path string) []byte {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
