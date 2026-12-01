package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSession_SQLRequests(t *testing.T) {
	const requestName = "00001_sql_request.json"
	// newSessionFolder builds a watch-folder root holding one session folder
	// that contains a single sql request and nothing else.
	newSessionFolder := func(t *testing.T) (root, folder, requestPath string) {
		t.Helper()
		root = t.TempDir()
		folder = filepath.Join(root, "sqls")
		if err := os.Mkdir(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		requestPath = filepath.Join(folder, requestName)
		if err := os.WriteFile(requestPath, []byte(`{"env":"stg","sql":"select 1"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		return root, folder, requestPath
	}

	t.Run("when_only_sql_request_then_session_discovered_and_pending", func(t *testing.T) {
		root, folder, _ := newSessionFolder(t)
		folders, err := DiscoverSessionFolders(root)
		if err != nil || len(folders) != 1 {
			t.Fatalf("folders = %v, error = %v", folders, err)
		}
		pending, err := PendingSQLRequests(folder)
		if err != nil || len(pending) != 1 || pending[0].Ordinal != "00001" {
			t.Fatalf("pending = %v, error = %v", pending, err)
		}
	})

	t.Run("when_only_sql_request_then_latest_activity_sees_it", func(t *testing.T) {
		_, folder, _ := newSessionFolder(t)
		if _, ok, err := LatestActivity(folder); err != nil || !ok {
			t.Fatalf("activity = %v, error = %v", ok, err)
		}
	})

	t.Run("when_sql_request_answered_then_not_pending", func(t *testing.T) {
		_, folder, requestPath := newSessionFolder(t)
		if err := os.WriteFile(SQLResponsePathFor(requestPath), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		pending, err := PendingSQLRequests(folder)
		if err != nil || len(pending) != 0 {
			t.Fatalf("pending = %v, error = %v", pending, err)
		}
	})
}
