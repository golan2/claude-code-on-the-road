package actions

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRegistry_Dispatch(t *testing.T) {
	env := Env{Folder: "/tmp/session", Ordinal: "00001", RequestPath: "/tmp/session/00001_action_request.json"}

	newTestRegistry := func() *Registry {
		r := NewRegistry()
		r.Register(Action{
			Name:    "noop",
			Summary: "does nothing",
			Timeout: time.Second,
			Run: func(ctx context.Context, env Env, args json.RawMessage) Outcome {
				return Outcome{Status: "ok"}
			},
		})
		r.Register(Action{
			Name:    "echo",
			Summary: "echoes args back",
			Timeout: time.Second,
			Run: func(ctx context.Context, env Env, args json.RawMessage) Outcome {
				return Outcome{Status: "ok", Result: args}
			},
		})
		return r
	}

	t.Run("when_known_action_then_status_from_action", func(t *testing.T) {
		resp := newTestRegistry().Dispatch(context.Background(), env, &Request{Action: "noop", Brief: "b"})
		if resp.Status != "ok" {
			t.Errorf("got status %q, want ok", resp.Status)
		}
		if resp.Action != "noop" {
			t.Errorf("got action %q, want noop", resp.Action)
		}
	})

	t.Run("when_absent_args_then_action_still_runs", func(t *testing.T) {
		resp := newTestRegistry().Dispatch(context.Background(), env, &Request{Action: "echo", Brief: "b"})
		if resp.Status != "ok" {
			t.Errorf("got status %q, want ok", resp.Status)
		}
	})

	t.Run("when_unknown_action_then_error_lists_valid_names", func(t *testing.T) {
		resp := newTestRegistry().Dispatch(context.Background(), env, &Request{Action: "bogus", Brief: "b"})
		if resp.Status != "error" {
			t.Fatalf("got status %q, want error", resp.Status)
		}
		if !strings.Contains(resp.Message, `unknown action "bogus"`) {
			t.Errorf("message %q does not name the unknown action", resp.Message)
		}
		if len(resp.ValidActions) != 2 || resp.ValidActions[0] != "echo" || resp.ValidActions[1] != "noop" {
			t.Errorf("got validActions %v, want [echo noop]", resp.ValidActions)
		}
	})

	t.Run("when_missing_action_then_ok_with_action_list", func(t *testing.T) {
		resp := newTestRegistry().Dispatch(context.Background(), env, &Request{Brief: "b"})
		if resp.Status != "ok" {
			t.Fatalf("got status %q, want ok", resp.Status)
		}
		infos, ok := resp.Result.([]Info)
		if !ok || len(infos) != 2 || infos[0].Name != "echo" || infos[1].Name != "noop" {
			t.Errorf("result = %#v, want the two described actions", resp.Result)
		}
	})

	t.Run("when_help_action_then_same_list_as_empty_action", func(t *testing.T) {
		r := newTestRegistry()
		empty := r.Dispatch(context.Background(), env, &Request{Brief: "b"})
		help := r.Dispatch(context.Background(), env, &Request{Action: "help", Brief: "b"})
		if help.Status != "ok" || help.Action != "help" {
			t.Fatalf("response = %+v", help)
		}
		if !reflect.DeepEqual(empty.Result, help.Result) {
			t.Errorf("help result %#v differs from empty result %#v", help.Result, empty.Result)
		}
	})

	t.Run("when_action_returns_no_status_then_error", func(t *testing.T) {
		r := NewRegistry()
		r.Register(Action{
			Name:    "empty",
			Timeout: time.Second,
			Run: func(ctx context.Context, env Env, args json.RawMessage) Outcome {
				return Outcome{}
			},
		})
		resp := r.Dispatch(context.Background(), env, &Request{Action: "empty", Brief: "b"})
		if resp.Status != "error" || resp.Message != "action returned no status" {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_action_exceeds_timeout_then_error", func(t *testing.T) {
		r := NewRegistry()
		r.Register(Action{
			Name:    "slow",
			Timeout: 20 * time.Millisecond,
			Run: func(ctx context.Context, env Env, args json.RawMessage) Outcome {
				<-ctx.Done()
				return Outcome{} // no status of its own: it noticed the deadline, not a result
			},
		})
		resp := r.Dispatch(context.Background(), env, &Request{Action: "slow", Brief: "b"})
		if resp.Status != "error" {
			t.Fatalf("got status %q, want error", resp.Status)
		}
		if !strings.Contains(resp.Message, "timed out after") {
			t.Errorf("message %q does not report the timeout", resp.Message)
		}
	})

	t.Run("when_group_busy_then_refused_immediately", func(t *testing.T) {
		release := make(chan struct{})
		r := NewRegistry()
		r.Register(Action{
			Name:    "hold",
			Group:   "g",
			Timeout: 5 * time.Second,
			Run: func(ctx context.Context, env Env, args json.RawMessage) Outcome {
				<-release
				return Outcome{Status: "ok"}
			},
		})
		done := make(chan Response, 1)
		go func() { done <- r.Dispatch(context.Background(), env, &Request{Action: "hold", Brief: "b"}) }()
		// Wait until the first dispatch is actually inside Run before trying the second.
		time.Sleep(50 * time.Millisecond)

		resp := r.Dispatch(context.Background(), env, &Request{Action: "hold", Brief: "b"})
		if resp.Status != "error" {
			t.Fatalf("got status %q, want error", resp.Status)
		}
		if !strings.Contains(resp.Message, "g busy") {
			t.Errorf("message %q does not report the busy group", resp.Message)
		}
		close(release)
		if first := <-done; first.Status != "ok" {
			t.Errorf("first dispatch got status %q, want ok", first.Status)
		}
	})
}

func TestRegistry_Register(t *testing.T) {
	valid := Action{
		Name:    "a",
		Timeout: time.Second,
		Run:     func(ctx context.Context, env Env, args json.RawMessage) Outcome { return Outcome{Status: "ok"} },
	}

	t.Run("when_empty_name_then_panics", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("want panic for empty name")
			}
		}()
		r := NewRegistry()
		bad := valid
		bad.Name = ""
		r.Register(bad)
	})

	t.Run("when_nil_run_then_panics", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("want panic for nil Run")
			}
		}()
		r := NewRegistry()
		bad := valid
		bad.Run = nil
		r.Register(bad)
	})

	t.Run("when_non_positive_timeout_then_panics", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("want panic for non-positive timeout")
			}
		}()
		r := NewRegistry()
		bad := valid
		bad.Timeout = 0
		r.Register(bad)
	})

	t.Run("when_duplicate_name_then_panics", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("want panic for duplicate name")
			}
		}()
		r := NewRegistry()
		r.Register(valid)
		r.Register(valid)
	})
}

func TestRegistry_Describe(t *testing.T) {
	r := NewRegistry()
	r.Register(Action{
		Name:    "zed",
		Summary: "last alphabetically",
		Timeout: 30 * time.Second,
		Args:    []ArgSpec{{Name: "who", Type: "string", Required: true}},
		Run:     func(ctx context.Context, env Env, args json.RawMessage) Outcome { return Outcome{Status: "ok"} },
	})
	r.Register(Action{
		Name:    "alpha",
		Summary: "first alphabetically",
		Timeout: 90 * time.Second,
		Run:     func(ctx context.Context, env Env, args json.RawMessage) Outcome { return Outcome{Status: "ok"} },
	})

	t.Run("when_described_then_sorted_with_full_info", func(t *testing.T) {
		infos := r.Describe()
		if len(infos) != 2 || infos[0].Name != "alpha" || infos[1].Name != "zed" {
			t.Fatalf("got order %v, want alpha then zed", infos)
		}
		if infos[0].TimeoutSeconds != 90 {
			t.Errorf("got timeoutSeconds %d, want 90", infos[0].TimeoutSeconds)
		}
		if infos[0].Args == nil {
			t.Error("args must be [], not nil")
		}
		if len(infos[1].Args) != 1 || infos[1].Args[0].Name != "who" {
			t.Errorf("got zed args %v, want the who spec", infos[1].Args)
		}
	})

	t.Run("when_args_serialized_then_empty_is_array", func(t *testing.T) {
		data, err := json.Marshal(r.Describe())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"args":[]`) {
			t.Errorf("got %s, want an empty args array for alpha", data)
		}
	})
}

func TestRegistry_Names(t *testing.T) {
	r := NewRegistry()
	mk := func(name string) Action {
		return Action{Name: name, Timeout: time.Second, Run: func(ctx context.Context, env Env, args json.RawMessage) Outcome { return Outcome{Status: "ok"} }}
	}
	r.Register(mk("b"))
	r.Register(mk("a"))

	t.Run("when_listed_then_sorted", func(t *testing.T) {
		names := r.Names()
		if len(names) != 2 || names[0] != "a" || names[1] != "b" {
			t.Errorf("got %v, want [a b]", names)
		}
	})
}

func TestParseRequest(t *testing.T) {
	t.Run("when_valid_then_decoded", func(t *testing.T) {
		req, err := ParseRequest([]byte(`{"action":"noop","brief":"say hi","args":{"x":1}}`))
		if err != nil {
			t.Fatal(err)
		}
		if req.Action != "noop" || req.Brief != "say hi" {
			t.Errorf("got %+v", req)
		}
		if string(req.Args) != `{"x":1}` {
			t.Errorf("got args %s", req.Args)
		}
	})

	t.Run("when_brief_missing_then_error", func(t *testing.T) {
		if _, err := ParseRequest([]byte(`{"action":"noop"}`)); err == nil {
			t.Error("want error for missing brief")
		}
	})

	t.Run("when_brief_blank_then_error", func(t *testing.T) {
		if _, err := ParseRequest([]byte(`{"action":"noop","brief":"   "}`)); err == nil {
			t.Error("want error for blank brief")
		}
	})

	t.Run("when_unknown_top_level_field_then_error", func(t *testing.T) {
		if _, err := ParseRequest([]byte(`{"action":"noop","brief":"b","surprise":true}`)); err == nil {
			t.Error("want error for unknown field")
		}
	})

	t.Run("when_malformed_json_then_error", func(t *testing.T) {
		if _, err := ParseRequest([]byte(`{not json`)); err == nil {
			t.Error("want error for malformed JSON")
		}
	})
}

func TestDecodeArgs(t *testing.T) {
	type args struct {
		Name string `json:"name"`
		N    int    `json:"n"`
	}

	t.Run("when_valid_then_decoded", func(t *testing.T) {
		var a args
		if err := DecodeArgs(json.RawMessage(`{"name":"x","n":3}`), &a); err != nil {
			t.Fatal(err)
		}
		if a.Name != "x" || a.N != 3 {
			t.Errorf("got %+v", a)
		}
	})

	t.Run("when_unknown_field_then_error", func(t *testing.T) {
		var a args
		if err := DecodeArgs(json.RawMessage(`{"name":"x","oops":1}`), &a); err == nil {
			t.Error("want error for unknown arg field")
		}
	})

	t.Run("when_empty_then_target_unchanged", func(t *testing.T) {
		a := args{Name: "keep"}
		if err := DecodeArgs(nil, &a); err != nil {
			t.Fatal(err)
		}
		if a.Name != "keep" {
			t.Errorf("got %+v, want defaults preserved", a)
		}
	})

	t.Run("when_json_null_then_target_unchanged", func(t *testing.T) {
		a := args{Name: "keep"}
		if err := DecodeArgs(json.RawMessage(`null`), &a); err != nil {
			t.Fatal(err)
		}
		if a.Name != "keep" {
			t.Errorf("got %+v, want defaults preserved", a)
		}
	})
}
