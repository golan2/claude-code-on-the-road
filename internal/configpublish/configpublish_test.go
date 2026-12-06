package configpublish

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golan2/claude-code-on-the-road/internal/config"
)

func TestConfigPublish_Publish(t *testing.T) {
	docs := []byte("{\n  \"watchFolder\": \"Root folder\"\n}\n")
	t.Run("when_loaded_with_defaults_then_both_files_written_and_overwritten", func(t *testing.T) {
		dir := t.TempDir()
		claude := filepath.Join(dir, "claude")
		if err := os.WriteFile(claude, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(map[string]any{"watchFolder": dir, "skillsCopyDir": filepath.Join(dir, "skills"), "claudePath": claude})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "config.json")
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.doc.json"), docs, 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{ConfigFileName, DocFileName} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("stale", 1000)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		var message string
		n, err := Publish(cfg, dir, func(format string, args ...any) { message = fmt.Sprintf(format, args...) })
		if err != nil {
			t.Fatal(err)
		}
		if n != len(cfg.Settings()) || message != fmt.Sprintf("Published goapp_config.json and goapp_config_doc.json (%d keys)", n) {
			t.Fatalf("count = %d, message = %q", n, message)
		}
		data, err := os.ReadFile(filepath.Join(dir, ConfigFileName))
		if err != nil {
			t.Fatal(err)
		}
		expected, err := json.MarshalIndent(cfg.Settings(), "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != string(expected) {
			t.Fatal("published settings differ")
		}
		var settings map[string]any
		if err := json.Unmarshal(data, &settings); err != nil {
			t.Fatal(err)
		}
		if settings["execOutputMaxChars"] != float64(30000) || settings["logFile"] != "goapp.log" {
			t.Fatal("defaulted keys absent")
		}
		raw, err := os.ReadFile(filepath.Join(dir, DocFileName))
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != string(docs) {
			t.Fatal("docs changed")
		}
	})
	t.Run("when_folder_missing_then_error_names_config_file_without_success_log", func(t *testing.T) {
		logged := false
		_, err := Publish(&config.Config{}, filepath.Join(t.TempDir(), "missing"), func(string, ...any) { logged = true })
		if err == nil || !strings.Contains(err.Error(), ConfigFileName) || logged {
			t.Fatalf("error = %v, logged = %v", err, logged)
		}
	})
	t.Run("when_folder_not_writable_then_error", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		_, err := Publish(&config.Config{}, dir, nil)
		if err == nil {
			t.Fatal("expected permission error")
		}
		if !strings.Contains(err.Error(), ConfigFileName) {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("when_doc_write_fails_then_error_names_doc_file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, DocFileName), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := Publish(&config.Config{}, dir, nil)
		if err == nil || !strings.Contains(err.Error(), DocFileName) {
			t.Fatalf("error = %v", err)
		}
	})
}
