package protocol

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/instructions"
)

func TestLatestActivity(t *testing.T) {
	// Shared fixture: an old answered request, as a restored session's files
	// look, plus the marker the restore wrote much later.
	old := time.Now().Add(-40 * 24 * time.Hour).Truncate(time.Second)
	restored := time.Now().Add(-time.Hour).Truncate(time.Second)
	writeAt := func(t *testing.T, path string, mtime time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	restoredFolder := t.TempDir()
	writeAt(t, filepath.Join(restoredFolder, "00001_cc_request.json"), old)
	writeAt(t, filepath.Join(restoredFolder, "00001_cc_response.json"), old)
	writeAt(t, filepath.Join(restoredFolder, UnarchivedMarkerName), restored)

	t.Run("when_unarchived_marker_is_newest_then_it_is_the_latest_activity", func(t *testing.T) {
		latest, ok, err := LatestActivity(restoredFolder)
		if err != nil || !ok || !latest.Equal(restored) {
			t.Fatalf("latest = %v, ok = %v, error = %v; want %v", latest, ok, err, restored)
		}
	})

	t.Run("when_only_the_unarchived_marker_then_it_counts_as_activity", func(t *testing.T) {
		folder := t.TempDir()
		writeAt(t, filepath.Join(folder, UnarchivedMarkerName), restored)
		latest, ok, err := LatestActivity(folder)
		if err != nil || !ok || !latest.Equal(restored) {
			t.Fatalf("latest = %v, ok = %v, error = %v; want %v", latest, ok, err, restored)
		}
	})

	t.Run("when_an_unrelated_file_is_newer_then_it_is_ignored", func(t *testing.T) {
		folder := t.TempDir()
		writeAt(t, filepath.Join(folder, "00001_cc_request.json"), old)
		writeAt(t, filepath.Join(folder, "notes.txt"), restored)
		latest, ok, err := LatestActivity(folder)
		if err != nil || !ok || !latest.Equal(old) {
			t.Fatalf("latest = %v, ok = %v, error = %v; want %v", latest, ok, err, old)
		}
	})
}

func TestSession_CheckRequests(t *testing.T) {
	const requestName = "00001_check_request.json"
	t.Run("when_only_check_request_then_session_discovered_and_pending", func(t *testing.T) {
		root := t.TempDir()
		folder := filepath.Join(root, "checks")
		if err := os.Mkdir(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(folder, requestName)
		if err := os.WriteFile(path, []byte(`{"names":["vpn"]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		folders, err := DiscoverSessionFolders(root)
		if err != nil || len(folders) != 1 {
			t.Fatalf("folders = %v, error = %v", folders, err)
		}
		pending, err := PendingCheckRequests(folder)
		if err != nil || len(pending) != 1 || pending[0].Ordinal != "00001" {
			t.Fatalf("pending = %v, error = %v", pending, err)
		}
		if _, ok, err := LatestActivity(folder); err != nil || !ok {
			t.Fatalf("activity = %v, error = %v", ok, err)
		}
		if err := os.WriteFile(CheckResponsePathFor(path), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		pending, err = PendingCheckRequests(folder)
		if err != nil || len(pending) != 0 {
			t.Fatalf("pending = %v, error = %v", pending, err)
		}
	})
}

func TestUpdateRequests(t *testing.T) {
	t.Run("when_update_has_no_response_then_it_is_pending", func(t *testing.T) {
		folder := t.TempDir()
		if err := os.WriteFile(filepath.Join(folder, "00003_update_request_001.json"), []byte(`{"prompt":"x"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		pending, err := PendingUpdateRequests(folder)
		if err != nil || len(pending) != 1 || pending[0].Ordinal != "00003" || pending[0].Counter != 1 {
			t.Fatalf("pending = %v, error = %v", pending, err)
		}
	})

	t.Run("when_update_has_a_response_then_it_is_not_pending", func(t *testing.T) {
		folder := t.TempDir()
		if err := os.WriteFile(filepath.Join(folder, "00003_update_request_001.json"), []byte(`{"prompt":"x"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(UpdateResponsePathFor(folder, "00003", 1), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		pending, err := PendingUpdateRequests(folder)
		if err != nil || len(pending) != 0 {
			t.Fatalf("pending = %v, error = %v", pending, err)
		}
	})

	t.Run("when_name_lacks_the_counter_then_it_is_not_an_update", func(t *testing.T) {
		folder := t.TempDir()
		for _, name := range []string{"00003_update_request.json", "00003_update_request_1.json"} {
			if err := os.WriteFile(filepath.Join(folder, name), []byte(`{}`), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		pending, err := PendingUpdateRequests(folder)
		if err != nil || len(pending) != 0 {
			t.Fatalf("pending = %v, error = %v", pending, err)
		}
	})

	t.Run("when_update_file_is_only_activity_then_it_does_not_make_a_session", func(t *testing.T) {
		root := t.TempDir()
		folder := filepath.Join(root, "s")
		if err := os.Mkdir(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "00003_update_request_001.json"), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		folders, err := DiscoverSessionFolders(root)
		if err != nil || len(folders) != 0 {
			t.Errorf("folders = %v, error = %v; want none", folders, err)
		}
	})

	t.Run("when_claude_code_request_answered_then_state_says_so", func(t *testing.T) {
		folder := t.TempDir()
		if err := os.WriteFile(filepath.Join(folder, "00003_cc_request.json"), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if exists, answered := ClaudeCodeRequestState(folder, "00003"); !exists || answered {
			t.Errorf("running: exists %v answered %v", exists, answered)
		}
		if err := os.WriteFile(CCResponsePathFor(folder, "00003"), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if exists, answered := ClaudeCodeRequestState(folder, "00003"); !exists || !answered {
			t.Errorf("answered: exists %v answered %v", exists, answered)
		}
		if exists, _ := ClaudeCodeRequestState(folder, "00009"); exists {
			t.Error("request 00009 reported as existing")
		}
	})
}

func TestDiscoverSessionFolders(t *testing.T) {
	const request = "00001_config_request.json"

	root := t.TempDir()
	mkSession := func(parts ...string) {
		dir := filepath.Join(append([]string{root}, parts...)...)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, request), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	legacyFolder := filepath.Join(root, "legacy-frontegg")
	if err := os.Mkdir(legacyFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyFolder, "00001_frontegg_request.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mkSession("real")
	mkSession(archivedFolderName)
	mkSession(instructions.FolderName)
	mkSession("group", "nested")

	got, err := DiscoverSessionFolders(root)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("when_folder_is_a_direct_child_with_requests_then_it_is_a_session", func(t *testing.T) {
		if len(got) != 1 || filepath.Base(got[0]) != "real" {
			t.Errorf("got %v; want only the direct child \"real\"", got)
		}
	})

	t.Run("when_only_legacy_frontegg_request_then_folder_is_not_a_session", func(t *testing.T) {
		for _, folder := range got {
			if folder == legacyFolder {
				t.Fatal("legacy Frontegg request made a session")
			}
		}
		if _, ok, err := LatestActivity(legacyFolder); err != nil || ok {
			t.Fatalf("legacy request activity = %v, error = %v", ok, err)
		}
	})

	t.Run("when_folder_is_reserved_then_it_is_never_a_session", func(t *testing.T) {
		for _, f := range got {
			if name := filepath.Base(f); name == archivedFolderName || name == instructions.FolderName {
				t.Errorf("reserved folder %q was returned as a session", name)
			}
		}
	})
}
