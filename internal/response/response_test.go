package response

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/golan2/claude-code-on-the-road/internal/config"
)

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
