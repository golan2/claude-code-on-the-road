package response

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/golan2/claude-code-on-the-road/internal/claudecode"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/shellexec"
)

const (
	OutcomeSuccess         = "success"
	OutcomeClaudeCodeError = "claude_code_error"
	OutcomeTimeout         = "timeout"
)

type ErrorDetail struct {
	Message  string `json:"message"`
	ExitCode int    `json:"exitCode,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
}

type Response struct {
	Outcome      string          `json:"outcome"`
	SessionID    string          `json:"sessionId,omitempty"`
	ClaudeResult json.RawMessage `json:"claudeResult,omitempty"`
	Error        *ErrorDetail    `json:"error,omitempty"`
	// RequestVersion is the last request version applied during the run.
	RequestVersion int `json:"requestVersion,omitempty"`
}

type claudeOutput struct {
	SessionID string `json:"session_id"`
}

func Build(result *claudecode.InvokeResult) *Response {
	if result.TimedOut {
		return &Response{
			Outcome: OutcomeTimeout,
			Error: &ErrorDetail{
				Message: "claude process exceeded the configured timeout and was killed",
			},
		}
	}

	var output claudeOutput
	parseErr := json.Unmarshal([]byte(result.Stdout), &output)
	if result.ExitCode == 0 && parseErr == nil {
		return &Response{
			Outcome:      OutcomeSuccess,
			SessionID:    output.SessionID,
			ClaudeResult: json.RawMessage(result.Stdout),
		}
	}

	message := fmt.Sprintf("claude exited with code %d", result.ExitCode)
	if parseErr != nil && result.ExitCode == 0 {
		message = "claude produced invalid JSON output"
	}

	resp := &Response{
		Outcome: OutcomeClaudeCodeError,
		Error: &ErrorDetail{
			Message:  message,
			ExitCode: result.ExitCode,
			Stderr:   result.Stderr,
		},
	}
	if parseErr == nil {
		resp.SessionID = output.SessionID
		resp.ClaudeResult = json.RawMessage(result.Stdout)
	}
	return resp
}

type ExecResponse struct {
	ExitCode  int    `json:"exitCode"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
	Error     string `json:"error,omitempty"` // present only when the command could not be launched, or timed out
}

func BuildExec(result *shellexec.InvokeResult, maxOutputChars int) *ExecResponse {
	resp := &ExecResponse{
		ExitCode:  result.ExitCode,
		Output:    result.Output,
		Truncated: false,
	}

	if result.TimedOut {
		resp.Error = "command exceeded the configured timeout and was killed"
	}

	runes := []rune(resp.Output)
	if len(runes) > maxOutputChars {
		resp.Output = string(runes[:maxOutputChars])
		resp.Truncated = true
	}

	return resp
}

// ConfigResponse is the NNNNN_config_response.json payload. Key always
// echoes back the key from the matching config-request, so the response is
// self-describing without needing to cross-reference that file. Exactly one
// of Value or Error is set: Value on success, Error when the requested key
// is unknown or not present in config.json.
type ConfigResponse struct {
	Key     string `json:"key"`
	Value   any    `json:"value,omitempty"`
	Error   string `json:"error,omitempty"`
	Message string `json:"message,omitempty"`
}

// BuildConfig resolves a config-request's key against cfg by reflecting over
// cfg's fields and matching key against each field's JSON tag name — any
// field in config.Config is queryable this way, with no per-key code. It
// fails fast with a ConfigResponse.Error (never partial data or a retry) when
// key doesn't match any field's JSON tag, or when the matched field was left
// at its zero value (i.e. not present in config.json).
func BuildConfig(cfg *config.Config, key string) *ConfigResponse {
	if value, ok := cfg.Settings()[key]; ok {
		return &ConfigResponse{Key: key, Value: value}
	}
	t := reflect.TypeOf(*cfg)
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" || name != key {
			continue
		}
		return &ConfigResponse{Key: key, Error: fmt.Sprintf("config key %q is not present in config.json", key)}
	}
	return &ConfigResponse{Key: key, Error: fmt.Sprintf("unknown config key %q", key)}
}

// FolderWarning, when set, is asked for a warning about the session folder
// every response is written into (main wires it to archiver.FolderWarning, so
// PC learns its folder is too large to archive from any answer it reads). It
// returns "" when there is nothing to say. Nil turns warnings off, which keeps
// this package free of the archiver and tests free of folder walks.
var FolderWarning func(folder string) string

// Marshal encodes v as the indented JSON GoApp writes to path. When
// FolderWarning has a warning for path's folder, it is added as a top-level
// "warning" key, so every response type carries it without a field of its
// own. A v that does not encode to a JSON object is returned unchanged, and
// FolderWarning is not asked, so a warning is never used up on a response
// that cannot show it.
func Marshal(path string, v any) ([]byte, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal response: %w", err)
	}
	if FolderWarning == nil {
		return data, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		return data, nil
	}
	warning := FolderWarning(filepath.Dir(path))
	if warning == "" {
		return data, nil
	}
	if obj["warning"], err = json.Marshal(warning); err != nil {
		return nil, fmt.Errorf("marshal response warning: %w", err)
	}
	out, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal response: %w", err)
	}
	return out, nil
}

// Write writes v to path as a response, through Marshal, so it carries the
// folder warning when one is due.
func Write(path string, v any) error {
	data, err := Marshal(path, v)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write response to %q: %w", path, err)
	}
	return nil
}
