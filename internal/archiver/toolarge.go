package archiver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// TooLargeMarkerName is the file the archiver writes into a session folder it
// would not zip because the folder is over archiveMaxFolderMB. It stays in the
// folder, so the oversize is visible from the Drive and a later step can warn
// PC about it, and it is removed when the folder is finally archived.
const TooLargeMarkerName = "__too_large.json"

// TooLargeMarker is the content of TooLargeMarkerName. SizeBytes, LimitBytes
// and FlaggedAt describe the latest archive attempt; WarnedBytes and WarnedAt
// record the size PC was last warned about (0 = never warned) and survive
// every rewrite, so a warning is not repeated for a folder that has not grown.
type TooLargeMarker struct {
	SizeBytes   int64  `json:"sizeBytes"`
	LimitBytes  int64  `json:"limitBytes"`
	FlaggedAt   string `json:"flaggedAt"` // RFC3339
	WarnedBytes int64  `json:"warnedBytes"`
	WarnedAt    string `json:"warnedAt,omitempty"` // RFC3339
}

// ReadTooLargeMarker reads the marker in folder. It returns (nil, nil) when
// the folder has no marker, which is the normal case.
func ReadTooLargeMarker(folder string) (*TooLargeMarker, error) {
	data, err := os.ReadFile(filepath.Join(folder, TooLargeMarkerName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read too-large marker: %w", err)
	}
	var m TooLargeMarker
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse too-large marker in %s: %w", folder, err)
	}
	return &m, nil
}

// tooLargeMu serializes every read-modify-write of a too-large marker. Two
// responses answered at once in one flagged folder would otherwise both read
// the old WarnedBytes before either records the new one, and both warn; the
// archive action re-flagging the folder at that moment could likewise drop a
// warning that was just recorded.
var tooLargeMu sync.Mutex

// writeTooLargeMarker records in folder that it is sizeBytes, over limitBytes,
// as of now. An existing marker's warnedBytes and warnedAt are kept, so
// re-flagging a folder at every start does not forget that PC was warned; an
// unreadable marker is replaced rather than blocking the flag.
func writeTooLargeMarker(folder string, sizeBytes, limitBytes int64, now time.Time) error {
	tooLargeMu.Lock()
	defer tooLargeMu.Unlock()
	m := TooLargeMarker{}
	if old, err := ReadTooLargeMarker(folder); err == nil && old != nil {
		m = *old
	}
	m.SizeBytes = sizeBytes
	m.LimitBytes = limitBytes
	m.FlaggedAt = now.Format(time.RFC3339)
	return saveTooLargeMarker(folder, m)
}

// FolderWarning returns the warning to add to a response written into folder,
// or "" when none is due. Only a folder the archiver flagged (it holds a
// TooLargeMarkerName) is measured, so the common case costs a single stat and
// no walk. limitBytes is the archiveMaxFolderMB configured now, not the limit
// stored in the marker: once the folder is at or below it, the marker is stale
// and is removed. Otherwise PC is warned on the first response after flagging
// (WarnedBytes == 0) and again only once the folder has grown by growthBytes
// since the last warning, so a big session does not repeat the same warning
// on every answer; the warned size is recorded in the marker. An unreadable
// marker is treated as never warned and rewritten. No error is returned: the
// warning is advice added to a response that is written regardless.
func FolderWarning(folder string, limitBytes, growthBytes int64, now time.Time) string {
	path := filepath.Join(folder, TooLargeMarkerName)
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	tooLargeMu.Lock()
	defer tooLargeMu.Unlock()
	m, err := ReadTooLargeMarker(folder)
	switch {
	case err != nil:
		m = &TooLargeMarker{}
	case m == nil:
		return "" // archived or cleaned up since the stat
	}
	_, size, err := treeEntries(context.Background(), folder)
	if err != nil {
		return ""
	}
	if size <= limitBytes {
		os.Remove(path)
		return ""
	}
	if m.WarnedBytes > 0 && size-m.WarnedBytes < growthBytes {
		return ""
	}
	if m.FlaggedAt == "" {
		// Rebuilding an unreadable marker: describe the folder as measured now.
		m.SizeBytes, m.LimitBytes, m.FlaggedAt = size, limitBytes, now.Format(time.RFC3339)
	}
	m.WarnedBytes = size
	m.WarnedAt = now.Format(time.RFC3339)
	// A failed save only means the warning is repeated on the next response,
	// which is better than withholding it now.
	_ = saveTooLargeMarker(folder, *m)
	return fmt.Sprintf("session folder is %s, over the %s archive limit (archiveMaxFolderMB); it will not be archived until it is cleaned up", formatMB(size), formatLimitMB(limitBytes))
}

// saveTooLargeMarker writes m as folder's marker. The caller holds tooLargeMu.
func saveTooLargeMarker(folder string, m TooLargeMarker) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal too-large marker: %w", err)
	}
	if err := os.WriteFile(filepath.Join(folder, TooLargeMarkerName), data, 0o644); err != nil {
		return fmt.Errorf("write too-large marker: %w", err)
	}
	return nil
}
