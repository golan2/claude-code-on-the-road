package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/archiver"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/session"
)

// writeSessionFile creates path (and its parent folder) with content, then
// back-dates it to mtime so the archiver's age filter sees an old session.
func writeSessionFile(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// archiveReport unwraps the *archiver.Report a successful (or timed-out)
// archive dispatch carries in Response.Result.
func archiveReport(t *testing.T, resp actions.Response) *archiver.Report {
	t.Helper()
	report, ok := resp.Result.(*archiver.Report)
	if !ok {
		t.Fatalf("result = %#v, want *archiver.Report", resp.Result)
	}
	return report
}

func TestRegistry_ArchiveAction(t *testing.T) {
	// Shared fixture: a watch folder with one old finished session ("idle")
	// and the "caller" session whose request file asks for the archive, so
	// the caller-protection path always has a real folder to protect.
	watch := t.TempDir()
	old := time.Now().Add(-40 * 24 * time.Hour)
	idleFolder := filepath.Join(watch, "idle")
	writeSessionFile(t, filepath.Join(idleFolder, "00001_cc_request.json"), "{}", old)
	writeSessionFile(t, filepath.Join(idleFolder, "00001_cc_response.json"), "{}", old)
	callerFolder := filepath.Join(watch, "caller")
	callerReq := filepath.Join(callerFolder, "00001_action_request.json")
	writeSessionFile(t, callerReq, `{"action":"archive","brief":"archive idle"}`, time.Now())

	cfg := &config.Config{WatchFolder: watch, ArchiveMaxFolderMB: 100}
	guard := newFolderGuard()
	registry := newActionRegistry(cfg, nil, guard)
	env := actions.Env{Folder: callerFolder, Ordinal: "00001", RequestPath: callerReq}

	t.Run("when_sessions_names_caller_then_it_is_skipped_as_requesting", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "archive", Args: json.RawMessage(`{"sessions":["caller"]}`)})
		if resp.Status != "ok" {
			t.Fatalf("response = %+v", resp)
		}
		report := archiveReport(t, resp)
		if len(report.Skipped) != 1 || report.Skipped[0].Session != "caller" || report.Skipped[0].Reason != "this is the requesting session" {
			t.Fatalf("skipped = %+v", report.Skipped)
		}
		if _, err := os.Stat(callerFolder); err != nil {
			t.Error("caller folder must be kept")
		}
	})

	t.Run("when_no_args_then_error", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "archive"})
		if resp.Status != "error" || resp.Message != "archive needs sessions, olderThanDays or olderThan" {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_both_age_args_then_error", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "archive", Args: json.RawMessage(`{"olderThanDays":30,"olderThan":"2020-01-01"}`)})
		if resp.Status != "error" || resp.Message != "olderThanDays and olderThan are mutually exclusive" {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_olderThanDays_is_zero_then_error", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "archive", Args: json.RawMessage(`{"olderThanDays":0}`)})
		if resp.Status != "error" || resp.Message != "olderThanDays must be at least 1" {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_olderThan_is_not_a_date_then_error", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "archive", Args: json.RawMessage(`{"olderThan":"last week"}`)})
		if resp.Status != "error" || !strings.HasPrefix(resp.Message, "olderThan must be a local date YYYY-MM-DD") {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_args_have_an_unknown_field_then_error", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "archive", Args: json.RawMessage(`{"sessionz":["idle"]}`)})
		if resp.Status != "error" || !strings.Contains(resp.Message, "invalid action args") {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_folder_is_held_then_it_is_skipped_as_busy", func(t *testing.T) {
		// busy is kept recent so the olderThanDays run below skips it
		// silently; only this test's explicit name makes it eligible.
		busyFolder := filepath.Join(watch, "busy")
		writeSessionFile(t, filepath.Join(busyFolder, "00001_cc_request.json"), "{}", time.Now())
		writeSessionFile(t, filepath.Join(busyFolder, "00001_cc_response.json"), "{}", time.Now())
		release, ok := guard.claim(busyFolder)
		if !ok {
			t.Fatal("could not claim busy folder")
		}
		defer release()

		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "archive", Args: json.RawMessage(`{"sessions":["busy"]}`)})
		if resp.Status != "ok" {
			t.Fatalf("response = %+v", resp)
		}
		report := archiveReport(t, resp)
		if len(report.Skipped) != 1 || report.Skipped[0].Session != "busy" || report.Skipped[0].Reason != "session is busy" {
			t.Fatalf("skipped = %+v", report.Skipped)
		}
		if _, err := os.Stat(busyFolder); err != nil {
			t.Error("held folder must be kept")
		}
	})

	t.Run("when_olderThanDays_then_idle_is_archived_and_caller_kept", func(t *testing.T) {
		resp := registry.Dispatch(context.Background(), env, &actions.Request{Action: "archive", Args: json.RawMessage(`{"olderThanDays":30}`)})
		if resp.Status != "ok" {
			t.Fatalf("response = %+v", resp)
		}
		report := archiveReport(t, resp)
		if len(report.Zipped) != 1 || report.Zipped[0].Session != "idle" || report.Zipped[0].Zip != "_archived/idle.zip" {
			t.Fatalf("zipped = %+v", report.Zipped)
		}
		if s, found := skipReason(report, "caller"); !found || s.Reason != "this is the requesting session" {
			t.Fatalf("skipped = %+v", report.Skipped)
		}
		if _, err := os.Stat(idleFolder); !os.IsNotExist(err) {
			t.Error("idle folder must be deleted")
		}
		if _, err := os.Stat(filepath.Join(watch, "_archived", "idle.zip")); err != nil {
			t.Error("idle.zip must exist under _archived")
		}
		if _, err := os.Stat(callerFolder); err != nil {
			t.Error("caller folder must be kept")
		}
	})
}

func TestRegistry_UnarchiveAction(t *testing.T) {
	ctx := context.Background()
	// Shared fixture: a finished session "done" with a subfolder, archived
	// through archiver.ArchiveSessions exactly as the archive action does,
	// and the "caller" session whose request file asks for the restore.
	watch := t.TempDir()
	old := time.Now().Add(-40 * 24 * time.Hour)
	doneFolder := filepath.Join(watch, "done")
	writeSessionFile(t, filepath.Join(doneFolder, "00001_cc_request.json"), "{}", old)
	writeSessionFile(t, filepath.Join(doneFolder, "00001_cc_response.json"), "{}", old)
	writeSessionFile(t, filepath.Join(doneFolder, "sub", "notes.txt"), "hi", old)
	if report := archiver.ArchiveSessions(ctx, watch, archiver.Options{Sessions: []string{"done"}}); len(report.Zipped) != 1 {
		t.Fatalf("fixture archive = %+v", report)
	}
	zipPath := filepath.Join(watch, "_archived", "done.zip")
	callerFolder := filepath.Join(watch, "caller")
	callerReq := filepath.Join(callerFolder, "00001_action_request.json")
	writeSessionFile(t, callerReq, `{"action":"unarchive","brief":"restore done"}`, time.Now())

	cfg := &config.Config{WatchFolder: watch, ArchiveMaxFolderMB: 100}
	registry := newActionRegistry(cfg, nil, newFolderGuard())
	env := actions.Env{Folder: callerFolder, Ordinal: "00001", RequestPath: callerReq}

	// test-hold-archive-lock is a test-only action in the "archive" group that
	// blocks until releaseLock is closed, so a test can hold the group lock
	// exactly as a long archive run would.
	lockHeld := make(chan struct{})
	releaseLock := make(chan struct{})
	registry.Register(actions.Action{
		Name:    "test-hold-archive-lock",
		Timeout: time.Minute,
		Group:   "archive",
		Run: func(context.Context, actions.Env, json.RawMessage) actions.Outcome {
			close(lockHeld)
			<-releaseLock
			return actions.Outcome{Status: "ok"}
		},
	})

	t.Run("when_described_then_session_is_a_required_string_arg", func(t *testing.T) {
		for _, info := range registry.Describe() {
			if info.Name != "unarchive" {
				continue
			}
			if info.TimeoutSeconds != 600 || info.Summary != "Restore a session folder from _archived" ||
				len(info.Args) != 1 || info.Args[0].Name != "session" || info.Args[0].Type != "string" || !info.Args[0].Required {
				t.Fatalf("info = %+v", info)
			}
			return
		}
		t.Fatal("unarchive is not registered")
	})

	t.Run("when_session_is_missing_then_error", func(t *testing.T) {
		resp := registry.Dispatch(ctx, env, &actions.Request{Action: "unarchive"})
		if resp.Status != "error" || resp.Message != "unarchive needs session" {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_args_have_an_unknown_field_then_error", func(t *testing.T) {
		resp := registry.Dispatch(ctx, env, &actions.Request{Action: "unarchive", Args: json.RawMessage(`{"sessions":["done"]}`)})
		if resp.Status != "error" || !strings.Contains(resp.Message, "invalid action args") {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_session_name_is_invalid_then_error", func(t *testing.T) {
		resp := registry.Dispatch(ctx, env, &actions.Request{Action: "unarchive", Args: json.RawMessage(`{"session":"../done"}`)})
		if resp.Status != "error" || resp.Message != `invalid session name "../done"` {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_zip_does_not_exist_then_error", func(t *testing.T) {
		resp := registry.Dispatch(ctx, env, &actions.Request{Action: "unarchive", Args: json.RawMessage(`{"session":"ghost"}`)})
		if resp.Status != "error" || resp.Message != "_archived/ghost.zip not found" {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_archive_group_is_busy_then_unarchive_is_refused", func(t *testing.T) {
		held := make(chan actions.Response, 1)
		go func() {
			held <- registry.Dispatch(ctx, env, &actions.Request{Action: "test-hold-archive-lock"})
		}()
		<-lockHeld

		resp := registry.Dispatch(ctx, env, &actions.Request{Action: "unarchive", Args: json.RawMessage(`{"session":"done"}`)})
		close(releaseLock)
		if holder := <-held; holder.Status != "ok" {
			t.Fatalf("lock holder response = %+v", holder)
		}

		if resp.Status != "error" || resp.Message != "archive busy: another archive action is running; retry later" {
			t.Fatalf("response = %+v", resp)
		}
		if _, err := os.Stat(zipPath); err != nil {
			t.Error("zip must be kept")
		}
		if _, err := os.Stat(doneFolder); !os.IsNotExist(err) {
			t.Error("done must not be restored")
		}
	})

	t.Run("when_zip_exists_then_session_is_restored_and_report_returned", func(t *testing.T) {
		resp := registry.Dispatch(ctx, env, &actions.Request{Action: "unarchive", Args: json.RawMessage(`{"session":"done"}`)})
		if resp.Status != "ok" || resp.Action != "unarchive" {
			t.Fatalf("response = %+v", resp)
		}
		report, ok := resp.Result.(*archiver.RestoreReport)
		if !ok {
			t.Fatalf("result = %#v, want *archiver.RestoreReport", resp.Result)
		}
		if *report != (archiver.RestoreReport{From: "_archived/done.zip", Files: 3, Bytes: 6, ZipDeleted: true}) {
			t.Errorf("report = %+v", *report)
		}
		if data, err := os.ReadFile(filepath.Join(doneFolder, "sub", "notes.txt")); err != nil || string(data) != "hi" {
			t.Errorf("notes.txt = %q, %v", data, err)
		}
		if _, err := os.Stat(filepath.Join(doneFolder, session.UnarchivedMarkerName)); err != nil {
			t.Error("unarchived marker missing")
		}
		if _, err := os.Stat(zipPath); !os.IsNotExist(err) {
			t.Error("zip must be deleted")
		}
	})

	t.Run("when_session_was_already_restored_then_zip_is_not_found", func(t *testing.T) {
		resp := registry.Dispatch(ctx, env, &actions.Request{Action: "unarchive", Args: json.RawMessage(`{"session":"done"}`)})
		if resp.Status != "error" || resp.Message != "_archived/done.zip not found" {
			t.Fatalf("response = %+v", resp)
		}
	})
}

// skipReason mirrors the archiver test helper: the Skipped entry for name,
// and whether there is one at all.
func skipReason(report *archiver.Report, name string) (archiver.Skipped, bool) {
	for _, s := range report.Skipped {
		if s.Session == name {
			return s, true
		}
	}
	return archiver.Skipped{}, false
}

func TestFolderGuard_Claim(t *testing.T) {
	guard := newFolderGuard()
	folder := filepath.Join(t.TempDir(), "session")

	t.Run("when_unheld_then_claim_succeeds_and_isHeld_reports_true", func(t *testing.T) {
		release, ok := guard.claim(folder)
		if !ok {
			t.Fatal("claim on an unheld folder must succeed")
		}
		guard.mu.Lock()
		held := guard.isHeld(folder)
		guard.mu.Unlock()
		if !held {
			t.Error("isHeld must report a claimed folder")
		}
		release()
	})

	t.Run("when_held_then_second_claim_fails", func(t *testing.T) {
		release, ok := guard.claim(folder)
		if !ok {
			t.Fatal("first claim must succeed")
		}
		defer release()
		if _, ok := guard.claim(folder); ok {
			t.Error("second claim on a held folder must fail")
		}
	})

	t.Run("when_released_then_folder_can_be_claimed_again", func(t *testing.T) {
		release, ok := guard.claim(folder)
		if !ok {
			t.Fatal("first claim must succeed")
		}
		release()
		guard.mu.Lock()
		held := guard.isHeld(folder)
		guard.mu.Unlock()
		if held {
			t.Error("isHeld must report a released folder as free")
		}
		release2, ok := guard.claim(folder)
		if !ok {
			t.Error("a released folder must be claimable again")
		}
		release2()
	})
}
