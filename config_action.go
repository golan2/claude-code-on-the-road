package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/configpublish"
)

func registerConfigActions(registry *actions.Registry, cfg *config.Config, logf func(format string, args ...any)) {
	registry.Register(actions.Action{
		Name: "copy-config", Summary: "Rewrite the effective config and descriptions in the root folder", Timeout: time.Minute,
		Run: func(ctx context.Context, env actions.Env, raw json.RawMessage) actions.Outcome {
			if err := actions.DecodeArgs(raw, &struct{}{}); err != nil {
				return actions.Outcome{Status: "error", Message: "invalid copy-config args"}
			}
			info, err := os.Stat(env.RequestPath)
			if err != nil {
				return actions.Outcome{Status: "error", Message: "cannot stat copy-config request"}
			}
			if time.Since(info.ModTime()) > fronteggInitMaxAge {
				return actions.Outcome{Status: "error", Message: "copy-config request is older than 10 minutes; send a new one"}
			}
			n, err := configpublish.Publish(cfg, cfg.WatchFolder, logf)
			if err != nil {
				return actions.Outcome{Status: "error", Message: err.Error()}
			}
			return actions.Outcome{Status: "ok", Message: fmt.Sprintf("wrote %s and %s (%d keys)", configpublish.ConfigFileName, configpublish.DocFileName, n)}
		},
	})
}
