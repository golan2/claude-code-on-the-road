package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

func awsTestDeps(t *testing.T) (*awsDeps, string, time.Time) {
	t.Helper()
	home := t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	expiry := now.Add(3 * time.Hour)
	writeSSOFixture(t, home, "[profile p]\nsso_start_url = https://sso.example/start\n", expiry)
	path := filepath.Join(home, "request.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &awsDeps{
		home: func() (string, error) { return home, nil }, now: func() time.Time { return now },
		urlTimeout: time.Second, loginTimeout: time.Second,
		run:    func(context.Context, ...string) error { return nil },
		open:   func(context.Context, ...string) error { return nil },
		logURL: func(string) error { t.Error("unexpected URL logging"); return nil },
		start: func(ctx context.Context, args ...string) (*awsChild, error) {
			return &awsChild{output: io.NopCloser(strings.NewReader("Attempting to open your default browser.\nhttps://sso.example/authorize\nThen enter the code:\nFAKE-CODE\n")), wait: func() error { return nil }, kill: func() error { return nil }}, nil
		},
	}
	return d, path, expiry
}

func TestAWS_LoginURL(t *testing.T) {
	t.Run("when_realistic_output_then_extracts_URL", func(t *testing.T) {
		if awsLoginURL("If the browser does not open, visit: https://sso.example/authorize?user_code=FAKE") == "" {
			t.Fatal("URL not found")
		}
	})
	t.Run("when_no_URL_then_empty", func(t *testing.T) {
		if awsLoginURL("Then enter the code: FAKE-CODE") != "" || awsLoginURL("https://") != "" {
			t.Fatal("unexpected URL")
		}
	})
}

func TestAWS_Login(t *testing.T) {
	t.Run("when_success_then_signed_in_with_expiry", func(t *testing.T) {
		d, path, expiry := awsTestDeps(t)
		d.start = func(ctx context.Context, args ...string) (*awsChild, error) {
			if !reflect.DeepEqual(args, []string{"sso", "login", "--profile", "p", "--no-browser"}) {
				t.Error("incorrect login command")
			}
			return &awsChild{output: io.NopCloser(strings.NewReader("https://sso.example/authorize\n")), wait: func() error { return nil }, kill: func() error { return nil }}, nil
		}
		d.run = func(ctx context.Context, args ...string) error {
			if !reflect.DeepEqual(args, []string{"sts", "get-caller-identity", "--profile", "p", "--output", "json"}) {
				t.Error("incorrect confirmation command")
			}
			return nil
		}
		d.open = func(ctx context.Context, args ...string) error {
			if len(args) != 3 || args[0] != "-a" || args[1] != "Google Chrome" {
				t.Error("Chrome not used")
			}
			return nil
		}
		out := d.login(context.Background(), "p", path)
		data, _ := json.Marshal(out.Result)
		if out.Status != "signed_in" || !strings.Contains(string(data), expiry.Format(time.RFC3339)) {
			t.Fatal("incorrect login result")
		}
	})
	t.Run("when_Chrome_fails_then_default_opener_used", func(t *testing.T) {
		d, path, _ := awsTestDeps(t)
		calls := 0
		d.open = func(ctx context.Context, args ...string) error {
			calls++
			if calls == 1 {
				if len(args) != 3 || args[1] != "Google Chrome" {
					t.Error("not Chrome first")
				}
				return errors.New("failed")
			}
			if len(args) != 1 {
				t.Error("not default fallback")
			}
			return nil
		}
		if d.login(context.Background(), "p", path).Status != "signed_in" || calls != 2 {
			t.Fatal("fallback failed")
		}
	})
	t.Run("when_both_openers_fail_then_URL_logged_only", func(t *testing.T) {
		d, path, _ := awsTestDeps(t)
		d.open = func(context.Context, ...string) error { return errors.New("failed") }
		logged := false
		d.logURL = func(u string) error { logged = strings.HasPrefix(u, "https://"); return nil }
		out := d.login(context.Background(), "p", path)
		data, _ := json.Marshal(out)
		if !logged || !strings.Contains(out.Message, "GoApp log on the Mac") || strings.Contains(string(data), "https://") || strings.Contains(string(data), "FAKE-CODE") {
			t.Fatal("unsafe or missing browser failure response")
		}
	})
	t.Run("when_timeout_then_child_killed", func(t *testing.T) {
		d, path, _ := awsTestDeps(t)
		d.loginTimeout = 20 * time.Millisecond
		r, w := io.Pipe()
		killed := false
		d.start = func(context.Context, ...string) (*awsChild, error) {
			return &awsChild{output: r, wait: func() error { return nil }, kill: func() error { killed = true; return w.Close() }}, nil
		}
		out := d.login(context.Background(), "p", path)
		if !killed || out.Status != "error" || out.Message != "sign-in not completed within 5 minutes" {
			t.Fatal("timeout did not kill child")
		}
	})
	t.Run("when_sign_in_stalls_after_URL_then_child_killed", func(t *testing.T) {
		d, path, _ := awsTestDeps(t)
		d.loginTimeout = 20 * time.Millisecond
		released := make(chan struct{})
		killed := false
		d.start = func(context.Context, ...string) (*awsChild, error) {
			return &awsChild{output: io.NopCloser(strings.NewReader("https://sso.example/authorize\n")), wait: func() error { <-released; return nil }, kill: func() error { killed = true; close(released); return nil }}, nil
		}
		out := d.login(context.Background(), "p", path)
		if !killed || out.Status != "error" || out.Message != "sign-in not completed within 5 minutes" {
			t.Fatal("stalled sign-in not killed")
		}
	})
	t.Run("when_URL_timeout_then_child_killed", func(t *testing.T) {
		d, path, _ := awsTestDeps(t)
		d.urlTimeout = time.Millisecond
		r, w := io.Pipe()
		killed := false
		d.start = func(context.Context, ...string) (*awsChild, error) {
			return &awsChild{output: r, wait: func() error { return nil }, kill: func() error { killed = true; return w.Close() }}, nil
		}
		out := d.login(context.Background(), "p", path)
		if !killed || out.Status != "error" {
			t.Fatal("URL timeout did not kill")
		}
	})
	t.Run("when_no_URL_then_error", func(t *testing.T) {
		d, path, _ := awsTestDeps(t)
		d.start = func(context.Context, ...string) (*awsChild, error) {
			return &awsChild{output: io.NopCloser(strings.NewReader("no URL\n")), wait: func() error { return nil }, kill: func() error { return nil }}, nil
		}
		if d.login(context.Background(), "p", path).Status != "error" {
			t.Fatal("expected error")
		}
	})
	t.Run("when_concurrent_same_profile_then_refused", func(t *testing.T) {
		d, path, _ := awsTestDeps(t)
		started := make(chan struct{})
		release := make(chan struct{})
		done := make(chan actions.Outcome, 1)
		d.open = func(context.Context, ...string) error { close(started); <-release; return nil }
		go func() { done <- d.login(context.Background(), "p", path) }()
		<-started
		second := d.login(context.Background(), "p", path)
		close(release)
		<-done
		if second.Status != "error" || second.Message != "login already in progress" {
			t.Fatal("concurrent login not refused")
		}
	})
	t.Run("when_stale_then_refused", func(t *testing.T) {
		d, path, _ := awsTestDeps(t)
		old := d.now().Add(-11 * time.Minute)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		out := d.login(context.Background(), "p", path)
		if out.Status != "error" || !strings.Contains(out.Message, "older than 10 minutes") {
			t.Fatal("stale request not refused")
		}
	})
	t.Run("when_identity_fails_then_short_safe_error", func(t *testing.T) {
		d, path, _ := awsTestDeps(t)
		d.run = func(context.Context, ...string) error { return errors.New("private child output") }
		out := d.login(context.Background(), "p", path)
		if out.Status != "error" || out.Message != "AWS identity confirmation failed" {
			t.Fatal("incorrect identity failure")
		}
	})
}

func TestAWS_Register(t *testing.T) {
	cfg := &config.Config{Environments: map[string]config.Environment{"prod": {AwsProfile: "p"}, "stg": {AwsProfile: "p"}, "empty": {}}}
	setup := func(t *testing.T) (*actions.Registry, actions.Env) {
		d, path, _ := awsTestDeps(t)
		r := actions.NewRegistry()
		registerAwsActions(r, cfg, d)
		return r, actions.Env{RequestPath: path}
	}
	dispatch := func(t *testing.T, raw string) actions.Response {
		r, env := setup(t)
		return r.Dispatch(context.Background(), env, &actions.Request{Action: "aws-login", Args: json.RawMessage(raw)})
	}
	t.Run("when_args_omitted_then_defaults_prod", func(t *testing.T) {
		if dispatch(t, `{}`).Status != "signed_in" {
			t.Fatal("default failed")
		}
	})
	t.Run("when_env_explicit_then_runs", func(t *testing.T) {
		if dispatch(t, `{"env":"stg"}`).Status != "signed_in" {
			t.Fatal("explicit env failed")
		}
	})
	t.Run("when_env_unknown_then_error", func(t *testing.T) {
		if dispatch(t, `{"env":"unknown"}`).Status != "error" {
			t.Fatal("unknown env accepted")
		}
	})
	t.Run("when_profile_missing_then_error", func(t *testing.T) {
		if dispatch(t, `{"env":"empty"}`).Status != "error" {
			t.Fatal("missing profile accepted")
		}
	})
	t.Run("when_unknown_arg_then_error", func(t *testing.T) {
		if dispatch(t, `{"typo":true}`).Status != "error" {
			t.Fatal("unknown arg accepted")
		}
	})
	t.Run("when_wrong_type_then_error", func(t *testing.T) {
		if dispatch(t, `{"env":3}`).Status != "error" {
			t.Fatal("wrong type accepted")
		}
	})
	t.Run("when_described_then_names_enum_and_default_match", func(t *testing.T) {
		r, _ := setup(t)
		infos := r.Describe()
		if len(infos) != 1 || infos[0].Name != "aws-login" || infos[0].Args[0].Default != "prod" || !reflect.DeepEqual(infos[0].Args[0].Enum, environmentNames(cfg)) {
			t.Fatal("incorrect metadata")
		}
	})
}

func TestAWS_Check(t *testing.T) {
	t.Run("when_valid_then_reports_TTL_without_token", func(t *testing.T) {
		d, _, _ := awsTestDeps(t)
		out, ok := d.check("stg", "p")
		if !ok || !strings.Contains(out, "3h0m left") || strings.Contains(out, "fixture-private-value") {
			t.Fatal("incorrect or unsafe check output")
		}
		report := buildReport("stg", []checkResult{{Name: "aws-sso", Status: "pass", Output: out}})
		if !strings.Contains(report, out) {
			t.Fatal("report omitted TTL")
		}
	})
	t.Run("when_STS_fails_then_TTL_still_present", func(t *testing.T) {
		d, _, _ := awsTestDeps(t)
		d.run = func(context.Context, ...string) error { return errors.New("fixture-private-value") }
		out, ok := d.check("stg", "p")
		if ok || !strings.Contains(out, "left, expires") || strings.Contains(out, "fixture-private-value") {
			t.Fatal("unsafe or missing TTL")
		}
	})
	t.Run("when_cache_missing_then_fails", func(t *testing.T) {
		d, _, _ := awsTestDeps(t)
		home := t.TempDir()
		d.home = func() (string, error) { return home, nil }
		out, ok := d.check("stg", "p")
		if ok || !strings.Contains(out, "no cached SSO session") {
			t.Fatal("missing cache accepted")
		}
	})
	t.Run("when_expired_then_fails_even_with_STS_success", func(t *testing.T) {
		d, _, expiry := awsTestDeps(t)
		d.now = func() time.Time { return expiry.Add(time.Minute) }
		_, ok := d.check("stg", "p")
		if ok {
			t.Fatal("expired accepted")
		}
	})
	t.Run("when_expiring_soon_then_passes", func(t *testing.T) {
		d, _, expiry := awsTestDeps(t)
		d.now = func() time.Time { return expiry.Add(-time.Minute) }
		out, ok := d.check("stg", "p")
		if !ok || !strings.Contains(out, "expiring soon") {
			t.Fatal("warning missing")
		}
	})
}
