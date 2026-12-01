package sqlrun

import (
	"strings"
	"testing"
	"time"
)

// jqSearchPath is where ResolveJQ looks for the real jq these tests need; it
// covers the Homebrew and system locations without consulting the test
// process's own PATH.
const jqSearchPath = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"

// realJQ resolves the real jq binary or skips the test, so machines without
// jq simply don't run the jq-dependent cases.
func realJQ(t *testing.T) string {
	t.Helper()
	bin, err := ResolveJQ("jq", jqSearchPath)
	if err != nil {
		t.Skipf("jq not available: %v", err)
	}
	return bin
}

func TestJQ_ApplyJQ(t *testing.T) {
	jq := realJQ(t)
	okResults := func(output string) []Result {
		return []Result{{Index: 1, SQL: "select 1", Status: StatusOK, Output: output, Bytes: len(output)}}
	}

	t.Run("when_filter_matches_then_output_is_replaced", func(t *testing.T) {
		results := okResults(`{"a":1,"b":2}` + "\n")
		ApplyJQ(jq, ".a", results, 30*time.Second)
		r := results[0]
		if r.Status != StatusOK {
			t.Fatalf("Status = %q (JQError %q), want ok", r.Status, r.JQError)
		}
		if strings.TrimSpace(r.Output) != "1" {
			t.Errorf("Output = %q, want 1", r.Output)
		}
		if r.Bytes != len(r.Output) {
			t.Errorf("Bytes = %d, want %d", r.Bytes, len(r.Output))
		}
	})

	t.Run("when_filter_is_bad_then_error_with_jq_stderr", func(t *testing.T) {
		results := okResults(`{"a":1}` + "\n")
		ApplyJQ(jq, ".[", results, 30*time.Second)
		r := results[0]
		if r.Status != StatusError || r.Error != "jq failed" {
			t.Fatalf("result = %+v, want error \"jq failed\"", r)
		}
		if r.JQError == "" {
			t.Error("JQError is empty, want jq's stderr")
		}
		if !strings.Contains(r.Output, `"a":1`) {
			t.Errorf("Output = %q, want the raw SQL output kept", r.Output)
		}
	})

	t.Run("when_result_is_not_ok_then_untouched", func(t *testing.T) {
		results := []Result{{Index: 1, SQL: "select x", Status: StatusError, Output: "", Error: "failed with sqlstate 42P01", Bytes: 0}}
		ApplyJQ(jq, ".", results, 30*time.Second)
		r := results[0]
		if r.Status != StatusError || r.Error != "failed with sqlstate 42P01" || r.JQError != "" {
			t.Errorf("result = %+v, want it untouched", r)
		}
	})
}

func TestJQ_ResolveJQ(t *testing.T) {
	t.Run("when_bare_name_is_on_sql_path_then_resolved", func(t *testing.T) {
		bin, err := ResolveJQ("jq", jqSearchPath)
		if err != nil {
			t.Skipf("jq not available: %v", err)
		}
		if !strings.HasSuffix(bin, "/jq") {
			t.Errorf("ResolveJQ = %q, want a path ending in /jq", bin)
		}
	})

	t.Run("when_not_found_then_error_names_jqpath_and_path", func(t *testing.T) {
		_, err := ResolveJQ("no-such-jq-binary", "/usr/bin:/bin")
		if err == nil || !strings.Contains(err.Error(), `jq not found (sql.jqPath "no-such-jq-binary" in sql.path)`) {
			t.Errorf("err = %v, want the jq-not-found message", err)
		}
	})
}
