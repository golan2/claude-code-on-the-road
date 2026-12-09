package protocol

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPrintRecentSessions(t *testing.T) {
	captureLog := func(t *testing.T) *bytes.Buffer {
		t.Helper()
		var buf bytes.Buffer
		prevOut, prevFlags := log.Writer(), log.Flags()
		log.SetOutput(&buf)
		log.SetFlags(0)
		t.Cleanup(func() {
			log.SetOutput(prevOut)
			log.SetFlags(prevFlags)
		})
		return &buf
	}
	writeSession := func(t *testing.T, root, name string, mtime time.Time) {
		t.Helper()
		folder := filepath.Join(root, name)
		if err := os.Mkdir(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(folder, "00001_cc_request.json")
		if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	t.Run("when_no_sessions_then_none_found_is_logged", func(t *testing.T) {
		root := t.TempDir()
		buf := captureLog(t)
		PrintRecentSessions(root)
		if got, want := buf.String(), "Recent sessions: none found\n"; got != want {
			t.Errorf("log = %q, want %q", got, want)
		}
	})

	t.Run("when_more_sessions_than_the_limit_then_the_newest_are_logged_newest_first", func(t *testing.T) {
		root := t.TempDir()
		writeSession(t, root, "oldest", base)
		writeSession(t, root, "newest", base.Add(3*time.Hour))
		writeSession(t, root, "middle", base.Add(1*time.Hour))
		writeSession(t, root, "second", base.Add(2*time.Hour))
		buf := captureLog(t)
		PrintRecentSessions(root)
		want := "Recent sessions:\n" +
			"  newest - last activity " + base.Add(3*time.Hour).Local().Format(time.RFC3339) + "\n" +
			"  second - last activity " + base.Add(2*time.Hour).Local().Format(time.RFC3339) + "\n" +
			"  middle - last activity " + base.Add(1*time.Hour).Local().Format(time.RFC3339) + "\n"
		if got := buf.String(); got != want {
			t.Errorf("log = %q, want %q", got, want)
		}
	})
}
