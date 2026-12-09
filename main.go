// Command claude-code-on-the-road (GoApp) bridges voice-command sessions from a
// phone to Claude Code on this Mac. PhoneClaude drops numbered request files
// into session folders under a locally-synced Google Drive folder, GoApp polls
// that folder, runs each request (Claude Code, shell command, config lookup,
// pre-flight check, action) and writes the response beside it.
//
// This file only loads the configuration, wires the pieces together and runs
// the poll loop; the work itself lives in the internal packages.
package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/applog"
	"github.com/golan2/claude-code-on-the-road/internal/archiver"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/configpublish"
	"github.com/golan2/claude-code-on-the-road/internal/folderlock"
	"github.com/golan2/claude-code-on-the-road/internal/frontegg"
	"github.com/golan2/claude-code-on-the-road/internal/instructions"
	"github.com/golan2/claude-code-on-the-road/internal/poller"
	"github.com/golan2/claude-code-on-the-road/internal/protocol"
	"github.com/golan2/claude-code-on-the-road/internal/response"
	"github.com/golan2/claude-code-on-the-road/internal/skillscopy"
	"github.com/golan2/claude-code-on-the-road/internal/startupmarker"
)

func main() {
	cfg, err := config.Load("config.json")
	if err != nil {
		log.Printf("ERROR: %v", err)
		os.Exit(1)
	}

	logFile, err := applog.Init(cfg.LogFile)
	if err != nil {
		// Not fatal — GoApp keeps running with stdout-only logging rather
		// than refusing to start over a log file it can't open.
		log.Printf("ERROR: %v", err)
	} else {
		defer logFile.Close()
	}
	log.Printf("GoApp starting up (pid %d), logging to %s", os.Getpid(), cfg.LogFile)
	for _, w := range cfg.Warnings {
		log.Printf("WARNING: %s", w)
	}

	startupmarker.WarnIfAnotherRunning(cfg.WatchFolder)
	startedAt := time.Now()
	startup := startupmarker.New(filepath.Join(cfg.WatchFolder, startupmarker.FileName), startedAt, os.Getpid())
	if err := startup.Write(startedAt); err != nil {
		log.Printf("ERROR: %v", err)
	}
	instructions.Sync(instructions.FolderName, cfg.WatchFolder, log.Printf)
	if _, err := configpublish.Publish(cfg, cfg.WatchFolder, log.Printf); err != nil {
		log.Printf("ERROR: %v", err)
	}

	guard := folderlock.New()
	fronteggMgr := frontegg.New(cfg, log.Printf)
	if accessPath, refreshPath, _, err := frontegg.DefaultPaths(); err == nil {
		frontegg.WarnFilePermissions(accessPath, refreshPath, log.Printf)
	}
	registry := newActionRegistry(cfg, fronteggMgr, guard)

	protocol.PrintRecentSessions(cfg.WatchFolder)

	// Archive idle sessions before polling starts, so nothing is in flight.
	if cfg.ArchiveAfterDays > 0 {
		archiver.Run(context.Background(), cfg.WatchFolder, cfg.ArchiveAfterDays, cfg.ArchiveMaxFolderMB, time.Now(), log.Printf)
	}

	skillscopy.StartLoop(skillscopy.Config{
		SkillPaths: cfg.SkillPaths,
		CopyDir:    cfg.SkillsCopyDir,
	}, time.Duration(cfg.SkillsCopyIntervalSeconds)*time.Second)

	p := poller.New(cfg, registry, guard, newResponseWriter(cfg))
	ticker := time.NewTicker(time.Duration(cfg.PollIntervalSeconds) * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		if err := startup.Write(time.Now()); err != nil {
			log.Printf("ERROR: %v", err)
		}
		p.PollOnce()
	}
}

// newResponseWriter returns the writer every response goes through. When the
// archiver limit is configured, a response written into a folder the archiver
// flagged as too large warns PC about it, so the folder gets cleaned up
// instead of silently never being archived.
func newResponseWriter(cfg *config.Config) *response.Writer {
	if cfg.ArchiveMaxFolderMB <= 0 {
		return response.NewWriter(nil)
	}
	limitBytes := int64(cfg.ArchiveMaxFolderMB) << 20
	growthBytes := int64(cfg.ArchiveWarnGrowthMB) << 20
	return response.NewWriter(func(folder string) string {
		return archiver.FolderWarning(folder, limitBytes, growthBytes, time.Now())
	})
}
