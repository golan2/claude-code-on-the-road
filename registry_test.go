package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/folderlock"
	"github.com/golan2/claude-code-on-the-road/internal/frontegg"
)

// TestRegistry_FronteggActions checks validation and discovery without starting
// a browser or contacting an IdP, so malformed actions have no side effects.
func TestRegistry_FronteggActions(t *testing.T) {
	cfg := &config.Config{}
	// nil manager is fine here: every remaining subtest either fails argument
	// decoding before the manager is consulted, exercises the nil-manager
	// error itself, or only describes the registry. Realm resolution and
	// missing-token outcomes are covered by the frontegg package's own tests.
	registry := newActionRegistry(cfg, nil, folderlock.New())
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

	t.Run("when_frontegg_not_configured_then_error", func(t *testing.T) {
		resp := newActionRegistry(cfg, nil, folderlock.New()).Dispatch(context.Background(), env, &actions.Request{Action: "frontegg-status"})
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
		if infos[1].TimeoutSeconds != int((frontegg.LoginTimeout+time.Minute)/time.Second) || infos[2].TimeoutSeconds != 120 || infos[3].TimeoutSeconds != 10 {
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
