package response

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/golan2/claude-code-on-the-road/internal/config"
	"testing"
)

// setFolderWarning installs hook as FolderWarning for one test and restores
// the default (off) afterwards, so no other test sees it.
func setFolderWarning(t *testing.T, hook func(folder string) string) {
	t.Helper()
	FolderWarning = hook
	t.Cleanup(func() { FolderWarning = nil })
}

func TestConfig_BuildConfig(t *testing.T) {
	t.Run("when_every_config_field_queried_then_settings_agree", func(t *testing.T) {
		cfg := &config.Config{}
		v := reflect.ValueOf(cfg).Elem()
		for i := 0; i < v.NumField(); i++ {
			name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			zero := BuildConfig(cfg, name)
			if zero.Error != fmt.Sprintf("config key %q is not present in config.json", name) {
				t.Fatalf("zero %s: %+v", name, zero)
			}
			switch v.Field(i).Kind() {
			case reflect.String:
				v.Field(i).SetString("value")
			case reflect.Int:
				v.Field(i).SetInt(1)
			case reflect.Map:
				v.Field(i).Set(reflect.MakeMap(v.Field(i).Type()))
			case reflect.Slice:
				v.Field(i).Set(reflect.MakeSlice(v.Field(i).Type(), 0, 0))
			case reflect.Pointer:
				v.Field(i).Set(reflect.New(v.Field(i).Type().Elem()))
			}
			resp := BuildConfig(cfg, name)
			if resp.Error != "" || !reflect.DeepEqual(resp.Value, cfg.Settings()[name]) {
				t.Fatalf("mismatch for %s", name)
			}
		}
		if got := BuildConfig(cfg, "Warnings"); got.Error != `unknown config key "Warnings"` {
			t.Fatalf("response = %+v", got)
		}
	})
	t.Run("when_key_requested_then_json_shape_unchanged", func(t *testing.T) {
		data, err := json.Marshal(BuildConfig(&config.Config{LogFile: "goapp.log"}, "logFile"))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != `{"key":"logFile","value":"goapp.log"}` {
			t.Fatalf("response = %s", data)
		}
	})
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
