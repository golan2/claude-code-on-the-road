package archiver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeSession creates root/name as an answered session (request and
// response, both at mtime) and returns its path.
func writeSession(t *testing.T, root, name string, mtime time.Time) string {
	t.Helper()
	folder := filepath.Join(root, name)
	writeFileAt(t, filepath.Join(folder, "00001_cc_request.json"), "{}", mtime)
	writeFileAt(t, filepath.Join(folder, "00001_cc_response.json"), "{}", mtime)
	return folder
}

// skipReason returns the reason name was skipped in report, and whether it was.
func skipReason(report Report, name string) (Skipped, bool) {
	for _, s := range report.Skipped {
		if s.Session == name {
			return s, true
		}
	}
	return Skipped{}, false
}

// zippedNames returns the sessions report zipped, in order.
func zippedNames(report Report) []string {
	var names []string
	for _, z := range report.Zipped {
		names = append(names, z.Session)
	}
	return names
}

func TestArchiveSessions(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	old := now.Add(-40 * 24 * time.Hour)
	cutoff := now.Add(-30 * 24 * time.Hour)
	recent := now.Add(-time.Hour).Truncate(time.Second)

	t.Run("when_session_is_idle_then_it_is_zipped_and_folder_removed", func(t *testing.T) {
		root := t.TempDir()
		folder := writeSession(t, root, "idle", old)
		writeFileAt(t, filepath.Join(folder, "sub", "notes.txt"), "hi", old)
		writeSession(t, root, "fresh", now)

		report := ArchiveSessions(ctx, root, Options{OlderThan: cutoff})

		if got := zippedNames(report); len(got) != 1 || got[0] != "idle" {
			t.Fatalf("zipped = %v", got)
		}
		if len(report.Skipped) != 0 {
			t.Errorf("skipped = %+v", report.Skipped)
		}
		if exists(folder) {
			t.Error("idle folder should be removed")
		}
		if !exists(filepath.Join(root, "fresh")) {
			t.Error("fresh folder should stay")
		}
		zipPath := filepath.Join(root, "_archived", "idle.zip")
		info, err := os.Stat(zipPath)
		if err != nil {
			t.Fatal(err)
		}
		z := report.Zipped[0]
		if z.Zip != "_archived/idle.zip" || z.Files != 3 || z.Bytes != 6 || z.ZipBytes != info.Size() {
			t.Errorf("zipped = %+v (zip is %d bytes)", z, info.Size())
		}
		if report.Deleted != (Deleted{Files: 3, Folders: 1}) {
			t.Errorf("deleted = %+v", report.Deleted)
		}
		if report.Totals != (Totals{Files: 3, Bytes: 6, ZipBytes: info.Size()}) {
			t.Errorf("totals = %+v", report.Totals)
		}
		names := zipNames(t, zipPath)
		for _, want := range []string{"idle/", "idle/00001_cc_request.json", "idle/00001_cc_response.json", "idle/sub/", "idle/sub/notes.txt"} {
			if !names[want] {
				t.Errorf("zip entries = %v, missing %s", names, want)
			}
		}
		if len(names) != 5 {
			t.Errorf("zip entries = %v", names)
		}
	})

	t.Run("when_old_request_is_unanswered_then_session_is_still_archived", func(t *testing.T) {
		root := t.TempDir()
		folder := writeSession(t, root, "stuck", old)
		writeFileAt(t, filepath.Join(folder, "00002_cc_request.json"), "{}", old)

		report := ArchiveSessions(ctx, root, Options{OlderThan: cutoff})

		if got := zippedNames(report); len(got) != 1 || got[0] != "stuck" {
			t.Fatalf("zipped = %v, skipped = %+v", got, report.Skipped)
		}
		if exists(folder) {
			t.Error("folder should be removed")
		}
	})

	t.Run("when_sessions_are_named_without_age_then_only_those_are_archived", func(t *testing.T) {
		root := t.TempDir()
		writeSession(t, root, "a", now)
		writeSession(t, root, "b", now)
		writeSession(t, root, "c", now)

		report := ArchiveSessions(ctx, root, Options{Sessions: []string{"a", "b"}})

		if got := zippedNames(report); len(got) != 2 || got[0] != "a" || got[1] != "b" {
			t.Fatalf("zipped = %v, skipped = %+v", got, report.Skipped)
		}
		if !exists(filepath.Join(root, "c")) {
			t.Error("unnamed session must stay")
		}
	})

	t.Run("when_named_session_is_too_recent_then_it_is_skipped_as_active", func(t *testing.T) {
		root := t.TempDir()
		writeSession(t, root, "busy", recent)

		report := ArchiveSessions(ctx, root, Options{Sessions: []string{"busy"}, OlderThan: cutoff})

		s, ok := skipReason(report, "busy")
		if !ok || s.Reason != "active since "+recent.Format(time.RFC3339) {
			t.Fatalf("skipped = %+v", report.Skipped)
		}
		if !exists(filepath.Join(root, "busy")) {
			t.Error("folder must be kept")
		}
	})

	t.Run("when_unnamed_session_is_too_recent_then_it_is_left_out_silently", func(t *testing.T) {
		root := t.TempDir()
		writeSession(t, root, "busy", recent)

		report := ArchiveSessions(ctx, root, Options{OlderThan: cutoff})

		if len(report.Zipped) != 0 || len(report.Skipped) != 0 {
			t.Fatalf("report = %+v", report)
		}
	})

	t.Run("when_named_session_does_not_exist_then_it_is_skipped", func(t *testing.T) {
		root := t.TempDir()

		report := ArchiveSessions(ctx, root, Options{Sessions: []string{"ghost"}})

		if s, ok := skipReason(report, "ghost"); !ok || s.Reason != "no such session folder" {
			t.Fatalf("skipped = %+v", report.Skipped)
		}
	})

	t.Run("when_session_is_the_callers_own_then_it_is_skipped", func(t *testing.T) {
		root := t.TempDir()
		me := writeSession(t, root, "me", old)
		writeSession(t, root, "other", old)

		report := ArchiveSessions(ctx, root, Options{Caller: filepath.Join(me, "00002_action_request.json")})

		if s, ok := skipReason(report, "me"); !ok || s.Reason != "this is the requesting session" {
			t.Fatalf("skipped = %+v", report.Skipped)
		}
		if got := zippedNames(report); len(got) != 1 || got[0] != "other" {
			t.Errorf("zipped = %v", got)
		}
		if !exists(me) {
			t.Error("caller's folder must be kept")
		}
	})

	t.Run("when_claim_fails_then_session_is_skipped_as_busy", func(t *testing.T) {
		root := t.TempDir()
		folder := writeSession(t, root, "claimed", old)
		claim := func(string) (func(), bool) { return nil, false }

		report := ArchiveSessions(ctx, root, Options{Claim: claim})

		if s, ok := skipReason(report, "claimed"); !ok || s.Reason != "session is busy" {
			t.Fatalf("skipped = %+v", report.Skipped)
		}
		if !exists(folder) {
			t.Error("folder must be kept")
		}
	})

	t.Run("when_claim_succeeds_then_it_is_released_after_archiving", func(t *testing.T) {
		root := t.TempDir()
		folder := writeSession(t, root, "claimed", old)
		var claimed, released []string
		claim := func(f string) (func(), bool) {
			claimed = append(claimed, f)
			return func() {
				if exists(f) {
					t.Error("released before the folder was deleted")
				}
				released = append(released, f)
			}, true
		}

		report := ArchiveSessions(ctx, root, Options{Claim: claim})

		if len(report.Zipped) != 1 || len(claimed) != 1 || claimed[0] != folder || len(released) != 1 {
			t.Fatalf("report = %+v, claimed = %v, released = %v", report, claimed, released)
		}
	})

	t.Run("when_folder_is_over_the_size_limit_then_it_is_kept_and_flagged", func(t *testing.T) {
		root := t.TempDir()
		folder := writeSession(t, root, "big", old)
		writeFileAt(t, filepath.Join(folder, "blob.bin"), "0123456789ab", old)
		var logs []string
		logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

		report := ArchiveSessions(ctx, root, Options{MaxFolderBytes: 10, Logf: logf, Now: now})

		s, ok := skipReason(report, "big")
		if !ok || !strings.HasPrefix(s.Reason, "folder too large: 0.0 MB, limit ") || s.Bytes != 16 {
			t.Fatalf("skipped = %+v", report.Skipped)
		}
		if len(logs) != 1 || !strings.HasPrefix(logs[0], "WARN: archiver: skipped big - folder is 0.0 MB, over the ") ||
			!strings.HasSuffix(logs[0], " limit (archiveMaxFolderMB)") {
			t.Errorf("logs = %q", logs)
		}
		marker, err := ReadTooLargeMarker(folder)
		if err != nil || marker == nil {
			t.Fatalf("marker = %+v, err = %v", marker, err)
		}
		if marker.SizeBytes != 16 || marker.LimitBytes != 10 || marker.FlaggedAt != now.Format(time.RFC3339) || marker.WarnedBytes != 0 {
			t.Errorf("marker = %+v", marker)
		}
		if exists(filepath.Join(root, "_archived", "big.zip")) {
			t.Error("no zip may be written")
		}
	})

	t.Run("when_previously_flagged_folder_is_archived_then_marker_is_removed", func(t *testing.T) {
		root := t.TempDir()
		folder := writeSession(t, root, "shrunk", old)
		if err := writeTooLargeMarker(folder, 999, 10, old); err != nil {
			t.Fatal(err)
		}

		report := ArchiveSessions(ctx, root, Options{MaxFolderBytes: bytesPerMB})

		if len(report.Zipped) != 1 || report.Zipped[0].Files != 2 || report.Zipped[0].Bytes != 4 {
			t.Fatalf("report = %+v", report)
		}
		if names := zipNames(t, filepath.Join(root, "_archived", "shrunk.zip")); names["shrunk/"+TooLargeMarkerName] {
			t.Errorf("marker must not be zipped: %v", names)
		}
	})

	t.Run("when_zip_exists_then_session_is_skipped", func(t *testing.T) {
		root := t.TempDir()
		folder := writeSession(t, root, "dup", old)
		writeFileAt(t, filepath.Join(root, "_archived", "dup.zip"), "x", old)

		report := ArchiveSessions(ctx, root, Options{})

		if s, ok := skipReason(report, "dup"); !ok || s.Reason != "_archived/dup.zip already exists" {
			t.Fatalf("skipped = %+v", report.Skipped)
		}
		if !exists(folder) {
			t.Error("folder must be kept")
		}
	})

	t.Run("when_folder_changes_between_zip_and_delete_then_zip_is_removed_and_folder_kept", func(t *testing.T) {
		root := t.TempDir()
		folder := writeSession(t, root, "live", old)
		orig := beforeRelist
		beforeRelist = func(f string) { writeFileAt(t, filepath.Join(f, "00002_cc_request.json"), "{}", now) }
		t.Cleanup(func() { beforeRelist = orig })

		report := ArchiveSessions(ctx, root, Options{})

		if s, ok := skipReason(report, "live"); !ok || s.Reason != "live changed while archiving" {
			t.Fatalf("skipped = %+v", report.Skipped)
		}
		if exists(filepath.Join(root, "_archived", "live.zip")) {
			t.Error("zip must be removed")
		}
		if !exists(filepath.Join(folder, "00002_cc_request.json")) {
			t.Error("folder must be kept with the new file")
		}
	})

	t.Run("when_ctx_is_cancelled_then_nothing_is_deleted_and_sessions_are_not_reached", func(t *testing.T) {
		root := t.TempDir()
		a := writeSession(t, root, "a", old)
		b := writeSession(t, root, "b", old)

		report := ArchiveSessions(cancelledCtx(), root, Options{})

		for _, name := range []string{"a", "b"} {
			if s, ok := skipReason(report, name); !ok || s.Reason != "not reached: context canceled" {
				t.Errorf("skipped = %+v", report.Skipped)
			}
		}
		if !exists(a) || !exists(b) || exists(filepath.Join(root, "_archived")) {
			t.Error("nothing may be deleted or zipped")
		}
	})

	t.Run("when_ctx_is_cancelled_during_a_session_then_its_folder_is_kept_and_the_rest_not_reached", func(t *testing.T) {
		root := t.TempDir()
		a := writeSession(t, root, "a", old)
		b := writeSession(t, root, "b", old)
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		claim := func(string) (func(), bool) { cancel(); return func() {}, true }

		report := ArchiveSessions(cctx, root, Options{Claim: claim})

		if s, ok := skipReason(report, "a"); !ok || s.Reason != "interrupted: context canceled" {
			t.Errorf("skipped = %+v", report.Skipped)
		}
		if s, ok := skipReason(report, "b"); !ok || s.Reason != "not reached: context canceled" {
			t.Errorf("skipped = %+v", report.Skipped)
		}
		if !exists(a) || !exists(b) || exists(filepath.Join(root, "_archived", "a.zip")) {
			t.Error("nothing may be deleted or zipped")
		}
	})

	t.Run("when_nothing_is_archived_then_lists_encode_as_empty_arrays", func(t *testing.T) {
		data, err := json.Marshal(ArchiveSessions(ctx, t.TempDir(), Options{}))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"zipped":[]`) || !strings.Contains(string(data), `"skipped":[]`) {
			t.Errorf("json = %s", data)
		}
	})
}

func TestCheckUnchanged(t *testing.T) {
	ctx := context.Background()
	now := time.Now()

	t.Run("when_folder_is_unchanged_then_it_passes", func(t *testing.T) {
		folder := writeSession(t, t.TempDir(), "s", now)
		entries, _, err := treeEntries(ctx, folder)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkUnchanged(ctx, folder, entries); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("when_a_file_is_added_then_it_fails", func(t *testing.T) {
		folder := writeSession(t, t.TempDir(), "s", now)
		entries, _, err := treeEntries(ctx, folder)
		if err != nil {
			t.Fatal(err)
		}
		writeFileAt(t, filepath.Join(folder, "new.txt"), "x", now)
		if err := checkUnchanged(ctx, folder, entries); err == nil || err.Error() != "s changed while archiving" {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("when_a_file_changes_size_then_it_fails", func(t *testing.T) {
		folder := writeSession(t, t.TempDir(), "s", now)
		entries, _, err := treeEntries(ctx, folder)
		if err != nil {
			t.Fatal(err)
		}
		writeFileAt(t, filepath.Join(folder, "00001_cc_response.json"), `{"a":1}`, now)
		if err := checkUnchanged(ctx, folder, entries); err == nil || err.Error() != "s changed while archiving" {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestWriteTooLargeMarker(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Hour)

	t.Run("when_marker_was_warned_then_rewrite_keeps_the_warning_and_updates_the_size", func(t *testing.T) {
		folder := t.TempDir()
		warned := TooLargeMarker{SizeBytes: 5, LimitBytes: 1, FlaggedAt: now.Format(time.RFC3339), WarnedBytes: 5, WarnedAt: now.Format(time.RFC3339)}
		data, err := json.Marshal(warned)
		if err != nil {
			t.Fatal(err)
		}
		writeFileAt(t, filepath.Join(folder, TooLargeMarkerName), string(data), now)

		if err := writeTooLargeMarker(folder, 9, 2, later); err != nil {
			t.Fatal(err)
		}

		got, err := ReadTooLargeMarker(folder)
		if err != nil {
			t.Fatal(err)
		}
		want := TooLargeMarker{SizeBytes: 9, LimitBytes: 2, FlaggedAt: later.Format(time.RFC3339), WarnedBytes: 5, WarnedAt: now.Format(time.RFC3339)}
		if *got != want {
			t.Errorf("marker = %+v, want %+v", *got, want)
		}
	})

	t.Run("when_folder_has_no_marker_then_read_returns_nil", func(t *testing.T) {
		got, err := ReadTooLargeMarker(t.TempDir())
		if got != nil || err != nil {
			t.Fatalf("marker = %+v, err = %v", got, err)
		}
	})
}
