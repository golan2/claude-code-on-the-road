package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const sessionConfFileName = "__session_conf.json"

// SessionConf holds the per-session metadata stored in __session_conf.json.
type SessionConf struct {
	SessionID      string `json:"sessionId"`
	Workdir        string `json:"workdir"`
	PermissionMode string `json:"permissionMode"`
	Model          string `json:"model,omitempty"`  // short name from config models; empty = claude default
	Effort         string `json:"effort,omitempty"` // low|medium|high|xhigh|max; empty = claude default
}

// LoadSessionConf reads __session_conf.json from sessionFolderPath. It returns
// (nil, nil) when the file does not exist yet (brand-new session).
func LoadSessionConf(sessionFolderPath string) (*SessionConf, error) {
	data, err := os.ReadFile(filepath.Join(sessionFolderPath, sessionConfFileName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read session conf: %w", err)
	}
	var conf SessionConf
	if err := json.Unmarshal(data, &conf); err != nil {
		return nil, fmt.Errorf("parse session conf in %s: %w", sessionFolderPath, err)
	}
	return &conf, nil
}

// SaveSessionConf writes __session_conf.json into sessionFolderPath as indented JSON.
func SaveSessionConf(sessionFolderPath string, conf *SessionConf) error {
	data, err := json.MarshalIndent(conf, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal session conf: %w", err)
	}
	path := filepath.Join(sessionFolderPath, sessionConfFileName)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write session conf: %w", err)
	}
	return nil
}
