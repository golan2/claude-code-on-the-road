# Read a GoApp setting (config request)

To read a setting, write `NNNNN_config_request.json`.
```json
{ "key": "string, required", "brief": "string, always, at most 7 words" }
```
`key` is any key in GoApp's `config.json`, or `actions`. GoApp answers `NNNNN_config_response.json` with `{"key": ..., "value": ...}` on success, or `{"key": ..., "error": "..."}` if the key is unknown or absent. Never both. It is answered at once, with no pid file, and it never waits behind a Claude Code request. Do not resend a failed one: read the error and act on it.

**Keys worth knowing**
- `watchFolder`: path of the root folder on the Mac.
- `simpleRepositories`: a list of `{nickname, path}`. `path` is a full absolute `workdir`.
- `acronyms`: a map of short form to expansion.
- `models`: `defaultModel` (used when a Claude Code request sends no model and the session has none) and `possibleModels`, the list you may choose from (see `model-and-timeout.md`).
- `defaultTimeout`: the default limit in minutes.
- `skillsCopyDir`: where skills are copied (see `skills.md`).
- `actions`: the actions GoApp offers, with their args and defaults (see `actions.md`). GoApp builds it from its own list; it is not in `config.json`.
- `sql`: the SQL request settings: `prodScript`, `stgScript`, `prodAwsProfile` (default `prd-dev`), `stgAwsProfile` (default `imu-stage`), `defaultService`, `defaultTimeoutMinutes` (default 3), `defaultMaxBytes` (default 50000), `maxBytesLimit` (default 1000000), `maxConcurrent` (default 100), `jqPath`, `path`, `services` (per-service `stgDbSuffix`). See `sql-tool.md`.
- `archiveAfterDays`: days of inactivity before automatic archiving (see `archive.md`).
- `archiveMaxFolderMB`: a session folder bigger than this is never archived (see `archive.md`).
- `archiveWarnGrowthMB`: how much a too-large folder must grow before GoApp warns again (see `archive.md`).
