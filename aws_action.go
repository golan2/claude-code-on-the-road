package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

type awsChild struct {
	output io.ReadCloser
	wait   func() error
	kill   func() error
}

type awsDeps struct {
	home                     func() (string, error)
	now                      func() time.Time
	run                      func(context.Context, ...string) error
	start                    func(context.Context, ...string) (*awsChild, error)
	open                     func(context.Context, ...string) error
	logURL                   func(string) error
	urlTimeout, loginTimeout time.Duration
	mu                       sync.Mutex
	running                  map[string]bool
}

func newAwsDeps(cfg *config.Config) *awsDeps {
	return &awsDeps{
		home: os.UserHomeDir, now: time.Now,
		urlTimeout: 30 * time.Second, loginTimeout: 5 * time.Minute,
		running: map[string]bool{},
		run:     func(ctx context.Context, args ...string) error { return exec.CommandContext(ctx, "aws", args...).Run() },
		start: func(ctx context.Context, args ...string) (*awsChild, error) {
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
			return &awsChild{output: output, wait: cmd.Wait, kill: cmd.Process.Kill}, nil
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

func awsLoginURL(line string) string {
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

func registerAwsActions(registry *actions.Registry, cfg *config.Config, deps *awsDeps) {
	registry.Register(actions.Action{
		Name: "aws-login", Summary: "Sign in to AWS SSO in Chrome on the Mac",
		Args:    []actions.ArgSpec{{Name: "env", Type: "string", Enum: environmentNames(cfg), Default: "prod"}},
		Timeout: deps.loginTimeout + time.Minute,
		Run: func(ctx context.Context, env actions.Env, raw json.RawMessage) actions.Outcome {
			args := struct {
				Env string `json:"env"`
			}{Env: "prod"}
			if err := actions.DecodeArgs(raw, &args); err != nil {
				return actions.Outcome{Status: "error", Message: "invalid aws-login args"}
			}
			target, ok := cfg.Environments[args.Env]
			if !ok {
				return actions.Outcome{Status: "error", Message: fmt.Sprintf("unknown env %q, known: %s", args.Env, strings.Join(environmentNames(cfg), ", "))}
			}
			if strings.TrimSpace(target.AwsProfile) == "" {
				return actions.Outcome{Status: "error", Message: "environment has no AWS profile"}
			}
			return deps.login(ctx, target.AwsProfile, env.RequestPath)
		},
	})
}

func (d *awsDeps) login(ctx context.Context, profile, requestPath string) actions.Outcome {
	fail := func(message string) actions.Outcome { return actions.Outcome{Status: "error", Message: message} }
	info, err := os.Stat(requestPath)
	if err != nil {
		return fail("cannot stat login request")
	}
	if d.now().Sub(info.ModTime()) > fronteggInitMaxAge {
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
				if u := awsLoginURL(scanner.Text()); u != "" {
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
	stop := func() { _ = child.kill(); _ = child.output.Close(); logAwsExit(<-done) }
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
		logAwsExit(err)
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

func logAwsExit(err error) {
	status := 0
	if err != nil {
		status = -1
		if exit, ok := err.(*exec.ExitError); ok {
			status = exit.ExitCode()
		}
	}
	log.Printf("aws-login: CLI exit status %d", status)
}

func browserMessage(message string) string {
	if message == "" {
		return ""
	}
	return "; " + message
}

func (d *awsDeps) check(env, profile string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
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
