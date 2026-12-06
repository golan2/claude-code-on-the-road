# GoApp actions (action request)

An action is an operation GoApp itself runs on the Mac: Frontegg sign-in, archive and unarchive. Write `NNNNN_action_request.json`. It takes the next number, like any request.
```json
{ "action": "string, required", "args": { }, "brief": "string, required, at most 7 words" }
```
- `action`: a kebab-case name, for example `frontegg-status`.
- `args`: optional. An unknown field is an error.
- `brief`: required. A request without one gets an error.

**Valid names and args.** Send an action request with `"action": "help"` (or an empty `action`) and read `result`. The config request, key `"actions"`, returns the same list. Each entry has `name`, `summary`, `timeoutSeconds` and `args` (each with `name`, `type`, `required`, `default`, `enum`, `description`). Trust that list over this file.

**The response.** GoApp answers `NNNNN_action_response.json`:
```json
{ "action": "archive", "status": "...", "message": "...", "result": { }, "validActions": ["..."], "durationMs": 1234 }
```
- `status` depends on the action: the Frontegg actions use their own words (see `frontegg.md`), archive and unarchive use `ok` or `error`.
- `error` always comes with a `message`. Read it and act on it. Do not resend the same request.
- An empty or `help` `action` gets `status` `ok` and `result`, the list of valid actions with their args.
- An unknown `action` gets `status` `error` and `validActions`, the list of valid names.
- `result` depends on the action.

**Running.** Actions start at once, even while a Claude Code request runs in the same session. They get no pid file and no status, and they cannot be cancelled. Each has a time limit and always ends with a response. Only one `archive` or `unarchive` runs at a time. A second one gets `archive busy`: retry a little later.

There is no dry run and no approval step for any action.

**The actions**

| Action | Args | Details |
|---|---|---|
| `frontegg-init`, `frontegg-refresh` | `realm` | `frontegg.md` |
| `frontegg-status` | none | `frontegg.md` |
| `archive` | `sessions`, `olderThanDays` or `olderThan` | `archive.md` |
| `unarchive` | `session` | `archive.md` |
| `copy-config` | none | Rewrites `goapp_config.json` and `goapp_config_doc.json` in the root folder now. |

**copy-config.** Use after a failed publish or when Izik has changed `config.json` while GoApp runs. It republishes the loaded effective config and descriptions; it does not reload changes from disk, so new settings require a restart. It answers `ok` with a message naming both files and the number of keys, or `error` with a message. Requests older than 10 minutes are refused; send a new request.
