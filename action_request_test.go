package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// testActionRegistry builds the registry action_request tests share: a
// single "noop" action that always reports ok and echoes its env's ordinal,
// so tests can prove the right request file was dispatched.
func testActionRegistry() *actions.Registry {
	r := actions.NewRegistry()
	r.Register(actions.Action{
		Name:    "noop",
		Summary: "does nothing",
		Timeout: 5 * time.Second,
		Run: func(ctx context.Context, env actions.Env, args json.RawMessage) actions.Outcome {
			return actions.Outcome{Status: "ok", Result: map[string]string{"ordinal": env.Ordinal}}
		},
	})
	return r
}

func writeActionRequest(t *testing.T, folder, ordinal, body string) string {
	t.Helper()
	path := filepath.Join(folder, ordinal+"_action_request.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func readActionResponse(t *testing.T, folder, ordinal string) *actions.Response {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(folder, ordinal+"_action_response.json"))
	if err != nil {
		t.Fatal(err)
	}
	var resp actions.Response
	if err := json.Unmarshal(data, &resp); err != nil {
		t.Fatal(err)
	}
	return &resp
}

func TestActionRunner_Process(t *testing.T) {
	folder := t.TempDir()
	runner := newActionRunner(testActionRegistry(), newFolderGuard())

	t.Run("when_known_action_then_ok_response_written", func(t *testing.T) {
		path := writeActionRequest(t, folder, "00001", `{"action":"noop","brief":"do nothing"}`)
		runner.process(folder, "00001", path)
		resp := readActionResponse(t, folder, "00001")
		if resp.Status != "ok" || resp.Action != "noop" {
			t.Errorf("got %+v, want ok noop", resp)
		}
	})

	t.Run("when_unknown_action_then_error_lists_valid_names", func(t *testing.T) {
		path := writeActionRequest(t, folder, "00002", `{"action":"bogus","brief":"do something"}`)
		runner.process(folder, "00002", path)
		resp := readActionResponse(t, folder, "00002")
		if resp.Status != "error" {
			t.Fatalf("got status %q, want error", resp.Status)
		}
		if len(resp.ValidActions) != 1 || resp.ValidActions[0] != "noop" {
			t.Errorf("got validActions %v, want [noop]", resp.ValidActions)
		}
	})

	t.Run("when_brief_missing_then_error_response_written", func(t *testing.T) {
		path := writeActionRequest(t, folder, "00003", `{"action":"noop"}`)
		runner.process(folder, "00003", path)
		resp := readActionResponse(t, folder, "00003")
		if resp.Status != "error" {
			t.Fatalf("got status %q, want error", resp.Status)
		}
		if resp.Action != "noop" {
			t.Errorf("got action %q, want noop echoed back", resp.Action)
		}
	})
}

func TestActionRunner_PollActions(t *testing.T) {
	folder := t.TempDir()
	runner := newActionRunner(testActionRegistry(), newFolderGuard())

	t.Run("when_request_pending_then_response_eventually_written", func(t *testing.T) {
		writeActionRequest(t, folder, "00001", `{"action":"noop","brief":"do nothing"}`)
		runner.pollActions(folder)

		respPath := filepath.Join(folder, "00001_action_response.json")
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(respPath); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("response was not written within 5s")
			}
			time.Sleep(10 * time.Millisecond)
		}
		resp := readActionResponse(t, folder, "00001")
		if resp.Status != "ok" {
			t.Errorf("got status %q, want ok", resp.Status)
		}
	})
}

func TestBuildConfigResponse(t *testing.T) {
	cfg := &config.Config{PollIntervalSeconds: 7}
	registry := testActionRegistry()

	t.Run("when_key_actions_then_registry_described", func(t *testing.T) {
		resp := buildConfigResponse(cfg, registry, "actions")
		if resp.Error != "" {
			t.Fatalf("got error %q", resp.Error)
		}
		infos, ok := resp.Value.([]actions.Info)
		if !ok || len(infos) != 1 || infos[0].Name != "noop" {
			t.Fatalf("got value %#v, want one Info for noop", resp.Value)
		}
	})

	t.Run("when_normal_key_then_config_value", func(t *testing.T) {
		resp := buildConfigResponse(cfg, registry, "pollIntervalSeconds")
		if resp.Error != "" {
			t.Fatalf("got error %q", resp.Error)
		}
		if resp.Value != 7 {
			t.Errorf("got value %v, want 7", resp.Value)
		}
	})
}

// TestRegistry_FronteggActions checks validation and discovery without starting
// a browser or contacting an IdP, so malformed actions have no side effects.
func TestRegistry_FronteggActions(t *testing.T) {
	cfg := &config.Config{}
	mgr := testFronteggManager(t, "http://unused")
	registry := newActionRegistry(cfg, mgr, newFolderGuard())
	folder := t.TempDir()
	env := actions.Env{Folder: folder, Ordinal: "00001", RequestPath: filepath.Join(folder, "00001_action_request.json")}

	t.Run("when_status_has_realm_then_args_rejected", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "frontegg-status", Args: json.RawMessage(`{"realm":"prod"}`)})
		if resp.Status != "error" || !strings.Contains(resp.Message, `unknown field "realm"`) {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_init_has_unknown_arg_then_args_rejected", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "frontegg-init", Args: json.RawMessage(`{"typo":true}`)})
		if resp.Status != "error" || !strings.Contains(resp.Message, "invalid action args") {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_refresh_has_wrong_realm_type_then_args_rejected", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "frontegg-refresh", Args: json.RawMessage(`{"realm":42}`)})
		if resp.Status != "error" || !strings.Contains(resp.Message, "invalid action args") {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_refresh_has_unknown_realm_then_error", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "frontegg-refresh", Args: json.RawMessage(`{"realm":"unknown"}`)})
		if resp.Status != "error" || !strings.Contains(resp.Message, "unknown realm") {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_refresh_token_missing_then_login_needed_with_action_message", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "frontegg-refresh"})
		if resp.Status != "login_needed" || resp.Message != "run the frontegg-init action at the Mac" || resp.Result != nil {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_frontegg_not_configured_then_error", func(t *testing.T) {
		resp := newActionRegistry(cfg, nil, newFolderGuard()).Dispatch(context.Background(), env, &actions.Request{Action: "frontegg-status"})
		if resp.Status != "error" || resp.Message != "frontegg is not configured in config.json" || resp.Result != nil {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_actions_described_then_timeouts_and_realm_defaults_reported", func(t *testing.T) {
		infos := registry.Describe()
		if len(infos) != 7 || infos[1].Name != "aws-login" || infos[2].Name != "copy-config" {
			t.Fatalf("actions = %+v", infos)
		}
		infos = append(infos[:1], infos[3:]...)
		if len(infos) != 5 || infos[0].Name != "archive" || infos[1].Name != "frontegg-init" || infos[2].Name != "frontegg-refresh" || infos[3].Name != "frontegg-status" || infos[4].Name != "unarchive" {
			t.Fatalf("actions = %+v", infos)
		}
		if infos[1].TimeoutSeconds != int((fronteggLoginTimeout+time.Minute)/time.Second) || infos[2].TimeoutSeconds != 120 || infos[3].TimeoutSeconds != 10 {
			t.Fatalf("timeouts = %+v", infos)
		}
		if len(infos[3].Args) != 0 {
			t.Fatalf("status args = %+v", infos[3].Args)
		}
		for _, info := range infos[1:3] {
			if len(info.Args) != 1 {
				t.Fatalf("%s args = %+v", info.Name, info.Args)
			}
			arg := info.Args[0]
			if arg.Name != "realm" || arg.Type != "string" || arg.Required || arg.Default != "prod" || len(arg.Enum) != 2 || arg.Enum[0] != "prod" || arg.Enum[1] != "stage" {
				t.Fatalf("%s realm spec = %+v", info.Name, arg)
			}
		}
	})
}

func TestCancelClaudeCode_Action(t *testing.T) {
	folder := t.TempDir()

	t.Run("when_ordinal_is_action_request_then_refused", func(t *testing.T) {
		writeActionRequest(t, folder, "00001", `{"action":"noop","brief":"do nothing"}`)
		resp := cancelClaudeCode(folder, "00001")
		if resp.Status != "error" || resp.Message != "actions cannot be cancelled" {
			t.Errorf("got %+v, want refusal", resp)
		}
	})
}
