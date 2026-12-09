package response

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Writer writes responses as the indented JSON GoApp puts in a session folder.
// Its warn function is asked for a warning about the folder each response is
// written into (GoApp wires it to archiver.FolderWarning, so PC learns its
// folder is too large to archive from any answer it reads); it returns "" when
// there is nothing to say. A nil warn turns warnings off, which keeps this
// package free of the archiver and tests free of folder walks.
type Writer struct {
	warn func(folder string) string
}

// NewWriter returns a Writer that adds warn's text, when it is not empty, to
// every response it writes. warn may be nil.
func NewWriter(warn func(folder string) string) *Writer {
	return &Writer{warn: warn}
}

// Marshal encodes v as the indented JSON GoApp writes to path. When the
// Writer's warn function has a warning for path's folder, it is added as a
// top-level "warning" key, so every response type carries it without a field
// of its own. A v that does not encode to a JSON object is returned unchanged,
// and warn is not asked, so a warning is never used up on a response that
// cannot show it.
func (w *Writer) Marshal(path string, v any) ([]byte, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal response: %w", err)
	}
	if w.warn == nil {
		return data, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		return data, nil
	}
	warning := w.warn(filepath.Dir(path))
	if warning == "" {
		return data, nil
	}
	if obj["warning"], err = json.Marshal(warning); err != nil {
		return nil, fmt.Errorf("marshal response warning: %w", err)
	}
	out, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal response: %w", err)
	}
	return out, nil
}

// Write writes v to path as a response, through Marshal, so it carries the
// folder warning when one is due.
func (w *Writer) Write(path string, v any) error {
	data, err := w.Marshal(path, v)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write response to %q: %w", path, err)
	}
	return nil
}
