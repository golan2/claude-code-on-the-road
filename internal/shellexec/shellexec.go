package shellexec

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"
)

// InvokeParams holds the parameters for invoking a shell command.
type InvokeParams struct {
	Command string
	Workdir string
	Timeout time.Duration
	// WaitDelay prevents a grandchild holding stdout open from delaying the timeout response.
	WaitDelay  time.Duration
	OnLaunched func(pid int) // called synchronously the moment cmd.Start() succeeds, with the shell's PID (also its process group ID)
}

// InvokeResult holds the outcome of a shell command invocation.
type InvokeResult struct {
	Output   string // merged stdout+stderr, in production order
	ExitCode int    // -1 if TimedOut
	TimedOut bool
}

// Invoke runs a command through a shell subprocess and captures its combined
// stdout and stderr. It enforces a hard wall-clock timeout via context.WithTimeout,
// and on timeout it kills the entire process group to avoid orphaned children.
//
// A non-zero exit code from the subprocess is NOT returned as a Go error — the
// caller decides what exit codes mean. A non-nil error is only returned when the
// process cannot be started at all (e.g. shell not found, invalid working directory).
func Invoke(params InvokeParams) (*InvokeResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), params.Timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "sh", "-c", params.Command)
	cmd.Dir = params.Workdir
	cmd.WaitDelay = params.WaitDelay
	cmd.Cancel = func() error {
		killProcessGroup(cmd)
		return nil
	}

	// Put the child in its own process group so we can kill the whole tree on
	// timeout (the shell may spawn subprocesses for pipelines, globs, etc.).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf // same writer value: os/exec synchronizes writes safely

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("shellexec: failed to start shell command: %w", err)
	}

	if params.OnLaunched != nil {
		params.OnLaunched(cmd.Process.Pid)
	}

	runErr := cmd.Wait()

	if ctx.Err() == context.DeadlineExceeded {
		killProcessGroup(cmd)
		return &InvokeResult{
			Output:   buf.String(),
			ExitCode: -1,
			TimedOut: true,
		}, nil
	}

	if runErr != nil {
		// The process ran but exited non-zero. This is a normal outcome, not a
		// Go error — extract the real exit code.
		return &InvokeResult{
			Output:   buf.String(),
			ExitCode: cmd.ProcessState.ExitCode(),
			TimedOut: false,
		}, nil
	}

	return &InvokeResult{
		Output:   buf.String(),
		ExitCode: 0,
		TimedOut: false,
	}, nil
}

// ArgsParams holds the parameters for invoking an executable directly, with an
// argument list and no shell in between. Because nothing goes through sh -c,
// args are passed to the child verbatim and are never shell-quoted.
type ArgsParams struct {
	Path       string // executable, run directly (no shell), so nothing is ever shell-quoted
	Args       []string
	Env        []string // full environment for the child ("KEY=value"); nil = inherit
	Dir        string
	Stdin      io.Reader // optional; nil = no stdin (the child gets /dev/null, so nothing can wait on a terminal)
	Timeout    time.Duration
	WaitDelay  time.Duration // same purpose as InvokeParams.WaitDelay
	OnLaunched func(pid int) // called right after Start with the pid (= process group id)
	// StderrWatch is called for every stderr line as it arrives; returning true
	// kills the whole process group at once. It lets a caller react to a known
	// stderr pattern (e.g. an interactive login prompt) without waiting for
	// the timeout.
	StderrWatch func(line string) bool
}

// ArgsResult holds the outcome of an argument-list invocation. Stdout and
// Stderr are captured separately (unlike InvokeResult, which merges them).
type ArgsResult struct {
	Stdout   string
	Stderr   string
	ExitCode int // -1 when killed or timed out
	TimedOut bool
	Killed   bool // StderrWatch asked to stop it
	Signaled bool // the process was ended by a signal from outside (e.g. a cancel request's SIGKILL)
}

// InvokeArgs runs p.Path with p.Args directly — no shell — capturing stdout
// and stderr separately. The child runs in its own process group, and on
// timeout (or when StderrWatch asks for a kill) the whole group is SIGKILLed,
// same as Invoke. Stderr is streamed through a pipe and scanned line by line
// so StderrWatch sees each line as it arrives; the complete stderr is kept in
// the result too.
//
// A non-zero exit code from the child is NOT returned as a Go error — the
// caller decides what exit codes mean. A non-nil error is only returned when
// the process cannot be started at all.
func InvokeArgs(p ArgsParams) (*ArgsResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), p.Timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, p.Path, p.Args...)
	cmd.Dir = p.Dir
	cmd.Env = p.Env // nil means inherit the parent's environment
	cmd.Stdin = p.Stdin
	cmd.WaitDelay = p.WaitDelay
	cmd.Cancel = func() error {
		killProcessGroup(cmd)
		return nil
	}

	// Same process-group setup as Invoke: the executable may spawn children
	// of its own, and a timeout must take the whole tree down with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var stdout bytes.Buffer
	cmd.Stdout = &stdout

	// Stderr goes through a pipe scanned line by line so StderrWatch sees it
	// live. The scanner goroutine also accumulates the full stderr; done
	// closes when the pipe hits EOF (the child and all pipe-holding
	// grandchildren are gone, bounded by WaitDelay).
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("shellexec: failed to open stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("shellexec: failed to start %q: %w", p.Path, err)
	}
	pid := cmd.Process.Pid

	var stderr bytes.Buffer
	var killed atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(stderrPipe)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			stderr.WriteString(line)
			stderr.WriteByte('\n')
			if p.StderrWatch != nil && p.StderrWatch(line) {
				killed.Store(true)
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}
	}()

	if p.OnLaunched != nil {
		p.OnLaunched(pid)
	}

	<-done
	runErr := cmd.Wait()

	if ctx.Err() == context.DeadlineExceeded {
		killProcessGroup(cmd)
		return &ArgsResult{
			Stdout:   stdout.String(),
			Stderr:   stderr.String(),
			ExitCode: -1,
			TimedOut: true,
		}, nil
	}

	result := &ArgsResult{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		ExitCode: 0,
	}
	if killed.Load() {
		result.Killed = true
		result.ExitCode = -1
		return result, nil
	}
	if runErr != nil {
		// The process ran but exited non-zero. This is a normal outcome, not a
		// Go error — extract the real exit code. ExitCode() is -1 when the
		// process died on a signal; Signaled tells the two -1s apart, and it
		// only counts as "from outside" here because our own kills are already
		// reported as TimedOut or Killed above.
		result.ExitCode = cmd.ProcessState.ExitCode()
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok {
			result.Signaled = ws.Signaled()
		}
	}
	return result, nil
}

// killProcessGroup sends SIGKILL to the entire process group of cmd to ensure
// no orphaned child processes survive after a timeout.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	// Negative pid targets the whole process group.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
