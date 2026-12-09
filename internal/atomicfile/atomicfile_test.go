package atomicfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWrite(t *testing.T) {
	t.Run("when_path_is_new_then_file_has_data_and_exact_perm", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.json")
		if err := Write(path, []byte("hello"), 0o640); err != nil {
			t.Fatalf("Write: %v", err)
		}
		assertFile(t, path, "hello", 0o640)
	})

	t.Run("when_path_exists_then_content_and_perm_are_replaced", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.json")
		if err := os.WriteFile(path, []byte("old content, longer"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Write(path, []byte("new"), 0o755); err != nil {
			t.Fatalf("Write: %v", err)
		}
		assertFile(t, path, "new", 0o755)
	})

	t.Run("when_write_succeeds_then_no_temp_file_is_left", func(t *testing.T) {
		dir := t.TempDir()
		if err := Write(filepath.Join(dir, "out.json"), []byte("x"), 0o644); err != nil {
			t.Fatalf("Write: %v", err)
		}
		assertDirNames(t, dir, "out.json")
	})

	t.Run("when_sibling_is_named_like_a_fixed_temp_then_it_is_untouched", func(t *testing.T) {
		dir := t.TempDir()
		sibling := filepath.Join(dir, "a.tmp")
		if err := os.WriteFile(sibling, []byte("sibling"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Write(filepath.Join(dir, "a"), []byte("data"), 0o644); err != nil {
			t.Fatalf("Write: %v", err)
		}
		assertFile(t, sibling, "sibling", 0o644)
	})

	t.Run("when_directory_is_missing_then_error", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing", "out.json")
		if err := Write(path, []byte("x"), 0o644); err == nil {
			t.Fatal("expected an error, got nil")
		}
	})

	t.Run("when_rename_fails_then_temp_is_removed_and_path_is_untouched", func(t *testing.T) {
		dir := t.TempDir()
		// A non-empty directory at path makes the final rename fail.
		path := filepath.Join(dir, "target")
		if err := os.MkdirAll(filepath.Join(path, "child"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := Write(path, []byte("x"), 0o644); err == nil {
			t.Fatal("expected an error, got nil")
		}
		assertDirNames(t, dir, "target")
		assertDirNames(t, path, "child")
	})
}

func assertFile(t *testing.T, path, wantData string, wantPerm os.FileMode) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != wantData {
		t.Errorf("content = %q, want %q", got, wantData)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != wantPerm {
		t.Errorf("perm = %v, want %v", info.Mode().Perm(), wantPerm)
	}
}

func assertDirNames(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if len(got) != len(want) {
		t.Fatalf("%s holds %v, want %v", dir, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s holds %v, want %v", dir, got, want)
		}
	}
}
