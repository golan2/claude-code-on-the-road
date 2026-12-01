package sqlrun

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/shellexec"
)

// ResolveJQ turns sql.jqPath into the jq binary to run. A jqPath containing
// "/" is already a path and is used as is, provided it exists and is
// executable; anything else is a bare name, looked up in the ":"-separated
// pathList (sql.path — never the process's own PATH, which is the Mac user's
// and may hold a different jq or none at all).
func ResolveJQ(jqPath, pathList string) (string, error) {
	if strings.Contains(jqPath, "/") {
		if err := checkJQExecutable(jqPath); err != nil {
			return "", err
		}
		return jqPath, nil
	}
	if path, ok := ResolveInPath(jqPath, pathList); ok {
		return path, nil
	}
	return "", fmt.Errorf("jq not found (sql.jqPath %q in sql.path)", jqPath)
}

// ResolveInPath finds the first executable file named name in the
// ":"-separated pathList, reporting the full path and whether it was found.
// It is the lookup ResolveJQ uses for a bare jqPath, factored out so the
// caller can resolve other binaries the same way (the "aws" of the STG SSO
// pre-check) without consulting the process PATH either.
func ResolveInPath(name, pathList string) (string, bool) {
	for _, dir := range strings.Split(pathList, ":") {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		return path, true
	}
	return "", false
}

// checkJQExecutable verifies an explicit jqPath points at an executable
// regular file, the same check config applies to the script paths.
func checkJQExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("sql.jqPath %q does not exist: %w", path, err)
	}
	if info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("sql.jqPath %q is not an executable file", path)
	}
	return nil
}

// ApplyJQ runs every result that came back ok through jq with the request's
// filter, replacing Output with jq's stdout (and Bytes with its size). The
// filter is one direct argument — no shell — and the result's own output is
// piped in on stdin, so neither is ever parsed or quoted. A jq that fails or
// cannot be started turns the result into an error ("jq failed") carrying
// jq's stderr in JQError, while Output keeps the raw SQL output, so PC can
// still see what the database returned. Results that are not ok are left
// untouched: there is no JSON to filter, and their status must survive.
func ApplyJQ(jqBin, filter string, results []Result, timeout time.Duration) {
	for i := range results {
		r := &results[i]
		if r.Status != StatusOK {
			continue
		}
		res, err := shellexec.InvokeArgs(shellexec.ArgsParams{
			Path:    jqBin,
			Args:    []string{filter},
			Stdin:   strings.NewReader(r.Output),
			Timeout: timeout,
		})
		if err != nil {
			r.Status = StatusError
			r.Error = "jq failed"
			r.JQError = err.Error()
			continue
		}
		if res.ExitCode != 0 || res.TimedOut || res.Killed {
			r.Status = StatusError
			r.Error = "jq failed"
			r.JQError = strings.TrimSpace(res.Stderr)
			if r.JQError == "" {
				r.JQError = fmt.Sprintf("jq exited with code %d", res.ExitCode)
			}
			continue
		}
		r.Output = res.Stdout
		r.Bytes = len(res.Stdout)
	}
}
