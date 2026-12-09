package archiver

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/protocol"
)

// restoreStagingPrefix names the folder, inside _archived, a restore is
// extracted into before it is moved into the watch folder. _archived is never
// scanned for sessions and the startup archiver skips dot folders there, so a
// half-extracted session is invisible to both.
const restoreStagingPrefix = ".restore-"

// RestoreReport is the outcome of Unarchive, shaped for an action response.
// From is relative to the watch folder (e.g. "_archived/x.zip"), since PC
// sees the Drive, not the Mac. Files and Bytes count the restored files, not
// the marker. ZipDeleted is false when the session was restored but its zip
// could not be removed; the zip is then still in _archived and blocks a later
// archive of the same name until it is cleaned up.
type RestoreReport struct {
	From       string `json:"from"`
	Files      int    `json:"files"`
	Bytes      int64  `json:"bytes"`
	ZipDeleted bool   `json:"zipDeleted"`
}

// unarchivedMarker is the content of protocol.UnarchivedMarkerName. The file's
// modification time is what keeps the restored session from looking idle; the
// timestamp inside is for a human reading the folder.
type unarchivedMarker struct {
	UnarchivedAt string `json:"unarchivedAt"` // RFC3339
}

// Unarchive restores the session folder watchFolder/name from
// watchFolder/_archived/<name>.zip, a zip written by this package with every
// entry under "<name>/". It never overwrites anything: it fails if the zip is
// missing or the folder already exists. Every entry name is checked before
// anything is written, so a zip that would write outside the session folder
// is refused whole. The zip is extracted into a staging folder inside
// _archived, each file read to the end (CRC check) and compared with its
// header size, a marker is added (see protocol.UnarchivedMarkerName), and the
// finished folder is moved into place with one rename, so the poller only
// ever sees it complete. The zip is deleted only after that rename. On any
// failure or when ctx is done, the staging folder is removed and the zip is
// left as it was; the returned report is then zero.
func Unarchive(ctx context.Context, watchFolder, name string, now time.Time) (RestoreReport, error) {
	if err := validSessionName(name); err != nil {
		return RestoreReport{}, err
	}
	rel := archivedFolderName + "/" + name + ".zip"
	zipPath := filepath.Join(watchFolder, archivedFolderName, name+".zip")
	target := filepath.Join(watchFolder, name)

	if _, err := os.Stat(zipPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return RestoreReport{}, fmt.Errorf("%s not found", rel)
		}
		return RestoreReport{}, err
	}
	if err := checkTargetFree(target, name); err != nil {
		return RestoreReport{}, err
	}

	staging := filepath.Join(watchFolder, archivedFolderName, restoreStagingPrefix+name)
	// Deferred first so it also runs after a failure part way through
	// staging; after a successful rename only the empty staging folder is left.
	defer os.RemoveAll(staging)
	files, bytes, err := stageRestore(ctx, zipPath, staging, name)
	if err != nil {
		return RestoreReport{}, err
	}
	staged := filepath.Join(staging, name)
	if err := writeUnarchivedMarker(staged, now); err != nil {
		return RestoreReport{}, err
	}

	// Checked again because the first check was before the extraction, which
	// can take minutes. rename(2) would refuse a non-empty target anyway, but
	// this gives the same clear error as the first check.
	if err := checkTargetFree(target, name); err != nil {
		return RestoreReport{}, err
	}
	if err := ctx.Err(); err != nil {
		return RestoreReport{}, err
	}
	if err := os.Rename(staged, target); err != nil {
		return RestoreReport{}, fmt.Errorf("move restored %s into place: %w", name, err)
	}
	report := RestoreReport{From: rel, Files: files, Bytes: bytes}
	os.RemoveAll(staging)
	// The session is restored at this point; a zip that cannot be removed is
	// reported through ZipDeleted rather than turning a restore into an error.
	report.ZipDeleted = os.Remove(zipPath) == nil
	return report, nil
}

// validSessionName refuses any name that is not a plain session folder name
// directly under the watch folder: no path separators, no "." or "..", and no
// leading "." or "_", which would name a hidden or reserved folder (such as
// _archived itself) rather than a session.
func validSessionName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) ||
		strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return fmt.Errorf("invalid session name %q", name)
	}
	return nil
}

// checkTargetFree fails when anything already exists at target. Lstat, not
// Stat, so even a dangling symlink there counts as taken.
func checkTargetFree(target, name string) error {
	_, err := os.Lstat(target)
	switch {
	case err == nil:
		return fmt.Errorf("folder %s already exists; not overwritten", name)
	case errors.Is(err, fs.ErrNotExist):
		return nil
	default:
		return err
	}
}

// stageRestore checks every entry of the zip at zipPath and only then
// extracts them all into a fresh staging folder, returning the number of
// files and their total size. A staging folder left by an earlier, killed
// restore is removed first, so its partial files can never be mixed in. The
// zip is closed when this returns, so the caller can delete it.
func stageRestore(ctx context.Context, zipPath, staging, name string) (files int, totalBytes int64, err error) {
	// With GODEBUG=zipinsecurepath=0 archive/zip flags a bad name itself but
	// still returns the reader; checkRestoreEntries below then names the entry.
	zr, err := zip.OpenReader(zipPath)
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return 0, 0, fmt.Errorf("open %s: %w", filepath.Base(zipPath), err)
	}
	defer zr.Close()
	if err := checkRestoreEntries(zr.File, name); err != nil {
		return 0, 0, err
	}

	if err := os.RemoveAll(staging); err != nil {
		return 0, 0, fmt.Errorf("remove leftover %s: %w", filepath.Base(staging), err)
	}
	if err := os.MkdirAll(filepath.Join(staging, name), 0o755); err != nil {
		return 0, 0, err
	}
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		n, err := extractEntry(ctx, f, filepath.Join(staging, filepath.FromSlash(f.Name)))
		if err != nil {
			return 0, 0, err
		}
		if !f.FileInfo().IsDir() {
			files++
			totalBytes += n
		}
	}
	return files, totalBytes, nil
}

// checkRestoreEntries requires every entry to be the session folder itself or
// something under it, named so that it cannot climb out of it: relative, no
// backslash (which Windows-made zips use and filepath would not treat as a
// separator here), and no ".." segment. Only directories and regular files
// are accepted, since that is all the archiver ever writes. Nothing is
// extracted from a zip that fails any of this, so a crafted zip can never
// write outside the folder being restored.
func checkRestoreEntries(files []*zip.File, name string) error {
	prefix := name + "/"
	for _, f := range files {
		n := f.Name
		mode := f.Mode()
		if !strings.HasPrefix(n, prefix) || path.IsAbs(n) || strings.Contains(n, `\`) ||
			slices.Contains(strings.Split(n, "/"), "..") || !(mode.IsDir() || mode.IsRegular()) {
			return fmt.Errorf("unexpected entry %s in %s.zip", n, name)
		}
	}
	return nil
}

// extractEntry writes one zip entry to dest. A file is created with O_EXCL, so
// a duplicate entry fails instead of silently replacing the first copy, and is
// read to the end through ctxReader, which both triggers archive/zip's CRC
// check and lets a cancel stop a large file within 1 MiB. The byte count must
// match the header's uncompressed size. The file keeps the modification time
// recorded in the zip, so the restored session shows its real history.
func extractEntry(ctx context.Context, f *zip.File, dest string) (n int64, err error) {
	if f.FileInfo().IsDir() {
		return 0, os.MkdirAll(dest, 0o755)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return 0, err
	}
	rc, err := f.Open()
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", f.Name, err)
	}
	defer rc.Close()
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, err
	}
	n, err = io.Copy(out, &ctxReader{ctx: ctx, r: rc})
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, fmt.Errorf("extract %s: %w", f.Name, err)
	}
	if uint64(n) != f.UncompressedSize64 {
		return 0, fmt.Errorf("%s has %d bytes in the zip, header says %d", f.Name, n, f.UncompressedSize64)
	}
	if !f.Modified.IsZero() {
		if err := os.Chtimes(dest, f.Modified, f.Modified); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// writeUnarchivedMarker writes protocol.UnarchivedMarkerName into folder. Its
// modification time is the restore time, which is what LatestActivity reads.
// It replaces a marker restored from the zip (a session restored, then
// archived again), since the old one describes an earlier restore.
func writeUnarchivedMarker(folder string, now time.Time) error {
	data, err := json.MarshalIndent(unarchivedMarker{UnarchivedAt: now.Format(time.RFC3339)}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal unarchived marker: %w", err)
	}
	if err := os.WriteFile(filepath.Join(folder, protocol.UnarchivedMarkerName), data, 0o644); err != nil {
		return fmt.Errorf("write unarchived marker: %w", err)
	}
	return nil
}
