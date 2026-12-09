// Package archiver zips whole session folders into the "_archived" folder and
// then deletes them. One code path, ArchiveSessions, serves both the startup
// archiver (Run, before polling begins, so no request is in flight) and the
// "archive" action (while polling, so it claims each folder before touching
// it). Every zip is read back and the folder re-listed before anything is
// deleted, so a failure or a concurrent write never loses data.
package archiver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/applog"
	"github.com/golan2/claude-code-on-the-road/internal/protocol"
)

// archivedFolderName is the folder, directly under the watch folder, that
// holds archived sessions. It must match the name the scanner skips.
const archivedFolderName = "_archived"

// bytesPerMB converts archiveMaxFolderMB to bytes. MB here is 1 MiB, the unit
// Finder and Drive sizes are closest to.
const bytesPerMB = 1 << 20

// Options selects which session folders ArchiveSessions archives. The startup
// archiver and the archive action fill it differently, but share every check.
type Options struct {
	// Sessions limits the run to these session folder names; empty means
	// every session folder.
	Sessions []string
	// OlderThan, when set, keeps only folders whose newest activity file is
	// older than it. Zero means no age filter.
	OlderThan time.Time
	// MaxFolderBytes, when > 0, is the largest folder that is zipped; a bigger
	// one is kept and flagged with a too-large marker.
	MaxFolderBytes int64
	// Caller is the path of the action request file that asked for the run,
	// "" at startup. Its own session folder is never archived: it still has to
	// receive the response.
	Caller string
	// Claim marks a folder busy while it is archived, so the poller does not
	// start a request in a folder that is being zipped and deleted; ok=false
	// means the folder is busy now. Nil at startup, when nothing is polling.
	Claim func(folder string) (release func(), ok bool)
	// Logf receives the log lines; nil discards them.
	Logf applog.Logf
	// Now stamps the too-large marker; zero means time.Now().
	Now time.Time
}

// Report is the outcome of ArchiveSessions, shaped for an action response so
// PC sees what was archived and why anything was not. Zipped and Skipped are
// always non-nil, so they encode as [] rather than null.
type Report struct {
	Zipped  []Zipped  `json:"zipped"`
	Deleted Deleted   `json:"deleted"`
	Skipped []Skipped `json:"skipped"`
	Totals  Totals    `json:"totals"`
}

// Zipped is one session that was zipped and deleted. Zip is relative to the
// watch folder (e.g. "_archived/x.zip"), since PC sees the Drive, not the Mac.
type Zipped struct {
	Session  string `json:"session"`
	Zip      string `json:"zip"`
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`
	ZipBytes int64  `json:"zipBytes"`
}

// Deleted counts what was removed from the watch folder: the files, and the
// session folders that held them. On the Drive volume a delete goes to the
// Drive trash, so it can still be recovered from there.
type Deleted struct {
	Files   int `json:"files"`
	Folders int `json:"folders"`
}

// Skipped is one session that was left in place, with the reason. Bytes is
// set when the reason is the folder's size.
type Skipped struct {
	Session string `json:"session"`
	Reason  string `json:"reason"`
	Bytes   int64  `json:"bytes,omitempty"`
}

// Totals sums the Zipped entries.
type Totals struct {
	Files    int   `json:"files"`
	Bytes    int64 `json:"bytes"`
	ZipBytes int64 `json:"zipBytes"`
}

// beforeRelist runs between writing a zip and re-listing its folder. It does
// nothing in GoApp; tests replace it to change the folder at exactly that
// moment.
var beforeRelist = func(folder string) {}

// archiveRun carries one ArchiveSessions call, so the per-session steps can
// add to the report and log without passing everything around.
type archiveRun struct {
	ctx         context.Context
	watchFolder string
	opts        Options
	report      Report
}

// ArchiveSessions zips each selected session folder to
// watchFolder/_archived/<name>.zip and deletes the folder, and reports what it
// did. A folder is selected when it is a session folder, is named in
// opts.Sessions (if set), is older than opts.OlderThan (if set) and is not the
// caller's own session. An old unanswered request does not protect a folder.
// A selected folder is still kept when it cannot be claimed, is over
// opts.MaxFolderBytes, already has a zip, or changes while it is archived.
// When ctx is done the run stops: the session in progress keeps its folder and
// every session not reached is reported as such.
func ArchiveSessions(ctx context.Context, watchFolder string, opts Options) Report {
	r := &archiveRun{ctx: ctx, watchFolder: watchFolder, opts: opts, report: Report{Zipped: []Zipped{}, Skipped: []Skipped{}}}
	folders := r.candidates()
	for i, folder := range folders {
		if err := ctx.Err(); err != nil {
			for _, f := range folders[i:] {
				r.skip(filepath.Base(f), "not reached: "+err.Error())
			}
			break
		}
		r.archive(folder)
	}
	return r.report
}

// candidates returns the session folders to archive, reporting every named or
// unarchivable one it drops. An unnamed folder that is simply too recent is
// dropped silently: at startup that is almost every session.
func (r *archiveRun) candidates() []string {
	folders, err := protocol.DiscoverSessionFolders(r.watchFolder)
	if err != nil {
		r.logf("ERROR: archiver: %v", err)
		for _, name := range r.opts.Sessions {
			r.skip(name, err.Error())
		}
		return nil
	}

	named := len(r.opts.Sessions) > 0
	if named {
		byName := make(map[string]string, len(folders))
		for _, f := range folders {
			byName[filepath.Base(f)] = f
		}
		var picked []string
		seen := make(map[string]bool, len(r.opts.Sessions))
		for _, name := range r.opts.Sessions {
			if seen[name] {
				continue
			}
			seen[name] = true
			f, ok := byName[name]
			if !ok {
				r.skip(name, "no such session folder")
				continue
			}
			picked = append(picked, f)
		}
		folders = picked
	}

	callerFolder := ""
	if r.opts.Caller != "" {
		callerFolder = filepath.Clean(filepath.Dir(r.opts.Caller))
	}
	var out []string
	for _, f := range folders {
		name := filepath.Base(f)
		if callerFolder != "" && filepath.Clean(f) == callerFolder {
			r.skip(name, "this is the requesting session")
			continue
		}
		if r.opts.OlderThan.IsZero() {
			out = append(out, f)
			continue
		}
		latest, ok, err := protocol.LatestActivity(f)
		switch {
		case err != nil:
			r.skip(name, err.Error())
		case !ok:
			r.skip(name, "no activity files, age unknown")
		case latest.Before(r.opts.OlderThan):
			out = append(out, f)
		case named:
			r.skip(name, "active since "+latest.Format(time.RFC3339))
		}
	}
	return out
}

// archive runs every per-session step for one folder and records the result.
// The folder is claimed for the whole time, so nothing new is written into it
// between listing and deleting.
func (r *archiveRun) archive(folder string) {
	name := filepath.Base(folder)
	if r.opts.Claim != nil {
		release, ok := r.opts.Claim(folder)
		if !ok {
			r.skip(name, "session is busy")
			return
		}
		defer release()
	}

	entries, total, err := treeEntries(r.ctx, folder)
	if err != nil {
		r.fail(name, err)
		return
	}

	limit := r.opts.MaxFolderBytes
	if limit > 0 && total > limit {
		r.logf("WARN: archiver: skipped %s - folder is %s, over the %s limit (archiveMaxFolderMB)", name, formatMB(total), formatLimitMB(limit))
		if err := writeTooLargeMarker(folder, total, limit, r.now()); err != nil {
			r.logf("ERROR: archiver: %s: %v", name, err)
		}
		r.report.Skipped = append(r.report.Skipped, Skipped{
			Session: name,
			Reason:  fmt.Sprintf("folder too large: %s, limit %s", formatMB(total), formatLimitMB(limit)),
			Bytes:   total,
		})
		return
	}

	// A marker left by an earlier oversize run is stale now; it must not end
	// up in the zip.
	markerName := name + "/" + TooLargeMarkerName
	if i := slices.IndexFunc(entries, func(e zipEntry) bool { return e.Name == markerName }); i >= 0 {
		if err := os.Remove(entries[i].Path); err != nil {
			r.skip(name, fmt.Sprintf("remove %s: %v", TooLargeMarkerName, err))
			return
		}
		total -= entries[i].Size
		entries = slices.Delete(entries, i, i+1)
	}

	rel := archivedFolderName + "/" + name + ".zip"
	dest := filepath.Join(r.watchFolder, archivedFolderName, name+".zip")
	if _, err := os.Stat(dest); err == nil {
		r.skip(name, rel+" already exists")
		return
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		r.skip(name, fmt.Sprintf("create %s: %v", archivedFolderName, err))
		return
	}
	zipBytes, err := zipVerifyRemove(r.ctx, folder, dest, entries)
	if err != nil {
		r.fail(name, err)
		return
	}

	files := 0
	for _, e := range entries {
		if !e.Dir {
			files++
		}
	}
	r.report.Zipped = append(r.report.Zipped, Zipped{Session: name, Zip: rel, Files: files, Bytes: total, ZipBytes: zipBytes})
	r.report.Deleted.Files += files
	r.report.Deleted.Folders++
	r.report.Totals.Files += files
	r.report.Totals.Bytes += total
	r.report.Totals.ZipBytes += zipBytes
}

// skip records and logs a session that is left in place.
func (r *archiveRun) skip(name, reason string) {
	r.logf("archiver: skipped %s - %s", name, reason)
	r.report.Skipped = append(r.report.Skipped, Skipped{Session: name, Reason: reason})
}

// fail records a session whose archiving failed part way. When ctx is done the
// failure is the cancellation itself, which is the more useful reason.
func (r *archiveRun) fail(name string, err error) {
	if ctxErr := r.ctx.Err(); ctxErr != nil {
		r.skip(name, "interrupted: "+ctxErr.Error())
		return
	}
	r.skip(name, err.Error())
}

// logf forwards to opts.Logf, which may be nil.
func (r *archiveRun) logf(format string, args ...any) {
	if r.opts.Logf != nil {
		r.opts.Logf(format, args...)
	}
}

// now returns opts.Now, or the wall clock when it is not set.
func (r *archiveRun) now() time.Time {
	if r.opts.Now.IsZero() {
		return time.Now()
	}
	return r.opts.Now
}

// zipVerifyRemove is the one way a folder is replaced by its zip: write and
// verify the zip of entries, re-list the folder and require it to match
// entries, and only then delete it. If the folder changed, or ctx is done,
// the zip is removed and the folder kept, so the zip never holds a stale copy
// of a folder that is still in use.
func zipVerifyRemove(ctx context.Context, folder, dest string, entries []zipEntry) (zipBytes int64, err error) {
	zipBytes, err = writeVerifiedZip(ctx, entries, dest)
	if err != nil {
		return 0, err
	}
	beforeRelist(folder)
	if err := checkUnchanged(ctx, folder, entries); err != nil {
		os.Remove(dest)
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		os.Remove(dest)
		return 0, err
	}
	if err := os.RemoveAll(folder); err != nil {
		return 0, fmt.Errorf("zipped to %s but could not remove folder: %w", filepath.Base(dest), err)
	}
	return zipBytes, nil
}

// checkUnchanged re-lists folder and compares names and sizes with zipped,
// the list the zip was written from. A difference means something was written
// while zipping, and deleting the folder would lose it.
func checkUnchanged(ctx context.Context, folder string, zipped []zipEntry) error {
	current, _, err := treeEntries(ctx, folder)
	if err != nil {
		return err
	}
	same := slices.EqualFunc(current, zipped, func(a, b zipEntry) bool {
		return a.Name == b.Name && a.Dir == b.Dir && a.Size == b.Size
	})
	if !same {
		return fmt.Errorf("%s changed while archiving", filepath.Base(folder))
	}
	return nil
}

// formatMB renders a folder size for the log and the skip reason.
func formatMB(b int64) string {
	return fmt.Sprintf("%.1f MB", float64(b)/bytesPerMB)
}

// formatLimitMB renders the size limit the way it is configured, in whole MB,
// and falls back to formatMB for a limit that is not a whole number of MB.
func formatLimitMB(b int64) string {
	if b%bytesPerMB == 0 {
		return fmt.Sprintf("%d MB", b/bytesPerMB)
	}
	return formatMB(b)
}

// Run is the startup archiver. It archives every session folder whose newest
// activity (any request, response or pid file) is older than days days and
// that is within maxFolderMB (see ArchiveSessions), then zips any plain folder
// found inside _archived (a session moved there by hand). It returns the names
// it archived and logs one summary line for each of the two parts that did
// anything.
func Run(ctx context.Context, watchFolder string, days, maxFolderMB int, now time.Time, logf applog.Logf) []string {
	report := ArchiveSessions(ctx, watchFolder, Options{
		OlderThan:      now.Add(-time.Duration(days) * 24 * time.Hour),
		MaxFolderBytes: int64(maxFolderMB) * bytesPerMB,
		Logf:           logf,
		Now:            now,
	})
	var archived []string
	for _, z := range report.Zipped {
		archived = append(archived, z.Session)
	}
	if len(archived) > 0 {
		logf("archiver: archived %d (idle > %d days) {%s}", len(archived), days, strings.Join(archived, ","))
	}

	// Plain folders already inside _archived were moved there by hand. A
	// dot-folder is Drive or Finder metadata, not a session.
	archiveRoot := filepath.Join(watchFolder, archivedFolderName)
	var zipped []string
	entries, _ := os.ReadDir(archiveRoot)
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		if err := zipAndRemove(ctx, filepath.Join(archiveRoot, e.Name()), archiveRoot); err != nil {
			logf("archiver: skipped %s/%s - %v", archivedFolderName, e.Name(), err)
			continue
		}
		zipped = append(zipped, e.Name())
	}
	if len(zipped) > 0 {
		logf("archiver: zipped %d unzipped folders in %s {%s}", len(zipped), archivedFolderName, strings.Join(zipped, ","))
	}
	return append(archived, zipped...)
}

// zipAndRemove replaces a hand-moved folder with destDir/<name>.zip (entries
// under "<name>/", so unzipping into the watch folder restores the session),
// through the same verified path as a session folder. It fails if the zip
// already exists.
func zipAndRemove(ctx context.Context, folder, destDir string) error {
	entries, _, err := treeEntries(ctx, folder)
	if err != nil {
		return err
	}
	_, err = zipVerifyRemove(ctx, folder, filepath.Join(destDir, filepath.Base(folder)+".zip"), entries)
	return err
}
