package main

import (
	"os"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// fronteggActionResult exposes only token metadata so action responses never
// carry a token, the authorize URL, a state or a code.
type fronteggActionResult struct {
	ValidUntil     string `json:"validUntil,omitempty"`
	RefreshFileAge string `json:"refreshFileAge,omitempty"`
}

// fronteggActionOutcome omits result altogether when there is no metadata,
// keeping errors and missing-token responses free of an empty result object.
func fronteggActionOutcome(status, message, validUntil, refreshFileAge string) actions.Outcome {
	out := actions.Outcome{Status: status, Message: message}
	if validUntil != "" || refreshFileAge != "" {
		out.Result = fronteggActionResult{ValidUntil: validUntil, RefreshFileAge: refreshFileAge}
	}
	return out
}

// runFronteggAction shares the existing token and login behavior between the
// registered actions. Init waits in the handler goroutine, keeping both the
// request's in-flight mark and the single-login guard held until it finishes.
func runFronteggAction(cfg *config.Config, mgr *fronteggManager, action, realmName, requestPath string) actions.Outcome {
	if mgr == nil {
		return actions.Outcome{Status: "error", Message: "frontegg is not configured in config.json"}
	}
	realm, err := mgr.realm(realmName)
	if err != nil {
		return actions.Outcome{Status: "error", Message: err.Error()}
	}

	switch action {
	case "status":
		rep := mgr.status()
		validUntil, refreshFileAge := "", ""
		if !rep.validUntil.IsZero() {
			validUntil = rep.validUntil.Format(time.RFC3339)
		}
		if rep.refreshFileAge > 0 {
			refreshFileAge = rep.refreshFileAge.String()
		}
		return fronteggActionOutcome(rep.status, "", validUntil, refreshFileAge)

	case "refresh":
		outcome := mgr.refresh(realm)
		validUntil := ""
		if !outcome.validUntil.IsZero() {
			validUntil = outcome.validUntil.Format(time.RFC3339)
		}
		return fronteggActionOutcome(outcome.status, outcome.message, validUntil, "")

	case "init":
		if info, err := os.Stat(requestPath); err == nil && time.Since(info.ModTime()) > fronteggInitMaxAge {
			return actions.Outcome{Status: "error", Message: "init request is older than 10 minutes; send a new one"}
		}
		if !mgr.loginRunning.CompareAndSwap(false, true) {
			return actions.Outcome{Status: "error", Message: "login already in progress"}
		}
		defer mgr.loginRunning.Store(false)

		browserFailed := false
		validUntil, err := mgr.login(realm, func() { browserFailed = true })
		if err != nil {
			message := err.Error()
			if browserFailed {
				// The sign-in may still be finished by hand from the logged URL,
				// so say where to look as well as why this request failed.
				message = "the browser did not open; check the GoApp log on the Mac for the sign-in URL (" + message + ")"
			}
			return actions.Outcome{Status: "error", Message: message}
		}
		return fronteggActionOutcome("signed_in", "", validUntil.Format(time.RFC3339), "")
	}
	return actions.Outcome{Status: "error", Message: "unknown action"}
}
