package main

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

func TestEffectiveTimeout(t *testing.T) {
	const defaultMinutes = 10
	two := 2.0
	half := 0.5
	zero := 0.0
	negative := -1.0
	huge := 1e300
	tiny := 1e-12

	t.Run("when_absent_then_default_applies", func(t *testing.T) {
		got, err := effectiveTimeout(defaultMinutes, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != 10*time.Minute {
			t.Errorf("got %v, want 10m0s", got)
		}
	})

	t.Run("when_positive_then_overrides_default", func(t *testing.T) {
		got, err := effectiveTimeout(defaultMinutes, &two)
		if err != nil {
			t.Fatal(err)
		}
		if got != 2*time.Minute {
			t.Errorf("got %v, want 2m0s", got)
		}
	})

	t.Run("when_fractional_then_exact", func(t *testing.T) {
		got, err := effectiveTimeout(defaultMinutes, &half)
		if err != nil {
			t.Fatal(err)
		}
		if got != 30*time.Second {
			t.Errorf("got %v, want 30s", got)
		}
	})

	t.Run("when_zero_then_error", func(t *testing.T) {
		if _, err := effectiveTimeout(defaultMinutes, &zero); err == nil {
			t.Error("want error for zero timeout")
		}
	})

	t.Run("when_negative_then_error", func(t *testing.T) {
		if _, err := effectiveTimeout(defaultMinutes, &negative); err == nil {
			t.Error("want error for negative timeout")
		}
	})

	t.Run("when_too_large_for_duration_then_error", func(t *testing.T) {
		if _, err := effectiveTimeout(defaultMinutes, &huge); err == nil {
			t.Error("want error for timeout too large to represent")
		}
	})

	t.Run("when_too_small_for_duration_then_error", func(t *testing.T) {
		if _, err := effectiveTimeout(defaultMinutes, &tiny); err == nil {
			t.Error("want error for timeout that truncates to zero")
		}
	})
}

func TestTimeoutParsing(t *testing.T) {
	dir := t.TempDir()
	write := func(t *testing.T, name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("when_cc_request_has_timeout_then_parsed", func(t *testing.T) {
		payload, err := loadRequest(write(t, "cc.json", `{"prompt":"p","timeout":3}`))
		if err != nil {
			t.Fatal(err)
		}
		if payload.Timeout == nil || *payload.Timeout != 3 {
			t.Errorf("Timeout = %v, want 3", payload.Timeout)
		}
	})

	t.Run("when_cc_request_lacks_timeout_then_nil", func(t *testing.T) {
		payload, err := loadRequest(write(t, "cc_none.json", `{"prompt":"p"}`))
		if err != nil {
			t.Fatal(err)
		}
		if payload.Timeout != nil {
			t.Errorf("Timeout = %v, want nil", *payload.Timeout)
		}
	})

	t.Run("when_exec_request_has_fractional_timeout_then_parsed", func(t *testing.T) {
		payload, err := loadExecRequest(write(t, "exec.json", `{"command":"echo hi","timeout":0.5}`))
		if err != nil {
			t.Fatal(err)
		}
		if payload.Timeout == nil || *payload.Timeout != 0.5 {
			t.Errorf("Timeout = %v, want 0.5", payload.Timeout)
		}
	})

	t.Run("when_timeout_is_not_a_number_then_load_fails", func(t *testing.T) {
		if _, err := loadExecRequest(write(t, "exec_bad.json", `{"command":"echo hi","timeout":"ten"}`)); err == nil {
			t.Error("want error for a non-numeric timeout")
		}
	})
}

func TestConfigRequest_Keyless(t *testing.T) {
	check := func(t *testing.T, body string) {
		t.Helper()
		dir := t.TempDir()
		path := filepath.Join(dir, "00001_config_request.json")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		processConfigRequest(&config.Config{WatchFolder: dir}, testActionRegistry(), dir, "00001", path)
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
	response.FolderWarning = func(f string) string {
		return archiver.FolderWarning(f, limitBytes, growthBytes, time.Now())
	}
	t.Cleanup(func() { response.FolderWarning = nil })
	cfg := &config.Config{PollIntervalSeconds: 7}
	registry := testActionRegistry()

	// answer writes config request ordinal, answers it, and returns the
	// response as raw top-level keys.
	answer := func(t *testing.T, ordinal string) map[string]json.RawMessage {
		t.Helper()
		path := filepath.Join(folder, ordinal+"_config_request.json")
		if err := os.WriteFile(path, []byte(`{"key":"pollIntervalSeconds","brief":"read poll interval"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		processConfigRequest(cfg, registry, folder, ordinal, path)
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

func TestTimeoutTag(t *testing.T) {
	const defaultMinutes = 10

	t.Run("when_equal_to_default_then_empty", func(t *testing.T) {
		if got := timeoutTag(10*time.Minute, defaultMinutes); got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})

	t.Run("when_shorter_than_default_then_empty", func(t *testing.T) {
		if got := timeoutTag(2*time.Minute, defaultMinutes); got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})

	t.Run("when_longer_than_default_then_tag_in_minutes", func(t *testing.T) {
		if got, want := timeoutTag(30*time.Minute, defaultMinutes), " [TO=30min]"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("when_longer_and_fractional_then_fraction_kept", func(t *testing.T) {
		if got, want := timeoutTag(90*time.Second+10*time.Minute, defaultMinutes), " [TO=11.5min]"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}
