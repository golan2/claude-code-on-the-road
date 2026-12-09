package archiver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/protocol"
)

// withArchivedZip returns a fresh watch folder holding only
// _archived/<name>.zip with zipData, so every subtest restores its own copy
// of the one zip the fixture built.
func withArchivedZip(t *testing.T, name string, zipData []byte) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, archivedFolderName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, archivedFolderName, name+".zip"), zipData, 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// assertInvalidName requires Unarchive to refuse name before touching root.
func assertInvalidName(t *testing.T, root, name string) {
	t.Helper()
	_, err := Unarchive(context.Background(), root, name, time.Now())
	if err == nil || err.Error() != fmt.Sprintf("invalid session name %q", name) {
		t.Fatalf("err = %v", err)
	}
}

func TestUnarchive(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	// Distinct, whole-second mtimes (the zip keeps seconds) prove each file
	// gets its own time back, not one shared one.
	requestAt := now.Add(-42 * 24 * time.Hour).Truncate(time.Second)
	responseAt := requestAt.Add(time.Hour)
	notesAt := requestAt.Add(2 * time.Hour)
	wantFiles := map[string]struct {
		content string
		mtime   time.Time
	}{
		"00001_cc_request.json":  {"{}", requestAt},
		"00001_cc_response.json": {`{"a":1}`, responseAt},
		"sub/notes.txt":          {"hello", notesAt},
	}

	// Shared fixture: a finished session "done" with a subfolder, archived
	// once through ArchiveSessions exactly as GoApp does. Subtests restore
	// copies of its zip.
	fixture := t.TempDir()
	for rel, f := range wantFiles {
		writeFileAt(t, filepath.Join(fixture, "done", filepath.FromSlash(rel)), f.content, f.mtime)
	}
	archived := ArchiveSessions(ctx, fixture, Options{Sessions: []string{"done"}})
	if len(archived.Zipped) != 1 {
		t.Fatalf("fixture archive = %+v", archived)
	}
	zipData, err := os.ReadFile(filepath.Join(fixture, archivedFolderName, "done.zip"))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("when_zip_exists_then_every_file_is_restored_with_its_mtime_and_the_zip_is_deleted", func(t *testing.T) {
		root := withArchivedZip(t, "done", zipData)

		report, err := Unarchive(ctx, root, "done", now)

		if err != nil {
			t.Fatal(err)
		}
		if report != (RestoreReport{From: "_archived/done.zip", Files: 3, Bytes: 14, ZipDeleted: true}) {
			t.Errorf("report = %+v", report)
		}
		target := filepath.Join(root, "done")
		for rel, want := range wantFiles {
			path := filepath.Join(target, filepath.FromSlash(rel))
			data, err := os.ReadFile(path)
			if err != nil || string(data) != want.content {
				t.Errorf("%s = %q, %v; want %q", rel, data, err, want.content)
				continue
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if !info.ModTime().Equal(want.mtime) {
				t.Errorf("%s mtime = %v, want %v", rel, info.ModTime(), want.mtime)
			}
		}
		data, err := os.ReadFile(filepath.Join(target, protocol.UnarchivedMarkerName))
		if err != nil {
			t.Fatal(err)
		}
		var marker unarchivedMarker
		if err := json.Unmarshal(data, &marker); err != nil || marker.UnarchivedAt != now.Format(time.RFC3339) {
			t.Errorf("marker = %s, %v", data, err)
		}
		if exists(filepath.Join(root, archivedFolderName, "done.zip")) {
			t.Error("zip must be deleted")
		}
		if exists(filepath.Join(root, archivedFolderName, restoreStagingPrefix+"done")) {
			t.Error("staging folder left behind")
		}
	})

	t.Run("when_restored_then_the_next_startup_archiver_keeps_it", func(t *testing.T) {
		root := withArchivedZip(t, "done", zipData)
		if _, err := Unarchive(ctx, root, "done", now); err != nil {
			t.Fatal(err)
		}

		got := Run(ctx, root, 30, 100, time.Now(), nop)

		if len(got) != 0 {
			t.Fatalf("archived = %v", got)
		}
		if !exists(filepath.Join(root, "done", "00001_cc_request.json")) {
			t.Error("restored session must stay")
		}
	})

	t.Run("when_a_staging_folder_is_left_over_then_it_is_replaced", func(t *testing.T) {
		root := withArchivedZip(t, "done", zipData)
		staging := filepath.Join(root, archivedFolderName, restoreStagingPrefix+"done")
		writeFileAt(t, filepath.Join(staging, "done", "stale.txt"), "old", now)

		if _, err := Unarchive(ctx, root, "done", now); err != nil {
			t.Fatal(err)
		}

		if exists(filepath.Join(root, "done", "stale.txt")) {
			t.Error("leftover staging content must not be restored")
		}
		if exists(staging) {
			t.Error("staging folder left behind")
		}
	})

	t.Run("when_target_folder_exists_then_error_and_nothing_is_touched", func(t *testing.T) {
		root := withArchivedZip(t, "done", zipData)
		writeFileAt(t, filepath.Join(root, "done", "mine.txt"), "keep", now)

		_, err := Unarchive(ctx, root, "done", now)

		if err == nil || err.Error() != "folder done already exists; not overwritten" {
			t.Fatalf("err = %v", err)
		}
		if !exists(filepath.Join(root, archivedFolderName, "done.zip")) {
			t.Error("zip must be kept")
		}
		if data, _ := os.ReadFile(filepath.Join(root, "done", "mine.txt")); string(data) != "keep" {
			t.Errorf("existing file = %q", data)
		}
		if exists(filepath.Join(root, "done", "00001_cc_request.json")) {
			t.Error("nothing may be extracted into an existing folder")
		}
	})

	t.Run("when_zip_is_missing_then_error", func(t *testing.T) {
		root := t.TempDir()

		_, err := Unarchive(ctx, root, "done", now)

		if err == nil || err.Error() != "_archived/done.zip not found" {
			t.Fatalf("err = %v", err)
		}
		if exists(filepath.Join(root, "done")) {
			t.Error("no folder may be created")
		}
	})

	t.Run("when_an_entry_climbs_out_of_the_session_then_error_and_nothing_is_extracted", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, archivedFolderName), 0o755); err != nil {
			t.Fatal(err)
		}
		zipPath := filepath.Join(root, archivedFolderName, "x.zip")
		writeStoredZip(t, zipPath, "x/", "", "x/00001_cc_request.json", "{}", "x/../../escape", "boom")

		_, err := Unarchive(ctx, root, "x", now)

		if err == nil || !strings.Contains(err.Error(), "unexpected entry x/../../escape") {
			t.Fatalf("err = %v", err)
		}
		for _, p := range []string{
			filepath.Join(root, "x"),
			filepath.Join(root, "escape"),
			filepath.Join(root, archivedFolderName, "escape"),
			filepath.Join(root, archivedFolderName, restoreStagingPrefix+"x"),
		} {
			if exists(p) {
				t.Errorf("%s must not exist", p)
			}
		}
		if !exists(zipPath) {
			t.Error("zip must be kept")
		}
	})

	t.Run("when_an_entry_is_outside_the_session_folder_then_error", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, archivedFolderName), 0o755); err != nil {
			t.Fatal(err)
		}
		writeStoredZip(t, filepath.Join(root, archivedFolderName, "x.zip"), "x/", "", "other/a.txt", "hi")

		_, err := Unarchive(ctx, root, "x", now)

		if err == nil || !strings.Contains(err.Error(), "unexpected entry other/a.txt") {
			t.Fatalf("err = %v", err)
		}
		if exists(filepath.Join(root, "x")) || exists(filepath.Join(root, "other")) {
			t.Error("nothing may be extracted")
		}
	})

	t.Run("when_name_is_empty_then_error", func(t *testing.T) {
		assertInvalidName(t, t.TempDir(), "")
	})

	t.Run("when_name_has_a_slash_then_error", func(t *testing.T) {
		assertInvalidName(t, t.TempDir(), "a/b")
	})

	t.Run("when_name_has_a_backslash_then_error", func(t *testing.T) {
		assertInvalidName(t, t.TempDir(), `a\b`)
	})

	t.Run("when_name_is_dot_then_error", func(t *testing.T) {
		assertInvalidName(t, t.TempDir(), ".")
	})

	t.Run("when_name_is_dot_dot_then_error", func(t *testing.T) {
		assertInvalidName(t, t.TempDir(), "..")
	})

	t.Run("when_name_starts_with_a_dot_then_error", func(t *testing.T) {
		assertInvalidName(t, t.TempDir(), ".restore-done")
	})

	t.Run("when_name_starts_with_an_underscore_then_error", func(t *testing.T) {
		assertInvalidName(t, t.TempDir(), "_archived")
	})

	t.Run("when_ctx_is_cancelled_then_error_and_zip_is_kept_and_nothing_is_left", func(t *testing.T) {
		root := withArchivedZip(t, "done", zipData)

		_, err := Unarchive(cancelledCtx(), root, "done", now)

		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		if !exists(filepath.Join(root, archivedFolderName, "done.zip")) {
			t.Error("zip must be kept")
		}
		if exists(filepath.Join(root, "done")) {
			t.Error("no target folder may be created")
		}
		if exists(filepath.Join(root, archivedFolderName, restoreStagingPrefix+"done")) {
			t.Error("staging folder left behind")
		}
	})
}
