package nibash

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/11ways/nib/internal/sh/interp"
	"mvdan.cc/sh/v3/syntax"
)

// pipeStatus is bash's array of the last pipeline's exit statuses, which mvdan does not set. A command line that names it is rewritten to set
// it where bash does: after each pipeline and each simple command, (...), [[ ]], (( )) or let on its own, and not after a loop, an if, a case,
// a function's declaration or a command run with &. One that a script read with source or eval names stays unset.
const pipeStatus = "PIPESTATUS"

// pipeVariable, with a pipeline's number in the command line after it, names the record the pipeline's stages leave their statuses in, in the
// shell that runs it and so in the stages' copies of that shell.
const pipeVariable = "NIBASH_PIPE_"

// setPipeStatus rewrites the command line in file, and the statements its jobs run, when it names PIPESTATUS. It is the last rewriting, as it
// moves statements into blocks.
func setPipeStatus(command string, file *syntax.File, jobs map[int]background) {
	if !strings.Contains(command, pipeStatus) {
		return
	}
	var stmts []*syntax.Stmt
	collect := func(node syntax.Node) {
		syntax.Walk(node, func(node syntax.Node) bool {
			if s, ok := node.(*syntax.Stmt); ok {
				stmts = append(stmts, s)
			}
			return true
		})
	}
	collect(file)
	for _, job := range jobs {
		collect(job.stmt)
	}
	// Pipelines first, as a stage sets nothing of its own.
	inPipeline := map[*syntax.Stmt]bool{}
	for k, s := range stmts {
		key := strconv.Itoa(k)
		cmd, ok := s.Cmd.(*syntax.BinaryCmd)
		if !ok || cmd.Op != syntax.Pipe && cmd.Op != syntax.PipeAll || inPipeline[s] {
			continue
		}
		var parts func(s *syntax.Stmt)
		parts = func(s *syntax.Stmt) {
			inPipeline[s] = true
			if b, ok := s.Cmd.(*syntax.BinaryCmd); ok && (b.Op == syntax.Pipe || b.Op == syntax.PipeAll) {
				parts(b.X)
				parts(b.Y)
			}
		}
		parts(cmd.X)
		parts(cmd.Y)
		list, _ := stages(cmd)
		for i, stage := range list {
			inner, at := *stage, strconv.Itoa(i)
			failed := &syntax.Stmt{Cmd: &syntax.BinaryCmd{Op: syntax.OrStmt, X: &inner, Y: internal(internalStage, key, at)}}
			*stage = syntax.Stmt{Position: stage.Position, Cmd: failed.Cmd}
			// An exit ends the stage's shell before anything after it, so the stage says beforehand which it is.
			if i < len(list)-1 && exits(&inner) {
				stage.Cmd = &syntax.Block{Stmts: []*syntax.Stmt{internal(internalInStage, key, at), failed}}
			}
		}
		if !s.Background {
			wrap(s, internal(internalPipe, key), internal(internalPiped, key, strconv.Itoa(len(list))))
		}
	}
	for _, s := range stmts {
		if !inPipeline[s] && !s.Background && !s.Coprocess && setsPipeStatus(s) {
			wrap(s, nil, internal(internalPiped))
		}
	}
}

// internal is the statement that runs nibash's own command name.
func internal(name string, args ...string) *syntax.Stmt {
	words := []*syntax.Word{literal(marker + name)}
	for _, arg := range args {
		words = append(words, literal(arg))
	}
	return &syntax.Stmt{Cmd: &syntax.CallExpr{Args: words}}
}

// wrap makes s a block of before (nil for none), s and after; a ! before s stays before the block, as it does not change PIPESTATUS.
func wrap(s, before, after *syntax.Stmt) {
	inner := *s
	inner.Negated = false
	block := &syntax.Block{Stmts: []*syntax.Stmt{&inner, after}}
	if before != nil {
		block.Stmts = append([]*syntax.Stmt{before}, block.Stmts...)
	}
	*s = syntax.Stmt{Position: s.Position, Negated: s.Negated, Cmd: block}
}

// setsPipeStatus says whether bash sets PIPESTATUS to the one status of s, a statement that is no pipeline.
func setsPipeStatus(s *syntax.Stmt) bool {
	switch cmd := s.Cmd.(type) {
	case nil, *syntax.DeclClause, *syntax.LetClause, *syntax.TestClause, *syntax.ArithmCmd, *syntax.Subshell:
		return true
	case *syntax.CallExpr:
		if len(cmd.Args) == 0 {
			return true
		}
		// nibash's own commands around the command line's are none of its.
		name, _ := wordLiteral(cmd.Args[0])
		rest, own := strings.CutPrefix(name, marker)
		return !own || strings.Contains(rest, ":")
	}
	return false
}

// exits says whether s holds an exit.
func exits(s *syntax.Stmt) bool {
	found := false
	syntax.Walk(s, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok && len(call.Args) > 0 {
			name, _ := wordLiteral(call.Args[0])
			found = found || name == "exit"
		}
		return !found
	})
	return found
}

// keepStatus is the shell code that leaves $? at status.
func keepStatus(status int) string { return fmt.Sprintf("(exit %d)", status) }

// pipelines are the records of the call's running pipelines; mu guards them.
type pipelines struct {
	next    int
	records map[int]*pipeRecord
	// stages are the interpreters that run a stage holding an exit, each with its pipeline's record and place in it.
	stages map[*interp.Runner]stagePlace
}

// pipeRecord is the statuses a pipeline's stages failed with, by their place, and the record its variable named before, as in a function that
// calls itself from its pipeline's last stage, which runs in the shell.
type pipeRecord struct {
	failed map[int]int
	outer  string
}

type stagePlace struct {
	record *pipeRecord
	at     int
}

// pipeline handles nibash's own commands around a pipeline: name, with the pipeline's number and then a stage's place or how many stages there
// are, or none after a command on its own. Each is replaced by shell code, which keeps $?.
func (c *call) pipeline(ctx context.Context, name string, args []string) []string {
	hc := interp.HandlerCtx(ctx)
	status := hc.LastExitStatus
	if len(args) == 0 {
		return []string{"eval", fmt.Sprintf("%s=(%d)\n%s", pipeStatus, status, keepStatus(status))}
	}
	variable, number := pipeVariable+args[0], 0
	if len(args) > 1 {
		number, _ = strconv.Atoi(args[1])
	}
	named := hc.Env.Get(variable).String()
	id, _ := strconv.Atoi(named)
	c.mu.Lock()
	defer c.mu.Unlock()
	p := &c.pipelines
	if p.records == nil {
		p.records, p.stages = map[int]*pipeRecord{}, map[*interp.Runner]stagePlace{}
	}
	record := p.records[id]
	code := ""
	switch {
	case name == internalPipe:
		p.next++
		p.records[p.next] = &pipeRecord{failed: map[int]int{}, outer: named}
		code = fmt.Sprintf("%s=%d\n", variable, p.next)
	case record == nil:
	case name == internalInStage:
		p.stages[runnerOf(ctx)] = stagePlace{record, number}
	case name == internalStage:
		record.failed[number] = status
	case name == internalPiped:
		statuses := make([]string, number)
		for i := range statuses {
			statuses[i] = strconv.Itoa(record.failed[i])
		}
		delete(p.records, id)
		code = fmt.Sprintf("%s=%s\n%s=(%s)\n", variable, record.outer, pipeStatus, strings.Join(statuses, " "))
	}
	return []string{"eval", code + keepStatus(status)}
}

// stageExits notes the status of an exit that ends a pipeline's stage.
func (c *call) stageExits(ctx context.Context, status int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if place, ok := c.pipelines.stages[runnerOf(ctx)]; ok {
		place.record.failed[place.at] = status
	}
}
