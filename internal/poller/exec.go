package poller

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/golan2/claude-code-on-the-road/internal/protocol"
	"github.com/golan2/claude-code-on-the-road/internal/response"
	"github.com/golan2/claude-code-on-the-road/internal/shellexec"
)

type execRequestPayload struct {
	Command string `json:"command"`
	Workdir string `json:"workdir,omitempty"`
	// Timeout, in minutes, overrides the default timeout for this command only.
	Timeout *float64 `json:"timeout,omitempty"`
	Brief   string   `json:"brief,omitempty"`
}

func loadExecRequest(path string) (*execRequestPayload, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read exec request file: %w", err)
	}

	var payload execRequestPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("malformed exec request JSON: %w", err)
	}
	if payload.Command == "" {
		return nil, fmt.Errorf("exec request command is missing or empty")
	}
	return &payload, nil
}

// processExecRequest runs one exec request and writes its response.
func (p *Poller) processExecRequest(folder, ordinal, execRequestFilePath string) {
	cfg := p.cfg
	sessionName := filepath.Base(folder)

	payload, err := loadExecRequest(execRequestFilePath)
	if err != nil {
		p.writeExecError(execRequestFilePath, ordinal, sessionName, "", err.Error())
		return
	}
	timeout, err := effectiveTimeout(cfg.DefaultTimeoutMinutes, payload.Timeout)
	if err != nil {
		p.writeExecError(execRequestFilePath, ordinal, sessionName, payload.Brief, err.Error())
		return
	}
	log.Printf("[%s][%s_exec][REQ]%s%s\n", sessionName, ordinal, briefSuffix(payload.Brief), timeoutTag(timeout, cfg.DefaultTimeoutMinutes))

	conf, err := protocol.LoadSessionConf(folder)
	if err != nil {
		p.writeExecError(execRequestFilePath, ordinal, sessionName, payload.Brief, fmt.Sprintf("invalid __session_conf.json: %v", err))
		return
	}
	if conf == nil {
		// No session has ever been established in this folder — support a
		// no-CC session: one that only ever runs exec-requests and never
		// invokes Claude Code at all. __session_conf.json is created with no
		// SessionID (there is no Claude Code session yet, and there may never
		// be one), and with whatever workdir the request carried — possibly
		// none, since not every command relates to a working directory.
		conf = &protocol.SessionConf{Workdir: payload.Workdir}
		if err := protocol.SaveSessionConf(folder, conf); err != nil {
			p.writeExecError(execRequestFilePath, ordinal, sessionName, payload.Brief, fmt.Sprintf("failed to save __session_conf.json: %v", err))
			return
		}
		log.Printf("[%s][%s_exec][INFO] - initialized new no-CC session\n", sessionName, ordinal)
	} else if conf.Workdir == "" && payload.Workdir != "" {
		conf.Workdir = payload.Workdir
		if err := protocol.SaveSessionConf(folder, conf); err != nil {
			p.writeExecError(execRequestFilePath, ordinal, sessionName, payload.Brief, fmt.Sprintf("failed to save __session_conf.json: %v", err))
			return
		}
	}
	if conf.Workdir == "" {
		log.Printf("[%s][%s_exec][INFO] - no workdir set for this session, running in %s\n", sessionName, ordinal, fallbackWorkdir)
	}

	result, err := shellexec.Invoke(shellexec.InvokeParams{
		Command: payload.Command,
		Workdir: effectiveWorkdir(conf.Workdir),
		Timeout: timeout,
		OnLaunched: func(pid int) {
			// The PID file is the "picked up" signal, exactly as for Claude Code
			// requests, and it is what makes the command cancellable from the
			// moment it starts.
			if err := writePidFile(protocol.PidPathFor(folder, ordinal), pid); err != nil {
				log.Printf("ERROR: %v", err)
			}
		},
	})

	var resp *response.ExecResponse
	if err != nil {
		resp = &response.ExecResponse{
			ExitCode:  -1,
			Error:     err.Error(),
			Truncated: false,
		}
	} else {
		resp = response.BuildExec(result, cfg.ExecOutputMaxChars)
	}

	if err := p.out.Write(protocol.ExecResponsePathFor(execRequestFilePath), resp); err != nil {
		log.Printf("ERROR: %v", err)
	}

	suffix := briefSuffix(payload.Brief)
	if resp.Error != "" {
		log.Printf("ERROR: [%s][%s_exec][RES] [error: %s]%s\n", sessionName, ordinal, resp.Error, suffix)
	} else {
		log.Printf("[%s][%s_exec][RES] [exit %d]%s\n", sessionName, ordinal, resp.ExitCode, suffix)
	}
}

func (p *Poller) writeExecError(execRequestFilePath, ordinal, sessionName, brief, message string) {
	resp := &response.ExecResponse{
		ExitCode:  -1,
		Error:     message,
		Truncated: false,
	}
	if err := p.out.Write(protocol.ExecResponsePathFor(execRequestFilePath), resp); err != nil {
		log.Printf("ERROR: %v", err)
	}
	log.Printf("ERROR: [%s][%s_exec][RES] [error: %s]%s\n", sessionName, ordinal, message, briefSuffix(brief))
}
