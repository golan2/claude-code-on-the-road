package shellexec

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestShellExec_Invoke(t *testing.T) {
	const timeout = 100 * time.Millisecond
	const waitDelay = 50 * time.Millisecond
	t.Run("when_grandchild_holds_stdout_then_timeout_returns_promptly", func(t *testing.T) {
		start := time.Now()
		result, err := Invoke(InvokeParams{Command: "sleep 10 & wait", Timeout: timeout, WaitDelay: waitDelay})
		if err != nil {
			t.Fatal(err)
		}
		if !result.TimedOut || result.ExitCode != -1 || time.Since(start) > 2*time.Second {
			t.Fatalf("result = %+v, elapsed = %s", result, time.Since(start))
		}
	})
	t.Run("when_command_fails_then_exit_code_and_output_preserved", func(t *testing.T) {
		result, err := Invoke(InvokeParams{Command: "printf failed; exit 4", Timeout: time.Second, WaitDelay: waitDelay})
		if err != nil {
			t.Fatal(err)
		}
		if result.ExitCode != 4 || result.Output != "failed" || result.TimedOut {
			t.Fatalf("result = %+v", result)
		}
	})
}

func TestShellExec_InvokeArgs(t *testing.T) {
	const timeout = 100 * time.Millisecond
	const waitDelay = 50 * time.Millisecond
	// Long enough that a kill is always reported as Killed/Signaled rather
	// than TimedOut, and that the first exec of a freshly written script
	// (which macOS may hold for a security scan under load) never counts as a
	// timeout. Passing tests finish in milliseconds.
	const longTimeout = 30 * time.Second

	dir := t.TempDir()
	// writeScript creates an executable sh script under dir and returns its
	// path, so every t.Run gets its own executable to invoke directly.
	writeScript := func(t *testing.T, name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name+".sh")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// metaArg exercises "no shell" for every metacharacter class at once: word
	// splitting, command substitution, quoting and separators would all
	// corrupt it if it ever went through sh -c.
	const metaArg = "a b; echo pwned $(x) 'q'"

	t.Run("when_script_prints_to_both_streams_then_they_are_captured_separately", func(t *testing.T) {
		script := writeScript(t, "both_streams", "echo out; echo err >&2")
		result, err := InvokeArgs(ArgsParams{Path: script, Timeout: longTimeout, WaitDelay: waitDelay})
		if err != nil {
			t.Fatal(err)
		}
		if result.Stdout != "out\n" || result.Stderr != "err\n" || result.ExitCode != 0 {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("when_args_contain_shell_metacharacters_then_they_reach_the_script_verbatim", func(t *testing.T) {
		script := writeScript(t, "echo_arg", `printf '%s' "$1"`)
		result, err := InvokeArgs(ArgsParams{Path: script, Args: []string{metaArg}, Timeout: longTimeout, WaitDelay: waitDelay})
		if err != nil {
			t.Fatal(err)
		}
		if result.Stdout != metaArg {
			t.Fatalf("stdout = %q, want %q", result.Stdout, metaArg)
		}
	})
	t.Run("when_env_is_given_then_the_child_sees_only_it", func(t *testing.T) {
		// Reading the variables directly (rather than running `env`) avoids
		// depending on where env lives, since the child gets no PATH.
		script := writeScript(t, "env", `printf '%s|%s\n' "${LC_ALL:-none}" "${HOME:-none}"`)
		result, err := InvokeArgs(ArgsParams{Path: script, Env: []string{"LC_ALL=C"}, Timeout: longTimeout, WaitDelay: waitDelay})
		if err != nil {
			t.Fatal(err)
		}
		if result.Stdout != "C|none\n" {
			t.Fatalf("stdout = %q", result.Stdout)
		}
	})
	t.Run("when_exit_code_is_nonzero_then_it_is_reported_without_error", func(t *testing.T) {
		script := writeScript(t, "exit7", "exit 7")
		result, err := InvokeArgs(ArgsParams{Path: script, Timeout: longTimeout, WaitDelay: waitDelay})
		if err != nil {
			t.Fatal(err)
		}
		if result.ExitCode != 7 || result.TimedOut || result.Killed || result.Signaled {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("when_timeout_passes_then_process_group_is_killed", func(t *testing.T) {
		// The sleeping grandchild outlives the script itself only if the
		// process-group kill misses it; "wait" keeps the script alive so the
		// timeout, not the script, is what ends the run.
		script := writeScript(t, "sleep_child", "sleep 30 & wait")
		start := time.Now()
		result, err := InvokeArgs(ArgsParams{Path: script, Timeout: timeout, WaitDelay: waitDelay})
		if err != nil {
			t.Fatal(err)
		}
		if !result.TimedOut || result.ExitCode != -1 || time.Since(start) > 2*time.Second {
			t.Fatalf("result = %+v, elapsed = %s", result, time.Since(start))
		}
	})
	t.Run("when_stderr_watch_returns_true_then_process_is_killed", func(t *testing.T) {
		script := writeScript(t, "sso_then_sleep", "echo 'aws sso login' >&2; sleep 30")
		watch := func(line string) bool { return strings.Contains(line, "aws sso login") }
		start := time.Now()
		result, err := InvokeArgs(ArgsParams{Path: script, Timeout: longTimeout, WaitDelay: waitDelay, StderrWatch: watch})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Killed || result.ExitCode != -1 || result.TimedOut || time.Since(start) > 2*time.Second {
			t.Fatalf("result = %+v, elapsed = %s", result, time.Since(start))
		}
	})
	t.Run("when_onlaunched_is_set_then_it_gets_the_pid", func(t *testing.T) {
		script := writeScript(t, "quick", "true")
		pid := 0
		_, err := InvokeArgs(ArgsParams{Path: script, Timeout: longTimeout, WaitDelay: waitDelay, OnLaunched: func(p int) { pid = p }})
		if err != nil {
			t.Fatal(err)
		}
		if pid <= 0 {
			t.Fatalf("pid = %d", pid)
		}
	})
	t.Run("when_stdin_is_given_then_the_child_reads_it", func(t *testing.T) {
		script := writeScript(t, "cat", "cat")
		result, err := InvokeArgs(ArgsParams{Path: script, Stdin: strings.NewReader("hello\n"), Timeout: longTimeout, WaitDelay: waitDelay})
		if err != nil {
			t.Fatal(err)
		}
		if result.Stdout != "hello\n" {
			t.Fatalf("stdout = %q", result.Stdout)
		}
	})
	t.Run("when_killed_from_outside_then_signaled_is_true", func(t *testing.T) {
		script := writeScript(t, "sleep_long", "sleep 30")
		// SIGKILL the whole group shortly after launch, the way a cancel
		// request would; OnLaunched hands us the pid (= process group id).
		onLaunched := func(pid int) {
			go func() {
				time.Sleep(50 * time.Millisecond)
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}()
		}
		result, err := InvokeArgs(ArgsParams{Path: script, Timeout: longTimeout, WaitDelay: waitDelay, OnLaunched: onLaunched})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Signaled || result.TimedOut || result.Killed {
			t.Fatalf("result = %+v", result)
		}
	})
	t.Run("when_executable_is_missing_then_error", func(t *testing.T) {
		result, err := InvokeArgs(ArgsParams{Path: filepath.Join(dir, "no_such_script.sh"), Timeout: longTimeout, WaitDelay: waitDelay})
		if err == nil || result != nil {
			t.Fatalf("result = %+v, err = %v", result, err)
		}
	})
}
