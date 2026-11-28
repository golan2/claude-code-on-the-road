package archiver

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeStoredZip writes an uncompressed zip at path from name, content pairs
// ("s/" style names are directories). Stored data sits verbatim in the file,
// so a test can corrupt one byte of it and know the CRC must catch it.
func writeStoredZip(t *testing.T, path string, nameContent ...string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 0; i+1 < len(nameContent); i += 2 {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: nameContent[i], Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(nameContent[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// cancelledCtx returns a context that is already done.
func cancelledCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// sourceFolder builds root/sess with a.txt ("hello") and sub/b.txt ("world!").
func sourceFolder(t *testing.T) string {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "sess")
	now := time.Now()
	writeFileAt(t, filepath.Join(folder, "a.txt"), "hello", now)
	writeFileAt(t, filepath.Join(folder, "sub", "b.txt"), "world!", now)
	return folder
}

func TestTreeEntries(t *testing.T) {
	folder := sourceFolder(t)

	t.Run("when_folder_has_files_and_subfolders_then_names_are_under_the_base", func(t *testing.T) {
		entries, total, err := treeEntries(context.Background(), folder)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name)
		}
		if strings.Join(names, ",") != "sess/,sess/a.txt,sess/sub/,sess/sub/b.txt" {
			t.Errorf("names = %v", names)
		}
		if total != 11 {
			t.Errorf("total = %d, want 11", total)
		}
		if !entries[0].Dir || entries[1].Dir || entries[1].Size != 5 {
			t.Errorf("entries = %+v", entries)
		}
	})

	t.Run("when_ctx_is_cancelled_then_ctx_error_is_returned", func(t *testing.T) {
		if _, _, err := treeEntries(cancelledCtx(), folder); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestWriteVerifiedZip(t *testing.T) {
	ctx := context.Background()
	folder := sourceFolder(t)
	entries, _, err := treeEntries(ctx, folder)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("when_entries_are_good_then_zip_is_written_and_readable", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "sess.zip")

		zipBytes, err := writeVerifiedZip(ctx, entries, dest)

		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(dest)
		if err != nil {
			t.Fatal(err)
		}
		if zipBytes != info.Size() {
			t.Errorf("zipBytes = %d, file is %d", zipBytes, info.Size())
		}
		if exists(dest + ".tmp") {
			t.Error("tmp file left behind")
		}
		zr, err := zip.OpenReader(dest)
		if err != nil {
			t.Fatal(err)
		}
		defer zr.Close()
		for _, f := range zr.File {
			if f.Name != "sess/sub/b.txt" {
				continue
			}
			if f.Method != zip.Deflate {
				t.Errorf("method = %d, want Deflate", f.Method)
			}
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil || string(data) != "world!" {
				t.Errorf("b.txt = %q, %v", data, err)
			}
		}
	})

	t.Run("when_dest_exists_then_it_fails_and_dest_is_untouched", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "_archived")
		dest := filepath.Join(dir, "sess.zip")
		writeFileAt(t, dest, "x", time.Now())

		_, err := writeVerifiedZip(ctx, entries, dest)

		if err == nil || err.Error() != "_archived/sess.zip already exists" {
			t.Fatalf("err = %v", err)
		}
		if data, _ := os.ReadFile(dest); string(data) != "x" {
			t.Errorf("dest = %q", data)
		}
	})

	t.Run("when_source_changes_size_then_it_fails_and_leaves_no_zip", func(t *testing.T) {
		changing := sourceFolder(t)
		changingEntries, _, err := treeEntries(ctx, changing)
		if err != nil {
			t.Fatal(err)
		}
		writeFileAt(t, filepath.Join(changing, "a.txt"), "hello, grown", time.Now())
		dest := filepath.Join(t.TempDir(), "sess.zip")

		_, err = writeVerifiedZip(ctx, changingEntries, dest)

		if err == nil || !strings.Contains(err.Error(), "changed size while zipping") {
			t.Fatalf("err = %v", err)
		}
		if exists(dest) || exists(dest+".tmp") {
			t.Error("zip or tmp left behind")
		}
	})

	t.Run("when_ctx_is_cancelled_then_it_stops_and_leaves_no_tmp", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "sess.zip")

		_, err := writeVerifiedZip(cancelledCtx(), entries, dest)

		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		if exists(dest) || exists(dest+".tmp") {
			t.Error("zip or tmp left behind")
		}
	})
}

func TestVerifyZip(t *testing.T) {
	ctx := context.Background()
	entries := []zipEntry{{Name: "s/", Dir: true}, {Name: "s/a.txt", Size: 5}}

	t.Run("when_zip_matches_the_entries_then_it_passes", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.zip")
		writeStoredZip(t, path, "s/", "", "s/a.txt", "hello")

		if err := verifyZip(ctx, path, entries); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("when_data_is_corrupted_then_the_crc_check_fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.zip")
		writeStoredZip(t, path, "s/", "", "s/a.txt", "hello")
		zr, err := zip.OpenReader(path)
		if err != nil {
			t.Fatal(err)
		}
		offset, err := zr.File[1].DataOffset()
		zr.Close()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data[offset] ^= 0xFF
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}

		if err := verifyZip(ctx, path, entries); !errors.Is(err, zip.ErrChecksum) {
			t.Fatalf("err = %v, want checksum error", err)
		}
	})

	t.Run("when_an_entry_is_missing_then_it_fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.zip")
		writeStoredZip(t, path, "s/", "")

		if err := verifyZip(ctx, path, entries); err == nil || !strings.Contains(err.Error(), "missing entry s/a.txt") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("when_an_entry_has_the_wrong_size_then_it_fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.zip")
		writeStoredZip(t, path, "s/", "", "s/a.txt", "hey")

		if err := verifyZip(ctx, path, entries); err == nil || !strings.Contains(err.Error(), "expected 5") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("when_an_entry_is_duplicated_then_it_fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.zip")
		writeStoredZip(t, path, "s/", "", "s/a.txt", "hello", "s/a.txt", "hello")

		if err := verifyZip(ctx, path, entries); err == nil || !strings.Contains(err.Error(), "duplicate entry") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("when_zip_has_an_unexpected_entry_then_it_fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.zip")
		writeStoredZip(t, path, "s/", "", "s/a.txt", "hello", "s/extra.txt", "x")

		if err := verifyZip(ctx, path, entries); err == nil || !strings.Contains(err.Error(), "unexpected entry") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("when_ctx_is_cancelled_then_it_fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.zip")
		writeStoredZip(t, path, "s/", "", "s/a.txt", "hello")

		if err := verifyZip(cancelledCtx(), path, entries); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestCtxReader_Read(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 3*ctxCheckBytes)

	t.Run("when_buffer_is_larger_than_the_check_interval_then_read_is_capped", func(t *testing.T) {
		r := &ctxReader{ctx: context.Background(), r: bytes.NewReader(data)}
		n, err := r.Read(make([]byte, len(data)))
		if err != nil || n != ctxCheckBytes {
			t.Fatalf("n = %d, err = %v", n, err)
		}
	})

	t.Run("when_ctx_is_cancelled_between_reads_then_the_next_read_fails", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		r := &ctxReader{ctx: ctx, r: bytes.NewReader(data)}
		buf := make([]byte, len(data))
		if _, err := r.Read(buf); err != nil {
			t.Fatal(err)
		}
		cancel()
		if _, err := r.Read(buf); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
}
