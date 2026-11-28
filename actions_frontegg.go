package main

import (
	"context"
	"encoding/json"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// fronteggRealmArgs limits sign-in and refresh to the realm PC intended,
// rejecting misspelled fields rather than silently using production.
type fronteggRealmArgs struct {
	Realm string `json:"realm"`
}

// registerFronteggActions exposes token operations through the shared action
// protocol while leaving login exclusion to the manager, so status and refresh
// remain available during a browser login and a second init keeps its message.
func registerFronteggActions(registry *actions.Registry, cfg *config.Config, mgr *fronteggManager) {
	realmArgs := []actions.ArgSpec{{Name: "realm", Type: "string", Enum: []string{"prod", "stage"}, Default: "prod", Description: "Frontegg realm to use"}}
	registry.Register(actions.Action{
		Name:    "frontegg-init",
		Summary: "Sign in to Frontegg in the Mac browser",
		Args:    realmArgs,
		Timeout: fronteggLoginTimeout + time.Minute,
		Run:     fronteggRealmAction(cfg, mgr, "init"),
	})
	registry.Register(actions.Action{
		Name:    "frontegg-refresh",
		Summary: "Refresh the stored Frontegg tokens",
		Args:    realmArgs,
		Timeout: 2 * time.Minute,
		Run:     fronteggRealmAction(cfg, mgr, "refresh"),
	})
	registry.Register(actions.Action{
		Name:    "frontegg-status",
		Summary: "Inspect stored Frontegg token metadata without contacting the IdP",
		Timeout: 10 * time.Second,
		Run: func(ctx context.Context, env actions.Env, raw json.RawMessage) actions.Outcome {
			var args struct{}
			if err := actions.DecodeArgs(raw, &args); err != nil {
				return actions.Outcome{Status: "error", Message: err.Error()}
			}
			return runFronteggAction(cfg, mgr, "status", "prod", env.RequestPath)
		},
	})
}

// fronteggRealmAction shares strict argument decoding and defaults between
// init and refresh so both operations resolve realms identically.
func fronteggRealmAction(cfg *config.Config, mgr *fronteggManager, action string) actions.RunFunc {
	return func(ctx context.Context, env actions.Env, raw json.RawMessage) actions.Outcome {
		args := fronteggRealmArgs{Realm: "prod"}
		if err := actions.DecodeArgs(raw, &args); err != nil {
			return actions.Outcome{Status: "error", Message: err.Error()}
		}
		return runFronteggAction(cfg, mgr, action, args.Realm, env.RequestPath)
	}
}
