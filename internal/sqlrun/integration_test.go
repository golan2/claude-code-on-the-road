package sqlrun

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// psqlDefaults are the connection settings TestScript_RealPsql uses for any
// PG* variable not already set, matching a local docker Postgres.
var psqlDefaults = map[string]string{
	"PGHOST":     "localhost",
	"PGUSER":     "postgres",
	"PGPASSWORD": "postgres",
	"PGDATABASE": "postgres",
}

// TestScript_RealPsql runs a BuildScript script through the real psql binary
// and parses its stdout, proving the markers and client variables behave as
// ParseOutput expects. It needs a reachable Postgres, so it only runs when
// CCOTR_PSQL_IT=1. Every query is read-only.
func TestScript_RealPsql(t *testing.T) {
	if os.Getenv("CCOTR_PSQL_IT") != "1" {
		t.Skip("set CCOTR_PSQL_IT=1 to run against a real psql and Postgres")
	}
	sqls := []string{
		"select 1 as a",
		"select * from ccotr_no_such_table",
		"select 2 as b",
		"select 3 as c;",
	}
	nonce := NewNonce()

	t.Run("when_one_sql_fails_then_ok_error_ok_ok", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "script.sql")
		if err := os.WriteFile(file, []byte(BuildScript(sqls, "csv", nonce, time.Minute)), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("psql", "-X", "-q", "-f", file)
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		for key, value := range psqlDefaults {
			if os.Getenv(key) == "" {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("psql: %v\nstderr:\n%s", err, stderr.String())
		}

		results, preamble := ParseOutput(stdout.String(), nonce, sqls)
		if preamble != "" {
			t.Fatalf("preamble = %q", preamble)
		}
		wantOutputs := []string{"a\n1\n", "", "b\n2\n", "c\n3\n"}
		for i, r := range results {
			if r.Output != wantOutputs[i] {
				t.Fatalf("results[%d].Output = %q, want %q", i, r.Output, wantOutputs[i])
			}
			if i == 1 {
				continue
			}
			if r.Status != StatusOK || r.RowCount == nil || *r.RowCount != 1 {
				t.Fatalf("results[%d] = %+v, want ok with rowCount 1", i, r)
			}
		}
		failed := results[1]
		if failed.Status != StatusError || failed.SQLState != "42P01" || !strings.Contains(failed.Error, "ccotr_no_such_table") {
			t.Fatalf("results[1] = %+v, want error 42P01 naming the table", failed)
		}
	})
}
