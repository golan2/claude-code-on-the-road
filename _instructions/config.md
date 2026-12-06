# Read a GoApp setting (config request)

To read a setting, write `NNNNN_config_request.json`.
```json
{ "key": "string, optional", "brief": "string, always, at most 7 words" }
```
`key` is any key in GoApp's `config.json`, or `actions`. GoApp answers `NNNNN_config_response.json` with `{"key": ..., "value": ...}` on success, or `{"key": ..., "error": "..."}` if the key is unknown or absent. Never both. It is answered at once, with no pid file, and it never waits behind a Claude Code request. Do not resend a failed one: read the error and act on it.

## Where the full config is

Read `goapp_config.json` (all effective settings) and `goapp_config_doc.json` (what each one means) in the root folder. GoApp rewrites both at each start. A keyless config request (omit `key` or send `"key": ""`) returns the file names, folder and a message. If the files look stale or missing, send an action request with action `"copy-config"` (see `actions.md`).

**Keys worth knowing**
- `watchFolder`: path of the root folder on the Mac.
- `simpleRepositories`: a list of `{nickname, path}`. `path` is a full absolute `workdir`.
- `acronyms`: a map of short form to expansion.
- `models`: the model list (see `model-and-timeout.md`).
- `defaultTimeout`: the default limit in minutes.
- `skillsCopyDir`: where skills are copied (see `skills.md`).
- `actions`: the actions GoApp offers, with their args and defaults (see `actions.md`). GoApp builds it from its own list; it is not in `config.json`.
- `archiveAfterDays`: days of inactivity before automatic archiving (see `archive.md`).
- `archiveMaxFolderMB`: a session folder bigger than this is never archived (see `archive.md`).
- `archiveWarnGrowthMB`: how much a too-large folder must grow before GoApp warns again (see `archive.md`).
