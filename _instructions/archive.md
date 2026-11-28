# Archive and unarchive sessions

`_archived` sits directly under the root folder and holds finished sessions, one `<name>.zip` each. GoApp never scans it, so nothing inside is picked up or answered.

Every zip is tested before anything is deleted. If the folder changes while it is being zipped, it is kept. Deleted folders go to the Drive trash.

**Automatic.** Every time GoApp starts, it archives session folders with no request, response or pid file written for `archiveAfterDays` days. Read the number with a config request. If the key is absent, automatic archiving is off. An old unanswered request does not stop it.

**Too large to archive.** A session folder bigger than `archiveMaxFolderMB` (default 100) is never archived, automatically or by request. GoApp logs a WARN and leaves `__too_large.json` in the folder. After that, responses in that session carry a `warning` field with the folder's size and the limit. It comes on the first response, then again only after the folder grows by another `archiveWarnGrowthMB` (default 100). Tell Izik when you see it. The request itself still runs normally. When the folder is back under the limit, the marker and the warnings stop.

## The archive action

See `actions.md` for the request format.
```json
{ "action": "archive", "args": { "sessions": ["name"], "olderThanDays": 7 }, "brief": "archive idle sessions" }
```
Args, at least one of:
- `sessions`: session folder names.
- `olderThanDays`, or `olderThan` as a local date `YYYY-MM-DD`: only sessions with no activity since then. Not both.

With both names and an age, only named sessions that are also old enough. The session you send the request from is never archived. There is no dry run and no approval step: send it when Izik asks.

`status` is `ok` when it ran, even if some sessions were skipped, or `error` with a `message`. `result`:
- `zipped`: one entry per session, with `session`, `zip` (path from the root folder), `files`, `bytes` and `zipBytes`.
- `deleted`: `files` and `folders` removed.
- `skipped`: `session` and `reason` (too large, busy, zip already exists, not found, still active...), and `bytes` when the folder was too large.
- `totals`: `files`, `bytes`, `zipBytes`.

Report the skipped sessions to Izik.

## The unarchive action

```json
{ "action": "unarchive", "args": { "session": "name" }, "brief": "restore old session" }
```
GoApp restores the whole folder from `_archived/<name>.zip`, adds `__unarchived_at.json` so the next start does not archive it again, and deletes the zip. There is no size limit. It never overwrites a folder that already has that name: it fails with a `message` instead. Then tell Izik.

`result`: `from` (the zip), `files`, `bytes`, `zipDeleted`.

To find what is archived, list `_archived` with an exec request (`ls`, `unzip -l <zip>`).

**One session by hand.** Izik can also move a session folder into `_archived` with a plain Drive move. GoApp zips it at its next start.

**Not yet available.** Archiving old requests inside a session that stays active ("mini archive") does not exist yet.
