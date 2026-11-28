package archiver

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// ctxCheckBytes bounds how much data is copied between two context checks, so
// cancelling an archive run stops even in the middle of one large file.
const ctxCheckBytes = 1 << 20

// zipEntry is one file or directory of a folder being archived. The list is
// taken once, before zipping, so the zip, its verification and the re-check
// before deleting all compare against the same snapshot.
type zipEntry struct {
	Path string // path on disk
	Name string // name inside the zip, slash-separated; directories end with "/"
	Dir  bool
	Size int64 // bytes of a regular file; 0 for a directory
}

// treeEntries lists folder for zipping: the folder itself and everything under
// it, named "<base>/..." so unzipping into the watch folder restores the
// session. Only regular files and directories are kept; a symlink or device
// has no content worth archiving. totalBytes is the sum of the file sizes,
// which the size limit is checked against. It stops with ctx.Err() as soon as
// ctx is done.
func treeEntries(ctx context.Context, folder string) (entries []zipEntry, totalBytes int64, err error) {
	base := filepath.Dir(folder)
	err = filepath.WalkDir(folder, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !d.IsDir() && !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return err
		}
		e := zipEntry{Path: path, Name: filepath.ToSlash(rel), Dir: d.IsDir()}
		if e.Dir {
			e.Name += "/"
		} else {
			e.Size = info.Size()
			totalBytes += e.Size
		}
		entries = append(entries, e)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return entries, totalBytes, nil
}

// writeVerifiedZip writes entries to dest and returns the zip's size. The
// folder is deleted once this returns, so the zip must be proven complete
// first: it is built under dest+".tmp", synced to disk, reopened and read back
// in full (verifyZip), and only then renamed to dest. On any failure the
// temporary file is removed and dest is never created, so a half-written zip
// can never pass for an archive. It fails if dest already exists, because an
// existing archive is never overwritten.
func writeVerifiedZip(ctx context.Context, entries []zipEntry, dest string) (zipBytes int64, err error) {
	if _, err := os.Stat(dest); err == nil {
		return 0, fmt.Errorf("%s already exists", filepath.Join(filepath.Base(filepath.Dir(dest)), filepath.Base(dest)))
	}
	tmp := dest + ".tmp"
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	if err := writeZipFile(ctx, entries, tmp); err != nil {
		return 0, err
	}
	if err := verifyZip(ctx, tmp, entries); err != nil {
		return 0, fmt.Errorf("verify zip: %w", err)
	}
	info, err := os.Stat(tmp)
	if err != nil {
		return 0, err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// writeZipFile writes entries to path (Deflate) and fsyncs it, so the
// verification that follows reads what is really on disk.
func writeZipFile(ctx context.Context, entries []zipEntry, path string) (err error) {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
	}()
	zw := zip.NewWriter(out)
	for _, e := range entries {
		if err := addZipEntry(ctx, zw, e); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return out.Sync()
}

// addZipEntry adds one entry to zw. A file whose copied size differs from the
// listed size was written to while zipping; it fails rather than archive a
// snapshot that does not match what the later checks expect.
func addZipEntry(ctx context.Context, zw *zip.Writer, e zipEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.Dir {
		info, err := os.Lstat(e.Path)
		if err != nil {
			return err
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = e.Name
		_, err = zw.CreateHeader(hdr)
		return err
	}
	f, err := os.Open(e.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	hdr, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	hdr.Name = e.Name
	hdr.Method = zip.Deflate
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	n, err := io.Copy(w, &ctxReader{ctx: ctx, r: f})
	if err != nil {
		return err
	}
	if n != e.Size {
		return fmt.Errorf("%s changed size while zipping (%d bytes, listed %d)", e.Name, n, e.Size)
	}
	return nil
}

// verifyZip reopens zipPath and reads every file entry to the end, which makes
// archive/zip check its CRC, and requires the zip to hold exactly the expected
// names, each once, with the expected sizes. It is the proof that the zip can
// replace the folder.
func verifyZip(ctx context.Context, zipPath string, entries []zipEntry) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	want := make(map[string]zipEntry, len(entries))
	for _, e := range entries {
		want[e.Name] = e
	}
	seen := make(map[string]bool, len(zr.File))
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		if seen[f.Name] {
			return fmt.Errorf("duplicate entry %s", f.Name)
		}
		seen[f.Name] = true
		e, ok := want[f.Name]
		if !ok {
			return fmt.Errorf("unexpected entry %s", f.Name)
		}
		if e.Dir {
			continue
		}
		n, err := readZipFile(ctx, f)
		if err != nil {
			return fmt.Errorf("read %s: %w", f.Name, err)
		}
		if n != e.Size || f.UncompressedSize64 != uint64(e.Size) {
			return fmt.Errorf("%s has %d bytes in the zip, expected %d", f.Name, n, e.Size)
		}
	}
	for _, e := range entries {
		if !seen[e.Name] {
			return fmt.Errorf("missing entry %s", e.Name)
		}
	}
	return nil
}

// readZipFile reads one zip entry to the end and returns its length; reading
// to the end is what triggers the CRC check.
func readZipFile(ctx context.Context, f *zip.File) (int64, error) {
	rc, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	return io.Copy(io.Discard, &ctxReader{ctx: ctx, r: rc})
}

// ctxReader checks ctx before every read and caps each read at ctxCheckBytes,
// so a copy of a large file notices cancellation at least every 1 MiB.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

// Read implements io.Reader.
func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > ctxCheckBytes {
		p = p[:ctxCheckBytes]
	}
	return c.r.Read(p)
}
