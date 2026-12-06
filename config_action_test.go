package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/configpublish"
)

func TestConfigAction_Run(t *testing.T) {
	t.Run("when_fresh_request_then_files_published_and_action_described", func(t *testing.T) {
		dir := t.TempDir()
		cfg := &config.Config{WatchFolder: dir, Docs: []byte(`{}`)}
		registry := newActionRegistry(cfg, nil, nil)
		path := writeActionRequest(t, dir, "00001", `{"action":"copy-config","brief":"publish config"}`)
		resp := registry.Dispatch(context.Background(), actions.Env{RequestPath: path}, &actions.Request{Action: "copy-config"})
		if resp.Status != "ok" || resp.Message != "wrote goapp_config.json and goapp_config_doc.json (1 keys)" {
			t.Fatalf("response = %+v", resp)
		}
		for _, name := range []string{configpublish.ConfigFileName, configpublish.DocFileName} {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		infos := buildConfigResponse(cfg, registry, "actions").Value.([]actions.Info)
		for _, info := range infos {
			if info.Name == "copy-config" && len(info.Args) == 0 {
				return
			}
		}
		t.Fatal("copy-config not described")
	})
	t.Run("when_stale_request_then_refused_without_publishing", func(t *testing.T) {
		dir := t.TempDir()
		registry := actions.NewRegistry()
		registerConfigActions(registry, &config.Config{WatchFolder: dir}, nil)
		path := writeActionRequest(t, dir, "00001", `{"action":"copy-config","brief":"publish config"}`)
		old := time.Now().Add(-11 * time.Minute)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		resp := registry.Dispatch(context.Background(), actions.Env{RequestPath: path}, &actions.Request{Action: "copy-config"})
		if resp.Status != "error" || resp.Message != "copy-config request is older than 10 minutes; send a new one" {
			t.Fatalf("response = %+v", resp)
		}
		if _, err := os.Stat(filepath.Join(dir, configpublish.ConfigFileName)); !os.IsNotExist(err) {
			t.Fatalf("stat = %v", err)
		}
	})
	t.Run("when_publish_fails_then_error_response", func(t *testing.T) {
		dir := t.TempDir()
		registry := actions.NewRegistry()
		registerConfigActions(registry, &config.Config{WatchFolder: filepath.Join(dir, "missing")}, nil)
		path := writeActionRequest(t, dir, "00001", `{}`)
		resp := registry.Dispatch(context.Background(), actions.Env{RequestPath: path}, &actions.Request{Action: "copy-config"})
		if resp.Status != "error" || !strings.Contains(resp.Message, configpublish.ConfigFileName) {
			t.Fatalf("response = %+v", resp)
		}
	})
}
