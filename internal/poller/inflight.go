package poller

import (
	"sync"

	"github.com/golan2/claude-code-on-the-road/internal/applog"
)

// inFlightSessions keeps track of all Claude Code invocations that are in progress and awaiting a response.
// The mutex prevents having 2 Claude Code invocations in flight for the same folder at once, which would
// cause confusion when responses come back. Unlike inFlightKeyed below, a folder's mark here is a real
// concurrency gate: it stays set for the entire duration of processRequest, genuinely serializing Claude
// Code requests one at a time per folder — not just protecting a map.
type inFlightSessions struct {
	mu         sync.Mutex
	processing map[string]bool // a set of all in flight sessions folder full-paths
}

func newInFlightSessions() *inFlightSessions {
	return &inFlightSessions{processing: make(map[string]bool)}
}

func (s *inFlightSessions) tryMark(folder string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.processing[folder] {
		return false
	}
	s.processing[folder] = true
	return true
}

func (s *inFlightSessions) unmark(folder string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.processing, folder)
}

// inFlightKeyed tracks an arbitrary set of string keys currently being
// processed. It backs exec-request and config-request de-duplication: unlike
// regular requests, "pending" for these is derived purely from "no response
// file yet" (protocol.PendingExecRequests / PendingConfigRequests), with no
// separate marker for "already dispatched, still running". Without this, an
// exec-request whose command runs longer than one poll tick gets re-dispatched
// as a brand-new goroutine on every subsequent tick that still finds no
// response file — running the same command multiple times concurrently,
// each invocation racing the others to write the final response.
//
// Its mutex is purely bookkeeping, not a concurrency gate the way
// inFlightSessions' is: tryMark/unmark only ever hold it for the instant it
// takes to check-and-set (or delete) one map entry, never while the exec
// command or config lookup itself runs. It never blocks two different
// ordinals, or the same ordinal in two different folders, from running fully
// concurrently — it only ever prevents the exact same (folder, ordinal) pair
// from being dispatched twice.
type inFlightKeyed struct {
	mu         sync.Mutex
	processing map[string]bool
}

func newInFlightKeyed() *inFlightKeyed {
	return &inFlightKeyed{processing: make(map[string]bool)}
}

func (s *inFlightKeyed) tryMark(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.processing[key] {
		return false
	}
	s.processing[key] = true
	return true
}

func (s *inFlightKeyed) unmark(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.processing, key)
}

// start runs run in a goroutine unless key is already in flight. The goroutine
// is wrapped in applog.RecoverPanic under label and releases key when run
// returns, however it returns.
func (s *inFlightKeyed) start(key, label string, run func()) {
	if !s.tryMark(key) {
		return
	}
	go func() {
		defer applog.RecoverPanic(label)
		defer s.unmark(key)
		run()
	}()
}

// execConfigKey builds the de-duplication key for one ordinal within one
// session folder, shared by every request type that uses an inFlightKeyed.
func execConfigKey(folder, ordinal string) string {
	return folder + ":" + ordinal
}
