# Run SQL on PROD or STG (sql request)

Write `NNNNN_sql_request.json`. It takes the next number, like any request. GoApp runs the SQL with psql through the RDS scripts on the Mac and answers `NNNNN_sql_response.json`. You never write shell quoting: the SQL goes in as JSON text.
```json
{
  "env": "prod, or an STG env name like izikg (required)",
  "service": "string, optional, default model-analysis-service",
  "sqls": ["one SQL per entry"],
  "sql": "a single SQL (instead of sqls; never both)",
  "format": "table, csv or json, optional, default table",
  "jq": "optional jq filter, only with format json",
  "timeout": "number, optional, minutes, default 3",
  "maxBytes": "number, optional, default 50000",
  "brief": "string, required, at most 7 words"
}
```

## Before you write SQL

- **Read the schema first.** Read `README.md` in the service's repository for its tables and columns. Get the repository path from the `simpleRepositories` config key, then read the file with an exec request (`cat <path>/README.md`). Never guess table or column names.
- **Never list or scan tables.** These databases have 100,000+ tables. No `\dt`, no `information_schema` scans, no `select ... from pg_tables`. Go straight to the table you need.
- **Always `LIMIT`.** The response is capped at `maxBytes`. Ask for what you need, not everything.

## PROD and STG

- **`env: "prod"`** runs through the read-only prod script. The session is read-only: writes fail. The database is found from the service's config.
- **Any other `env`** is an STG environment on the shared STG instance. The database is `<env>_<service with - as _>`, for example `izikg_model_analysis_service`. The SQL runs exactly as given, writes included, as an admin user. A wrong `env` hits someone else's data, so be sure of the env name.
- GoApp always runs psql with `LC_ALL=C`, so messages come back in English.
- The SQL is sent as given. GoApp does not rewrite it and has no placeholders.

## Several SQLs

`sqls` runs each entry in one psql session, in order, and gives each its own result. A failing SQL does not stop the ones after it. Put one statement per entry: an entry that opens a transaction and fails, or runs a psql `\` command such as `\q`, can affect the entries after it.

## Formats and jq

- `table`: psql's aligned table. `csv`: CSV with a header line.
- `json`: the values only, one row per line, no header, no alignment. Select a single json or jsonb column (for example `select row_to_json(t) from (...) t` or `select jsonb_agg(...)`), so each line is clean JSON.
- `jq`: GoApp runs jq on each result's output with your filter. It needs `format: "json"`. A jq failure marks that result `error` with `jqError` and keeps the raw output.

## The response

```json
{ "status": "ok", "message": "...", "env": "prod", "service": "...", "database": "STG only", "format": "table",
  "results": [ { "index": 1, "sql": "...", "status": "ok", "rowCount": 3, "sqlstate": "...", "output": "...",
                 "error": "...", "jqError": "...", "truncated": false, "bytes": 812 } ],
  "notes": "...", "exitCode": 0, "truncated": false, "totalBytes": 812, "durationMs": 1430 }
```
Top-level `status`:
- `ok`: every SQL succeeded. `partial`: some failed, the others ran. `error`: all failed, or the request itself was wrong; read `message`.
- `login_needed`: the AWS SSO session expired. Tell Izik to run the `aws sso login` command in `message`. Do not retry until he says it is done.
- `login_failed`: AWS worked but the database refused the login. Report it to Izik.
- `timeout`: the time limit passed. `cancelled`: a cancel request stopped it.

Per result: `status` is `ok`, `error` (with `error` and `sqlstate`) or `not_run`. `rowCount` is the number of rows returned or changed. `notes` holds the script's own messages. When the output is cut, `truncated` is true and `bytes` / `totalBytes` give the full size.

## Running

- GoApp writes `NNNNN_pid.json` when psql starts. A cancel request stops it, like exec (see `cancel.md`). There is no status snapshot.
- SQL requests start at once, even while a Claude Code request runs in the session.
- At most `maxConcurrent` SQL requests run at the same time (default 100). Past that, a new one waits, with no pid file, and starts when a slot frees. It is never rejected for this.

## Examples

One prod query:
```json
{"env":"prod","sql":"select id, status from models order by created_at desc limit 3","brief":"latest prod models"}
```
Several queries on STG, CSV:
```json
{"env":"izikg","sqls":["select count(*) from models","select id from models order by created_at desc limit 5"],"format":"csv","brief":"izikg model counts"}
```
JSON with jq:
```json
{"env":"prod","sql":"select config from models where id = '...'","format":"json","jq":".panels | length","brief":"count panels of model"}
```
