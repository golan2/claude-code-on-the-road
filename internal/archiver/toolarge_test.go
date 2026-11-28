package archiver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// writeBytes writes a file of n zero bytes at path, creating its parent
// folders; it gives a session folder a known size.
func writeBytes(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, n), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeMarker writes m as folder's too-large marker.
func writeMarker(t *testing.T, folder string, m TooLargeMarker) {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	writeFileAt(t, filepath.Join(folder, TooLargeMarkerName), string(data), time.Now())
}

// readMarker reads folder's too-large marker and fails when it is missing.
func readMarker(t *testing.T, folder string) TooLargeMarker {
	t.Helper()
	m, err := ReadTooLargeMarker(folder)
	if err != nil || m == nil {
		t.Fatalf("marker = %+v, err = %v", m, err)
	}
	return *m
}

func TestFolderWarning(t *testing.T) {
	const (
		limit  = 1 << 20 // 1 MB
		growth = 1 << 20 // 1 MB
		big    = 2 << 20 // over limit
		bigger = 3 << 20 // big grown by exactly one growth step
	)
	now := time.Now()
	flagged := TooLargeMarker{SizeBytes: big, LimitBytes: limit, FlaggedAt: now.Add(-time.Hour).Format(time.RFC3339)}
	wantText := "session folder is 2.0 MB, over the 1 MB archive limit (archiveMaxFolderMB); it will not be archived until it is cleaned up"

	t.Run("when_folder_has_no_marker_then_no_warning_and_no_marker_is_created", func(t *testing.T) {
		folder := t.TempDir()
		writeBytes(t, filepath.Join(folder, "data.bin"), big)

		if got := FolderWarning(folder, limit, growth, now); got != "" {
			t.Errorf("warning = %q, want none", got)
		}
		if exists(filepath.Join(folder, TooLargeMarkerName)) {
			t.Error("marker was created")
		}
	})

	t.Run("when_first_response_after_flagging_then_warns_and_records_warned_bytes", func(t *testing.T) {
		folder := t.TempDir()
		writeBytes(t, filepath.Join(folder, "sub", "data.bin"), big)
		writeMarker(t, folder, flagged)

		if got := FolderWarning(folder, limit, growth, now); got != wantText {
			t.Errorf("warning = %q, want %q", got, wantText)
		}
		m := readMarker(t, folder)
		if m.WarnedBytes < big || m.WarnedAt != now.Format(time.RFC3339) {
			t.Errorf("marker = %+v, want warnedBytes >= %d and warnedAt %s", m, big, now.Format(time.RFC3339))
		}
		if m.SizeBytes != flagged.SizeBytes || m.FlaggedAt != flagged.FlaggedAt {
			t.Errorf("marker = %+v, want the archiver's size and flaggedAt kept", m)
		}
	})

	t.Run("when_folder_grew_less_than_the_step_then_no_warning", func(t *testing.T) {
		folder := t.TempDir()
		writeBytes(t, filepath.Join(folder, "data.bin"), big)
		warned := flagged
		warned.WarnedBytes, warned.WarnedAt = big, now.Add(-time.Hour).Format(time.RFC3339)
		writeMarker(t, folder, warned)

		if got := FolderWarning(folder, limit, growth, now); got != "" {
			t.Errorf("warning = %q, want none", got)
		}
		if m := readMarker(t, folder); m != warned {
			t.Errorf("marker = %+v, want unchanged %+v", m, warned)
		}
	})

	t.Run("when_folder_grew_by_the_step_then_warns_again_and_updates_warned_bytes", func(t *testing.T) {
		folder := t.TempDir()
		writeBytes(t, filepath.Join(folder, "data.bin"), bigger)
		warned := flagged
		warned.WarnedBytes, warned.WarnedAt = big, now.Add(-time.Hour).Format(time.RFC3339)
		writeMarker(t, folder, warned)

		want := "session folder is 3.0 MB, over the 1 MB archive limit (archiveMaxFolderMB); it will not be archived until it is cleaned up"
		if got := FolderWarning(folder, limit, growth, now); got != want {
			t.Errorf("warning = %q, want %q", got, want)
		}
		m := readMarker(t, folder)
		if m.WarnedBytes < bigger || m.WarnedAt != now.Format(time.RFC3339) {
			t.Errorf("marker = %+v, want warnedBytes >= %d and warnedAt %s", m, bigger, now.Format(time.RFC3339))
		}
	})

	t.Run("when_folder_shrank_below_the_configured_limit_then_no_warning_and_marker_removed", func(t *testing.T) {
		folder := t.TempDir()
		writeBytes(t, filepath.Join(folder, "data.bin"), limit/2)
		// The marker's own limit is lower; the configured one decides.
		stale := flagged
		stale.LimitBytes = limit / 4
		writeMarker(t, folder, stale)

		if got := FolderWarning(folder, limit, growth, now); got != "" {
			t.Errorf("warning = %q, want none", got)
		}
		if exists(filepath.Join(folder, TooLargeMarkerName)) {
			t.Error("marker was not removed")
		}
	})

	t.Run("when_marker_is_unreadable_then_warns_and_rewrites_it", func(t *testing.T) {
		folder := t.TempDir()
		writeBytes(t, filepath.Join(folder, "data.bin"), big)
		writeFileAt(t, filepath.Join(folder, TooLargeMarkerName), "not json", now)

		if got := FolderWarning(folder, limit, growth, now); got != wantText {
			t.Errorf("warning = %q, want %q", got, wantText)
		}
		m := readMarker(t, folder)
		if m.WarnedBytes < big || m.SizeBytes < big || m.LimitBytes != limit || m.FlaggedAt != now.Format(time.RFC3339) {
			t.Errorf("marker = %+v, want it rebuilt from the current size", m)
		}
	})

	t.Run("when_two_responses_race_then_only_one_warns", func(t *testing.T) {
		folder := t.TempDir()
		writeBytes(t, filepath.Join(folder, "data.bin"), big)
		writeMarker(t, folder, flagged)

		var wg sync.WaitGroup
		results := make([]string, 2)
		for i := range results {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				results[i] = FolderWarning(folder, limit, growth, now)
			}(i)
		}
		wg.Wait()
		if (results[0] == "") == (results[1] == "") {
			t.Errorf("warnings = %q, want exactly one", results)
		}
	})
}
