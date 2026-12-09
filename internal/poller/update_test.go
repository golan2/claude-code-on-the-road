package poller

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golan2/claude-code-on-the-road/internal/claudecode"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// fakeInput records the prompts delivered to a running request, or fails with err.
type fakeInput struct {
	got []string
	err error
}

func (f *fakeInput) Send(text string) error {
	if f.err != nil {
		return f.err
	}
	f.got = append(f.got, text)
	return nil
}

// newRunFolder makes a session folder with one running Claude Code request, 00003.
func newRunFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "00003_cc_request.json"), []byte(`{"prompt":"original"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeUpdate(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readResponse(t *testing.T, dir, name string) (updateResponse, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return updateResponse{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var resp updateResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		t.Fatal(err)
	}
	return resp, true
}

func TestParseUpdate(t *testing.T) {
	t.Run("when_prompt_present_then_accepted", func(t *testing.T) {
		p, reason := parseUpdate([]byte(`{"prompt":"do the other thing","brief":"switch goal"}`))
		if reason != "" || p.Prompt != "do the other thing" || p.Brief != "switch goal" {
			t.Errorf("got %+v, %q", p, reason)
		}
	})

	t.Run("when_prompt_blank_then_rejected", func(t *testing.T) {
		if _, reason := parseUpdate([]byte(`{"prompt":"   "}`)); reason != "prompt is missing or empty" {
			t.Errorf("got reason %q", reason)
		}
	})

	t.Run("when_json_malformed_then_rejected_with_reason", func(t *testing.T) {
		if _, reason := parseUpdate([]byte(`{"prompt":`)); !strings.HasPrefix(reason, "malformed update request JSON") {
			t.Errorf("got reason %q", reason)
		}
	})
}

func TestApplyPendingUpdates(t *testing.T) {
	p := newTestPoller(&config.Config{}, nil)
	t.Run("when_update_arrives_then_applied_as_next_version_and_answered", func(t *testing.T) {
		dir := newRunFolder(t)
		writeUpdate(t, dir, "00003_update_request_001.json", `{"prompt":"new goal"}`)
		in := &fakeInput{}
		tracker := claudecode.NewProgressTracker()
		tracker.SetRequestVersion(1)

		p.applyPendingUpdates(dir, "s", "00003", in, tracker)

		if len(in.got) != 1 || in.got[0] != editMessage(2, "new goal") {
			t.Fatalf("delivered %q", in.got)
		}
		resp, ok := readResponse(t, dir, "00003_update_response_001.json")
		if !ok || resp.Status != "applied" || resp.RequestVersion != 2 {
			t.Errorf("response %+v, present %v", resp, ok)
		}
		if tracker.RequestVersion() != 2 {
			t.Errorf("tracker version %d, want 2", tracker.RequestVersion())
		}
	})

	t.Run("when_already_answered_then_not_delivered_again", func(t *testing.T) {
		dir := newRunFolder(t)
		writeUpdate(t, dir, "00003_update_request_001.json", `{"prompt":"new goal"}`)
		in := &fakeInput{}
		tracker := claudecode.NewProgressTracker()
		tracker.SetRequestVersion(1)

		p.applyPendingUpdates(dir, "s", "00003", in, tracker)
		p.applyPendingUpdates(dir, "s", "00003", in, tracker)

		if len(in.got) != 1 {
			t.Errorf("delivered %d times, want 1", len(in.got))
		}
	})

	t.Run("when_two_updates_then_each_gets_its_own_version_in_order", func(t *testing.T) {
		dir := newRunFolder(t)
		writeUpdate(t, dir, "00003_update_request_001.json", `{"prompt":"first change"}`)
		writeUpdate(t, dir, "00003_update_request_002.json", `{"prompt":"second change"}`)
		in := &fakeInput{}
		tracker := claudecode.NewProgressTracker()
		tracker.SetRequestVersion(1)

		p.applyPendingUpdates(dir, "s", "00003", in, tracker)

		want := []string{editMessage(2, "first change"), editMessage(3, "second change")}
		if strings.Join(in.got, "\x00") != strings.Join(want, "\x00") {
			t.Errorf("delivered %q, want %q", in.got, want)
		}
		if resp, _ := readResponse(t, dir, "00003_update_response_002.json"); resp.RequestVersion != 3 {
			t.Errorf("second response %+v, want requestVersion 3", resp)
		}
	})

	t.Run("when_update_names_another_request_then_left_alone", func(t *testing.T) {
		dir := newRunFolder(t)
		writeUpdate(t, dir, "00004_update_request_001.json", `{"prompt":"not for 3"}`)
		in := &fakeInput{}

		p.applyPendingUpdates(dir, "s", "00003", in, claudecode.NewProgressTracker())

		if len(in.got) != 0 {
			t.Errorf("delivered %q to the wrong request", in.got)
		}
		if _, ok := readResponse(t, dir, "00004_update_response_001.json"); ok {
			t.Error("update for another request was answered by this one")
		}
	})

	t.Run("when_prompt_blank_then_rejected_and_nothing_delivered", func(t *testing.T) {
		dir := newRunFolder(t)
		writeUpdate(t, dir, "00003_update_request_001.json", `{"prompt":""}`)
		in := &fakeInput{}

		p.applyPendingUpdates(dir, "s", "00003", in, claudecode.NewProgressTracker())

		resp, ok := readResponse(t, dir, "00003_update_response_001.json")
		if len(in.got) != 0 || !ok || resp.Status != "rejected" || resp.Message != "prompt is missing or empty" {
			t.Errorf("delivered %q, response %+v present %v", in.got, resp, ok)
		}
	})

	t.Run("when_request_already_finished_during_delivery_then_rejected_saying_so", func(t *testing.T) {
		dir := newRunFolder(t)
		writeUpdate(t, dir, "00003_update_request_001.json", `{"prompt":"too late"}`)
		in := &fakeInput{err: claudecode.ErrInputClosed}
		tracker := claudecode.NewProgressTracker()
		tracker.SetRequestVersion(1)

		p.applyPendingUpdates(dir, "s", "00003", in, tracker)

		resp, ok := readResponse(t, dir, "00003_update_response_001.json")
		if !ok || resp.Status != "rejected" || !strings.Contains(resp.Message, "finished") || resp.RequestVersion != 1 {
			t.Errorf("response %+v present %v", resp, ok)
		}
		if tracker.RequestVersion() != 1 {
			t.Errorf("tracker version %d, want 1 (nothing applied)", tracker.RequestVersion())
		}
	})
}

func TestRejectStaleUpdates(t *testing.T) {
	p := newTestPoller(&config.Config{}, nil)
	t.Run("when_request_already_has_a_response_then_update_rejected_as_finished", func(t *testing.T) {
		dir := newRunFolder(t)
		writeUpdate(t, dir, "00003_cc_response.json", `{"outcome":"success"}`)
		writeUpdate(t, dir, "00003_update_request_001.json", `{"prompt":"late"}`)

		p.rejectStaleUpdates(dir)

		resp, ok := readResponse(t, dir, "00003_update_response_001.json")
		if !ok || resp.Status != "rejected" || !strings.Contains(resp.Message, "already finished") {
			t.Errorf("response %+v present %v", resp, ok)
		}
	})

	t.Run("when_no_such_request_then_update_rejected_as_unknown", func(t *testing.T) {
		dir := newRunFolder(t)
		writeUpdate(t, dir, "00009_update_request_001.json", `{"prompt":"who?"}`)

		p.rejectStaleUpdates(dir)

		resp, ok := readResponse(t, dir, "00009_update_response_001.json")
		if !ok || resp.Status != "rejected" || !strings.Contains(resp.Message, "no Claude Code request 00009") {
			t.Errorf("response %+v present %v", resp, ok)
		}
	})

	t.Run("when_request_still_running_then_update_left_for_its_watcher", func(t *testing.T) {
		dir := newRunFolder(t)
		writeUpdate(t, dir, "00003_update_request_001.json", `{"prompt":"fresh"}`)

		p.rejectStaleUpdates(dir)

		if _, ok := readResponse(t, dir, "00003_update_response_001.json"); ok {
			t.Error("update for a running request was answered before its watcher could apply it")
		}
	})
}

func TestEditMessage(t *testing.T) {
	t.Run("when_built_then_names_both_versions_and_carries_prompt", func(t *testing.T) {
		got := editMessage(3, "do the other thing")
		want := "The request was updated to version 3 and replaces version 2. New request:\ndo the other thing"
		if got != want {
			t.Errorf("got %q\nwant %q", got, want)
		}
	})
}
