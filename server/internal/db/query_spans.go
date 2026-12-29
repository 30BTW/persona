package db

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

// A statement inside a traced request is a span (telemetry.DBQuery, #38442) with its operation and its first table,
// read from the statement only for a traced one (once it ended; a batch's when it starts); the statement and its
// parameters never leave. The pool's tracer (poolTracer) starts and ends them: one span per Exec, Query or QueryRow,
// one per batch (SendBatch) and one per CopyFrom (#38629). Waiting for a guarded pool's connection is a span too
// (guardedPool.acquire).

// spanStart starts a statement's span under ctx's span when that one is being recorded (telemetry.DBQuery); end is
// nil when it is not.
type spanStart func(ctx context.Context) (_ context.Context, end func(operation, table string, rows int64, failed bool))

// queryEndKey holds a traced query's statement and its span's end, from the tracer's start to its end.
type queryEndKey struct{}

type queryEnd struct {
	sql string
	end func(operation, table string, rows int64, failed bool)
}

// startQuerySpan is ctx with sql's span started, when ctx is in a traced request.
func startQuerySpan(ctx context.Context, start spanStart, sql string) context.Context {
	ctx, end := start(ctx)
	if end == nil {
		return ctx
	}
	return context.WithValue(ctx, queryEndKey{}, &queryEnd{sql: sql, end: end})
}

// endQuerySpan ends the span startQuerySpan started in ctx, if it did.
func endQuerySpan(ctx context.Context, data pgx.TraceQueryEndData) {
	q, ok := ctx.Value(queryEndKey{}).(*queryEnd)
	if !ok {
		return
	}
	operation, table := queryShape(q.sql)
	q.end(operation, table, data.CommandTag.RowsAffected(), data.Err != nil)
}

// batchEndKey holds a traced batch's span from the tracer's batch start to its end.
type batchEndKey struct{}

// batchSpan is a batch's one span: what its statements share, the rows they returned or changed so far, whether one
// failed, and its end. pgx can end a batch twice (one that fails before it is sent ends in SendBatch and again in
// Close): the second end is ignored.
type batchSpan struct {
	operation, table string
	rows             int64
	failed           bool
	ended            bool
	end              func(operation, table string, rows int64, failed bool)
}

// batchShape is the operation and first table a batch's statements share: "other" and "unknown" once two statements
// differ, and when there is none. Each distinct statement is read once, and none after both are given up.
func batchShape(stmts []string) (operation, table string) {
	if len(stmts) == 0 {
		return "other", "unknown"
	}
	operation, table = queryShape(stmts[0])
	read := map[string]bool{stmts[0]: true}
	for _, sql := range stmts[1:] {
		if operation == "other" && table == "unknown" {
			break
		}
		if read[sql] {
			continue
		}
		read[sql] = true
		o, t := queryShape(sql)
		if o != operation {
			operation = "other"
		}
		if t != table {
			table = "unknown"
		}
	}
	return operation, table
}

// startBatchSpan is ctx with the span of batch started, when ctx is in a traced request. Its shape is read from the
// statements queued, not the ones answered: a pipelined batch (pgx's default) does not report a failed Exec.
func startBatchSpan(ctx context.Context, start spanStart, batch *pgx.Batch) context.Context {
	ctx, end := start(ctx)
	if end == nil {
		return ctx
	}
	var stmts []string
	if batch != nil {
		stmts = make([]string, len(batch.QueuedQueries))
		for i, q := range batch.QueuedQueries {
			stmts[i] = q.SQL
		}
	}
	b := &batchSpan{end: end}
	b.operation, b.table = batchShape(stmts)
	return context.WithValue(ctx, batchEndKey{}, b)
}

// noteBatchQuery adds what one of the batch's statements returned or changed to its span, if it has one.
func noteBatchQuery(ctx context.Context, data pgx.TraceBatchQueryData) {
	if b, ok := ctx.Value(batchEndKey{}).(*batchSpan); ok {
		b.rows += data.CommandTag.RowsAffected()
		b.failed = b.failed || data.Err != nil
	}
}

// endBatchSpan ends the span startBatchSpan started in ctx, if it did and it is not ended yet.
func endBatchSpan(ctx context.Context, data pgx.TraceBatchEndData) {
	b, ok := ctx.Value(batchEndKey{}).(*batchSpan)
	if !ok || b.ended {
		return
	}
	b.ended = true
	b.end(b.operation, b.table, b.rows, b.failed || data.Err != nil)
}

// copyEndKey holds a traced CopyFrom's table and its span's end. pgx leaves a CopyFrom whose target it could not
// describe without an end: that span is never ended, so never exported.
type copyEndKey struct{}

type copyEnd struct {
	table string
	end   func(operation, table string, rows int64, failed bool)
}

// startCopySpan is ctx with the span of a CopyFrom into name started, when ctx is in a traced request. COPY FROM adds
// rows, so its operation is insert; its table is name's last part when that is a plain name, else "unknown".
func startCopySpan(ctx context.Context, start spanStart, name pgx.Identifier) context.Context {
	ctx, end := start(ctx)
	if end == nil {
		return ctx
	}
	table := "unknown"
	if len(name) > 0 {
		if t, ok := plainTable(strings.ToLower(name[len(name)-1])); ok {
			table = t
		}
	}
	return context.WithValue(ctx, copyEndKey{}, &copyEnd{table: table, end: end})
}

// endCopySpan ends the span startCopySpan started in ctx, if it did.
func endCopySpan(ctx context.Context, data pgx.TraceCopyFromEndData) {
	if c, ok := ctx.Value(copyEndKey{}).(*copyEnd); ok {
		c.end("insert", c.table, data.CommandTag.RowsAffected(), data.Err != nil)
	}
}

// queryShape is a statement's operation (its first keyword, ignoring leading "(", or "other") and its first table: the
// first plain name after FROM, INTO, UPDATE, JOIN, LOCK [TABLE], TRUNCATE [TABLE], COPY, or DDL TABLE, skipping
// ONLY/LATERAL qualifiers and FROM inside EXTRACT/TRIM/SUBSTRING/OVERLAY/DISTINCT FROM, without its schema, lowercase;
// "unknown" when there is none. Quoted strings and comments are skipped, so a literal never comes out.
func queryShape(sql string) (string, string) {
	words := sqlWords(sql)
	opIdx := 0
	for opIdx < len(words) && words[opIdx] == "(" {
		opIdx++
	}
	if opIdx >= len(words) {
		return "other", "unknown"
	}
	first := words[opIdx]
	operation := "other"
	switch first {
	case "select", "insert", "update", "delete", "with",
		"begin", "commit", "rollback", "savepoint", "set", "lock", "truncate", "copy", "pragma":
		operation = first
	case "release":
		if opIdx+1 < len(words) && words[opIdx+1] == "savepoint" {
			operation = "savepoint"
		}
	}
	if first == "create" || first == "alter" || first == "drop" {
		// Only step across table-DDL header modifiers so CREATE VIEW/INDEX/FUNCTION/POLICY never misreads a
		// later "table" column or parameter name as CREATE TABLE.
		for i := opIdx + 1; i+1 < len(words); i++ {
			switch words[i] {
			case "or", "replace", "global", "local", "temp", "temporary", "unlogged", "foreign":
				continue
			case "table":
				j := i + 1
				if j < len(words) && words[j] == "if" {
					j++
					if j < len(words) && words[j] == "not" {
						j++
					}
					if j < len(words) && words[j] == "exists" {
						j++
					}
				}
				if j < len(words) && words[j] == "only" {
					j++
				}
				if j < len(words) {
					if table, ok := plainTable(words[j]); ok {
						return operation, table
					}
				}
			}
			break
		}
	}
	for i := opIdx; i < len(words)-1; i++ {
		w := words[i]
		switch w {
		case "extract", "trim", "substring", "overlay":
			// SQL expressions like EXTRACT(EPOCH FROM now() - ts) carry a FROM that names no table.
			if words[i+1] == "(" {
				i = skipBalancedParens(words, i+1)
			}
		case "from":
			if i > opIdx && words[i-1] == "distinct" {
				continue
			}
			if table, ok := tableAfter(words, i+1); ok {
				return operation, table
			}
		case "into", "update", "join":
			if table, ok := tableAfter(words, i+1); ok {
				return operation, table
			}
		case "lock", "truncate":
			if i != opIdx {
				continue
			}
			j := i + 1
			if j < len(words) && words[j] == "table" {
				j++
			}
			if table, ok := tableAfter(words, j); ok {
				return operation, table
			}
		case "copy":
			if i != opIdx {
				continue
			}
			if words[i+1] == "(" {
				continue // COPY (SELECT ... FROM t) TO STDOUT
			}
			if table, ok := plainTable(words[i+1]); ok {
				return operation, table
			}
			return operation, "unknown" // do not fall through to FROM STDIN / FROM PROGRAM
		}
	}
	return operation, "unknown"
}

// skipBalancedParens advances past the "(" at open to its matching ")" (or the end of words).
func skipBalancedParens(words []string, open int) int {
	depth := 0
	for i := open; i < len(words); i++ {
		switch words[i] {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(words) - 1
}

// tableAfter returns the plain table name starting at words[j], skipping optional ONLY and LATERAL modifiers.
func tableAfter(words []string, j int) (string, bool) {
	for j < len(words) && (words[j] == "only" || words[j] == "lateral") {
		j++
	}
	if j >= len(words) {
		return "", false
	}
	return plainTable(words[j])
}

// sqlWords are sql's words, lowercase, outside quoted strings ('…', E'…' with its backslash escapes, $$…$$ and
// $tag$…$tag$) and comments (including nested PostgreSQL /* … */): runs of letters, digits, '_', '.' and '"' (so a
// schema-qualified or quoted name is one word), and "(" and ")" on their own (so FROM (SELECT …) names no table and
// EXTRACT(… FROM …) can be skipped); every other character ends a word and is dropped. A string or comment left open
// ends the words there.
func sqlWords(sql string) []string {
	var words []string
	start := -1
	flush := func(i int) {
		if start >= 0 {
			words = append(words, strings.ToLower(sql[start:i]))
			start = -1
		}
	}
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case c == '\'':
			escapes := start >= 0 && i-start == 1 && (sql[start] == 'e' || sql[start] == 'E') // E'…': backslash escapes
			if escapes {
				start = -1 // the E is the string's prefix, not a word
			}
			flush(i)
			for i++; i < len(sql); i++ {
				if escapes && sql[i] == '\\' {
					i++
					continue
				}
				if sql[i] != '\'' {
					continue
				}
				if i+1 < len(sql) && sql[i+1] == '\'' { // '' is a quote inside the string
					i++
					continue
				}
				break
			}
			if i >= len(sql) {
				return words
			}
		case c == '$' && dollarTag(sql[i:]) != "":
			flush(i)
			tag := dollarTag(sql[i:])
			end := strings.Index(sql[i+len(tag):], tag)
			if end < 0 {
				return words
			}
			i += len(tag) + end + len(tag) - 1
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-':
			flush(i)
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			flush(i)
			depth := 1
			for i += 2; i < len(sql) && depth > 0; i++ {
				if sql[i] == '/' && i+1 < len(sql) && sql[i+1] == '*' {
					depth++
					i++
				} else if sql[i] == '*' && i+1 < len(sql) && sql[i+1] == '/' {
					depth--
					i++
				}
			}
			if depth > 0 {
				return words
			}
			i-- // loop increments i
		case c == '_' || c == '.' || c == '"' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			if start < 0 {
				start = i
			}
		default:
			flush(i)
			if c == '(' {
				words = append(words, "(")
			} else if c == ')' {
				words = append(words, ")")
			}
		}
	}
	flush(len(sql))
	return words
}

// plainTable is word as a table's name: its last dotted part without quotes, when that is a plain lowercase name of
// at most 63 characters starting with a letter.
func plainTable(word string) (string, bool) {
	if i := strings.LastIndexByte(word, '.'); i >= 0 {
		word = word[i+1:]
	}
	if strings.HasPrefix(word, `"`) || strings.HasSuffix(word, `"`) {
		if len(word) < 2 || !strings.HasPrefix(word, `"`) || !strings.HasSuffix(word, `"`) {
			return "", false
		}
		word = word[1 : len(word)-1]
	}
	if word == "" || len(word) > 63 || word[0] < 'a' || word[0] > 'z' {
		return "", false
	}
	for i := 0; i < len(word); i++ {
		if c := word[i]; c != '_' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return "", false
		}
	}
	return word, true
}

// dollarTag is the dollar quote s starts with ("$$", "$tag$"); "" when it starts none (a parameter such as $1).
func dollarTag(s string) string {
	for i := 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == '$':
			return s[:i+1]
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 1 && c >= '0' && c <= '9':
		default:
			return ""
		}
	}
	return ""
}
