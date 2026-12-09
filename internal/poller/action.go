package poller

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/protocol"
)

// pollActions dispatches each pending action request in folder to its own
// goroutine, keyed by (folder, ordinal) so a request still running on the
// next poll tick is never dispatched twice. Called once per folder per poll
// tick, outside the per-session lock: an action is not a prompt and must be
// able to run (or refuse a busy group) while a Claude Code request is in
// flight in the same folder.
func (p *Poller) pollActions(folder string) {
	pending, err := protocol.PendingActionRequests(folder)
	if err != nil {
		log.Printf("ERROR: %v", err)
		return
	}
	for _, req := range pending {
		p.actionReqs.start(execConfigKey(folder, req.Ordinal), panicLabel("action", folder, req.Ordinal), func() {
			p.processActionRequest(folder, req.Ordinal, req.Path)
		})
	}
}

// processActionRequest answers one NNNNN_action_request.json: parse it,
// dispatch the named action, write NNNNN_action_response.json. A request that
// can't even be parsed still gets an "error" response file, so PC is never
// left waiting on an answer that can't come.
func (p *Poller) processActionRequest(folder, ordinal, requestPath string) {
	sessionName := filepath.Base(folder)

	data, err := os.ReadFile(requestPath)
	if err != nil {
		p.writeActionResponse(requestPath, &actions.Response{Status: "error", Message: fmt.Sprintf("failed to read action request file: %v", err)})
		log.Printf("ERROR: [%s][%s_action][RES] [error: %s]\n", sessionName, ordinal, err.Error())
		return
	}
	req, err := actions.ParseRequest(data)
	if err != nil {
		resp := &actions.Response{Status: "error", Message: err.Error()}
		if req != nil {
			resp.Action = req.Action
		}
		p.writeActionResponse(requestPath, resp)
		log.Printf("ERROR: [%s][%s_action][RES] [error: %s]\n", sessionName, ordinal, err.Error())
		return
	}
	log.Printf("[%s][%s_action][REQ] action %q%s\n", sessionName, ordinal, req.Action, briefSuffix(req.Brief))

	resp := p.registry.Dispatch(context.Background(), actions.Env{Folder: folder, Ordinal: ordinal, RequestPath: requestPath}, req)
	p.writeActionResponse(requestPath, &resp)

	if resp.Status == "error" || resp.Status == "login_needed" {
		log.Printf("ERROR: [%s][%s_action][RES] [%s: %s] action %q%s\n", sessionName, ordinal, resp.Status, resp.Message, req.Action, briefSuffix(req.Brief))
	} else {
		log.Printf("[%s][%s_action][RES] [%s] action %q%s\n", sessionName, ordinal, resp.Status, req.Action, briefSuffix(req.Brief))
	}
}

func (p *Poller) writeActionResponse(requestPath string, resp *actions.Response) {
	if err := p.out.Write(protocol.ActionResponsePathFor(requestPath), resp); err != nil {
		log.Printf("ERROR: %v", err)
	}
}
