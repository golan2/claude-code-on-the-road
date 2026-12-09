package poller

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"syscall"

	"github.com/golan2/claude-code-on-the-road/internal/protocol"
)

type cancelResponse struct {
	Status  string `json:"status"`
	PID     int    `json:"pid,omitempty"`
	Message string `json:"message,omitempty"`
}

func (p *Poller) processCancelRequest(folder, ordinal string) {
	sessionName := filepath.Base(folder)
	resp := cancelClaudeCode(folder, ordinal)

	if err := p.out.Write(protocol.CancelResponsePathFor(folder, ordinal), resp); err != nil {
		log.Printf("ERROR: %v", err)
		return
	}

	if resp.Status == "success" {
		log.Printf("[%s][%s_cancel][RES] [ok: killed process group of pid %d]\n", sessionName, ordinal, resp.PID)
	} else {
		log.Printf("ERROR: [%s][%s_cancel][RES] [error: %s]\n", sessionName, ordinal, resp.Message)
	}
}

// cancelClaudeCode kills the process recorded in the request's NNNNN_pid.json
// (a Claude Code request's process, or an exec request's shell). It refuses once the request has a cc_response, since by then
// the PID may already belong to an unrelated process.
func cancelClaudeCode(folder, ordinal string) cancelResponse {
	if _, err := os.Stat(filepath.Join(folder, ordinal+"_check_request.json")); err == nil {
		return cancelResponse{Status: "error", Message: "check requests cannot be cancelled"}
	}
	if _, err := os.Stat(filepath.Join(folder, ordinal+"_action_request.json")); err == nil {
		return cancelResponse{Status: "error", Message: "actions cannot be cancelled"}
	}
	// Ordinals are unique across request types, so the ordinal identifies
	// either a Claude Code request or an exec request.
	responsePath := protocol.CCResponsePathFor(folder, ordinal)
	execRequestPath := filepath.Join(folder, ordinal+"_exec_request.json")
	if _, err := os.Stat(execRequestPath); err == nil {
		responsePath = protocol.ExecResponsePathFor(execRequestPath)
	}
	if _, err := os.Stat(responsePath); err == nil {
		return cancelResponse{Status: "error", Message: "request already finished"}
	}

	data, err := os.ReadFile(protocol.PidPathFor(folder, ordinal))
	if errors.Is(err, fs.ErrNotExist) {
		return cancelResponse{Status: "error", Message: "PID file not found"}
	}
	if err != nil {
		return cancelResponse{Status: "error", Message: fmt.Sprintf("read PID file: %v", err)}
	}

	var pf pidFile
	if err := json.Unmarshal(data, &pf); err != nil || pf.PID <= 0 {
		return cancelResponse{Status: "error", Message: "PID file is invalid"}
	}

	// Claude Code and exec shells each run in their own process group (see
	// claudecode.Invoke and shellexec.Invoke), and their subprocesses inherit stdout. Killing only the PID leaves them holding
	// the pipe open, so the request would never get its cc_response.
	if err := syscall.Kill(-pf.PID, syscall.SIGKILL); err != nil {
		return cancelResponse{Status: "error", Message: fmt.Sprintf("kill -9 -%d failed: %v", pf.PID, err)}
	}
	return cancelResponse{Status: "success", PID: pf.PID}
}
