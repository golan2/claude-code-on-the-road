package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/archiver"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// folderGuard is the mutual-exclusion point between the archive action and
// the poll loop. The archiver claims a session folder for the whole time it
// zips and deletes it, and pollOnce holds guard.mu for its entire folder
// scan, skipping held folders — so once claim returns ok, no scan can slip
// between the archiver's check and the dispatch of a request into that
// folder. Unlike inFlightSessions, a held folder is not "a request is
// running" but "the folder itself is about to disappear": even a pending
// request must not be picked up for it.
type folderGuard struct {
	mu   sync.Mutex
	held map[string]bool // session folder full-paths currently being archived
}

func newFolderGuard() *folderGuard {
	return &folderGuard{held: make(map[string]bool)}
}

// claim marks folder held until the returned release is called. ok is false
// when the folder is already held, meaning another archive (or unarchive)
// operation owns it and the caller must leave it alone.
func (g *folderGuard) claim(folder string) (release func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held[folder] {
		return nil, false
	}
	g.held[folder] = true
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(g.held, folder)
	}, true
}

// isHeld reports whether folder is claimed. The caller must already hold
// g.mu: it exists only for pollOnce, which keeps the lock for its whole
// scan so the answer can never go stale between the check and the dispatch.
func (g *folderGuard) isHeld(folder string) bool {
	return g.held[folder]
}

// archiveArgs are the "archive" action's arguments: which sessions to zip,
// or how idle a session must be. Sessions is an explicit name list; the age
// filters pick every session folder old enough. The two age spellings are
// mutually exclusive so a request can never mean two cutoffs at once.
type archiveArgs struct {
	Sessions      []string `json:"sessions,omitempty"`
	OlderThanDays *int     `json:"olderThanDays,omitempty"`
	OlderThan     string   `json:"olderThan,omitempty"`
}

// unarchiveArgs are the "unarchive" action's arguments: the one session to
// restore. Restoring is always a whole session, so there is nothing else to
// choose.
type unarchiveArgs struct {
	Session string `json:"session"`
}

// unarchiveTimeout bounds one restore. It is a named constant because the
// timeout message repeats it.
const unarchiveTimeout = 10 * time.Minute

// registerArchiveActions exposes archiver.ArchiveSessions and
// archiver.Unarchive through the action protocol. Both are in the "archive"
// lock group, since zipping a folder away and restoring one back must never
// overlap: an archive by age could otherwise pick up a session while it is
// being restored, or a restore could race the archive of the same name.
func registerArchiveActions(registry *actions.Registry, cfg *config.Config, guard *folderGuard) {
	registry.Register(actions.Action{
		Name:    "archive",
		Summary: "Zip session folders into _archived and delete them",
		Args: []actions.ArgSpec{
			{Name: "sessions", Type: "[]string", Description: "session folder names to archive; empty selects by age"},
			{Name: "olderThanDays", Type: "int", Description: "archive sessions idle for at least this many days"},
			{Name: "olderThan", Type: "string", Description: "archive sessions last active before this local date, YYYY-MM-DD"},
		},
		Timeout: 15 * time.Minute,
		Group:   "archive",
		Run:     runArchiveAction(cfg, guard),
	})
	registry.Register(actions.Action{
		Name:    "unarchive",
		Summary: "Restore a session folder from _archived",
		Args: []actions.ArgSpec{
			{Name: "session", Type: "string", Required: true, Description: "session folder name"},
		},
		Timeout: unarchiveTimeout,
		Group:   "archive",
		Run:     runUnarchiveAction(cfg),
	})
}

// runUnarchiveAction decodes the args and restores the named session with
// archiver.Unarchive. It needs no folder guard: the restored folder appears
// in the watch folder with a single rename, already complete, so the poller
// can never see it half-written, and the shared lock group keeps the archive
// action away while it runs. Every failure leaves the zip in place, so the
// error message alone tells PC what to fix before retrying.
func runUnarchiveAction(cfg *config.Config) actions.RunFunc {
	return func(ctx context.Context, env actions.Env, raw json.RawMessage) actions.Outcome {
		var args unarchiveArgs
		if err := actions.DecodeArgs(raw, &args); err != nil {
			return actions.Outcome{Status: "error", Message: err.Error()}
		}
		if args.Session == "" {
			return actions.Outcome{Status: "error", Message: "unarchive needs session"}
		}

		report, err := archiver.Unarchive(ctx, cfg.WatchFolder, args.Session, time.Now())
		if err != nil {
			if ctx.Err() != nil {
				return actions.Outcome{Status: "error", Message: fmt.Sprintf("timed out after %s; nothing was restored", unarchiveTimeout)}
			}
			return actions.Outcome{Status: "error", Message: err.Error()}
		}
		log.Printf("unarchive: restored %s (%d files) from %s", args.Session, report.Files, report.From)
		if !report.ZipDeleted {
			log.Printf("WARN: unarchive: restored %s but could not delete %s", args.Session, report.From)
		}
		return actions.Outcome{Status: "ok", Result: &report}
	}
}

// runArchiveAction decodes and validates the args, then runs the same
// ArchiveSessions the startup archiver uses — with two additions only the
// action needs: the caller's own folder is protected (it still has to
// receive the response) and every folder is claimed against the poller.
// The report is always returned as Result, even on timeout, so PC can see
// exactly how far the run got. Skipped sessions alone are not an error:
// "kept" is a legitimate outcome, not a failure.
func runArchiveAction(cfg *config.Config, guard *folderGuard) actions.RunFunc {
	return func(ctx context.Context, env actions.Env, raw json.RawMessage) actions.Outcome {
		var args archiveArgs
		if err := actions.DecodeArgs(raw, &args); err != nil {
			return actions.Outcome{Status: "error", Message: err.Error()}
		}

		var olderThan time.Time
		now := time.Now()
		switch {
		case args.OlderThanDays != nil && args.OlderThan != "":
			return actions.Outcome{Status: "error", Message: "olderThanDays and olderThan are mutually exclusive"}
		case args.OlderThanDays != nil:
			if *args.OlderThanDays < 1 {
				return actions.Outcome{Status: "error", Message: "olderThanDays must be at least 1"}
			}
			olderThan = now.AddDate(0, 0, -*args.OlderThanDays)
		case args.OlderThan != "":
			// ParseInLocation keeps the cutoff in the Mac's timezone: "older
			// than 2026-01-01" means midnight local time, matching how the
			// folder mtimes PC sees are produced.
			day, err := time.ParseInLocation("2006-01-02", args.OlderThan, time.Local)
			if err != nil {
				return actions.Outcome{Status: "error", Message: "olderThan must be a local date YYYY-MM-DD: " + err.Error()}
			}
			olderThan = day
		}
		if len(args.Sessions) == 0 && olderThan.IsZero() {
			return actions.Outcome{Status: "error", Message: "archive needs sessions, olderThanDays or olderThan"}
		}

		report := archiver.ArchiveSessions(ctx, cfg.WatchFolder, archiver.Options{
			Sessions:       args.Sessions,
			OlderThan:      olderThan,
			MaxFolderBytes: int64(cfg.ArchiveMaxFolderMB) << 20,
			Caller:         env.RequestPath,
			Claim:          guard.claim,
			Logf:           log.Printf,
			Now:            now,
		})
		if ctx.Err() != nil {
			return actions.Outcome{Status: "error", Message: "timed out after 15m0s; see result for what was done", Result: &report}
		}
		return actions.Outcome{Status: "ok", Result: &report}
	}
}
