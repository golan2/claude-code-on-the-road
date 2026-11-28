package archiver

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFileAt writes content to path, creating its parent folders, and sets
// its mtime, which is what session age is read from.
func writeFileAt(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// exists reports whether path is present.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// nop discards log lines.
func nop(string, ...any) {}

// zipNames returns the entry names of the zip at path.
func zipNames(t *testing.T, path string) map[string]bool {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	return names
}

func TestRun(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	old := now.Add(-40 * 24 * time.Hour)

	t.Run("when_session_is_idle_then_it_is_zipped_and_folder_removed", func(t *testing.T) {
		root := t.TempDir()
		writeFileAt(t, filepath.Join(root, "idle", "00001_cc_request.json"), "{}", old)
		writeFileAt(t, filepath.Join(root, "idle", "sub", "notes.txt"), "hi", old)
		writeFileAt(t, filepath.Join(root, "fresh", "00001_cc_request.json"), "{}", now)

		got := Run(ctx, root, 30, 0, now, nop)

		if len(got) != 1 || got[0] != "idle" {
			t.Fatalf("archived = %v", got)
		}
		if exists(filepath.Join(root, "idle")) {
			t.Error("idle folder should be removed")
		}
		if !exists(filepath.Join(root, "fresh")) {
			t.Error("fresh folder should stay")
		}
		names := zipNames(t, filepath.Join(root, "_archived", "idle.zip"))
		if !names["idle/00001_cc_request.json"] || !names["idle/sub/notes.txt"] {
			t.Errorf("zip entries = %v", names)
		}
	})

	t.Run("when_folder_was_moved_to_archived_by_hand_then_it_is_zipped", func(t *testing.T) {
		root := t.TempDir()
		writeFileAt(t, filepath.Join(root, "_archived", "manual", "a.json"), "{}", old)

		got := Run(ctx, root, 30, 0, now, nop)

		if len(got) != 1 || got[0] != "manual" {
			t.Fatalf("archived = %v", got)
		}
		if exists(filepath.Join(root, "_archived", "manual")) {
			t.Error("manual folder should be removed")
		}
		if !exists(filepath.Join(root, "_archived", "manual.zip")) {
			t.Error("manual.zip missing")
		}
	})

	t.Run("when_dot_folder_is_in_archived_then_it_is_left_alone", func(t *testing.T) {
		root := t.TempDir()
		writeFileAt(t, filepath.Join(root, "_archived", ".tmp.drivedownload", "a"), "x", old)

		got := Run(ctx, root, 30, 0, now, nop)

		if len(got) != 0 {
			t.Fatalf("archived = %v", got)
		}
		if !exists(filepath.Join(root, "_archived", ".tmp.drivedownload", "a")) {
			t.Error("dot folder must be kept")
		}
	})

	t.Run("when_zip_already_exists_then_folder_is_kept", func(t *testing.T) {
		root := t.TempDir()
		writeFileAt(t, filepath.Join(root, "dup", "00001_cc_request.json"), "{}", old)
		writeFileAt(t, filepath.Join(root, "_archived", "dup.zip"), "x", old)

		got := Run(ctx, root, 30, 0, now, nop)

		if len(got) != 0 {
			t.Fatalf("archived = %v", got)
		}
		if !exists(filepath.Join(root, "dup", "00001_cc_request.json")) {
			t.Error("folder must be kept")
		}
	})

	t.Run("when_run_twice_then_second_run_does_nothing", func(t *testing.T) {
		root := t.TempDir()
		writeFileAt(t, filepath.Join(root, "idle", "00001_cc_request.json"), "{}", old)
		Run(ctx, root, 30, 0, now, nop)

		if got := Run(ctx, root, 30, 0, now, nop); len(got) != 0 {
			t.Fatalf("second run archived %v", got)
		}
	})

	t.Run("when_session_is_over_the_size_limit_then_it_is_kept_and_warned", func(t *testing.T) {
		root := t.TempDir()
		writeFileAt(t, filepath.Join(root, "big", "00001_cc_request.json"), "{}", old)
		writeFileAt(t, filepath.Join(root, "big", "blob.bin"), strings.Repeat("x", bytesPerMB+1), old)
		var logs []string
		logf := func(format string, args ...any) { logs = append(logs, format) }

		got := Run(ctx, root, 30, 1, now, logf)

		if len(got) != 0 {
			t.Fatalf("archived = %v", got)
		}
		if !exists(filepath.Join(root, "big", "blob.bin")) {
			t.Error("folder must be kept")
		}
		if !exists(filepath.Join(root, "big", TooLargeMarkerName)) {
			t.Error("too-large marker missing")
		}
		if len(logs) == 0 || !strings.HasPrefix(logs[0], "WARN: archiver: skipped") {
			t.Errorf("logs = %q", logs)
		}
	})
}
