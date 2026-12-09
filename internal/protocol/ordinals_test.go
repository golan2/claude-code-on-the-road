package protocol

import (
	"os"
	"path/filepath"
	"testing"
)

// TestPendingActionRequests covers action-request discovery: a folder that
// only ever holds an action request must still count as a session, and an
// action request counts as pending until its response exists.
func TestPendingActionRequests(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "s1")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(t *testing.T, name string) string {
		t.Helper()
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("when_folder_holds_only_action_request_then_discovered", func(t *testing.T) {
		write(t, "00001_action_request.json")
		folders, err := DiscoverSessionFolders(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(folders) != 1 || folders[0] != folder {
			t.Fatalf("got %v, want [%s]", folders, folder)
		}
	})

	t.Run("when_action_request_unanswered_then_pending", func(t *testing.T) {
		pending, err := PendingActionRequests(folder)
		if err != nil {
			t.Fatal(err)
		}
		if len(pending) != 1 || pending[0].Ordinal != "00001" {
			t.Fatalf("got %v, want one pending request for 00001", pending)
		}
		if filepath.Base(pending[0].Path) != "00001_action_request.json" {
			t.Errorf("got path %s", pending[0].Path)
		}
	})

	t.Run("when_action_response_exists_then_not_pending", func(t *testing.T) {
		write(t, "00001_action_response.json")
		write(t, "00002_action_request.json")
		pending, err := PendingActionRequests(folder)
		if err != nil {
			t.Fatal(err)
		}
		if len(pending) != 1 || pending[0].Ordinal != "00002" {
			t.Fatalf("got %v, want only 00002 pending", pending)
		}
	})
}

func TestActionResponsePathFor(t *testing.T) {
	dir := t.TempDir()
	requestPath := filepath.Join(dir, "00007_action_request.json")

	t.Run("when_request_path_then_response_name_mapped", func(t *testing.T) {
		got := ActionResponsePathFor(requestPath)
		if filepath.Base(got) != "00007_action_response.json" {
			t.Errorf("got %s", got)
		}
	})

	t.Run("when_name_does_not_match_then_returned_unchanged", func(t *testing.T) {
		odd := filepath.Join(dir, "not_a_request.json")
		if got := ActionResponsePathFor(odd); got != odd {
			t.Errorf("got %s, want unchanged", got)
		}
	})
}
