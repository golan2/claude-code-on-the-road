package aws

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// Register exposes the aws-login action: it resolves the requested
// environment's AWS profile and hands the sign-in to the deps.
func Register(registry *actions.Registry, cfg *config.Config, deps *Deps) {
	registry.Register(actions.Action{
		Name: "aws-login", Summary: "Sign in to AWS SSO in Chrome on the Mac",
		Args:    []actions.ArgSpec{{Name: "env", Type: "string", Enum: config.EnvironmentNames(cfg), Default: "prod"}},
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
				return actions.Outcome{Status: "error", Message: fmt.Sprintf("unknown env %q, known: %s", args.Env, strings.Join(config.EnvironmentNames(cfg), ", "))}
			}
			if strings.TrimSpace(target.AwsProfile) == "" {
				return actions.Outcome{Status: "error", Message: "environment has no AWS profile"}
			}
			return deps.Login(ctx, target.AwsProfile, env.RequestPath)
		},
	})
}
