package response

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestWriter_Marshal(t *testing.T) {
	folder := filepath.Join("watch", "session-a")
	path := filepath.Join(folder, "00001_config_response.json")
	resp := &ConfigResponse{Key: "pollIntervalSeconds", Value: 7}
	plain, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("when_warn_returns_text_then_warning_key_is_added_and_original_keys_kept", func(t *testing.T) {
		var askedFor string
		w := NewWriter(func(f string) string {
			askedFor = f
			return "folder is too big"
		})

		data, err := w.Marshal(path, resp)
		if err != nil {
			t.Fatal(err)
		}
		if askedFor != folder {
			t.Errorf("warn asked for %q, want %q", askedFor, folder)
		}
		var got map[string]any
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got["warning"] != "folder is too big" || got["key"] != "pollIntervalSeconds" || got["value"] != float64(7) {
			t.Errorf("response = %s", data)
		}
	})

	t.Run("when_warn_is_nil_then_output_is_unchanged", func(t *testing.T) {
		data, err := NewWriter(nil).Marshal(path, resp)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != string(plain) {
			t.Errorf("response = %s, want %s", data, plain)
		}
	})

	t.Run("when_warn_returns_empty_then_output_is_unchanged", func(t *testing.T) {
		data, err := NewWriter(func(string) string { return "" }).Marshal(path, resp)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != string(plain) {
			t.Errorf("response = %s, want %s", data, plain)
		}
	})

	t.Run("when_value_is_not_a_json_object_then_output_is_unchanged_and_warn_not_asked", func(t *testing.T) {
		asked := false
		w := NewWriter(func(string) string {
			asked = true
			return "folder is too big"
		})

		data, err := w.Marshal(path, []string{"a"})
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "[\n  \"a\"\n]" || asked {
			t.Errorf("response = %s, warn asked = %v", data, asked)
		}
	})
}
