package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/response"
	"github.com/golan2/claude-code-on-the-road/internal/session"
)

// actionRunner dispatches pending NNNNN_action_request.json files to the
// action registry. Action requests bypass the
// per-session Claude Code lock entirely: an action is not a prompt and must
// be able to run (or refuse a busy group) while a Claude Code request is in
// flight in the same folder. inFlight provides the "already dispatched,
// still running" de-duplication that PendingActionRequests itself can't —
// exactly the role it plays for exec and config requests.
type actionRunner struct {
	registry *actions.Registry
	inFlight *inFlightKeyed
	// guard is shared with the poll loop (see pollOnce): it is the same
	// mutex-and-set the archive action claims folders through, so a folder
	// being zipped away can never be scanned and dispatched mid-archive.
	guard *folderGuard
}

func newActionRunner(registry *actions.Registry, guard *folderGuard) *actionRunner {
	if guard == nil {
		guard = newFolderGuard()
	}
	return &actionRunner{registry: registry, guard: guard, inFlight: &inFlightKeyed{processing: make(map[string]bool)}}
}

// newActionRegistry builds the actions GoApp advertises to PC, keeping
// discovery and dispatch backed by the same registry. guard is the one
// pollOnce consults, handed to the archive action so both sides exclude
// each other through the same lock.
func newActionRegistry(cfg *config.Config, fronteggMgr *fronteggManager, guard *folderGuard) *actions.Registry {
	if guard == nil {
		guard = newFolderGuard()
	}
	registry := actions.NewRegistry()
	registerFronteggActions(registry, cfg, fronteggMgr)
	registerAwsActions(registry, cfg, newAwsDeps(cfg))
	registerConfigActions(registry, cfg, log.Printf)
	registerArchiveActions(registry, cfg, guard)
	return registry
}

// pollActions dispatches each pending action request in folder to its own
// goroutine, keyed by (folder, ordinal) so a request still running on the
// next poll tick is never dispatched twice. Called once per folder per poll
// tick, outside the per-session lock.
func (r *actionRunner) pollActions(folder string) {
	pending, err := session.PendingActionRequests(folder)
	if err != nil {
		log.Printf("ERROR: %v", err)
		return
	}
	for _, req := range pending {
		key := execConfigKey(folder, req.Ordinal)
		if !r.inFlight.tryMark(key) {
			continue
		}
		go func(folder, ordinal, path string) {
			defer recoverPanic(fmt.Sprintf("processActionRequest[%s][action_%s]", filepath.Base(folder), ordinal))
			defer r.inFlight.unmark(key)
			r.process(folder, ordinal, path)
		}(folder, req.Ordinal, req.Path)
	}
}

// process answers one NNNNN_action_request.json: parse it, dispatch the
// named action, write NNNNN_action_response.json. A request that can't even
// be parsed still gets an "error" response file, so PC is never left
// waiting on an answer that can't come.
func (r *actionRunner) process(folder, ordinal, requestPath string) {
	sessionName := filepath.Base(folder)

	data, err := os.ReadFile(requestPath)
	if err != nil {
		r.writeResponse(requestPath, &actions.Response{Status: "error", Message: fmt.Sprintf("failed to read action request file: %v", err)})
		log.Printf("ERROR: [%s][%s_action][RES] [error: %s]\n", sessionName, ordinal, err.Error())
		return
	}
	req, err := actions.ParseRequest(data)
	if err != nil {
		resp := &actions.Response{Status: "error", Message: err.Error()}
		if req != nil {
			resp.Action = req.Action
		}
		r.writeResponse(requestPath, resp)
		log.Printf("ERROR: [%s][%s_action][RES] [error: %s]\n", sessionName, ordinal, err.Error())
		return
	}
	log.Printf("[%s][%s_action][REQ] action %q%s\n", sessionName, ordinal, req.Action, briefSuffix(req.Brief))

	resp := r.registry.Dispatch(context.Background(), actions.Env{Folder: folder, Ordinal: ordinal, RequestPath: requestPath}, req)
	r.writeResponse(requestPath, &resp)

	if resp.Status == "error" || resp.Status == "login_needed" {
		log.Printf("ERROR: [%s][%s_action][RES] [%s: %s] action %q%s\n", sessionName, ordinal, resp.Status, resp.Message, req.Action, briefSuffix(req.Brief))
	} else {
		log.Printf("[%s][%s_action][RES] [%s] action %q%s\n", sessionName, ordinal, resp.Status, req.Action, briefSuffix(req.Brief))
	}
}

func (r *actionRunner) writeResponse(requestPath string, resp *actions.Response) {
	if err := response.Write(session.ActionResponsePathFor(requestPath), resp); err != nil {
		log.Printf("ERROR: %v", err)
	}
}
