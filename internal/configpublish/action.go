package configpublish

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/applog"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// Register exposes the "copy-config" action, which rewrites the effective
// config and its descriptions into the root watch folder through Publish. The
// request file must be fresh (actions.RequestMaxAge), so a stale request left
// in the Drive cannot republish the config long after PC asked for it.
func Register(registry *actions.Registry, cfg *config.Config, logf applog.Logf) {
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
			if time.Since(info.ModTime()) > actions.RequestMaxAge {
				return actions.Outcome{Status: "error", Message: "copy-config request is older than 10 minutes; send a new one"}
			}
			n, err := Publish(cfg, cfg.WatchFolder, logf)
			if err != nil {
				return actions.Outcome{Status: "error", Message: err.Error()}
			}
			return actions.Outcome{Status: "ok", Message: fmt.Sprintf("wrote %s and %s (%d keys)", ConfigFileName, DocFileName, n)}
		},
	})
}
