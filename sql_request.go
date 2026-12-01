package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/response"
	"github.com/golan2/claude-code-on-the-road/internal/session"
	"github.com/golan2/claude-code-on-the-road/internal/shellexec"
	"github.com/golan2/claude-code-on-the-road/internal/sqlrun"
)

// sqlGrace is added to the request timeout for the wall-clock limit on the
// script process; the script's server-side statement_timeout normally ends a
// slow query first, so this grace is the process-level backstop around it.
var sqlGrace = 30 * time.Second

// ssoPreCheckTimeout bounds the `aws sts get-caller-identity` run that proves
// the STG AWS SSO session is still alive before the STG script is started.
const ssoPreCheckTimeout = 15 * time.Second

// jqApplyTimeout bounds each jq run ApplyJQ performs on a result's output.
const jqApplyTimeout = 30 * time.Second

// notesMaxBytes caps the Notes a sql response carries (preamble + stderr).
const notesMaxBytes = 4000

// sqlRunner dispatches pending NNNNN_sql_request.json files. Sql requests
// bypass the per-session Claude Code lock entirely, like exec requests: a
// sql run is not a prompt and must be able to run while a Claude Code
// request is in flight in the same folder. slots bounds how many run at
// once (nil = no cap, used when the sql section is absent and every request
// just gets the "not configured" answer); a request that finds no free slot
// is left pending — it is picked up on a later poll tick, so it waits
// rather than being rejected. inFlight provides the "already dispatched,
// still running" de-duplication PendingSQLRequests itself can't, exactly as
// for exec and config requests.
type sqlRunner struct {
	slots    chan struct{}
	inFlight *inFlightKeyed
	// mu guards waiting, the set of folder:ordinal keys that already logged
	// "waiting for a free sql slot", so a request stuck behind full slots
	// logs once instead of once per poll tick.
	mu      sync.Mutex
	waiting map[string]bool
}

func newSQLRunner(cfg *config.Config) *sqlRunner {
	r := &sqlRunner{inFlight: &inFlightKeyed{processing: make(map[string]bool)}, waiting: make(map[string]bool)}
	if cfg.SQL != nil {
		r.slots = make(chan struct{}, cfg.SQL.MaxConcurrent)
	}
	return r
}

// pollSQL dispatches each pending sql request in folder to its own
// goroutine, keyed by (folder, ordinal) like every other keyed request type.
// Called once per folder per poll tick, outside the per-session lock. A
// request whose slot is unavailable stays pending and is retried on the next
// tick; it logs the wait only the first time.
func (r *sqlRunner) pollSQL(cfg *config.Config, folder string) {
	pending, err := session.PendingSQLRequests(folder)
	if err != nil {
		log.Printf("ERROR: %v", err)
		return
	}
	for _, req := range pending {
		key := execConfigKey(folder, req.Ordinal)
		if !r.inFlight.tryMark(key) {
			continue
		}
		if r.slots != nil {
			select {
			case r.slots <- struct{}{}:
			default:
				r.inFlight.unmark(key)
				r.mu.Lock()
				if !r.waiting[key] {
					r.waiting[key] = true
					log.Printf("[%s][%s_sql][INFO] - waiting for a free sql slot (maxConcurrent %d)\n", filepath.Base(folder), req.Ordinal, cfg.SQL.MaxConcurrent)
				}
				r.mu.Unlock()
				continue
			}
		}
		r.mu.Lock()
		delete(r.waiting, key)
		r.mu.Unlock()
		go func(folder, ordinal, path string) {
			defer recoverPanic(fmt.Sprintf("processSQLRequest[%s][sql_%s]", filepath.Base(folder), ordinal))
			defer r.inFlight.unmark(key)
			defer func() {
				if r.slots != nil {
					<-r.slots
				}
			}()
			processSQLRequest(cfg, folder, ordinal, path)
		}(folder, req.Ordinal, req.Path)
	}
}

// SQLResponse is the NNNNN_sql_response.json payload. Status uses the same
// lowercase words as the Frontegg actions; Results is never null so PC can
// always range over it. Database is the STG database the SQL ran against
// (STG only — on PROD the script resolves the database itself).
type SQLResponse struct {
	Status     string          `json:"status"` // ok|partial|error|login_needed|login_failed|timeout|cancelled
	Message    string          `json:"message,omitempty"`
	Env        string          `json:"env"`
	Service    string          `json:"service"`
	Database   string          `json:"database,omitempty"` // STG only
	Format     string          `json:"format"`
	Results    []sqlrun.Result `json:"results"`
	Notes      string          `json:"notes,omitempty"`
	ExitCode   int             `json:"exitCode"`
	Truncated  bool            `json:"truncated"`
	TotalBytes int             `json:"totalBytes"`
	DurationMs int64           `json:"durationMs"`
}

// processSQLRequest answers one NNNNN_sql_request.json: normalize it, run
// the SQL through the env's script, and write NNNNN_sql_response.json. Every
// early failure still writes a response, so PC is never left waiting on an
// answer that can't come.
func processSQLRequest(cfg *config.Config, folder, ordinal, requestPath string) {
	sessionName := filepath.Base(folder)
	start := time.Now()

	data, err := os.ReadFile(requestPath)
	if err != nil {
		writeSQLResponse(requestPath, ordinal, sessionName, "", start, &SQLResponse{
			Status: "error", Message: fmt.Sprintf("failed to read sql request file: %v", err), ExitCode: -1,
		})
		return
	}
	payload, err := sqlrun.ParsePayload(data)
	if err != nil {
		writeSQLResponse(requestPath, ordinal, sessionName, "", start, &SQLResponse{
			Status: "error", Message: err.Error(), ExitCode: -1,
		})
		return
	}
	brief := payload.Brief
	if cfg.SQL == nil {
		writeSQLResponse(requestPath, ordinal, sessionName, brief, start, &SQLResponse{
			Status: "error", Message: "sql is not configured in config.json", ExitCode: -1,
		})
		return
	}
	req, err := payload.Normalize(cfg.SQL)
	if err != nil {
		writeSQLResponse(requestPath, ordinal, sessionName, brief, start, &SQLResponse{
			Status: "error", Message: err.Error(), ExitCode: -1,
		})
		return
	}
	resp := &SQLResponse{
		Status:   "error",
		Env:      req.Env,
		Service:  req.Service,
		Format:   req.Format,
		Results:  []sqlrun.Result{},
		ExitCode: -1, // -1 until the script runs and reports its own code
	}
	if !req.Prod {
		resp.Database = req.DBArg
	}

	cancelPath := filepath.Join(folder, ordinal+"_cancel_request.json")
	if _, err := os.Stat(cancelPath); err == nil {
		resp.Status = "cancelled"
		resp.Message = "cancelled before it started"
		writeSQLResponse(requestPath, ordinal, sessionName, brief, start, resp)
		return
	}

	// jq is resolved before anything touches a database, so a missing jq
	// fails fast instead of after the SQL has already run.
	jqBin := ""
	if req.JQ != "" {
		jqBin, err = sqlrun.ResolveJQ(cfg.SQL.JqPath, cfg.SQL.Path)
		if err != nil {
			resp.Message = err.Error()
			writeSQLResponse(requestPath, ordinal, sessionName, brief, start, resp)
			return
		}
	}

	timeout, err := effectiveTimeout(cfg.SQL.DefaultTimeoutMinutes, payload.Timeout)
	if err != nil {
		resp.Message = err.Error()
		writeSQLResponse(requestPath, ordinal, sessionName, brief, start, resp)
		return
	}
	log.Printf("[%s][%s_sql][REQ] env %q service %q %d sqls%s%s\n", sessionName, ordinal, req.Env, req.Service, len(req.SQLs), briefSuffix(brief), timeoutTag(timeout, cfg.SQL.DefaultTimeoutMinutes))

	env := sqlChildEnv(cfg.SQL, req.Prod)
	profile := cfg.SQL.StgAwsProfile
	if req.Prod {
		profile = cfg.SQL.ProdAwsProfile
	}

	// The STG script falls back to an interactive `aws sso login` when the
	// SSO session is dead, which would hang forever, so the session is
	// verified here before the script is ever started.
	if !req.Prod {
		if msg, status := sqlSTGSSOPrecheck(cfg.SQL, env); status != "ok" {
			resp.Status = status
			resp.Message = msg
			writeSQLResponse(requestPath, ordinal, sessionName, brief, start, resp)
			return
		}
	}

	// The script file lives outside the Drive folder: it holds PC's SQL and
	// is a build artifact, never something PC should sync or read back.
	nonce := sqlrun.NewNonce()
	tmp, err := os.CreateTemp("", "ccotr-sql-*.sql")
	if err != nil {
		resp.Message = fmt.Sprintf("failed to create temp sql file: %v", err)
		writeSQLResponse(requestPath, ordinal, sessionName, brief, start, resp)
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.WriteString(sqlrun.BuildScript(req.SQLs, req.Format, nonce, timeout)); err != nil {
		tmp.Close()
		resp.Message = fmt.Sprintf("failed to write temp sql file: %v", err)
		writeSQLResponse(requestPath, ordinal, sessionName, brief, start, resp)
		return
	}
	if err := tmp.Close(); err != nil {
		resp.Message = fmt.Sprintf("failed to write temp sql file: %v", err)
		writeSQLResponse(requestPath, ordinal, sessionName, brief, start, resp)
		return
	}

	scriptPath := cfg.SQL.StgScript
	if req.Prod {
		scriptPath = cfg.SQL.ProdScript
	}
	res, err := shellexec.InvokeArgs(shellexec.ArgsParams{
		Path:    scriptPath,
		Args:    []string{req.DBArg, "-X", "-q", "-f", tmpPath},
		Env:     env,
		Timeout: timeout + sqlGrace,
		OnLaunched: func(pid int) {
			if err := writePidFile(session.PidPathFor(folder, ordinal), pid); err != nil {
				log.Printf("ERROR: %v", err)
			}
			// A cancel that landed between the pre-start check and the
			// launch still wins: kill the group at once rather than let a
			// cancelled query run to completion.
			if _, err := os.Stat(cancelPath); err == nil {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		},
		StderrWatch: sqlStderrWatch,
	})
	if err != nil {
		resp.Message = fmt.Sprintf("failed to start sql script: %v", err)
		writeSQLResponse(requestPath, ordinal, sessionName, brief, start, resp)
		return
	}
	resp.ExitCode = res.ExitCode

	results, preamble := sqlrun.ParseOutput(res.Stdout, nonce, req.SQLs)
	resp.Results = results
	resp.Notes = sqlNotes(preamble, res.Stderr)

	switch {
	case res.Killed:
		// The stderr watch killed it: the script tried to open an SSO login.
		resp.Status = "login_needed"
		resp.Message = ssoLoginMessage(profile, res.Stderr)
	case res.TimedOut:
		resp.Status = "timeout"
		resp.Message = fmt.Sprintf("timed out after %v", timeout)
	case res.Signaled && fileExists(cancelPath):
		resp.Status = "cancelled"
		resp.Message = "cancelled"
	case req.Prod && res.ExitCode == 1:
		resp.Message = "prod script usage error: " + stderrTail(res.Stderr)
	case req.Prod && res.ExitCode == 4:
		// The dbname did not resolve; the script's stderr tells what to ask
		// the user, so it is the message.
		resp.Message = stderrTail(res.Stderr)
	case req.Prod && res.ExitCode == 5:
		if strings.Contains(res.Stderr, "could not mint a token") {
			resp.Status = "login_needed"
			resp.Message = stderrTail(res.Stderr)
		} else {
			// The DB login itself was refused.
			resp.Status = "login_failed"
			resp.Message = "database login refused: " + stderrTail(res.Stderr)
		}
	case req.Prod && res.ExitCode == 6:
		resp.Message = "prod script error: " + stderrTail(res.Stderr)
	case res.ExitCode == 2 && !anySQLOk(results):
		// psql could not connect at all (e.g. the database does not exist),
		// so no entry ever ran.
		resp.Message = stderrTail(res.Stderr)
	default:
		resp.Status, resp.Message = sqlResultsStatus(results)
	}

	// jq runs only when the run produced results; a jq failure can turn an
	// ok response into partial/error, so the status is recomputed from the
	// results after it. Statuses that did not come from the results
	// (timeout, cancelled, the login statuses) are left alone — recomputing
	// them from results would clobber the real outcome.
	if req.JQ != "" && len(results) > 0 && (resp.Status == "ok" || resp.Status == "partial" || resp.Status == "error") {
		sqlrun.ApplyJQ(jqBin, req.JQ, results, jqApplyTimeout)
		resp.Status, resp.Message = sqlResultsStatus(results)
	}

	resp.Truncated, resp.TotalBytes = sqlrun.Truncate(results, req.MaxBytes)
	writeSQLResponse(requestPath, ordinal, sessionName, brief, start, resp)
}

// sqlChildEnv builds the script process's environment explicitly. The Mac
// user's environment is never inherited wholesale: psql follows the locale
// and would answer in Hebrew, so LC_ALL/LANG are pinned to C, PATH comes
// from sql.path, and AWS_PAGER is emptied so aws never pages its output.
// The only credential-affecting variable is the env's AWS profile.
func sqlChildEnv(sql *config.SQLConfig, prod bool) []string {
	env := []string{
		"LC_ALL=C",
		"LANG=C",
		"PATH=" + sql.Path,
		"HOME=" + os.Getenv("HOME"),
		"USER=" + os.Getenv("USER"),
		"TMPDIR=" + os.Getenv("TMPDIR"),
		"AWS_PAGER=",
	}
	if prod {
		return append(env, "PROD_RDS_AWS_PROFILE="+sql.ProdAwsProfile)
	}
	return append(env, "STG_RDS_AWS_PROFILE="+sql.StgAwsProfile)
}

// sqlSTGSSOPrecheck runs `aws sts get-caller-identity` with the STG profile
// in the same restricted env the script gets, proving the SSO session is
// alive before the script starts. Missing or unlaunchable aws is a config
// error; a failed or timed-out check reports login_needed instead. Status
// is ok only when the check exits 0.
func sqlSTGSSOPrecheck(sql *config.SQLConfig, env []string) (message, status string) {
	awsBin, found := sqlrun.ResolveInPath("aws", sql.Path)
	if !found {
		return fmt.Sprintf("aws not found in sql.path (%q)", sql.Path), "error"
	}
	res, err := shellexec.InvokeArgs(shellexec.ArgsParams{
		Path:    awsBin,
		Args:    []string{"sts", "get-caller-identity", "--profile", sql.StgAwsProfile},
		Env:     env,
		Timeout: ssoPreCheckTimeout,
	})
	if err != nil {
		return fmt.Sprintf("failed to start aws SSO precheck: %v", err), "error"
	}
	if res.TimedOut || res.Killed || res.ExitCode != 0 {
		return ssoLoginMessage(sql.StgAwsProfile, res.Stderr), "login_needed"
	}
	return "", "ok"
}

// sqlStderrWatch is the StderrWatch for a sql script run: it kills the
// process group the moment the script starts an interactive SSO login,
// which cannot ever complete without a human and would otherwise sit there
// until the timeout.
func sqlStderrWatch(line string) bool {
	l := strings.ToLower(line)
	return strings.Contains(l, "aws sso login") ||
		strings.Contains(l, "attempting to automatically open the sso authorization page") ||
		strings.Contains(l, "device.sso") ||
		strings.Contains(l, "browser will not be automatically opened")
}

// ssoLoginMessage builds the login_needed message for a dead AWS SSO
// session, pointing at the one command only Izik can run — GoApp can't log
// in for him. The first stderr line is appended when there is one, since it
// usually names the real cause.
func ssoLoginMessage(profile, stderr string) string {
	msg := fmt.Sprintf("AWS SSO session for profile %s is missing or expired; Izik must run: aws sso login --profile %s", profile, profile)
	if line := firstStderrLine(stderr); line != "" {
		msg += ": " + line
	}
	return msg
}

// firstStderrLine returns the first non-empty stderr line, trimmed.
func firstStderrLine(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return s
		}
	}
	return ""
}

// stderrTail returns stderr trimmed for a response message.
func stderrTail(stderr string) string {
	return strings.TrimSpace(stderr)
}

// anySQLOk reports whether at least one result came back ok.
func anySQLOk(results []sqlrun.Result) bool {
	for _, r := range results {
		if r.Status == sqlrun.StatusOK {
			return true
		}
	}
	return false
}

// sqlResultsStatus computes the top-level status from the per-entry
// results: ok when all succeeded, error when none did, partial in between.
func sqlResultsStatus(results []sqlrun.Result) (status, message string) {
	failed := 0
	for _, r := range results {
		if r.Status != sqlrun.StatusOK {
			failed++
		}
	}
	switch {
	case failed == 0:
		return "ok", ""
	case failed == len(results):
		return "error", fmt.Sprintf("all %d SQLs failed", len(results))
	default:
		return "partial", fmt.Sprintf("%d of %d SQLs failed", failed, len(results))
	}
}

// sqlNotes joins the preamble and stderr into the response's Notes, capped
// at notesMaxBytes so a noisy script can't bloat the file.
func sqlNotes(preamble, stderr string) string {
	notes := preamble
	if s := strings.TrimRight(stderr, "\n"); s != "" {
		if notes != "" {
			notes += "\n"
		}
		notes += s + "\n"
	}
	if len(notes) > notesMaxBytes {
		notes = notes[:notesMaxBytes]
	}
	return notes
}

// fileExists reports whether path exists.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// writeSQLResponse writes resp through response.Write (so it also carries
// the folder warning) and logs the single RES line every request ends with.
// Any status other than ok and partial is logged as an error, matching the
// convention the other request types follow.
func writeSQLResponse(requestPath, ordinal, sessionName, brief string, start time.Time, resp *SQLResponse) {
	if resp.Results == nil {
		resp.Results = []sqlrun.Result{}
	}
	resp.DurationMs = time.Since(start).Milliseconds()
	if err := response.Write(session.SQLResponsePathFor(requestPath), resp); err != nil {
		log.Printf("ERROR: %v", err)
	}
	suffix := briefSuffix(brief)
	if resp.Status == "ok" || resp.Status == "partial" {
		log.Printf("[%s][%s_sql][RES] [%s] %d sqls%s\n", sessionName, ordinal, resp.Status, len(resp.Results), suffix)
	} else {
		log.Printf("ERROR: [%s][%s_sql][RES] [%s] %d sqls%s\n", sessionName, ordinal, resp.Status, len(resp.Results), suffix)
	}
}
