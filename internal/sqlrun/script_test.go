package sqlrun

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// testNonce is a fixed nonce, so golden scripts and fake psql output are
// stable.
const testNonce = "CCOTR_0123456789abcdef"

// assertResults fails t unless got equals want, printing both as JSON so
// RowCount shows its value rather than a pointer.
func assertResults(t *testing.T, got, want []Result) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	gotJSON, _ := json.MarshalIndent(got, "", "  ")
	wantJSON, _ := json.MarshalIndent(want, "", "  ")
	t.Fatalf("results =\n%s\nwant\n%s", gotJSON, wantJSON)
}

func TestScript_NewNonce(t *testing.T) {
	t.Run("when_called_then_prefix_and_16_hex_chars", func(t *testing.T) {
		nonce := NewNonce()
		if !regexp.MustCompile(`^CCOTR_[0-9a-f]{16}$`).MatchString(nonce) {
			t.Fatalf("nonce = %q", nonce)
		}
	})

	t.Run("when_called_twice_then_different", func(t *testing.T) {
		if a, b := NewNonce(), NewNonce(); a == b {
			t.Fatalf("both nonces = %q", a)
		}
	})
}

func TestScript_BuildScript(t *testing.T) {
	// statementTimeout is rendered as 180000 ms in every golden script below.
	const statementTimeout = 3 * time.Minute

	t.Run("when_format_is_table_and_sql_lacks_semicolon_then_terminator_is_added", func(t *testing.T) {
		const want = `\set ON_ERROR_STOP off
\set QUIET on
\pset pager off
\pset format aligned
\pset footer off
SET statement_timeout = 180000;
\echo CCOTR_0123456789abcdef BEGIN 1
select 1 as a
;
\echo CCOTR_0123456789abcdef END 1 :ERROR :SQLSTATE :ROW_COUNT
\if :ERROR
\echo CCOTR_0123456789abcdef ERRMSG 1 :LAST_ERROR_MESSAGE
\endif
`
		if got := BuildScript([]string{"select 1 as a"}, "table", testNonce, statementTimeout); got != want {
			t.Fatalf("script =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("when_format_is_csv_and_sql_has_semicolon_then_no_terminator", func(t *testing.T) {
		const want = `\set ON_ERROR_STOP off
\set QUIET on
\pset pager off
\pset format csv
SET statement_timeout = 180000;
\echo CCOTR_0123456789abcdef BEGIN 1
select 1 as a;
\echo CCOTR_0123456789abcdef END 1 :ERROR :SQLSTATE :ROW_COUNT
\if :ERROR
\echo CCOTR_0123456789abcdef ERRMSG 1 :LAST_ERROR_MESSAGE
\endif
`
		if got := BuildScript([]string{"select 1 as a;"}, "csv", testNonce, statementTimeout); got != want {
			t.Fatalf("script =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("when_format_is_json_then_unaligned_tuples_only", func(t *testing.T) {
		const want = `\set ON_ERROR_STOP off
\set QUIET on
\pset pager off
\pset format unaligned
\pset tuples_only on
SET statement_timeout = 180000;
\echo CCOTR_0123456789abcdef BEGIN 1
select '{}'::jsonb
;
\echo CCOTR_0123456789abcdef END 1 :ERROR :SQLSTATE :ROW_COUNT
\if :ERROR
\echo CCOTR_0123456789abcdef ERRMSG 1 :LAST_ERROR_MESSAGE
\endif
`
		if got := BuildScript([]string{"select '{}'::jsonb"}, "json", testNonce, statementTimeout); got != want {
			t.Fatalf("script =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("when_several_sqls_then_markers_are_numbered_from_one", func(t *testing.T) {
		got := BuildScript([]string{"select 1", "select 2"}, "table", testNonce, statementTimeout)
		if !strings.Contains(got, testNonce+" BEGIN 1\nselect 1\n") || !strings.Contains(got, testNonce+" BEGIN 2\nselect 2\n") {
			t.Fatalf("script =\n%s", got)
		}
	})
}

func TestScript_needsTerminator(t *testing.T) {
	t.Run("when_sql_lacks_semicolon_then_true", func(t *testing.T) {
		if !needsTerminator("select 1") {
			t.Fatal("needsTerminator = false")
		}
	})

	t.Run("when_sql_ends_with_semicolon_and_whitespace_then_false", func(t *testing.T) {
		if needsTerminator("select 1;  \n\n") {
			t.Fatal("needsTerminator = true")
		}
	})

	t.Run("when_semicolon_is_followed_by_comment_lines_then_false", func(t *testing.T) {
		if needsTerminator("select 1; -- note\n-- done\n") {
			t.Fatal("needsTerminator = true")
		}
	})

	t.Run("when_semicolon_is_inside_trailing_comment_then_true", func(t *testing.T) {
		if !needsTerminator("select 1 -- done;") {
			t.Fatal("needsTerminator = false")
		}
	})
}

func TestScript_ParseOutput(t *testing.T) {
	sqls := []string{"select 1", "select 2", "select 3"}
	// begin, end and errmsg build the marker lines psql echoes for the
	// script BuildScript writes.
	begin := func(i int) string { return fmt.Sprintf("%s BEGIN %d\n", testNonce, i) }
	end := func(i int, isError bool, sqlState, rowCount string) string {
		return fmt.Sprintf("%s END %d %t %s %s\n", testNonce, i, isError, sqlState, rowCount)
	}
	errmsg := func(i int, msg string) string { return fmt.Sprintf("%s ERRMSG %d %s\n", testNonce, i, msg) }
	// ok is the Result of a successful entry with the given output and row count.
	ok := func(i int, output string, rowCount int) Result {
		return Result{Index: i, SQL: sqls[i-1], Status: StatusOK, RowCount: intPtr(rowCount), Output: output, Bytes: len(output)}
	}

	t.Run("when_all_sqls_succeed_then_outputs_and_row_counts", func(t *testing.T) {
		stdout := begin(1) + "a\n1\n" + end(1, false, "00000", "1") +
			begin(2) + "b\n2\n2\n" + end(2, false, "00000", "2") +
			begin(3) + "c\n3\n" + end(3, false, "00000", "1")
		results, preamble := ParseOutput(stdout, testNonce, sqls)
		assertResults(t, results, []Result{ok(1, "a\n1\n", 1), ok(2, "b\n2\n2\n", 2), ok(3, "c\n3\n", 1)})
		if preamble != "" {
			t.Fatalf("preamble = %q", preamble)
		}
	})

	t.Run("when_middle_sql_fails_with_errmsg_then_error_message_and_others_ok", func(t *testing.T) {
		const message = `relation "nope" does not exist`
		stdout := begin(1) + "a\n1\n" + end(1, false, "00000", "1") +
			begin(2) + end(2, true, "42P01", "0") + errmsg(2, message) +
			begin(3) + "c\n3\n" + end(3, false, "00000", "1")
		results, _ := ParseOutput(stdout, testNonce, sqls)
		assertResults(t, results, []Result{
			ok(1, "a\n1\n", 1),
			{Index: 2, SQL: sqls[1], Status: StatusError, SQLState: "42P01", Error: message},
			ok(3, "c\n3\n", 1),
		})
	})

	t.Run("when_errmsg_spans_several_lines_then_error_keeps_them_all", func(t *testing.T) {
		stdout := begin(1) + end(1, true, "XX000", "0") + errmsg(1, "first line") + "second line\n"
		results, _ := ParseOutput(stdout, testNonce, sqls[:1])
		if results[0].Error != "first line\nsecond line" || results[0].Output != "" {
			t.Fatalf("result = %+v", results[0])
		}
	})

	t.Run("when_end_reports_error_without_errmsg_then_error_names_sqlstate", func(t *testing.T) {
		stdout := begin(1) + end(1, true, "57014", "0")
		results, _ := ParseOutput(stdout, testNonce, sqls[:1])
		assertResults(t, results, []Result{
			{Index: 1, SQL: sqls[0], Status: StatusError, SQLState: "57014", Error: "failed with sqlstate 57014"},
		})
	})

	t.Run("when_sql_begins_without_end_then_error_and_later_sqls_not_run", func(t *testing.T) {
		stdout := begin(1) + "a\n1\n" + end(1, false, "00000", "1") + begin(2) + "partial\n"
		results, _ := ParseOutput(stdout, testNonce, sqls)
		assertResults(t, results, []Result{
			ok(1, "a\n1\n", 1),
			{Index: 2, SQL: sqls[1], Status: StatusError, Error: stoppedEarlyMessage, Output: "partial\n", Bytes: len("partial\n")},
			{Index: 3, SQL: sqls[2], Status: StatusNotRun},
		})
	})

	t.Run("when_stdout_is_empty_then_every_sql_is_not_run", func(t *testing.T) {
		results, preamble := ParseOutput("", testNonce, sqls)
		assertResults(t, results, []Result{
			{Index: 1, SQL: sqls[0], Status: StatusNotRun},
			{Index: 2, SQL: sqls[1], Status: StatusNotRun},
			{Index: 3, SQL: sqls[2], Status: StatusNotRun},
		})
		if preamble != "" {
			t.Fatalf("preamble = %q", preamble)
		}
	})

	t.Run("when_data_line_contains_BEGIN_without_the_nonce_then_it_is_output", func(t *testing.T) {
		const output = "BEGIN 2\nCCOTR_ffffffffffffffff END 1 true 42P01 0\n"
		stdout := begin(1) + output + end(1, false, "00000", "2")
		results, _ := ParseOutput(stdout, testNonce, sqls[:1])
		assertResults(t, results, []Result{ok(1, output, 2)})
	})

	t.Run("when_query_returns_no_output_then_empty_output_and_zero_bytes", func(t *testing.T) {
		stdout := begin(1) + end(1, false, "00000", "0")
		results, _ := ParseOutput(stdout, testNonce, sqls[:1])
		assertResults(t, results, []Result{ok(1, "", 0)})
	})

	t.Run("when_row_count_is_not_numeric_then_row_count_is_unset", func(t *testing.T) {
		stdout := begin(1) + end(1, false, "00000", ":ROW_COUNT")
		results, _ := ParseOutput(stdout, testNonce, sqls[:1])
		assertResults(t, results, []Result{{Index: 1, SQL: sqls[0], Status: StatusOK}})
	})

	t.Run("when_text_precedes_first_begin_then_it_is_the_preamble", func(t *testing.T) {
		stdout := "Timing is on.\nsomething else\n" + begin(1) + "a\n1\n" + end(1, false, "00000", "1")
		results, preamble := ParseOutput(stdout, testNonce, sqls[:1])
		assertResults(t, results, []Result{ok(1, "a\n1\n", 1)})
		if preamble != "Timing is on.\nsomething else\n" {
			t.Fatalf("preamble = %q", preamble)
		}
	})
}

func TestScript_Truncate(t *testing.T) {
	// results builds one Result per output, with Bytes at the full size the
	// way ParseOutput sets it.
	results := func(outputs ...string) []Result {
		rs := make([]Result, len(outputs))
		for i, out := range outputs {
			rs[i] = Result{Index: i + 1, Status: StatusOK, Output: out, Bytes: len(out)}
		}
		return rs
	}

	t.Run("when_outputs_fit_the_budget_then_unchanged", func(t *testing.T) {
		rs := results("aaa", "bb")
		truncated, total := Truncate(rs, 5)
		if truncated || total != 5 {
			t.Fatalf("truncated = %v, total = %d", truncated, total)
		}
		assertResults(t, rs, results("aaa", "bb"))
	})

	t.Run("when_cut_falls_inside_a_multibyte_rune_then_cut_before_it", func(t *testing.T) {
		// "ab€" is 5 bytes: the euro sign takes bytes 2 to 4, so a 3-byte
		// budget lands inside it and only "ab" is kept.
		const output = "ab€"
		rs := results(output)
		truncated, total := Truncate(rs, 3)
		if !truncated || total != len(output) {
			t.Fatalf("truncated = %v, total = %d", truncated, total)
		}
		if rs[0].Output != "ab" || !rs[0].Truncated || rs[0].Bytes != len(output) {
			t.Fatalf("result = %+v", rs[0])
		}
	})

	t.Run("when_budget_is_spent_then_later_outputs_are_emptied", func(t *testing.T) {
		rs := results("aaaa", "bbbb", "", "cc")
		truncated, total := Truncate(rs, 6)
		if !truncated || total != 10 {
			t.Fatalf("truncated = %v, total = %d", truncated, total)
		}
		want := results("aaaa", "bbbb", "", "cc")
		want[1].Output, want[1].Truncated = "bb", true
		want[3].Output, want[3].Truncated = "", true
		assertResults(t, rs, want)
	})
}
