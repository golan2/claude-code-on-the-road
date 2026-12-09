package poller

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/response"
)

// nopGuard is a Guard that never holds a folder, for tests that do not archive.
type nopGuard struct{}

func (nopGuard) Lock()              {}
func (nopGuard) Unlock()            {}
func (nopGuard) IsHeld(string) bool { return false }

// newTestPoller returns a Poller over cfg and registry whose responses carry no
// folder warning.
func newTestPoller(cfg *config.Config, registry *actions.Registry) *Poller {
	return New(cfg, registry, nopGuard{}, response.NewWriter(nil))
}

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

func TestProcessActionRequest(t *testing.T) {
	folder := t.TempDir()
	runner := newTestPoller(&config.Config{}, testActionRegistry())

	t.Run("when_known_action_then_ok_response_written", func(t *testing.T) {
		path := writeActionRequest(t, folder, "00001", `{"action":"noop","brief":"do nothing"}`)
		runner.processActionRequest(folder, "00001", path)
		resp := readActionResponse(t, folder, "00001")
		if resp.Status != "ok" || resp.Action != "noop" {
			t.Errorf("got %+v, want ok noop", resp)
		}
	})

	t.Run("when_unknown_action_then_error_lists_valid_names", func(t *testing.T) {
		path := writeActionRequest(t, folder, "00002", `{"action":"bogus","brief":"do something"}`)
		runner.processActionRequest(folder, "00002", path)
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
		runner.processActionRequest(folder, "00003", path)
		resp := readActionResponse(t, folder, "00003")
		if resp.Status != "error" {
			t.Fatalf("got status %q, want error", resp.Status)
		}
		if resp.Action != "noop" {
			t.Errorf("got action %q, want noop echoed back", resp.Action)
		}
	})
}

func TestPollActions(t *testing.T) {
	folder := t.TempDir()
	runner := newTestPoller(&config.Config{}, testActionRegistry())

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
