// Package folderlock is the mutual-exclusion point between the archive
// action and the poll loop. The archiver claims a session folder for the
// whole time it zips and deletes it, and the poller (see poller.Guard, which
// Guard satisfies) holds the lock for its entire folder scan, skipping held
// folders — so once Claim returns ok, no scan can slip between the
// archiver's check and the dispatch of a request into that folder. A held
// folder is not "a request is running" but "the folder itself is about to
// disappear": even a pending request must not be picked up for it.
package folderlock

import "sync"

// Guard is the mutual-exclusion point between the archive action and the
// poll loop. The archiver claims a session folder for the whole time it
// zips and deletes it, and the poller (see poller.Guard, which Guard
// satisfies) holds the lock for its entire folder scan, skipping held
// folders — so once Claim returns ok, no scan can slip between the
// archiver's check and the dispatch of a request into that folder. A held
// folder is not "a request is running" but "the folder itself is about to
// disappear": even a pending request must not be picked up for it.
type Guard struct {
	mu   sync.Mutex
	held map[string]bool // session folder full-paths currently being archived
}

// New returns an empty Guard.
func New() *Guard {
	return &Guard{held: make(map[string]bool)}
}

// Claim marks folder held until the returned release is called. ok is false
// when the folder is already held, meaning another archive (or unarchive)
// operation owns it and the caller must leave it alone.
func (g *Guard) Claim(folder string) (release func(), ok bool) {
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

// Lock blocks every Claim until Unlock. The poller holds it for a whole
// scan so the answer IsHeld gives can never go stale between the check and
// the dispatch.
func (g *Guard) Lock() { g.mu.Lock() }

// Unlock ends the scan Lock began.
func (g *Guard) Unlock() { g.mu.Unlock() }

// IsHeld reports whether folder is claimed. The caller must hold the lock
// (Lock): it exists only for the poller's scan.
func (g *Guard) IsHeld(folder string) bool {
	return g.held[folder]
}
