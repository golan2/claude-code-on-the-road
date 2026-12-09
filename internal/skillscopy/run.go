package skillscopy

import (
	"log"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/applog"
)

// runOnce performs one Sync pass using cfg's skill settings. Called once at
// startup (before any session is ever launched, so the very first Claude Code
// invocation already sees a populated CopyDir) and then on every StartLoop
// tick thereafter. A nil cfg.SkillPaths (never configured) makes Sync a no-op,
// not an error.
func runOnce(cfg Config) {
	err := Sync(cfg, log.Printf)
	if err != nil {
		log.Printf("ERROR: %v", err)
	}
}

// StartLoop runs one Sync pass now and then one every interval, in its own
// goroutine, for the life of the process. Errors are logged with log.Printf,
// never returned. interval must be positive.
func StartLoop(cfg Config, interval time.Duration) {
	runOnce(cfg)
	go func() {
		defer applog.RecoverPanic("skillsCopyLoop")
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for range ticker.C {
			runOnce(cfg)
		}
	}()
}
