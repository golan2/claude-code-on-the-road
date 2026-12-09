// Package poller is GoApp's request engine. On every tick it scans the watch
// folder for pending requests (see package protocol) and runs each one in its
// own goroutine: Claude Code, exec, config, check, cancel and action requests,
// plus the status and update requests that reach a running Claude Code request.
//
// A Poller owns all of the in-flight bookkeeping that keeps one request from
// being dispatched twice, so nothing here is shared with the rest of GoApp
// except what New is handed.
package poller

import (
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/applog"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/protocol"
	"github.com/golan2/claude-code-on-the-road/internal/response"
)

// Guard is the mutual-exclusion point between the poll loop and whatever
// removes session folders from under it (the archive action). PollOnce holds
// the guard's lock for its whole folder scan and skips held folders, so once an
// archive has claimed a folder no scan can slip in and dispatch a request into
// the folder it is about to zip and delete.
type Guard interface {
	// Lock and Unlock bracket one scan. While locked, no folder can be claimed.
	Lock()
	Unlock()
	// IsHeld reports whether folder is claimed. The caller must hold the lock.
	IsHeld(folder string) bool
}

// Poller scans the watch folder and dispatches pending requests. Build one
// with New and call PollOnce on every tick.
type Poller struct {
	cfg      *config.Config
	registry *actions.Registry
	guard    Guard
	out      *response.Writer

	// sem caps how many Claude Code requests run at once.
	sem chan struct{}

	claude     *inFlightSessions // Claude Code requests, one per folder
	execs      *inFlightKeyed    // exec and check requests
	configs    *inFlightKeyed
	cancels    *inFlightKeyed
	actionReqs *inFlightKeyed
}

// New returns a Poller for cfg.WatchFolder. Action requests are dispatched to
// registry, guard excludes folders being archived from every scan, and out
// writes every response.
func New(cfg *config.Config, registry *actions.Registry, guard Guard, out *response.Writer) *Poller {
	return &Poller{
		cfg:        cfg,
		registry:   registry,
		guard:      guard,
		out:        out,
		sem:        make(chan struct{}, cfg.MaxConcurrentSessions),
		claude:     newInFlightSessions(),
		execs:      newInFlightKeyed(),
		configs:    newInFlightKeyed(),
		cancels:    newInFlightKeyed(),
		actionReqs: newInFlightKeyed(),
	}
}

// PollOnce makes one pass over the watch folder, starting a goroutine for every
// pending request that is not already in flight.
func (p *Poller) PollOnce() {
	folders, err := protocol.DiscoverSessionFolders(p.cfg.WatchFolder)
	if err != nil {
		log.Printf("ERROR: %v", err)
		return
	}
	// The folder guard is held for the whole scan: an archive action claims
	// a folder through the same mutex, so once its claim returns there is no
	// scan between that check and the dispatch of a request into the folder
	// it is about to zip and delete. Held folders are skipped outright —
	// even a pending request in one must wait for the archive to finish.
	p.guard.Lock()
	defer p.guard.Unlock()
	for _, folder := range folders {
		if p.guard.IsHeld(folder) {
			continue
		}
		p.pollFolder(folder)
	}
}

// pollFolder dispatches every kind of pending request in one session folder.
func (p *Poller) pollFolder(folder string) {
	p.pollCancels(folder)

	// Update requests for a running request are applied by its own watcher;
	// the ones that can no longer reach a request are answered here.
	p.rejectStaleUpdates(folder)

	p.pollClaude(folder)
	p.pollChecks(folder)
	if !p.pollExecs(folder) || !p.pollConfigs(folder) {
		return
	}

	// Action requests likewise bypass the per-session lock: an action is
	// not a prompt and must answer (or refuse a busy group) even while a
	// Claude Code request is running in this folder.
	p.pollActions(folder)
}

// pollCancels dispatches cancel requests. They are checked before the folder's
// in-flight gate, since the gate stays held for the whole Claude Code run they
// need to interrupt.
func (p *Poller) pollCancels(folder string) {
	ordinals, err := protocol.PendingCancelRequests(folder)
	if err != nil {
		log.Printf("ERROR: %v", err)
	}
	for _, ordinal := range ordinals {
		p.cancels.start(execConfigKey(folder, ordinal), panicLabel("cancel", folder, ordinal), func() {
			p.processCancelRequest(folder, ordinal)
		})
	}
}

// pollClaude starts the folder's next pending Claude Code request, unless one
// is already running in it.
func (p *Poller) pollClaude(folder string) {
	if !p.claude.tryMark(folder) {
		return
	}
	ordinal, requestFilePath, found, err := protocol.NextPendingRequest(folder)
	if err != nil {
		log.Printf("ERROR: %v", err)
		p.claude.unmark(folder)
		return
	}
	if !found {
		p.claude.unmark(folder)
		return
	}
	go func() {
		defer applog.RecoverPanic(fmt.Sprintf("processRequest[%s][request_%s]", filepath.Base(folder), ordinal))
		p.sem <- struct{}{}
		defer func() {
			<-p.sem
			p.claude.unmark(folder)
		}()
		p.processRequest(folder, ordinal, requestFilePath)
	}()
}

func (p *Poller) pollChecks(folder string) {
	requests, err := protocol.PendingCheckRequests(folder)
	if err != nil {
		log.Printf("ERROR: %v", err)
	}
	for _, req := range requests {
		p.execs.start(execConfigKey(folder, req.Ordinal)+"_check", panicLabel("check", folder, req.Ordinal), func() {
			p.processCheckRequest(folder, req.Ordinal, req.Path)
		})
	}
}

// pollExecs dispatches exec requests. It reports false when the folder could
// not be read, in which case the rest of the folder is skipped this tick.
func (p *Poller) pollExecs(folder string) bool {
	requests, err := protocol.PendingExecRequests(folder)
	if err != nil {
		log.Printf("ERROR: %v", err)
		return false
	}
	for _, req := range requests {
		p.execs.start(execConfigKey(folder, req.Ordinal), panicLabel("exec", folder, req.Ordinal), func() {
			p.processExecRequest(folder, req.Ordinal, req.Path)
		})
	}
	return true
}

// pollConfigs dispatches config requests, with the same contract as pollExecs.
func (p *Poller) pollConfigs(folder string) bool {
	requests, err := protocol.PendingConfigRequests(folder)
	if err != nil {
		log.Printf("ERROR: %v", err)
		return false
	}
	for _, req := range requests {
		p.configs.start(execConfigKey(folder, req.Ordinal), panicLabel("config", folder, req.Ordinal), func() {
			p.processConfigRequest(folder, req.Ordinal, req.Path)
		})
	}
	return true
}

// panicLabel names a request's goroutine in a recovered-panic log line, e.g.
// processExecRequest[session][exec_00007].
func panicLabel(kind, folder, ordinal string) string {
	return fmt.Sprintf("process%sRequest[%s][%s_%s]", strings.ToUpper(kind[:1])+kind[1:], filepath.Base(folder), kind, ordinal)
}
