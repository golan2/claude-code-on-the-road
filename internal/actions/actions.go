// Package actions is the framework behind NNNNN_action_request.json /
// NNNNN_action_response.json: a registry of named actions PC can invoke in a
// session folder. An action is any well-defined operation that doesn't fit
// the Claude Code / exec / config request shapes — Frontegg sign-in and token
// refresh, archiving, and so on. The framework owns request parsing,
// argument decoding, per-group mutual exclusion, timeouts and the response
// envelope; the actions themselves only choose a status word and fill in
// result data.
package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// RequestMaxAge is how old a request file may be when picked up before it is
// refused: a stale request means the intent is long past, so acting on it now
// would only confuse. Shared by every action that checks its request file's
// age.
const RequestMaxAge = 10 * time.Minute

// ArgSpec describes one argument an action accepts, surfaced to PC through
// the "actions" config-request key so it can build valid requests without
// hardcoding each action's signature.
type ArgSpec struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"` // "string", "int", "[]string" or "bool"
	Required    bool     `json:"required,omitempty"`
	Default     any      `json:"default,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Description string   `json:"description,omitempty"`
}

// Env is the execution context handed to every action: which session folder
// the request came from, its ordinal, and the request file's path — enough
// for an action to read sibling files or log meaningfully.
type Env struct {
	Folder      string
	Ordinal     string
	RequestPath string
}

// Response is the NNNNN_action_response.json envelope. The status word is
// chosen by the action itself ("signed_in", "ok", "expired", ...); the
// framework only ever writes "error" for its own failures — a malformed
// request, an unknown action, a timeout or a busy lock group. ValidActions
// lists the registered action names when the requested one can't be run.
type Response struct {
	Action       string   `json:"action"`
	Status       string   `json:"status"`
	Message      string   `json:"message,omitempty"`
	Result       any      `json:"result,omitempty"`
	ValidActions []string `json:"validActions,omitempty"`
	DurationMs   int64    `json:"durationMs"`
}

// Outcome is what an action returns: the status word it chose, an optional
// human-readable message and an optional JSON-able result payload.
type Outcome struct {
	Status  string
	Message string
	Result  any
}

// RunFunc is the body of an action. args is the request's raw "args" object
// (possibly empty); decoding and validating it is the action's job, usually
// through DecodeArgs.
type RunFunc func(ctx context.Context, env Env, args json.RawMessage) Outcome

// Action is one registered operation. Group names a lock group: two actions
// of the same group never run at once — a second one is refused immediately
// rather than queued, because actions like a browser login can't sensibly
// overlap.
type Action struct {
	Name    string
	Summary string
	Args    []ArgSpec
	Timeout time.Duration
	Group   string
	Run     RunFunc
}

// Registry holds every action known to GoApp and dispatches requests to
// them. It also owns one mutex per lock group, created lazily at Register
// time so Dispatch never has to allocate under lock.
type Registry struct {
	byName map[string]*Action
	groups map[string]*sync.Mutex
}

// NewRegistry returns an empty Registry.
func NewRegistry() *Registry {
	return &Registry{byName: make(map[string]*Action), groups: make(map[string]*sync.Mutex)}
}

// Register adds an action. It panics on an empty name, a nil Run, a
// non-positive Timeout or a duplicate name: those are programmer errors
// caught at startup, not runtime conditions worth an error return.
func (r *Registry) Register(a Action) {
	if a.Name == "" {
		panic("actions: action with empty name")
	}
	if a.Run == nil {
		panic(fmt.Sprintf("actions: action %q has nil Run", a.Name))
	}
	if a.Timeout <= 0 {
		panic(fmt.Sprintf("actions: action %q has non-positive timeout", a.Name))
	}
	if _, exists := r.byName[a.Name]; exists {
		panic(fmt.Sprintf("actions: duplicate action %q", a.Name))
	}
	action := a
	r.byName[a.Name] = &action
	if a.Group != "" && r.groups[a.Group] == nil {
		r.groups[a.Group] = &sync.Mutex{}
	}
}

// Names returns the registered action names, sorted — the same order used
// in "valid actions" error messages and Describe.
func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.byName))
	for name := range r.byName {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Info is the public description of one action, returned in config-request
// responses for the "actions" key so PC can render help or validate a
// request before sending it.
type Info struct {
	Name           string    `json:"name"`
	Summary        string    `json:"summary"`
	TimeoutSeconds int       `json:"timeoutSeconds"`
	Args           []ArgSpec `json:"args"`
}

// Describe returns one Info per registered action, sorted by name. Args is
// never nil — an action with no arguments reports [] rather than null, so a
// client can always iterate it.
func (r *Registry) Describe() []Info {
	out := make([]Info, 0, len(r.byName))
	for _, name := range r.Names() {
		a := r.byName[name]
		args := a.Args
		if args == nil {
			args = []ArgSpec{}
		}
		out = append(out, Info{
			Name:           a.Name,
			Summary:        a.Summary,
			TimeoutSeconds: int(a.Timeout / time.Second),
			Args:           args,
		})
	}
	return out
}

// Request is the parsed NNNNN_action_request.json payload: which action to
// run, the usual brief (required, like every other request type) and the
// action-specific arguments passed through verbatim.
type Request struct {
	Action string          `json:"action"`
	Brief  string          `json:"brief"`
	Args   json.RawMessage `json:"args,omitempty"`
}

// ParseRequest strictly decodes an action request body: unknown top-level
// fields are rejected so a typo'd field never silently becomes a no-op. It
// errors when the brief is missing or blank, since every request is
// expected to say what it's for. The returned Request is always non-nil so
// the caller can still read Action for logging or the error response.
func ParseRequest(data []byte) (*Request, error) {
	var req Request
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return &req, fmt.Errorf("malformed action request JSON: %w", err)
	}
	if strings.TrimSpace(req.Brief) == "" {
		return &req, fmt.Errorf("action request brief is missing or empty")
	}
	return &req, nil
}

// DecodeArgs strictly decodes raw into v: unknown fields are rejected for
// the same reason ParseRequest rejects them. An absent or JSON-null args
// field leaves v untouched, so the action's defaults survive.
func DecodeArgs(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid action args: %w", err)
	}
	return nil
}

// Dispatch runs the requested action and builds the response envelope. An
// empty or unknown action is refused with the valid names; an action whose
// lock group is already taken is refused with a "busy" error rather than
// queued, because the same request file stays pending and will be retried
// by the client anyway. The action runs under its own timeout; if it comes
// back after the deadline without a status of its own, the framework
// reports the timeout itself. DurationMs is always filled.
func (r *Registry) Dispatch(ctx context.Context, env Env, req *Request) Response {
	start := time.Now()
	names := r.Names()

	action, ok := r.byName[req.Action]
	if req.Action == "" || req.Action == "help" {
		return Response{
			Action:     req.Action,
			Status:     "ok",
			Message:    "supported actions are listed in result",
			Result:     r.Describe(),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	if !ok {
		return Response{
			Action:       req.Action,
			Status:       "error",
			Message:      fmt.Sprintf("unknown action %q; valid actions: %s", req.Action, strings.Join(names, ", ")),
			ValidActions: names,
			DurationMs:   time.Since(start).Milliseconds(),
		}
	}

	if action.Group != "" {
		mu := r.groups[action.Group]
		if !mu.TryLock() {
			return Response{
				Action:     action.Name,
				Status:     "error",
				Message:    fmt.Sprintf("%s busy: another %s action is running; retry later", action.Group, action.Group),
				DurationMs: time.Since(start).Milliseconds(),
			}
		}
		defer mu.Unlock()
	}

	runCtx, cancel := context.WithTimeout(ctx, action.Timeout)
	defer cancel()
	outcome := action.Run(runCtx, env, req.Args)

	resp := Response{
		Action:     action.Name,
		Status:     outcome.Status,
		Message:    outcome.Message,
		Result:     outcome.Result,
		DurationMs: time.Since(start).Milliseconds(),
	}
	if resp.Status == "" {
		resp.Status = "error"
		resp.Message = "action returned no status"
		if runCtx.Err() != nil {
			resp.Message = fmt.Sprintf("timed out after %s", action.Timeout)
		}
	}
	return resp
}
