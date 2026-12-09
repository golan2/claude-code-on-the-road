// Package startupmarker maintains goapp_started.json, the file GoApp keeps in
// the watch folder root (not in any session folder) so PhoneClaude and the user
// can tell whether GoApp is alive and when it last started. startedAt and pid
// are written once at startup; heartbeat is rewritten on every poll tick. At
// startup, WarnIfAnotherRunning reads the previous marker before it is
// overwritten, to warn when another GoApp may still be polling the same folder.
package startupmarker

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/atomicfile"
)

// FileName is the marker's file name inside the watch folder.
const FileName = "goapp_started.json"

// Marker is the on-disk shape of goapp_started.json. Times are RFC 3339.
type Marker struct {
	StartedAt string `json:"startedAt"`
	PID       int    `json:"pid"`
	Heartbeat string `json:"heartbeat,omitempty"`
}

// Writer rewrites one marker file. It keeps startedAt and pid in memory, so a
// heartbeat never has to read the file back. It is not safe for concurrent use:
// GoApp calls it only from the main poll loop.
type Writer struct {
	path   string
	marker Marker
}

// New returns a Writer for the marker at path, recording startedAt and pid.
// It does not touch the file; call Write to create it.
func New(path string, startedAt time.Time, pid int) *Writer {
	return &Writer{
		path:   path,
		marker: Marker{StartedAt: startedAt.Format(time.RFC3339), PID: pid},
	}
}

// Write sets heartbeat to now and replaces the file atomically (see
// atomicfile.Write), so a reader never sees a partial file.
func (w *Writer) Write(now time.Time) error {
	w.marker.Heartbeat = now.Format(time.RFC3339)
	data, err := json.MarshalIndent(w.marker, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", FileName, err)
	}
	if err := atomicfile.Write(w.path, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", FileName, err)
	}
	return nil
}

// WarnIfAnotherRunning logs a WARNING when the marker left by the previous start
// in watchFolder names a different process that is still alive. Two GoApps
// polling the same folder each keep their own in-flight state, so both pick up
// and run every request, and every log line appears twice. It only warns; it
// never stops either process. It can only see the most recent earlier start,
// because each start overwrites the marker, and a reused PID is possible, which
// is why the other process's command line is printed for judgment.
func WarnIfAnotherRunning(watchFolder string) {
	data, err := os.ReadFile(filepath.Join(watchFolder, FileName))
	if err != nil {
		return
	}
	var prev Marker
	if err := json.Unmarshal(data, &prev); err != nil || prev.PID <= 0 || prev.PID == os.Getpid() {
		return
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(prev.PID), "-o", "command=").Output()
	command := strings.TrimSpace(string(out))
	if err != nil || command == "" {
		return
	}
	if len(command) > 160 {
		command = command[:160] + "..."
	}
	log.Printf("WARNING: another GoApp may already be running: pid %d, started %s, command: %s", prev.PID, prev.StartedAt, command)
}
