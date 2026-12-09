package poller

import (
	"os"
	"path/filepath"
	"testing"
)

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
