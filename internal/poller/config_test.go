package poller

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/archiver"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/response"
)

func TestConfigRequest_Keyless(t *testing.T) {
	check := func(t *testing.T, body string) {
		t.Helper()
		dir := t.TempDir()
		path := filepath.Join(dir, "00001_config_request.json")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		newTestPoller(&config.Config{WatchFolder: dir}, testActionRegistry()).processConfigRequest(dir, "00001", path)
		data, err := os.ReadFile(filepath.Join(dir, "00001_config_response.json"))
		if err != nil {
			t.Fatal(err)
		}
		var resp response.ConfigResponse
		if err := json.Unmarshal(data, &resp); err != nil {
			t.Fatal(err)
		}
		value, ok := resp.Value.(map[string]any)
		if !ok || resp.Key != "" || resp.Error != "" || resp.Message != "The full config can be found in goapp_config.json in the root folder, with descriptions in goapp_config_doc.json." || value["file"] != "goapp_config.json" || value["docFile"] != "goapp_config_doc.json" || value["folder"] != dir {
			t.Fatalf("response = %+v", resp)
		}
	}
	t.Run("when_key_missing_then_file_locations_and_message_returned", func(t *testing.T) { check(t, `{}`) })
	t.Run("when_key_empty_then_file_locations_and_message_returned", func(t *testing.T) { check(t, `{"key":""}`) })
}

func TestProcessConfigRequest(t *testing.T) {
	const (
		limitBytes  = 1 << 10 // 1 KiB: the session folder below is well over it
		growthBytes = 1 << 20 // 1 MiB: far more than one config response adds
	)
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "big.bin"), make([]byte, 4*limitBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	marker, err := json.Marshal(archiver.TooLargeMarker{SizeBytes: 4 * limitBytes, LimitBytes: limitBytes, FlaggedAt: time.Now().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, archiver.TooLargeMarkerName), marker, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{PollIntervalSeconds: 7}
	p := New(cfg, testActionRegistry(), nopGuard{}, response.NewWriter(func(f string) string {
		return archiver.FolderWarning(f, limitBytes, growthBytes, time.Now())
	}))

	// answer writes config request ordinal, answers it, and returns the
	// response as raw top-level keys.
	answer := func(t *testing.T, ordinal string) map[string]json.RawMessage {
		t.Helper()
		path := filepath.Join(folder, ordinal+"_config_request.json")
		if err := os.WriteFile(path, []byte(`{"key":"pollIntervalSeconds","brief":"read poll interval"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		p.processConfigRequest(folder, ordinal, path)
		data, err := os.ReadFile(filepath.Join(folder, ordinal+"_config_response.json"))
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	t.Run("when_first_response_in_a_flagged_folder_then_it_carries_a_warning", func(t *testing.T) {
		got := answer(t, "00001")
		if _, ok := got["warning"]; !ok {
			t.Errorf("response = %s, want a warning", got)
		}
		if string(got["value"]) != "7" {
			t.Errorf("value = %s, want 7", got["value"])
		}
	})

	t.Run("when_folder_has_not_grown_by_the_step_then_next_response_has_no_warning", func(t *testing.T) {
		got := answer(t, "00002")
		if w, ok := got["warning"]; ok {
			t.Errorf("warning = %s, want none", w)
		}
		if string(got["value"]) != "7" {
			t.Errorf("value = %s, want 7", got["value"])
		}
	})
}
