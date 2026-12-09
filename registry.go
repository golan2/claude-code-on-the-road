package main

import (
	"log"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/archiver"
	"github.com/golan2/claude-code-on-the-road/internal/aws"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/configpublish"
	"github.com/golan2/claude-code-on-the-road/internal/folderlock"
	"github.com/golan2/claude-code-on-the-road/internal/frontegg"
)

// newActionRegistry builds the actions GoApp advertises to PC, keeping
// discovery and dispatch backed by the same registry. Each action registers
// from the package that owns its code; this function only wires them
// together. guard is the one the poller consults (see poller.Guard), handed to
// archiver.Register so the archive actions and the poller exclude each other
// through the same lock.
func newActionRegistry(cfg *config.Config, fronteggMgr *frontegg.Manager, guard *folderlock.Guard) *actions.Registry {
	if guard == nil {
		guard = folderlock.New()
	}
	registry := actions.NewRegistry()
	frontegg.Register(registry, cfg, fronteggMgr)
	aws.Register(registry, cfg, aws.NewDeps(cfg, log.Printf))
	configpublish.Register(registry, cfg, log.Printf)
	archiver.Register(registry, cfg, guard)
	return registry
}
