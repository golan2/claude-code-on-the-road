package claudecode

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// ErrInputClosed is returned by Session.Send once the claude process no longer
// accepts input: its result event has arrived, or the process has exited.
var ErrInputClosed = errors.New("claude input is closed")

// Session is the live input side of one running claude process. Messages sent
// through Send are written to claude's stdin as stream-json user messages, so
// claude reads them at its next step boundary (after the tool call in progress,
// if any). Input is closed when the result event arrives, so the process exits
// on its own and no further messages are accepted.
type Session struct {
	mu     sync.Mutex
	stdin  io.WriteCloser
	closed bool
}

// userMessage is the stream-json input shape claude expects on stdin.
type userMessage struct {
	Type    string `json:"type"`
	Message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"message"`
}

func newSession(stdin io.WriteCloser) *Session {
	return &Session{stdin: stdin}
}

// Send writes text to claude as a user message. It returns ErrInputClosed when
// the result has already arrived or the process has exited.
func (s *Session) Send(text string) error {
	var msg userMessage
	msg.Type = "user"
	msg.Message.Role = "user"
	msg.Message.Content = text
	line, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("claudecode: marshal user message: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrInputClosed
	}
	if _, err := s.stdin.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("claudecode: write user message: %w", err)
	}
	return nil
}

// closeInput stops accepting messages and closes claude's stdin. It is safe to
// call more than once.
func (s *Session) closeInput() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	_ = s.stdin.Close()
}
