package poller

import (
	"log"
	"sync/atomic"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/claudecode"
	"github.com/golan2/claude-code-on-the-road/internal/protocol"
)

// statusRequestPollIntervalSeconds controls how often the session folder is
// polled for new NNNNN_status_request_MMM.json files while a request is in flight.
const statusRequestPollIntervalSeconds = 1

// runStatusRequestWatcher polls the session folder for new status_request marker
// files for the current ordinal. For each newly discovered counter, it writes a
// status_response snapshot from tracker unless the request has already finished.
func (p *Poller) runStatusRequestWatcher(
	sessionFolderPath string,
	ordinal string,
	finished *atomic.Bool,
	tracker *claudecode.ProgressTracker,
	done <-chan struct{},
) {
	ticker := time.NewTicker(statusRequestPollIntervalSeconds * time.Second)
	defer ticker.Stop()

	handled := make(map[int]struct{})

	for {
		select {
		case <-ticker.C:
			counters, err := protocol.StatusRequestCounters(sessionFolderPath, ordinal)
			if err != nil {
				log.Printf("ERROR: %v", err)
				continue
			}
			for _, c := range counters {
				if _, ok := handled[c]; ok {
					continue
				}
				if finished.Load() {
					// No status_responses are written once the claude process has
					// finished; the final response will be written instead.
					return
				}
				handled[c] = struct{}{}
				p.writeStatusResponse(protocol.StatusResponsePathFor(sessionFolderPath, ordinal, c), tracker.Snapshot())
			}
		case <-done:
			return
		}
	}
}

// writeStatusResponse writes one status snapshot through the Poller's response writer, like
// every other response, so it also carries the too-large folder warning.
func (p *Poller) writeStatusResponse(path string, progress claudecode.Progress) {
	if err := p.out.Write(path, progress); err != nil {
		log.Printf("ERROR: %v", err)
	}
}
