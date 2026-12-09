// Package aws owns the aws-login action and the aws-sso pre-flight check: it
// drives `aws sso login`, opens the sign-in URL in Chrome on the Mac and reads
// the cached SSO session's expiry. All side effects are injectable so tests
// never touch the real AWS CLI, a real browser or the real ~/.aws.
package aws

import (
	"bufio"
	"context"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/applog"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

type child struct {
	output io.ReadCloser
	wait   func() error
	kill   func() error
}

// Deps carries every side effect the login and check flows need, so tests can
// substitute a temp home, a fake CLI and a recorded browser launch.
type Deps struct {
	home                     func() (string, error)
	now                      func() time.Time
	run                      func(context.Context, ...string) error
	start                    func(context.Context, ...string) (*child, error)
	open                     func(context.Context, ...string) error
	logURL                   func(string) error
	urlTimeout, loginTimeout time.Duration
	logf                     applog.Logf
	mu                       sync.Mutex
	running                  map[string]bool
}

// log sends a line to the configured logger, dropping it when deps were built
// by hand without one.
func (d *Deps) log(format string, args ...any) {
	if d.logf != nil {
		d.logf(format, args...)
	}
}

// NewDeps builds the production dependencies from config: the real aws CLI,
// the macOS "open" command and the GoApp log file for the sign-in URL fallback.
// logf may be nil.
func NewDeps(cfg *config.Config, logf applog.Logf) *Deps {
	return &Deps{
		home: os.UserHomeDir, now: time.Now,
		urlTimeout: 30 * time.Second, loginTimeout: 5 * time.Minute,
		logf:    logf,
		running: map[string]bool{},
		run:     func(ctx context.Context, args ...string) error { return exec.CommandContext(ctx, "aws", args...).Run() },
		start: func(ctx context.Context, args ...string) (*child, error) {
			cmd := exec.CommandContext(ctx, "aws", args...)
			output, err := cmd.StdoutPipe()
			if err != nil {
				return nil, err
			}
			cmd.Stderr = io.Discard
			if err := cmd.Start(); err != nil {
				output.Close()
				return nil, err
			}
			return &child{output: output, wait: cmd.Wait, kill: cmd.Process.Kill}, nil
		},
		open: func(ctx context.Context, args ...string) error {
			return exec.CommandContext(ctx, "open", args...).Run()
		},
		logURL: func(u string) error {
			path := cfg.LogFile
			if path == "" {
				path = "goapp.log"
			}
			f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			defer f.Close()
			log.New(f, "", log.LstdFlags).Printf("aws-login: browser did not open; sign in manually at %s", u)
			return nil
		},
	}
}

// loginURL extracts the https sign-in URL out of one line of `aws sso login
// --no-browser` output, or "" when the line carries none.
func loginURL(line string) string {
	i := strings.Index(line, "https://")
	if i < 0 {
		return ""
	}
	fields := strings.Fields(line[i:])
	candidate := strings.TrimRight(fields[0], "\"'<>).,]")
	u, err := url.Parse(candidate)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return candidate
}

// Login runs `aws sso login --no-browser` for profile, opens the sign-in URL it
// prints in Chrome on the Mac (falling back to the default browser, then to the
// GoApp log) and confirms the session with sts get-caller-identity and the SSO
// cache. requestPath is the action request file: a stale one is refused.
func (d *Deps) Login(ctx context.Context, profile, requestPath string) actions.Outcome {
	fail := func(message string) actions.Outcome { return actions.Outcome{Status: "error", Message: message} }
	info, err := os.Stat(requestPath)
	if err != nil {
		return fail("cannot stat login request")
	}
	if d.now().Sub(info.ModTime()) > actions.RequestMaxAge {
		return fail("login request is older than 10 minutes; send a new one")
	}
	d.mu.Lock()
	if d.running[profile] {
		d.mu.Unlock()
		return fail("login already in progress")
	}
	if d.running == nil {
		d.running = map[string]bool{}
	}
	d.running[profile] = true
	d.mu.Unlock()
	defer func() { d.mu.Lock(); delete(d.running, profile); d.mu.Unlock() }()
	ctx, cancel := context.WithTimeout(ctx, d.loginTimeout)
	defer cancel()
	child, err := d.start(ctx, "sso", "login", "--profile", profile, "--no-browser")
	if err != nil {
		return fail("cannot start AWS sign-in")
	}
	defer child.output.Close()
	urls := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(child.output)
		found := false
		for scanner.Scan() {
			if !found {
				if u := loginURL(scanner.Text()); u != "" {
					urls <- u
					found = true
				}
			}
		}
		if !found {
			urls <- ""
		}
		done <- child.wait()
	}()
	stop := func() { _ = child.kill(); _ = child.output.Close(); d.logExit(<-done) }
	timer := time.NewTimer(d.urlTimeout)
	defer timer.Stop()
	var signInURL string
	select {
	case signInURL = <-urls:
	case <-timer.C:
		stop()
		return fail("no sign-in URL received within 30 seconds")
	case <-ctx.Done():
		stop()
		return fail("sign-in not completed within 5 minutes")
	}
	if signInURL == "" {
		stop()
		return fail("AWS sign-in did not provide a sign-in URL")
	}
	browserFailed := false
	if d.open(ctx, "-a", "Google Chrome", signInURL) != nil && d.open(ctx, signInURL) != nil {
		browserFailed = true
		if d.logURL(signInURL) != nil {
			stop()
			return fail("the browser did not open and the GoApp log could not be written")
		}
	}
	message := ""
	if browserFailed {
		message = "the browser did not open; check the GoApp log on the Mac"
	}
	select {
	case err = <-done:
		d.logExit(err)
		if err != nil {
			if ctx.Err() != nil {
				return fail("sign-in not completed within 5 minutes" + browserMessage(message))
			}
			if message != "" {
				return fail(message + "; AWS sign-in failed")
			}
			return fail("AWS sign-in failed")
		}
	case <-ctx.Done():
		stop()
		return fail("sign-in not completed within 5 minutes" + browserMessage(message))
	}
	if d.run(ctx, "sts", "get-caller-identity", "--profile", profile, "--output", "json") != nil {
		return fail("AWS identity confirmation failed" + browserMessage(message))
	}
	home, err := d.home()
	if err != nil {
		return fail("cannot locate AWS SSO cache" + browserMessage(message))
	}
	expiry, err := cachedSSOExpiry(home, profile)
	if err != nil || !expiry.After(d.now()) {
		return fail("no valid cached SSO session" + browserMessage(message))
	}
	return actions.Outcome{Status: "signed_in", Message: message, Result: struct {
		ValidUntil string `json:"validUntil"`
	}{expiry.Format(time.RFC3339)}}
}

func (d *Deps) logExit(err error) {
	status := 0
	if err != nil {
		status = -1
		if exit, ok := err.(*exec.ExitError); ok {
			status = exit.ExitCode()
		}
	}
	d.log("aws-login: CLI exit status %d", status)
}

func browserMessage(message string) string {
	if message == "" {
		return ""
	}
	return "; " + message
}

// Check is the in-Go part of the aws-sso pre-flight check: it confirms the
// identity with sts, reads the cached SSO session's TTL and reports both.
// timeout bounds the sts call.
func (d *Deps) Check(env, profile string, timeout time.Duration) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	stsOK := d.run(ctx, "sts", "get-caller-identity", "--profile", profile, "--query", "Arn", "--output", "text") == nil
	home, err := d.home()
	if err != nil {
		return "aws-sso (" + env + "): no cached SSO session", false
	}
	expiry, err := cachedSSOExpiry(home, profile)
	if err != nil {
		return "aws-sso (" + env + "): no cached SSO session", false
	}
	text, valid := ssoTTL(env, expiry, d.now())
	if !stsOK {
		text += "\nAWS identity check failed"
	}
	return text, valid && stsOK
}
