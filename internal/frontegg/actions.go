package frontegg

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// realmArgs limits sign-in and refresh to the realm PC intended, rejecting
// misspelled fields rather than silently using production.
type realmArgs struct {
	Realm string `json:"realm"`
}

// actionResult exposes only token metadata so action responses never carry a
// token, the authorize URL, a state or a code.
type actionResult struct {
	ValidUntil     string `json:"validUntil,omitempty"`
	RefreshFileAge string `json:"refreshFileAge,omitempty"`
}

// actionOutcome omits result altogether when there is no metadata, keeping
// errors and missing-token responses free of an empty result object.
func actionOutcome(status, message, validUntil, refreshFileAge string) actions.Outcome {
	out := actions.Outcome{Status: status, Message: message}
	if validUntil != "" || refreshFileAge != "" {
		out.Result = actionResult{ValidUntil: validUntil, RefreshFileAge: refreshFileAge}
	}
	return out
}

// Register exposes token operations through the shared action protocol while
// leaving login exclusion to the manager, so status and refresh remain
// available during a browser login and a second init keeps its message.
func Register(registry *actions.Registry, cfg *config.Config, mgr *Manager) {
	realmArgs := []actions.ArgSpec{{Name: "realm", Type: "string", Enum: []string{"prod", "stage"}, Default: "prod", Description: "Frontegg realm to use"}}
	registry.Register(actions.Action{
		Name:    "frontegg-init",
		Summary: "Sign in to Frontegg in the Mac browser",
		Args:    realmArgs,
		Timeout: LoginTimeout + time.Minute,
		Run:     realmAction(cfg, mgr, "init"),
	})
	registry.Register(actions.Action{
		Name:    "frontegg-refresh",
		Summary: "Refresh the stored Frontegg tokens",
		Args:    realmArgs,
		Timeout: 2 * time.Minute,
		Run:     realmAction(cfg, mgr, "refresh"),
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
			return runAction(cfg, mgr, "status", "prod", env.RequestPath)
		},
	})
}

// realmAction shares strict argument decoding and defaults between init and
// refresh so both operations resolve realms identically.
func realmAction(cfg *config.Config, mgr *Manager, action string) actions.RunFunc {
	return func(ctx context.Context, env actions.Env, raw json.RawMessage) actions.Outcome {
		args := realmArgs{Realm: "prod"}
		if err := actions.DecodeArgs(raw, &args); err != nil {
			return actions.Outcome{Status: "error", Message: err.Error()}
		}
		return runAction(cfg, mgr, action, args.Realm, env.RequestPath)
	}
}

// runAction shares the existing token and login behavior between the
// registered actions. Init waits in the handler goroutine, keeping both the
// request's in-flight mark and the single-login guard held until it finishes.
func runAction(cfg *config.Config, mgr *Manager, action, realmName, requestPath string) actions.Outcome {
	if mgr == nil {
		return actions.Outcome{Status: "error", Message: "frontegg is not configured in config.json"}
	}
	realm, err := mgr.realm(realmName)
	if err != nil {
		return actions.Outcome{Status: "error", Message: err.Error()}
	}

	switch action {
	case "status":
		rep := mgr.Status()
		validUntil, refreshFileAge := "", ""
		if !rep.ValidUntil.IsZero() {
			validUntil = rep.ValidUntil.Format(time.RFC3339)
		}
		if rep.RefreshFileAge > 0 {
			refreshFileAge = rep.RefreshFileAge.String()
		}
		return actionOutcome(rep.Status, "", validUntil, refreshFileAge)

	case "refresh":
		outcome := mgr.Refresh(realm)
		validUntil := ""
		if !outcome.ValidUntil.IsZero() {
			validUntil = outcome.ValidUntil.Format(time.RFC3339)
		}
		return actionOutcome(outcome.Status, outcome.Message, validUntil, "")

	case "init":
		if info, err := os.Stat(requestPath); err == nil && time.Since(info.ModTime()) > actions.RequestMaxAge {
			return actions.Outcome{Status: "error", Message: "init request is older than 10 minutes; send a new one"}
		}
		if !mgr.loginRunning.CompareAndSwap(false, true) {
			return actions.Outcome{Status: "error", Message: "login already in progress"}
		}
		defer mgr.loginRunning.Store(false)

		browserFailed := false
		validUntil, err := mgr.Login(realm, func() { browserFailed = true })
		if err != nil {
			message := err.Error()
			if browserFailed {
				// The sign-in may still be finished by hand from the logged URL,
				// so say where to look as well as why this request failed.
				message = "the browser did not open; check the GoApp log on the Mac for the sign-in URL (" + message + ")"
			}
			return actions.Outcome{Status: "error", Message: message}
		}
		return actionOutcome("signed_in", "", validUntil.Format(time.RFC3339), "")
	}
	return actions.Outcome{Status: "error", Message: "unknown action"}
}
