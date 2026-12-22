package engine

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"modernc.org/sqlite"

	"github.com/11ways/nib/internal/sqlitero"
)

const (
	// databaseRows bounds the rows one read of a table fetches; the budget usually shows fewer.
	databaseRows = 500
	// cellChars is the most of one value a row shows.
	cellChars = 120
)

// queryTimeout stops what one table, view, query or outline asks of a database when it runs too long, as a recursive view can forever;
// countTimeout is an outline's for the rows of one table or view, so one of them keeps no other from being counted.
var (
	queryTimeout = 5 * time.Second
	countTimeout = 2 * time.Second
)

// queryWords start what read runs as a query, in the order a note names them; held is whether a CTE can hold the statement, which lets
// its values be read as stored.
var queryWords = []struct {
	word string
	held bool
}{{"SELECT", true}, {"WITH", true}, {"VALUES", true}, {"PRAGMA", false}, {"EXPLAIN", false}}

// queryWord finds the word text starts with, space aside, among queryWords.
func queryWord(text string) (held, ok bool) {
	text = strings.TrimSpace(text)
	end := strings.IndexFunc(text, func(r rune) bool { return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z') })
	if end < 0 {
		end = len(text)
	}
	for _, w := range queryWords {
		if strings.EqualFold(text[:end], w.word) {
			return w.held, true
		}
	}
	return false, false
}

// isDatabase reports whether file starts like a SQLite 3 database.
func isDatabase(file *os.File) bool {
	start := make([]byte, len(sqlitero.Magic))
	n, _ := file.ReadAt(start, 0)
	return bytes.Equal(start[:n], sqlitero.Magic)
}

// databaseAt resolves path when it names a SQLite database.
func databaseAt(ctx *Context, path string) *target {
	t, err := resolveTarget(path, ctx, false)
	if err != nil {
		return nil
	}
	if readable(t.canonical) != nil {
		return nil
	}
	file, err := os.Open(t.canonical)
	if err != nil {
		return nil
	}
	defer file.Close()
	if !isDatabase(file) {
		return nil
	}
	return t
}

// databaseTable resolves input as DATABASE:TABLE, the path a row selector was split from, when DATABASE is a SQLite database.
func databaseTable(ctx *Context, input string) (*target, string) {
	at := strings.LastIndex(input, ":")
	if at <= 0 || at == len(input)-1 {
		return nil, ""
	}
	if t := databaseAt(ctx, input[:at]); t != nil {
		return t, input[at+1:]
	}
	return nil, ""
}

// databaseQuery splits entry as DATABASE:QUERY at the first colon after a SQLite database's path whose text starts with a query word, so
// a colon inside the query stays in it; an entry naming an existing file is never a query.
func databaseQuery(ctx *Context, entry string) (path, query string) {
	if exists(ctx.resolve(entry)) {
		return "", ""
	}
	for at := strings.Index(entry, ":"); at >= 0; at = nextColon(entry, at) {
		if _, ok := queryWord(entry[at+1:]); ok && at > 0 && databaseAt(ctx, entry[:at]) != nil {
			return entry[:at], strings.TrimSpace(entry[at+1:])
		}
	}
	return "", ""
}

func nextColon(text string, at int) int {
	next := strings.Index(text[at+1:], ":")
	if next < 0 {
		return -1
	}
	return at + 1 + next
}

// quoted is name as an SQL identifier.
func quoted(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// dbObject is a table or view of a database, with its columns' names and declared types.
type dbObject struct {
	kind, name     string
	columns, types []string
	// primary are the primary key's columns in key order; order is how rows are ordered, as said in a heading.
	primary []string
	noRowid bool
}

// databaseBlock reads a SQLite database read-only: without tables, an outline of its tables and views; with them, their rows by position.
// Values are shown, never anchors, and nothing counts as seen.
func (e *Engine) databaseBlock(ctx *Context, t *target, sel selection) (*block, error) {
	db, err := sqlitero.Open(t.canonical)
	if err != nil {
		return noteBlock(fmt.Sprintf("[%s: %s]", t.display, err)), nil
	}
	defer db.Close()
	if sel.query != "" {
		return databaseQueryBlock(ctx.Ctx, db, t, sel.query)
	}
	objects, err := databaseObjects(ctx.Ctx, db)
	if err != nil {
		if ctx.aborted() != nil {
			return nil, ctx.aborted()
		}
		return noteBlock(fmt.Sprintf("[%s: %s]", t.display, err)), nil
	}
	if len(sel.symbols) == 0 {
		if sel.ranges != nil || sel.tail > 0 {
			return noteBlock(fmt.Sprintf("[%s is a SQLite database, read by table: %s:TABLE:%s]", t.display, t.display, selectorText(sel))), nil
		}
		return databaseOutline(ctx.Ctx, db, t, objects)
	}
	var sections []*block
	for _, name := range sel.symbols {
		var found *dbObject
		for i := range objects {
			if objects[i].name == name {
				found = &objects[i]
			}
		}
		if found == nil {
			var names []string
			for _, o := range objects {
				names = append(names, o.name)
			}
			note := fmt.Sprintf("[%s has no table or view %s; it has %s", t.display, name, strings.Join(names, ", "))
			if strings.ContainsAny(name, " \t\n") {
				words := make([]string, len(queryWords))
				for i, w := range queryWords {
					words[i] = w.word
				}
				note += "; a query starts with " + strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
			}
			return noteBlock(note + "]"), nil
		}
		section, err := databaseRowsOf(ctx.Ctx, db, t, found, sel)
		if err != nil {
			return nil, err
		}
		sections = append(sections, section)
	}
	if len(sections) == 1 {
		return sections[0], nil
	}
	// Several tables share one block: each heading becomes a row above its rows, and each notes what it left out.
	joined := &block{head: "[" + t.display + "]"}
	var ends []int
	var finishes []func(int) []string
	for _, s := range sections {
		joined.rows = append(joined.rows, blockRow{text: strings.TrimPrefix(s.head, "["+t.display+"] ")})
		joined.rows = append(joined.rows, s.rows...)
		ends = append(ends, len(joined.rows))
		finishes = append(finishes, s.finish)
	}
	joined.finish = func(shown int) []string {
		var notes []string
		start := 0
		for i, end := range ends {
			// A section's rows start after its heading row.
			notes = append(notes, finishes[i](max(0, min(shown, end)-start-1))...)
			start = end
		}
		return notes
	}
	return joined, nil
}

// selectorText writes a row selector back as typed.
func selectorText(sel selection) string {
	if sel.tail > 0 {
		return "-" + strconv.Itoa(sel.tail)
	}
	var parts []string
	for _, r := range sel.ranges {
		switch {
		case r.end == 0:
			parts = append(parts, fmt.Sprintf("%d-", r.start))
		case r.end == r.start:
			parts = append(parts, strconv.Itoa(r.start))
		default:
			parts = append(parts, fmt.Sprintf("%d-%d", r.start, r.end))
		}
	}
	return strings.Join(parts, ",")
}

// databaseObjects lists the tables and views, sqlite's own left out, in the order they were created.
func databaseObjects(ctx context.Context, db *sql.DB) ([]dbObject, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := db.QueryContext(ctx, `select type, name from sqlite_schema where type in ('table', 'view') and name not like 'sqlite\_%' escape '\' order by rowid`)
	if err != nil {
		return nil, err
	}
	var objects []dbObject
	for rows.Next() {
		var o dbObject
		if err := rows.Scan(&o.kind, &o.name); err != nil {
			rows.Close()
			return nil, err
		}
		objects = append(objects, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range objects {
		o := &objects[i]
		columns, err := db.QueryContext(ctx, "select name, type, pk from pragma_table_info(?)", o.name)
		if err != nil {
			return nil, err
		}
		keys := map[int]string{}
		for columns.Next() {
			var name, kind string
			var pk int
			if err := columns.Scan(&name, &kind, &pk); err != nil {
				columns.Close()
				return nil, err
			}
			o.columns, o.types = append(o.columns, name), append(o.types, kind)
			if pk > 0 {
				keys[pk] = name
			}
		}
		columns.Close()
		for k := 1; k <= len(keys); k++ {
			o.primary = append(o.primary, keys[k])
		}
		if o.kind == "table" {
			var wr int
			if err := db.QueryRowContext(ctx, "select wr from pragma_table_list where name = ? and schema = 'main'", o.name).Scan(&wr); err == nil {
				o.noRowid = wr == 1
			}
		}
	}
	return objects, nil
}

func tableSize(ctx context.Context, db *sql.DB, name string) (int, error) {
	var total int
	err := db.QueryRowContext(ctx, "select count(*) from "+quoted(name)).Scan(&total)
	return total, err
}

// databaseOutline is a row per table and view: its row count and its columns with their declared types. Tables are counted first, since a
// view can take any time.
func databaseOutline(ctx context.Context, db *sql.DB, t *target, objects []dbObject) (*block, error) {
	head := "[" + t.display + "] SQLite database, read-only"
	if len(objects) == 0 {
		return noteBlock(head + ", no tables"), nil
	}
	counts := map[string]string{}
	all, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	for _, kind := range []string{"table", "view"} {
		for _, o := range objects {
			if o.kind != kind {
				continue
			}
			one, cancel := context.WithTimeout(all, countTimeout)
			total, err := tableSize(one, db, o.name)
			switch {
			case err == nil:
				counts[o.name] = plural(total, "row")
			case errors.Is(one.Err(), context.DeadlineExceeded):
				counts[o.name] = "rows not counted in time"
			default:
				counts[o.name] = "rows unknown"
			}
			cancel()
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}
	b := &block{head: head}
	for _, o := range objects {
		facts := []string{o.kind + " " + o.name, counts[o.name]}
		if o.noRowid {
			facts = append(facts, "without rowid")
		}
		columns := make([]string, len(o.columns))
		for i, name := range o.columns {
			columns[i] = strings.TrimSpace(name + " " + o.types[i])
		}
		b.rows = append(b.rows, blockRow{text: strings.Join(facts, ", ") + ": " + strings.Join(columns, ", ")})
	}
	b.finish = func(shown int) []string {
		var notes []string
		if shown < len(b.rows) {
			notes = append(notes, fmt.Sprintf("[%d more tables and views not shown]", len(b.rows)-shown))
		}
		return append(notes, fmt.Sprintf("[read %s:TABLE for its rows, %s:TABLE:-15 for the last 15, %s:SELECT ... for a query]", t.display, t.display, t.display))
	}
	return b, nil
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// databaseRowsOf is the rows of one table or view at the positions sel asks, in rowid order, primary key order for a table without rowid,
// and the view's own order for a view.
func databaseRowsOf(call context.Context, db *sql.DB, t *target, o *dbObject, sel selection) (*block, error) {
	ctx, cancel := context.WithTimeout(call, queryTimeout)
	defer cancel()
	failed := func(doing string, err error) (*block, error) {
		switch {
		case call.Err() != nil:
			return nil, call.Err()
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return noteBlock(fmt.Sprintf("[%s: %s %s: %s its rows ran past %s and was stopped; a query with a LIMIT may still read some, as %s:SELECT * FROM %s LIMIT 20]",
				t.display, o.kind, o.name, doing, queryTimeout, t.display, quoted(o.name))), nil
		}
		return noteBlock(fmt.Sprintf("[%s: %s %s: %s]", t.display, o.kind, o.name, err)), nil
	}
	total, err := tableSize(ctx, db, o.name)
	if err != nil {
		return failed("counting", err)
	}
	order, orderBy := "in rowid order", " order by rowid"
	switch {
	case o.kind == "view":
		order, orderBy = "in the view's order", ""
	case o.noRowid:
		keys := make([]string, len(o.primary))
		for i, k := range o.primary {
			keys[i] = quoted(k)
		}
		order, orderBy = "in primary key order", " order by "+strings.Join(keys, ", ")
	}
	heading := fmt.Sprintf("[%s] %s %s", t.display, o.kind, o.name)
	if total == 0 {
		return noteBlock(heading + ", no rows"), nil
	}
	// An open range runs to the last row rather than read's line count.
	sel.ranges = slices.Clone(sel.ranges)
	if sel.tail == 0 && sel.ranges == nil {
		sel.ranges = []lineRange{{1, total}}
	}
	for i := range sel.ranges {
		if sel.ranges[i].end == 0 {
			sel.ranges[i].end = max(total, sel.ranges[i].start)
		}
	}
	spans, err := selectLines(sel, total)
	if err != nil {
		return noteBlock(fmt.Sprintf("%s has %s; nothing at the positions asked", heading, plural(total, "row"))), nil
	}
	columns := make([]string, len(o.columns))
	for i, c := range o.columns {
		columns[i] = quoted(c)
	}
	query := atOnce("", columns, "from "+quoted(o.name)+orderBy+" limit ? offset ?")
	b := &block{rows: []blockRow{{text: strings.Join(o.columns, " | ")}}}
	var positions []int
	var unfetched []span2
	fetched := 0
	for _, span := range spans {
		end := min(span.end, span.start+databaseRows-fetched-1)
		if end < span.start {
			unfetched = append(unfetched, span)
			continue
		}
		if end < span.end {
			unfetched = append(unfetched, span2{end + 1, span.end})
		}
		rows, err := db.QueryContext(ctx, query, end-span.start+1, span.start-1)
		if err != nil {
			return failed("reading", err)
		}
		position := span.start
		for rows.Next() {
			text, err := scanRow(rows, len(o.columns))
			if err != nil {
				rows.Close()
				return failed("reading", err)
			}
			b.rows = append(b.rows, blockRow{text: text})
			positions = append(positions, position)
			position++
			fetched++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return failed("reading", err)
		}
	}
	shownSpans := func(count int) string {
		var parts []string
		for i := 0; i < count; {
			j := i
			for j+1 < count && positions[j+1] == positions[j]+1 {
				j++
			}
			parts = append(parts, spanText(positions[i], positions[j]))
			i = j + 1
		}
		return strings.Join(parts, ", ")
	}
	b.head = fmt.Sprintf("%s, rows %s of %d, %s", heading, shownSpans(len(positions)), total, order)
	b.finish = func(shown int) []string {
		// The first row is the columns' names.
		kept := max(0, shown-1)
		var left []span2
		for i := kept; i < len(positions); i++ {
			left = append(left, span2{positions[i], positions[i]})
		}
		left = append(left, unfetched...)
		slices.SortFunc(left, func(a, b span2) int { return a.start - b.start })
		var merged []span2
		for _, s := range left {
			if n := len(merged); n > 0 && merged[n-1].end+1 >= s.start {
				merged[n-1].end = max(merged[n-1].end, s.end)
			} else {
				merged = append(merged, s)
			}
		}
		left = merged
		if len(left) == 0 {
			return nil
		}
		var parts []string
		for _, s := range left {
			parts = append(parts, spanText(s.start, s.end))
		}
		return []string{fmt.Sprintf("[rows %s not shown; read %s:%s:%d+50 for more]", strings.Join(parts, ", "), t.display, o.name, left[0].start)}
	}
	return b, nil
}

func spanText(start, end int) string {
	if start == end {
		return strconv.Itoa(start)
	}
	return fmt.Sprintf("%d-%d", start, end)
}

// cellEscapes keep a value on its row and its columns apart.
var cellEscapes = strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\r", `\r`, "\t", `\t`, "|", `\|`)

// atOnce is a select of columns from rest, after the table expressions of with, that does all its work before it gives its first row. The driver stops a statement whose time is
// up only until then: a step to a later row that finds none, as in an endless view whose rows a condition passes over, would never end. A
// column's value comes as an expression, which has no declared type, so the driver never turns a DATETIME's text into a time, and a blob as
// its length, which cell shows.
func atOnce(with string, columns []string, rest string) string {
	values := make([]string, len(columns))
	for i, c := range columns {
		values[i] = fmt.Sprintf("case typeof(%s) when 'blob' then cast(length(%[1]s) as blob) else %[1]s end", c)
	}
	return "with " + with + "nib_query as materialized (select " + strings.Join(values, ", ") + " " + rest + ") select * from nib_query"
}

// cell is a value as a row shows it: NULL, a number, a blob's size, as atOnce gives it, or text escaped and cut to cellChars characters.
func cell(value any) string {
	switch v := value.(type) {
	case nil:
		return "NULL"
	case []byte:
		return fmt.Sprintf("<blob %s bytes>", v)
	case string:
		text := []rune(cellEscapes.Replace(v))
		if len(text) > cellChars {
			return fmt.Sprintf("%s... (+%d chars)", string(text[:cellChars]), len(text)-cellChars)
		}
		return string(text)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

// scanRow is the row rows stands at, its n values shown as cell shows them.
func scanRow(rows *sql.Rows, n int) (string, error) {
	cells := make([]any, n)
	pointers := make([]any, n)
	for i := range cells {
		pointers[i] = &cells[i]
	}
	if err := rows.Scan(pointers...); err != nil {
		return "", err
	}
	texts := make([]string, n)
	for i, v := range cells {
		texts[i] = cell(v)
	}
	return strings.Join(texts, " | "), nil
}

// databaseQueryBlock runs one statement on the read-only connection and shows its rows as a table read does, at most databaseRows of
// them; an error, a write included, is SQLite's own on one line.
func databaseQueryBlock(call context.Context, db *sql.DB, t *target, query string) (*block, error) {
	statement, more := oneStatement(query)
	if more {
		return noteBlock(fmt.Sprintf("[%s: read runs one statement; drop what follows its first ;]", t.display)), nil
	}
	ctx, cancel := context.WithTimeout(call, queryTimeout)
	defer cancel()
	failed := func(err error) (*block, error) {
		if call.Err() != nil {
			return nil, call.Err()
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return noteBlock(fmt.Sprintf("[%s: the query ran past %s and was stopped]", t.display, queryTimeout)), nil
		}
		return noteBlock(fmt.Sprintf("[%s: %s]", t.display, strings.Join(strings.Fields(err.Error()), " "))), nil
	}
	held, _ := queryWord(statement)
	if checked := checkPragma.FindStringSubmatch(statement); checked != nil {
		held, statement = true, "select * from pragma_"+checked[1]
		// A number is the most problems to give; the function would take it for a table's name.
		if _, err := strconv.Atoi(checked[2]); err == nil {
			statement += " limit " + checked[2]
		} else if checked[2] != "" {
			statement += "('" + strings.ReplaceAll(strings.Trim(checked[2], "'\"`[]"), "'", "''") + "')"
		}
	}
	var columns []string
	if held {
		var err error
		if columns, err = columnNames(ctx, db, statement); err != nil {
			return failed(err)
		}
	}
	// A statement without columns is a write, which the connection refuses with SQLite's own words.
	if held && len(columns) > 0 {
		names := make([]string, len(columns))
		for i := range columns {
			names[i] = fmt.Sprintf("c%d", i+1)
		}
		// The offset keeps SQLite from merging the statement into the select around it, where a value named three times is worked out as often.
		whole := fmt.Sprintf("nib_rows(%s) as not materialized (select * from (\n%s\n) limit %d offset 0), ", strings.Join(names, ", "), statement, databaseRows+1)
		statement = atOnce(whole, names, "from nib_rows")
	}
	rows, err := db.QueryContext(ctx, statement)
	if err != nil {
		return failed(err)
	}
	if columns == nil {
		if columns, err = rows.Columns(); err != nil {
			rows.Close()
			return failed(err)
		}
	}
	b := &block{rows: []blockRow{{text: strings.Join(columns, " | ")}}}
	fetched, capped := 0, false
	for rows.Next() {
		if fetched == databaseRows {
			capped = true
			break
		}
		text, err := scanRow(rows, len(columns))
		if err != nil {
			rows.Close()
			return failed(err)
		}
		b.rows = append(b.rows, blockRow{text: text})
		fetched++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return failed(err)
	}
	b.head = fmt.Sprintf("[%s] query, %s", t.display, plural(fetched, "row"))
	if capped {
		b.head = fmt.Sprintf("[%s] query, first %d rows; more follow, narrow it with LIMIT/OFFSET or WHERE", t.display, fetched)
	}
	b.finish = func(shown int) []string {
		// The first row is the columns' names.
		if kept := max(0, shown-1); kept < fetched {
			return []string{fmt.Sprintf("[rows %s not shown; narrow it with LIMIT/OFFSET or WHERE]", spanText(kept+1, fetched))}
		}
		return nil
	}
	return b, nil
}

// checkPragma are the pragmas that read whole tables, which a select from their table-valued function runs too, as a statement atOnce holds.
var checkPragma = regexp.MustCompile(`(?i)^\s*pragma\s+(foreign_key_check|integrity_check|quick_check)\s*(?:\(\s*([^()]*?)\s*\))?\s*$`)

// columnNames are the names of the columns statement gives, which it is prepared for but not run.
func columnNames(ctx context.Context, db *sql.DB, statement string) (names []string, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	err = conn.Raw(func(driver any) error {
		describer, ok := driver.(interface {
			ColumnInfo(query string) ([]sqlite.ColumnInfo, error)
		})
		if !ok {
			return errors.New("the SQLite driver describes no columns")
		}
		columns, err := describer.ColumnInfo(statement)
		for _, c := range columns {
			names = append(names, c.Name)
		}
		return err
	})
	return names, err
}

// oneStatement is query up to its first ; outside quotes and comments, and whether anything but space, comments and more ; follows it.
func oneStatement(query string) (string, bool) {
	end := statementEnd(query)
	if end == len(query) {
		return query, false
	}
	for rest := query[end+1:]; ; {
		rest = strings.TrimSpace(rest)
		switch {
		case rest == "":
			return query[:end], false
		case strings.HasPrefix(rest, ";"):
			rest = rest[1:]
		case strings.HasPrefix(rest, "--") || strings.HasPrefix(rest, "/*"):
			rest = rest[skipComment(rest, 0):]
		default:
			return query[:end], true
		}
	}
}

// statementEnd is where the first ; outside quotes and comments sits in query, or its length.
func statementEnd(query string) int {
	for i := 0; i < len(query); i++ {
		switch c := query[i]; {
		case c == ';':
			return i
		case c == '\'' || c == '"' || c == '`' || c == '[':
			closing := c
			if c == '[' {
				closing = ']'
			}
			// A doubled quote inside closes and opens again, which comes to the same.
			next := strings.IndexByte(query[i+1:], closing)
			if next < 0 {
				return len(query)
			}
			i += next + 1
		case strings.HasPrefix(query[i:], "--") || strings.HasPrefix(query[i:], "/*"):
			i = skipComment(query, i) - 1
		}
	}
	return len(query)
}

// skipComment is where the comment starting at i in text ends.
func skipComment(text string, i int) int {
	closing := "\n"
	if strings.HasPrefix(text[i:], "/*") {
		closing = "*/"
	}
	end := strings.Index(text[i+2:], closing)
	if end < 0 {
		return len(text)
	}
	return i + 2 + end + len(closing)
}
