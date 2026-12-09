package poller

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/configpublish"
	"github.com/golan2/claude-code-on-the-road/internal/protocol"
	"github.com/golan2/claude-code-on-the-road/internal/response"
)

type configRequestPayload struct {
	Key   string `json:"key"`
	Brief string `json:"brief,omitempty"`
}

func loadConfigRequest(path string) (*configRequestPayload, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config request file: %w", err)
	}

	var payload configRequestPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("malformed config request JSON: %w", err)
	}
	return &payload, nil
}

// processConfigRequest answers a config-request synchronously — there is no
// subprocess to launch and therefore no ack file, just an immediate
// NNNNN_config_response.json written from the in-memory cfg.
func (p *Poller) processConfigRequest(folder, ordinal, configRequestFilePath string) {
	sessionName := filepath.Base(folder)

	payload, err := loadConfigRequest(configRequestFilePath)
	if err != nil {
		p.writeConfigError(configRequestFilePath, ordinal, sessionName, "", err.Error())
		return
	}
	log.Printf("[%s][%s_config][REQ]%s\n", sessionName, ordinal, briefSuffix(payload.Brief))

	resp := buildConfigResponse(p.cfg, p.registry, payload.Key)
	if err := p.out.Write(protocol.ConfigResponsePathFor(configRequestFilePath), resp); err != nil {
		log.Printf("ERROR: %v", err)
	}

	suffix := briefSuffix(payload.Brief)
	if resp.Error != "" {
		log.Printf("ERROR: [%s][%s_config][RES] [error: %s]%s\n", sessionName, ordinal, resp.Error, suffix)
	} else {
		log.Printf("[%s][%s_config][RES] [ok]%s\n", sessionName, ordinal, suffix)
	}
}

// buildConfigResponse resolves a config-request key. The computed key
// "actions" is not a config.json field — it describes the action registry
// instead, so PC can discover which actions exist and what args they take.
// Every other key is looked up in cfg by reflection as before.
func buildConfigResponse(cfg *config.Config, registry *actions.Registry, key string) *response.ConfigResponse {
	if key == "" {
		return &response.ConfigResponse{Key: "", Value: map[string]string{
			"file": configpublish.ConfigFileName, "docFile": configpublish.DocFileName, "folder": cfg.WatchFolder,
		}, Message: "The full config can be found in goapp_config.json in the root folder, with descriptions in goapp_config_doc.json."}
	}
	if key == "actions" {
		return &response.ConfigResponse{Key: key, Value: registry.Describe()}
	}
	return response.BuildConfig(cfg, key)
}

func (p *Poller) writeConfigError(configRequestFilePath, ordinal, sessionName, brief, message string) {
	resp := &response.ConfigResponse{Error: message}
	if err := p.out.Write(protocol.ConfigResponsePathFor(configRequestFilePath), resp); err != nil {
		log.Printf("ERROR: %v", err)
	}
	log.Printf("ERROR: [%s][%s_config][RES] [error: %s]%s\n", sessionName, ordinal, message, briefSuffix(brief))
}
