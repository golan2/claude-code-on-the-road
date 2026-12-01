package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/sqlrun"
)

// sqlFixture is the test environment every sql-request test shares: a bin
// dir of fake executables (the two "scripts" GoApp invokes and a fake aws),
// the files they append their args/env to so tests can assert them, and a
// config pointing at it all.
type sqlFixture struct {
	binDir     string
	cfg        *config.Config
	prodRecord string
	stgRecord  string
	awsMarker  string // touch this file and the fake aws fails like a dead SSO session
}

// fakeScript is both the prod and the STG script: a sh script that finds the
// -f file in its args, extracts the BuildScript nonce, and replays the
// BEGIN/END/ERRMSG markers a real psql run would produce. The SQL text picks
// the behavior: FAIL makes that entry an error, SLEEP hangs past any
// timeout, SSO pretends to start an interactive login, and the EXIT* words
// exit like the real scripts' failure codes. Every invocation records its
// args and the env vars the tests care about.
const fakeScript = `#!/bin/sh
file=
prev=
for a in "$@"; do
  if [ "$prev" = "-f" ]; then file=$a; fi
  prev=$a
done
{
  echo "ARGS:$*"
  echo "ENV:LC_ALL=$LC_ALL|LANG=$LANG|PROD=$PROD_RDS_AWS_PROFILE|STG=$STG_RDS_AWS_PROFILE|AWS_PAGER=[$AWS_PAGER]"
} >> "RECORD_PATH"
content=$(cat "$file")
case "$content" in
  *SLEEP*) sleep 60; exit 0 ;;
  *SSO*) echo "aws sso login" >&2; sleep 60; exit 0 ;;
  *EXIT4*) echo "unknown database; ask the user which database name to use" >&2; exit 4 ;;
  *EXIT5MINT*) echo "could not mint a token for the database" >&2; exit 5 ;;
  *EXIT5LOGIN*) echo "password authentication failed for user app" >&2; exit 5 ;;
esac
nonce=$(grep -o 'CCOTR_[0-9a-f]*' "$file" | head -1)
n=$(grep -c "$nonce BEGIN" "$file")
i=1
while [ "$i" -le "$n" ]; do
  sql=$(awk -v n="$nonce" -v i="$i" '$2==n && $3=="BEGIN" && $4==i {f=1;next} $2==n && $3=="END" && $4==i {f=0} f' "$file")
  echo "$nonce BEGIN $i"
  case "$sql" in
    *FAIL*)
      echo "$nonce END $i true 42P01 0"
      echo "$nonce ERRMSG $i relation \"missing_table\" does not exist"
      ;;
    *)
      echo "{\"row\":$i}"
      echo "$nonce END $i false 00000 1"
      ;;
  esac
  i=$((i+1))
done
exit 0
`

// fakeAWS answers `aws sts get-caller-identity` successfully, unless the
// marker file exists — then it fails like an expired SSO session.
const fakeAWS = `#!/bin/sh
if [ -f "AWS_MARKER" ]; then
  echo "Error when retrieving token from sso: Token has expired" >&2
  exit 255
fi
echo '{"Account":"123456789"}'
exit 0
`

// newSQLFixture builds the fixture: fake executables in a private bin dir,
// and cfg whose sql section points at them. sql.path is the bin dir plus the
// system dirs the scripts' tools (sh, grep, awk, sleep) live in.
func newSQLFixture(t *testing.T) *sqlFixture {
	t.Helper()
	binDir := t.TempDir()
	fx := &sqlFixture{
		binDir:     binDir,
		prodRecord: filepath.Join(binDir, "prod_record"),
		stgRecord:  filepath.Join(binDir, "stg_record"),
		awsMarker:  filepath.Join(binDir, "aws_dead"),
	}
	writeExe := func(name, body string) string {
		t.Helper()
		path := filepath.Join(binDir, name)
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	fx.cfg = &config.Config{SQL: &config.SQLConfig{
		ProdScript:            writeExe("prod_psql.sh", strings.ReplaceAll(fakeScript, "RECORD_PATH", fx.prodRecord)),
		StgScript:             writeExe("stg_psql.sh", strings.ReplaceAll(fakeScript, "RECORD_PATH", fx.stgRecord)),
		ProdAwsProfile:        "prd-dev",
		StgAwsProfile:         "imu-stage",
		DefaultService:        "model-analysis-service",
		DefaultTimeoutMinutes: 1,
		DefaultMaxBytes:       50000,
		MaxBytesLimit:         1000000,
		MaxConcurrent:         2,
		JqPath:                "jq",
		Path:                  binDir + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin",
	}}
	writeExe("aws", strings.ReplaceAll(fakeAWS, "AWS_MARKER", fx.awsMarker))
	return fx
}

// runSQL writes ordinal_sql_request.json with body into a fresh session
// folder, runs processSQLRequest on it, and returns the parsed response.
func (fx *sqlFixture) runSQL(t *testing.T, cfg *config.Config, ordinal, body string) (string, *SQLResponse) {
	t.Helper()
	folder := t.TempDir()
	requestPath := filepath.Join(folder, ordinal+"_sql_request.json")
	if err := os.WriteFile(requestPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	processSQLRequest(cfg, folder, ordinal, requestPath)
	data, err := os.ReadFile(filepath.Join(folder, ordinal+"_sql_response.json"))
	if err != nil {
		t.Fatalf("no sql response written: %v", err)
	}
	var resp SQLResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		t.Fatal(err)
	}
	return folder, &resp
}

// record returns what the named record file captured so far.
func record(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func TestSQL_ProcessSQLRequest(t *testing.T) {
	fx := newSQLFixture(t)
	cfg := fx.cfg

	t.Run("when_prod_query_succeeds_then_ok_and_script_args_and_env_are_right", func(t *testing.T) {
		_, resp := fx.runSQL(t, cfg, "00010", `{"env":"prod","brief":"count open models","sql":"select 1"}`)
		if resp.Status != "ok" {
			t.Fatalf("Status = %q (%s), want ok", resp.Status, resp.Message)
		}
		if len(resp.Results) != 1 || resp.Results[0].Status != "ok" {
			t.Fatalf("Results = %+v, want one ok result", resp.Results)
		}
		rec := record(t, fx.prodRecord)
		if !strings.Contains(rec, "ARGS:model-analysis-service -X -q -f ") {
			t.Errorf("record = %q, want service then -X -q -f", rec)
		}
		for _, forbidden := range []string{"--write", "--profile", "--approved-by-user", "--username"} {
			if strings.Contains(rec, forbidden) {
				t.Errorf("record = %q, must never contain %s", rec, forbidden)
			}
		}
		if !strings.Contains(rec, "LC_ALL=C") || !strings.Contains(rec, "LANG=C") || !strings.Contains(rec, "PROD=prd-dev") {
			t.Errorf("record = %q, want LC_ALL=C, LANG=C and PROD_RDS_AWS_PROFILE=prd-dev", rec)
		}
	})

	t.Run("when_stg_then_dbarg_is_env_service_with_underscores", func(t *testing.T) {
		_, resp := fx.runSQL(t, cfg, "00011", `{"env":"stg","service":"model-analysis-service","brief":"check stg rows","sql":"select 1"}`)
		if resp.Status != "ok" {
			t.Fatalf("Status = %q (%s), want ok", resp.Status, resp.Message)
		}
		if resp.Database != "stg_model_analysis_service" {
			t.Errorf("Database = %q, want stg_model_analysis_service", resp.Database)
		}
		rec := record(t, fx.stgRecord)
		if !strings.Contains(rec, "ARGS:stg_model_analysis_service -X -q -f ") {
			t.Errorf("stg record = %q, want the resolved db name as first arg", rec)
		}
		if !strings.Contains(rec, "STG=imu-stage") {
			t.Errorf("stg record = %q, want STG_RDS_AWS_PROFILE=imu-stage", rec)
		}
	})

	t.Run("when_one_of_many_sqls_fails_then_partial_with_per_result_status", func(t *testing.T) {
		_, resp := fx.runSQL(t, cfg, "00012", `{"env":"prod","brief":"mixed batch","sqls":["select 1","FAIL query","select 3"]}`)
		if resp.Status != "partial" || resp.Message != "1 of 3 SQLs failed" {
			t.Fatalf("Status = %q %q, want partial \"1 of 3 SQLs failed\"", resp.Status, resp.Message)
		}
		if len(resp.Results) != 3 {
			t.Fatalf("Results = %+v, want 3", resp.Results)
		}
		if resp.Results[0].Status != "ok" || resp.Results[2].Status != "ok" {
			t.Errorf("results 0 and 2 = %+v / %+v, want ok", resp.Results[0], resp.Results[2])
		}
		failed := resp.Results[1]
		if failed.Status != "error" || failed.SQLState != "42P01" || !strings.Contains(failed.Error, "missing_table") {
			t.Errorf("failed result = %+v, want error 42P01 with the errmsg", failed)
		}
	})

	t.Run("when_all_sqls_fail_then_error", func(t *testing.T) {
		_, resp := fx.runSQL(t, cfg, "00013", `{"env":"prod","brief":"two bad queries","sqls":["FAIL a","FAIL b"]}`)
		if resp.Status != "error" || resp.Message != "all 2 SQLs failed" {
			t.Fatalf("Status = %q %q, want error \"all 2 SQLs failed\"", resp.Status, resp.Message)
		}
	})

	t.Run("when_prod_script_exits_4_then_error_with_script_stderr", func(t *testing.T) {
		_, resp := fx.runSQL(t, cfg, "00014", `{"env":"prod","brief":"bad db name","sql":"EXIT4"}`)
		if resp.Status != "error" || resp.ExitCode != 4 {
			t.Fatalf("Status = %q exit %d, want error exit 4", resp.Status, resp.ExitCode)
		}
		if !strings.Contains(resp.Message, "ask the user") {
			t.Errorf("Message = %q, want the script's stderr", resp.Message)
		}
	})

	t.Run("when_prod_script_exits_5_with_mint_error_then_login_needed", func(t *testing.T) {
		_, resp := fx.runSQL(t, cfg, "00015", `{"env":"prod","brief":"mint fails","sql":"EXIT5MINT"}`)
		if resp.Status != "login_needed" {
			t.Fatalf("Status = %q (%s), want login_needed", resp.Status, resp.Message)
		}
	})

	t.Run("when_prod_script_exits_5_with_login_error_then_login_failed", func(t *testing.T) {
		_, resp := fx.runSQL(t, cfg, "00016", `{"env":"prod","brief":"login refused","sql":"EXIT5LOGIN"}`)
		if resp.Status != "login_failed" {
			t.Fatalf("Status = %q (%s), want login_failed", resp.Status, resp.Message)
		}
	})

	t.Run("when_stg_sso_precheck_fails_then_login_needed_and_script_never_ran", func(t *testing.T) {
		if err := os.WriteFile(fx.awsMarker, []byte("dead"), 0o644); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(fx.awsMarker)
		before := record(t, fx.stgRecord)
		_, resp := fx.runSQL(t, cfg, "00017", `{"env":"stg","brief":"stg while sso dead","sql":"select 1"}`)
		if resp.Status != "login_needed" {
			t.Fatalf("Status = %q (%s), want login_needed", resp.Status, resp.Message)
		}
		if !strings.Contains(resp.Message, "aws sso login --profile imu-stage") {
			t.Errorf("Message = %q, want the sso login hint for imu-stage", resp.Message)
		}
		if after := record(t, fx.stgRecord); after != before {
			t.Error("stg script ran despite the failed SSO pre-check")
		}
	})

	t.Run("when_aws_is_not_in_sql_path_then_error_and_script_never_ran", func(t *testing.T) {
		sqlConfig := *cfg.SQL
		sqlConfig.Path = t.TempDir()
		missingAWSConfig := &config.Config{SQL: &sqlConfig}
		before := record(t, fx.stgRecord)
		_, resp := fx.runSQL(t, missingAWSConfig, "00026", `{"env":"stg","brief":"missing aws executable","sql":"select 1"}`)
		if resp.Status != "error" {
			t.Fatalf("Status = %q (%s), want error", resp.Status, resp.Message)
		}
		if want := `aws not found in sql.path ("` + sqlConfig.Path + `")`; resp.Message != want {
			t.Errorf("Message = %q, want %q", resp.Message, want)
		}
		if after := record(t, fx.stgRecord); after != before {
			t.Error("stg script ran despite aws being absent from sql.path")
		}
	})

	t.Run("when_stderr_shows_sso_login_then_login_needed_quickly", func(t *testing.T) {
		start := time.Now()
		_, resp := fx.runSQL(t, cfg, "00018", `{"env":"prod","brief":"sso mid run","sql":"SSO"}`)
		if resp.Status != "login_needed" {
			t.Fatalf("Status = %q (%s), want login_needed", resp.Status, resp.Message)
		}
		if elapsed := time.Since(start); elapsed > 20*time.Second {
			t.Errorf("took %v, want the stderr watch to kill it fast", elapsed)
		}
	})

	t.Run("when_run_exceeds_timeout_then_timeout", func(t *testing.T) {
		originalGrace := sqlGrace
		sqlGrace = 200 * time.Millisecond
		t.Cleanup(func() { sqlGrace = originalGrace })
		_, resp := fx.runSQL(t, cfg, "00019", `{"env":"prod","brief":"slow query","sql":"SLEEP","timeout":0.01}`)
		if resp.Status != "timeout" {
			t.Fatalf("Status = %q (%s), want timeout", resp.Status, resp.Message)
		}
		if resp.ExitCode != -1 {
			t.Errorf("ExitCode = %d, want -1", resp.ExitCode)
		}
	})

	t.Run("when_cancel_request_exists_before_start_then_cancelled_and_script_never_ran", func(t *testing.T) {
		folder := t.TempDir()
		requestPath := filepath.Join(folder, "00020_sql_request.json")
		if err := os.WriteFile(requestPath, []byte(`{"env":"prod","brief":"cancel me","sql":"select 1"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "00020_cancel_request.json"), []byte(`{"brief":"stop"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		before := record(t, fx.prodRecord)
		processSQLRequest(cfg, folder, "00020", requestPath)
		data, err := os.ReadFile(filepath.Join(folder, "00020_sql_response.json"))
		if err != nil {
			t.Fatal(err)
		}
		var resp SQLResponse
		if err := json.Unmarshal(data, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Status != "cancelled" || resp.Message != "cancelled before it started" {
			t.Errorf("resp = %+v, want cancelled \"cancelled before it started\"", resp)
		}
		if after := record(t, fx.prodRecord); after != before {
			t.Error("script ran despite the pre-start cancel")
		}
	})

	t.Run("when_output_exceeds_maxbytes_then_truncated_with_totalbytes", func(t *testing.T) {
		_, resp := fx.runSQL(t, cfg, "00021", `{"env":"prod","brief":"big output","sql":"select 1","maxBytes":4}`)
		if !resp.Truncated {
			t.Fatalf("Truncated = false, want true (resp %+v)", resp)
		}
		if resp.TotalBytes <= 4 {
			t.Errorf("TotalBytes = %d, want the full size", resp.TotalBytes)
		}
	})

	t.Run("when_jq_with_format_json_then_filter_applied", func(t *testing.T) {
		if _, err := sqlrun.ResolveJQ("jq", "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"); err != nil {
			t.Skipf("jq not available: %v", err)
		}
		_, resp := fx.runSQL(t, cfg, "00022", `{"env":"prod","brief":"jq filter","sql":"select json","format":"json","jq":".row"}`)
		if resp.Status != "ok" {
			t.Fatalf("Status = %q (%s), want ok", resp.Status, resp.Message)
		}
		if strings.TrimSpace(resp.Results[0].Output) != "1" {
			t.Errorf("Output = %q, want jq's .row result 1", resp.Results[0].Output)
		}
	})

	t.Run("when_jq_with_format_table_then_normalize_error", func(t *testing.T) {
		_, resp := fx.runSQL(t, cfg, "00023", `{"env":"prod","brief":"bad combo","sql":"select 1","format":"table","jq":"."}`)
		if resp.Status != "error" || !strings.Contains(resp.Message, `"jq" needs format "json"`) {
			t.Errorf("resp = %+v, want the Normalize jq/format error", resp)
		}
	})

	t.Run("when_sql_not_configured_then_error", func(t *testing.T) {
		_, resp := fx.runSQL(t, &config.Config{}, "00024", `{"env":"prod","brief":"no sql section","sql":"select 1"}`)
		if resp.Status != "error" || resp.Message != "sql is not configured in config.json" {
			t.Errorf("resp = %+v, want the not-configured error", resp)
		}
	})

	t.Run("when_script_launches_then_pid_file_written", func(t *testing.T) {
		folder, _ := fx.runSQL(t, cfg, "00025", `{"env":"prod","brief":"pid file","sql":"select 1"}`)
		if _, err := os.Stat(filepath.Join(folder, "00025_pid.json")); err != nil {
			t.Errorf("no pid file written: %v", err)
		}
	})
}

func TestSQLRunner_PollSQL(t *testing.T) {
	fx := newSQLFixture(t)
	cfg := fx.cfg
	cfg.SQL.MaxConcurrent = 1
	runner := newSQLRunner(cfg)
	folder := t.TempDir()

	t.Run("when_slot_is_taken_then_request_stays_pending_until_released", func(t *testing.T) {
		requestPath := filepath.Join(folder, "00030_sql_request.json")
		if err := os.WriteFile(requestPath, []byte(`{"env":"prod","brief":"waits for a slot","sql":"select 1"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		runner.slots <- struct{}{} // pretend another sql request holds the only slot
		runner.pollSQL(cfg, folder)
		responsePath := filepath.Join(folder, "00030_sql_response.json")
		if _, err := os.Stat(responsePath); err == nil {
			t.Fatal("response written while no slot was free")
		}
		<-runner.slots
		runner.pollSQL(cfg, folder)
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(responsePath); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("request was not dispatched after the slot was released")
			}
			time.Sleep(20 * time.Millisecond)
		}
	})

	t.Run("when_only_slot_holds_running_request_then_second_poll_neither_logs_waiting_nor_restarts_it", func(t *testing.T) {
		fx := newSQLFixture(t)
		fx.cfg.SQL.MaxConcurrent = 1
		folder := t.TempDir()
		stopPath := filepath.Join(fx.binDir, "stop")
		requestBody := `{"env":"prod","brief":"running across poll ticks","sql":"SLEEP"}`
		blockingScript := strings.ReplaceAll(fakeScript, "RECORD_PATH", fx.prodRecord)
		blockingScript = strings.Replace(blockingScript, "*SLEEP*) sleep 60; exit 0 ;;", `*SLEEP*) while [ ! -f "`+stopPath+`" ]; do sleep 0.02; done ;;`, 1)
		if err := os.WriteFile(fx.cfg.SQL.ProdScript, []byte(blockingScript), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "00031_sql_request.json"), []byte(requestBody), 0o644); err != nil {
			t.Fatal(err)
		}
		runner := newSQLRunner(fx.cfg)
		stopAndWait := func() {
			if err := os.WriteFile(stopPath, nil, 0o644); err != nil {
				t.Error(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				runner.inFlight.mu.Lock()
				running := len(runner.inFlight.processing) != 0
				runner.inFlight.mu.Unlock()
				if !running {
					return
				}
				if time.Now().After(deadline) {
					t.Error("request did not finish after the stop file was written")
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		t.Cleanup(stopAndWait)
		runner.pollSQL(fx.cfg, folder)
		deadline := time.Now().Add(10 * time.Second)
		for !strings.Contains(record(t, fx.prodRecord), "ARGS:") {
			if time.Now().After(deadline) {
				t.Fatal("script did not start")
			}
			time.Sleep(20 * time.Millisecond)
		}
		logPath := filepath.Join(t.TempDir(), "poll.log")
		logFile, err := os.Create(logPath)
		if err != nil {
			t.Fatal(err)
		}
		defer logFile.Close()
		previousOutput := log.Writer()
		log.SetOutput(logFile)
		runner.pollSQL(fx.cfg, folder)
		log.SetOutput(previousOutput)
		if output := record(t, logPath); strings.Contains(output, "waiting for a free sql slot") {
			t.Errorf("second poll logged a running request as waiting: %s", output)
		}
		stopAndWait()
		if count := strings.Count(record(t, fx.prodRecord), "ARGS:"); count != 1 {
			t.Errorf("script invocation count = %d, want 1", count)
		}
		if !fileExists(filepath.Join(folder, "00031_sql_response.json")) {
			t.Error("request finished without writing a response")
		}
	})
}

func TestSQL_CancelClaudeCode(t *testing.T) {
	folder := t.TempDir()

	t.Run("when_sql_request_is_still_waiting_for_a_slot_then_success", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(folder, "00040_sql_request.json"), []byte(`{"env":"prod","brief":"queued","sql":"select 1"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		resp := cancelClaudeCode(folder, "00040")
		if resp.Status != "success" || !strings.Contains(resp.Message, "had not started") {
			t.Errorf("resp = %+v, want success \"had not started; it will not run\"", resp)
		}
	})

	t.Run("when_sql_response_exists_then_already_finished", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(folder, "00040_sql_response.json"), []byte(`{"status":"ok"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		resp := cancelClaudeCode(folder, "00040")
		if resp.Status != "error" || resp.Message != "request already finished" {
			t.Errorf("resp = %+v, want error \"request already finished\"", resp)
		}
	})
}
