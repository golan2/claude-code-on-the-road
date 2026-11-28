package response

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// setFolderWarning installs hook as FolderWarning for one test and restores
// the default (off) afterwards, so no other test sees it.
func setFolderWarning(t *testing.T, hook func(folder string) string) {
	t.Helper()
	FolderWarning = hook
	t.Cleanup(func() { FolderWarning = nil })
}

func TestMarshal(t *testing.T) {
	folder := filepath.Join("watch", "session-a")
	path := filepath.Join(folder, "00001_config_response.json")
	resp := &ConfigResponse{Key: "pollIntervalSeconds", Value: 7}
	plain, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("when_hook_returns_text_then_warning_key_is_added_and_original_keys_kept", func(t *testing.T) {
		var askedFor string
		setFolderWarning(t, func(f string) string {
			askedFor = f
			return "folder is too big"
		})

		data, err := Marshal(path, resp)
		if err != nil {
			t.Fatal(err)
		}
		if askedFor != folder {
			t.Errorf("hook asked for %q, want %q", askedFor, folder)
		}
		var got map[string]any
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got["warning"] != "folder is too big" || got["key"] != "pollIntervalSeconds" || got["value"] != float64(7) {
			t.Errorf("response = %s", data)
		}
	})

	t.Run("when_hook_is_nil_then_output_is_unchanged", func(t *testing.T) {
		setFolderWarning(t, nil)

		data, err := Marshal(path, resp)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != string(plain) {
			t.Errorf("response = %s, want %s", data, plain)
		}
	})

	t.Run("when_hook_returns_empty_then_output_is_unchanged", func(t *testing.T) {
		setFolderWarning(t, func(string) string { return "" })

		data, err := Marshal(path, resp)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != string(plain) {
			t.Errorf("response = %s, want %s", data, plain)
		}
	})

	t.Run("when_value_is_not_a_json_object_then_output_is_unchanged_and_hook_not_asked", func(t *testing.T) {
		asked := false
		setFolderWarning(t, func(string) string {
			asked = true
			return "folder is too big"
		})

		data, err := Marshal(path, []string{"a"})
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "[\n  \"a\"\n]" || asked {
			t.Errorf("response = %s, hook asked = %v", data, asked)
		}
	})
}
