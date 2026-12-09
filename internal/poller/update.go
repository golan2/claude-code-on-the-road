package poller

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/applog"
	"github.com/golan2/claude-code-on-the-road/internal/claudecode"
	"github.com/golan2/claude-code-on-the-road/internal/protocol"
)

// updateRequestPollIntervalSeconds controls how often a running request's folder
// is scanned for new NNNNN_update_request_MMM.json files.
const updateRequestPollIntervalSeconds = 1

// updateRequestPayload is the content of NNNNN_update_request_MMM.json: the new
// instructions for a running Claude Code request. Only prompt and brief are read.
type updateRequestPayload struct {
	Prompt string `json:"prompt"`
	Brief  string `json:"brief,omitempty"`
}

// updateResponse is the content of NNNNN_update_response_MMM.json. Status is
// "applied" once the prompt has been delivered to the running claude process, or
// "rejected" with a Message saying why it was not. RequestVersion is the last
// prompt version in effect for the run.
type updateResponse struct {
	Status         string `json:"status"`
	RequestVersion int    `json:"requestVersion,omitempty"`
	Message        string `json:"message,omitempty"`
}

// liveInput is the running claude process's input. *claudecode.Session satisfies it.
type liveInput interface {
	Send(text string) error
}

// parseUpdate reads an update request's content. It returns the payload, or the
// reason the update must be rejected.
func parseUpdate(data []byte) (updateRequestPayload, string) {
	var p updateRequestPayload
	if err := json.Unmarshal(data, &p); err != nil {
		return p, fmt.Sprintf("malformed update request JSON: %v", err)
	}
	if strings.TrimSpace(p.Prompt) == "" {
		return p, "prompt is missing or empty"
	}
	return p, ""
}

// writeUpdateResponse writes an update response, but only if none exists yet.
// Two writers can answer the same update (the running request's watcher and the
// poll loop), so the file is created exclusively and a second writer is a no-op.
// It is marshaled through the response Writer's Marshal, which adds the too-large folder
// warning, only after the create succeeds: a writer that loses the race must
// not record a warning in the marker that PC then never sees.
func (p *Poller) writeUpdateResponse(path string, resp updateResponse) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("create update response %s: %w", path, err)
	}
	data, err := p.out.Marshal(path, resp)
	if err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("update response %s: %w", path, err)
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		_ = f.Close()
		return fmt.Errorf("write update response %s: %w", path, err)
	}
	return f.Close()
}

// applyPendingUpdates delivers every update request for ordinal that has no
// response yet to the running claude process, in counter order, and answers
// each one. An update is applied as the next prompt version, worded like the
// old in-place edit: "The request was updated to version N and replaces version
// N-1. New request: ...". It is called on every tick while the request runs.
func (p *Poller) applyPendingUpdates(folder, sessionName, ordinal string, input liveInput, tracker *claudecode.ProgressTracker) {
	pending, err := protocol.PendingUpdateRequests(folder)
	if err != nil {
		log.Printf("ERROR: %v", err)
		return
	}
	for _, u := range pending {
		if u.Ordinal != ordinal {
			continue
		}
		data, err := os.ReadFile(u.Path)
		if err != nil {
			continue // half-synced or gone: read again on the next tick
		}
		payload, reason := parseUpdate(data)
		if reason == "" {
			version := tracker.RequestVersion() + 1
			err := input.Send(editMessage(version, payload.Prompt))
			if err == nil {
				tracker.SetRequestVersion(version)
				p.answerUpdate(u.ResponsePath, updateResponse{Status: "applied", RequestVersion: version})
				log.Printf("[%s][%s_cc][INFO] - update %03d applied as version %d%s\n", sessionName, ordinal, u.Counter, version, updateBriefSuffix(payload.Brief))
				continue
			}
			reason = deliveryFailure(ordinal, err)
		}
		p.answerUpdate(u.ResponsePath, updateResponse{Status: "rejected", RequestVersion: tracker.RequestVersion(), Message: reason})
		log.Printf("ERROR: [%s][%s_cc][INFO] - update %03d rejected: %s%s\n", sessionName, ordinal, u.Counter, reason, updateBriefSuffix(payload.Brief))
	}
}

// rejectStaleUpdates answers update requests that can never reach a running
// request: the request already has a response, or no Claude Code request with
// that number exists. An update for a request that is queued or running is left
// for applyPendingUpdates.
func (p *Poller) rejectStaleUpdates(folder string) {
	pending, err := protocol.PendingUpdateRequests(folder)
	if err != nil {
		log.Printf("ERROR: %v", err)
		return
	}
	for _, u := range pending {
		exists, answered := protocol.ClaudeCodeRequestState(folder, u.Ordinal)
		var reason string
		switch {
		case answered:
			reason = fmt.Sprintf("request %s already finished, so this update was not applied; send a new request instead", u.Ordinal)
		case !exists:
			reason = fmt.Sprintf("no Claude Code request %s in this session", u.Ordinal)
		default:
			continue
		}
		p.answerUpdate(u.ResponsePath, updateResponse{Status: "rejected", Message: reason})
		log.Printf("ERROR: [%s][%s_cc][INFO] - update %03d rejected: %s\n", filepath.Base(folder), u.Ordinal, u.Counter, reason)
	}
}

// deliveryFailure is the rejection message when claude did not accept a prompt.
func deliveryFailure(ordinal string, err error) string {
	if errors.Is(err, claudecode.ErrInputClosed) {
		return fmt.Sprintf("request %s finished before this update arrived; send a new request instead", ordinal)
	}
	return fmt.Sprintf("could not deliver the update to the running request: %v", err)
}

// answerUpdate writes the update response at path and logs a failure to write it.
func (p *Poller) answerUpdate(path string, resp updateResponse) {
	if err := p.writeUpdateResponse(path, resp); err != nil {
		log.Printf("ERROR: %v", err)
	}
}

// updateBriefSuffix formats an update's brief for the log line, or nothing when
// the update has none. Unlike briefSuffix it never warns about a missing brief.
func updateBriefSuffix(brief string) string {
	if brief == "" {
		return ""
	}
	return fmt.Sprintf(" - brief: %q", trimBrief(brief))
}

// editMessage is the text sent to claude for an applied update. It tells claude
// which prompt replaces which, so it can change course without a new run.
func editMessage(version int, prompt string) string {
	return fmt.Sprintf("The request was updated to version %d and replaces version %d. New request:\n%s", version, version-1, prompt)
}

// startUpdateRequestWatcher is the OnSession hook for a Claude Code request. It
// applies update requests for the request's ordinal to the running claude
// process every tick, until done is closed.
func (p *Poller) startUpdateRequestWatcher(
	folder, sessionName, ordinal string,
	tracker *claudecode.ProgressTracker,
	done <-chan struct{},
) func(*claudecode.Session) {
	return func(input *claudecode.Session) {
		go func() {
			defer applog.RecoverPanic(fmt.Sprintf("runUpdateRequestWatcher[%s][request_%s]", sessionName, ordinal))
			ticker := time.NewTicker(updateRequestPollIntervalSeconds * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ticker.C:
					p.applyPendingUpdates(folder, sessionName, ordinal, input, tracker)
				}
			}
		}()
	}
}
