package configpublish

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/golan2/claude-code-on-the-road/internal/applog"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

const (
	ConfigFileName = "goapp_config.json"
	DocFileName    = "goapp_config_doc.json"
)

func Publish(cfg *config.Config, watchFolder string, logf applog.Logf) (int, error) {
	settings := cfg.Settings()
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return 0, fmt.Errorf("marshal %s: %w", ConfigFileName, err)
	}
	if err := os.WriteFile(filepath.Join(watchFolder, ConfigFileName), data, 0o644); err != nil {
		return 0, fmt.Errorf("write %s: %w", ConfigFileName, err)
	}
	if err := os.WriteFile(filepath.Join(watchFolder, DocFileName), cfg.Docs, 0o644); err != nil {
		return 0, fmt.Errorf("write %s: %w", DocFileName, err)
	}
	if logf != nil {
		logf("Published goapp_config.json and goapp_config_doc.json (%d keys)", len(settings))
	}
	return len(settings), nil
}
