package sqlrun

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Result statuses, one per SQL entry.
const (
	StatusOK     = "ok"
	StatusError  = "error"
	StatusNotRun = "not_run"
)

// nonceBytes is how many random bytes NewNonce draws (two hex chars each).
const nonceBytes = 8

// stoppedEarlyMessage is the error of an entry psql began but never
// finished, e.g. because psql died or was killed by the timeout.
const stoppedEarlyMessage = "psql stopped before this SQL finished; see notes"

// NewNonce returns "CCOTR_" followed by 16 random hex characters. BuildScript
// prefixes every marker line with it, and ParseOutput only trusts lines that
// carry it, so table data (which cannot know the nonce) can never fake a
// marker.
func NewNonce() string {
	b := make([]byte, nonceBytes)
	// crypto/rand.Read never returns an error; it aborts the program instead.
	_, _ = rand.Read(b)
	return "CCOTR_" + hex.EncodeToString(b)
}

// BuildScript returns the psql script GoApp writes to a temp file and runs
// with psql -f. Every SQL entry is wrapped in BEGIN/END marker lines echoed
// to stdout, and END carries psql's client variables for that entry, so
// ParseOutput can attribute output and status to each entry from stdout alone.
func BuildScript(sqls []string, format, nonce string, statementTimeout time.Duration) string {
	var b strings.Builder
	// ON_ERROR_STOP off keeps running after a failed SQL, so one bad entry
	// does not hide the results of the ones after it.
	b.WriteString("\\set ON_ERROR_STOP off\n")
	// QUIET drops informational output (command tags, \pset confirmations),
	// so stdout carries only markers and query results.
	b.WriteString("\\set QUIET on\n")
	b.WriteString("\\pset pager off\n")
	b.WriteString(formatLines(format))
	// statement_timeout makes the server cancel a runaway query itself,
	// instead of relying only on GoApp killing psql.
	fmt.Fprintf(&b, "SET statement_timeout = %d;\n", statementTimeout.Milliseconds())
	for i, sql := range sqls {
		n := i + 1
		fmt.Fprintf(&b, "\\echo %s BEGIN %d\n", nonce, n)
		b.WriteString(sql)
		b.WriteString("\n")
		if needsTerminator(sql) {
			// Ends an entry that lacks a semicolon. It is only added when
			// needed: psql sends a lone ";" as an empty query, which resets
			// ERROR, SQLSTATE and ROW_COUNT and would hide the entry's status.
			b.WriteString(";\n")
		}
		// Status comes from psql's client variables, echoed to stdout right
		// after the entry, instead of from stderr, whose interleaving with
		// stdout is not reliable.
		fmt.Fprintf(&b, "\\echo %s END %d :ERROR :SQLSTATE :ROW_COUNT\n", nonce, n)
		b.WriteString("\\if :ERROR\n")
		fmt.Fprintf(&b, "\\echo %s ERRMSG %d :LAST_ERROR_MESSAGE\n", nonce, n)
		b.WriteString("\\endif\n")
	}
	return b.String()
}

// formatLines returns the \pset lines for an output format. json uses
// unaligned tuples-only output, so a query returning one jsonb value comes
// back as clean JSON with no header or footer around it.
func formatLines(format string) string {
	switch format {
	case "csv":
		return "\\pset format csv\n"
	case "json":
		return "\\pset format unaligned\n\\pset tuples_only on\n"
	default:
		return "\\pset format aligned\n\\pset footer off\n"
	}
}

// needsTerminator reports whether BuildScript must add a ";" line after sql:
// true unless the last line holding code (ignoring blank lines and "--"
// comments) ends with a semicolon. It is a plain text check, not a SQL
// parser, so a "--" inside a string literal just adds a terminator. That is
// the safe side: an extra ";" only costs the entry its status variables,
// while a missing one would merge the entry into the next.
func needsTerminator(sql string) bool {
	for _, line := range slices.Backward(strings.Split(sql, "\n")) {
		code, _, _ := strings.Cut(line, "--")
		code = strings.TrimSpace(code)
		if code != "" {
			return !strings.HasSuffix(code, ";")
		}
	}
	return true
}

// Result is the outcome of one SQL entry, as returned to PC. RowCount is set
// only for a successful entry whose ROW_COUNT was numeric. Bytes is the full
// size of the output, even when Output was truncated.
type Result struct {
	Index     int    `json:"index"`
	SQL       string `json:"sql"`
	Status    string `json:"status"`
	RowCount  *int   `json:"rowCount,omitempty"`
	SQLState  string `json:"sqlstate,omitempty"`
	Output    string `json:"output"`
	Error     string `json:"error,omitempty"`
	JQError   string `json:"jqError,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Bytes     int    `json:"bytes"`
}

// entryState collects what ParseOutput saw for one entry.
type entryState struct {
	begun, ended bool
	lines        []string
	endFields    []string
	errMsg       []string
	hasErrMsg    bool
}

// ParseOutput splits psql's stdout for a BuildScript script into one Result
// per entry of sqls. Only lines starting with "<nonce> BEGIN|END|ERRMSG <i>"
// are markers; lines between BEGIN i and END i are entry i's output. An entry
// that began but never ended is an error (psql stopped mid-way), and an entry
// that never began is not_run. Text before the first BEGIN is returned as
// preamble, since it can only come from the script's setup lines.
func ParseOutput(stdout, nonce string, sqls []string) (results []Result, preamble string) {
	marker := regexp.MustCompile(`^` + regexp.QuoteMeta(nonce) + ` (BEGIN|END|ERRMSG) (\d+)(?: (.*))?$`)
	entries := make([]entryState, len(sqls))
	var preambleLines []string
	current, errMsgOf := -1, -1
	seenBegin := false

	lines := strings.Split(stdout, "\n")
	// A final newline would otherwise yield one extra empty line.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for _, line := range lines {
		m := marker.FindStringSubmatch(line)
		idx := -1
		if m != nil {
			if n, err := strconv.Atoi(m[2]); err == nil && n >= 1 && n <= len(sqls) {
				idx = n - 1
			}
		}
		if idx < 0 {
			switch {
			case current >= 0:
				entries[current].lines = append(entries[current].lines, line)
			case errMsgOf >= 0:
				// LAST_ERROR_MESSAGE may span several lines.
				entries[errMsgOf].errMsg = append(entries[errMsgOf].errMsg, line)
			case !seenBegin:
				preambleLines = append(preambleLines, line)
			}
			continue
		}
		e := &entries[idx]
		current, errMsgOf = -1, -1
		switch m[1] {
		case "BEGIN":
			seenBegin = true
			*e = entryState{begun: true}
			current = idx
		case "END":
			e.ended = true
			e.endFields = strings.Fields(m[3])
		case "ERRMSG":
			e.hasErrMsg = true
			e.errMsg = []string{m[3]}
			errMsgOf = idx
		}
	}

	results = make([]Result, len(sqls))
	for i, sql := range sqls {
		results[i] = entries[i].result(i+1, sql)
	}
	return results, joinLines(preambleLines)
}

// result turns what was collected for one entry into its Result.
func (e *entryState) result(index int, sql string) Result {
	r := Result{Index: index, SQL: sql, Output: joinLines(e.lines)}
	r.Bytes = len(r.Output)
	switch {
	case !e.begun:
		r.Status = StatusNotRun
	case !e.ended:
		r.Status = StatusError
		r.Error = stoppedEarlyMessage
	default:
		// Padded so a short END line reads as missing fields, not a panic.
		fields := make([]string, 3)
		copy(fields, e.endFields)
		isError, sqlState, rowCount := fields[0], fields[1], fields[2]
		if isError == "false" {
			r.Status = StatusOK
			if n, err := strconv.Atoi(rowCount); err == nil {
				r.RowCount = &n
			}
			break
		}
		r.Status = StatusError
		r.SQLState = sqlState
		r.Error = fmt.Sprintf("failed with sqlstate %s", sqlState)
		if e.hasErrMsg {
			r.Error = strings.Join(e.errMsg, "\n")
		}
	}
	return r
}

// joinLines joins lines with "\n" and keeps a trailing newline when there is
// at least one line, so output reads the way psql printed it.
func joinLines(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

// Truncate fits the results' outputs into one budget of maxBytes, spent in
// result order. An output that does not fit is cut at a UTF-8 boundary and
// marked Truncated; once the budget is spent, every later non-empty output
// is cut to nothing. Bytes is left at the full size. It reports whether any
// output was cut, and the total full size of all outputs.
func Truncate(results []Result, maxBytes int) (truncated bool, totalBytes int) {
	budget := maxBytes
	for i := range results {
		r := &results[i]
		size := len(r.Output)
		totalBytes += size
		if size <= budget {
			budget -= size
			continue
		}
		cut := budget
		for cut > 0 && !utf8.RuneStart(r.Output[cut]) {
			cut--
		}
		r.Output = r.Output[:cut]
		r.Truncated = true
		truncated = true
		// Later outputs get nothing, so PC never sees a gap in the middle.
		budget = 0
	}
	return truncated, totalBytes
}
