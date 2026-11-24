package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClaudeScript stands in for the claude binary. It reads two stdin lines,
// logs each one to $FAKE_CLAUDE_LOG, then emits a result event and exits.
const fakeClaudeScript = `#!/bin/sh
n=0
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$FAKE_CLAUDE_LOG"
  n=$((n+1))
  if [ "$n" -eq 2 ]; then break; fi
done
echo '{"type":"system","subtype":"init","session_id":"fake-session"}'
echo '{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"fake-session"}'
`

func writeFakeClaude(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-claude")
	if err := os.WriteFile(path, []byte(fakeClaudeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBuildArgs(t *testing.T) {
	t.Run("when_built_then_prompt_is_not_an_argument_and_input_is_stream_json", func(t *testing.T) {
		args := buildArgs(InvokeParams{Prompt: "hello", PermissionMode: "default"})
		for _, a := range args {
			if a == "hello" {
				t.Errorf("prompt passed as an argument: %v", args)
			}
		}
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "--input-format stream-json") {
			t.Errorf("missing --input-format stream-json: %v", args)
		}
		if !strings.Contains(joined, "--output-format stream-json") {
			t.Errorf("missing --output-format stream-json: %v", args)
		}
	})
}

func TestSessionSend(t *testing.T) {
	t.Run("when_sent_then_written_as_stream_json_user_message", func(t *testing.T) {
		var buf strings.Builder
		s := newSession(nopWriteCloser{&buf})
		if err := s.Send("new request"); err != nil {
			t.Fatal(err)
		}
		var msg userMessage
		if err := json.Unmarshal([]byte(strings.TrimSpace(buf.String())), &msg); err != nil {
			t.Fatalf("not valid JSON: %v (%q)", err, buf.String())
		}
		if msg.Type != "user" || msg.Message.Role != "user" || msg.Message.Content != "new request" {
			t.Errorf("got %+v", msg)
		}
	})

	t.Run("when_input_closed_then_send_returns_ErrInputClosed", func(t *testing.T) {
		var buf strings.Builder
		s := newSession(nopWriteCloser{&buf})
		s.closeInput()
		if err := s.Send("late edit"); err != ErrInputClosed {
			t.Errorf("got %v, want ErrInputClosed", err)
		}
		if buf.Len() != 0 {
			t.Errorf("nothing should be written after close, got %q", buf.String())
		}
	})
}

func TestInvokeLiveEdit(t *testing.T) {
	t.Run("when_edit_sent_while_running_then_claude_receives_both_messages_in_order", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "claude-stdin.log")
		t.Setenv("FAKE_CLAUDE_LOG", logPath)
		const prompt = "first version"
		const edit = "The request was updated to version 2 and replaces version 1. New request:\nsecond version"

		var (
			sendErr  error
			sendOnce sync.Once
			wg       sync.WaitGroup
		)
		var got *Session
		res, err := Invoke(InvokeParams{
			ClaudePath: writeFakeClaude(t),
			Prompt:     prompt,
			Workdir:    t.TempDir(),
			Timeout:    30 * time.Second,
			OnSession: func(s *Session) {
				got = s
				wg.Add(1)
				go func() {
					defer wg.Done()
					sendOnce.Do(func() { sendErr = s.Send(edit) })
				}()
			},
		})
		wg.Wait()
		if err != nil {
			t.Fatal(err)
		}
		if sendErr != nil {
			t.Fatalf("edit not delivered: %v", sendErr)
		}
		if res.TimedOut || res.ExitCode != 0 {
			t.Fatalf("run failed: exit %d timedOut %v stderr %q", res.ExitCode, res.TimedOut, res.Stderr)
		}
		if !strings.Contains(res.Stdout, `"type":"result"`) {
			t.Errorf("final stdout is not the result event: %q", res.Stdout)
		}

		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) != 2 {
			t.Fatalf("claude read %d messages, want 2: %q", len(lines), data)
		}
		var first, second userMessage
		if err := json.Unmarshal([]byte(lines[0]), &first); err != nil || first.Message.Content != prompt {
			t.Errorf("first message: %v %q", err, lines[0])
		}
		if err := json.Unmarshal([]byte(lines[1]), &second); err != nil || second.Message.Content != edit {
			t.Errorf("second message: %v %q", err, lines[1])
		}

		if err := got.Send("after the result"); err != ErrInputClosed {
			t.Errorf("send after run: got %v, want ErrInputClosed", err)
		}
	})
}

// nopWriteCloser adapts a strings.Builder to the io.WriteCloser a Session needs.
type nopWriteCloser struct{ *strings.Builder }

func (nopWriteCloser) Close() error { return nil }
