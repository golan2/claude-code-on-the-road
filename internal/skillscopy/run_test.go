package skillscopy

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunOnce(t *testing.T) {
	captureLog := func(t *testing.T) *bytes.Buffer {
		t.Helper()
		var buf bytes.Buffer
		prev := log.Writer()
		log.SetOutput(&buf)
		t.Cleanup(func() { log.SetOutput(prev) })
		return &buf
	}

	t.Run("when_no_skill_paths_then_copy_dir_is_not_created", func(t *testing.T) {
		copyDir := filepath.Join(t.TempDir(), "copy")
		buf := captureLog(t)
		runOnce(Config{CopyDir: copyDir})
		if _, err := os.Stat(copyDir); !os.IsNotExist(err) {
			t.Errorf("copy dir stat error = %v, want not exist", err)
		}
		if buf.Len() != 0 {
			t.Errorf("want no log output, got %q", buf.String())
		}
	})

	t.Run("when_copy_dir_cannot_be_created_then_error_is_logged", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(blocker, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		buf := captureLog(t)
		runOnce(Config{SkillPaths: []string{t.TempDir()}, CopyDir: filepath.Join(blocker, "copy")})
		if !strings.Contains(buf.String(), "ERROR: skillscopy: create copy dir") {
			t.Errorf("log = %q, want the create copy dir error", buf.String())
		}
	})
}
