package poller

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/golan2/claude-code-on-the-road/internal/applog"
	"github.com/golan2/claude-code-on-the-road/internal/claudecode"
	"github.com/golan2/claude-code-on-the-road/internal/protocol"
	"github.com/golan2/claude-code-on-the-road/internal/response"
	"github.com/golan2/claude-code-on-the-road/internal/skillscopy"
)

type requestPayload struct {
	Prompt         string `json:"prompt"`
	Workdir        string `json:"workdir,omitempty"`
	PermissionMode string `json:"permissionMode,omitempty"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	// Timeout, in minutes, overrides the default timeout for this request only.
	Timeout *float64 `json:"timeout,omitempty"`
	Brief   string   `json:"brief,omitempty"`
}

// fallbackWorkdir is where a request runs when its session has no workdir. /tmp
// is the least harmful place for a Claude Code or shell run that isn't tied to
// any repository; PC can notice and send a request carrying a proper workdir.
const fallbackWorkdir = "/tmp"

// effectiveWorkdir returns the directory a request should run in: the
// session's workdir, or fallbackWorkdir when the session has none.
func effectiveWorkdir(workdir string) string {
	if workdir == "" {
		return fallbackWorkdir
	}
	return workdir
}

// processRequest runs one Claude Code request and writes its response.
func (p *Poller) processRequest(folder, ordinal, requestFilePath string) {
	cfg := p.cfg
	sessionName := filepath.Base(folder)
	if _, err := os.Stat(protocol.PidPathFor(folder, ordinal)); err == nil {
		log.Printf("[%s][%s_cc][INFO] - already started but unanswered (started by a previous run), reprocessing\n", sessionName, ordinal)
	}

	payload, err := loadRequest(requestFilePath)
	if err != nil {
		p.writeRequestError(requestFilePath, ordinal, sessionName, "", err.Error())
		return
	}
	timeout, err := effectiveTimeout(cfg.DefaultTimeoutMinutes, payload.Timeout)
	if err != nil {
		p.writeRequestError(requestFilePath, ordinal, sessionName, payload.Brief, err.Error())
		return
	}
	log.Printf("[%s][%s_cc][REQ]%s%s\n", sessionName, ordinal, briefSuffix(payload.Brief), timeoutTag(timeout, cfg.DefaultTimeoutMinutes))

	conf, err := protocol.LoadSessionConf(folder)
	if err != nil {
		p.writeRequestError(requestFilePath, ordinal, sessionName, payload.Brief, fmt.Sprintf("invalid __session_conf.json: %v", err))
		return
	}

	isNewSession := conf == nil
	var confWorkdir, permissionMode, resumeSessionID string
	if isNewSession {
		confWorkdir = payload.Workdir
		permissionMode = payload.PermissionMode
		if permissionMode == "" {
			permissionMode = cfg.PermissionMode
		}
	} else {
		confWorkdir = conf.Workdir
		if confWorkdir == "" {
			// The session has no workdir yet (it started without one); a request
			// that carries one sets it. Once set it is never changed.
			confWorkdir = payload.Workdir
		}
		permissionMode = conf.PermissionMode
		if payload.PermissionMode != "" {
			permissionMode = payload.PermissionMode
		}
		if permissionMode == "" {
			// The existing __session_conf.json may have been created by an
			// exec-request bootstrapping a no-CC session, which never sets a
			// permission mode since it never invokes Claude Code. This is the
			// folder's first-ever Claude Code request, so fall back to the
			// configured default exactly as a brand-new session would.
			permissionMode = cfg.PermissionMode
		}
		resumeSessionID = conf.SessionID
	}
	// The model is sticky for the session, like permissionMode: a request's
	// model replaces the stored one. The stored value is the short name, so a
	// version change in config.json takes effect on the next request.
	modelName := payload.Model
	if modelName == "" && !isNewSession {
		modelName = conf.Model
	}
	modelID, err := resolveModel(cfg, modelName)
	if err != nil {
		p.writeRequestError(requestFilePath, ordinal, sessionName, payload.Brief, err.Error())
		return
	}
	effort := payload.Effort
	if effort == "" && !isNewSession {
		effort = conf.Effort
	}
	if err := validateEffort(effort); err != nil {
		p.writeRequestError(requestFilePath, ordinal, sessionName, payload.Brief, err.Error())
		return
	}
	workdir := effectiveWorkdir(confWorkdir)
	if confWorkdir == "" {
		log.Printf("[%s][%s_cc][INFO] - no workdir set for this session, running in %s\n", sessionName, ordinal, fallbackWorkdir)
	}

	tracker := claudecode.NewProgressTracker()
	tracker.SetRequestVersion(1) // the original prompt is version 1; each applied update adds one
	statusDone := make(chan struct{})
	updateDone := make(chan struct{})
	var finished atomic.Bool
	go func() {
		defer applog.RecoverPanic(fmt.Sprintf("runStatusRequestWatcher[%s][request_%s]", sessionName, ordinal))
		p.runStatusRequestWatcher(folder, ordinal, &finished, tracker, statusDone)
	}()

	invokeResult, err := claudecode.Invoke(claudecode.InvokeParams{
		ClaudePath:      cfg.ClaudePath,
		Prompt:          payload.Prompt,
		Workdir:         workdir,
		PermissionMode:  permissionMode,
		Model:           modelID,
		Effort:          effort,
		AddDirs:         []string{folder, cfg.SkillsCopyDir},
		ResumeSessionID: resumeSessionID,
		Timeout:         timeout,
		Progress:        tracker,
		OnLaunched: func(pid int) {
			if err := writePidFile(protocol.PidPathFor(folder, ordinal), pid); err != nil {
				log.Printf("ERROR: %v", err)
			}
		},
		OnSession: p.startUpdateRequestWatcher(folder, sessionName, ordinal, tracker, updateDone),
	})
	finished.Store(true)
	close(statusDone)
	close(updateDone)

	if err == nil {
		if invoked := tracker.InvokedSkills(); len(invoked) > 0 {
			log.Printf("[%s][%s_cc][INFO] - skills invoked: %s\n", sessionName, ordinal, strings.Join(skillscopy.ShortenForLog(invoked), ", "))
		}
	}

	var resp *response.Response
	if err != nil {
		resp = &response.Response{
			Outcome: response.OutcomeClaudeCodeError,
			Error:   &response.ErrorDetail{Message: err.Error()},
		}
	} else {
		resp = response.Build(invokeResult)
	}
	resp.RequestVersion = tracker.RequestVersion()

	if err := p.out.Write(protocol.ResponsePathFor(requestFilePath), resp); err != nil {
		log.Printf("ERROR: %v", err)
	}

	// A folder's __session_conf.json may already exist with no SessionID —
	// a no-CC session, bootstrapped by an exec-request, running its first
	// Claude Code request here for the first time. That case must persist
	// the newly-obtained SessionID too, same as a brand-new session, not
	// just a changed permission mode.
	gainedSessionID := !isNewSession && conf.SessionID == "" && resp.SessionID != ""
	switch {
	case isNewSession && resp.SessionID != "":
		err = protocol.SaveSessionConf(folder, &protocol.SessionConf{
			SessionID:      resp.SessionID,
			Workdir:        confWorkdir,
			PermissionMode: permissionMode,
			Model:          modelName,
			Effort:         effort,
		})
	case !isNewSession && (permissionMode != conf.PermissionMode || gainedSessionID || confWorkdir != conf.Workdir || modelName != conf.Model || effort != conf.Effort):
		sessionID := conf.SessionID
		if gainedSessionID {
			sessionID = resp.SessionID
		}
		err = protocol.SaveSessionConf(folder, &protocol.SessionConf{
			SessionID:      sessionID,
			Workdir:        confWorkdir,
			PermissionMode: permissionMode,
			Model:          modelName,
			Effort:         effort,
		})
	default:
		err = nil
	}
	if err != nil {
		log.Printf("ERROR: %v", err)
	}

	printCompletion(resp.Outcome, ordinal, sessionName, payload.Brief)
}

func loadRequest(path string) (*requestPayload, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read request file: %w", err)
	}

	var payload requestPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("malformed request JSON: %w", err)
	}
	if payload.Prompt == "" {
		return nil, fmt.Errorf("request prompt is missing or empty")
	}
	return &payload, nil
}

func (p *Poller) writeRequestError(requestFilePath, ordinal, sessionName, brief, message string) {
	resp := &response.Response{
		Outcome: response.OutcomeClaudeCodeError,
		Error:   &response.ErrorDetail{Message: message},
	}
	if err := p.out.Write(protocol.ResponsePathFor(requestFilePath), resp); err != nil {
		log.Printf("ERROR: %v", err)
	}
	log.Printf("ERROR: [%s][%s_cc][RES] [error: %s]%s\n", sessionName, ordinal, message, briefSuffix(brief))
}

func printCompletion(outcome, ordinal, sessionName, brief string) {
	suffix := briefSuffix(brief)
	switch outcome {
	case response.OutcomeSuccess:
		log.Printf("[%s][%s_cc][RES] [success]%s\n", sessionName, ordinal, suffix)
	case response.OutcomeClaudeCodeError:
		log.Printf("ERROR: [%s][%s_cc][RES] [error]%s\n", sessionName, ordinal, suffix)
	case response.OutcomeTimeout:
		log.Printf("TIMEOUT: [%s][%s_cc][RES] [timeout]%s\n", sessionName, ordinal, suffix)
	}
}
