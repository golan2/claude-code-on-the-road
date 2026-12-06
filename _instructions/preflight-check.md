# Pre-flight Check

Advice, never a gate: it tells Izik what is missing and he decides whether to go on. It must never block, delay or cancel anything he asked for.

When Izik asks for a pre-flight check, run it on STG straight away. Do not ask which environment.
- Use PROD only when he names PROD explicitly in that request. Never choose PROD on your own.
- Send the check request and relay the result as a side note.
- Do not offer the check on your own at the start of a session.

## The request

`NNNNN_check_request.json`:
```json
{"env": "stg"}
```
`env` is `stg` or `prod`. GoApp runs all the checks for it (VPN, AWS SSO, kubectl, Frontegg token, skill scripts) and answers `NNNNN_check_response.json`. Relay its `report` field to Izik as is. It already says what failed and how to fix it. `status` (`pass`, `fail`, `timeout`) and `results` are there if you need detail.

If a check fails, carry on with the work unless Izik says to stop. Do not re-run the checks unless he asks.

## Rules for the environment's own commands
- Pass `--profile` and `--context` on every aws or kubectl command, read with a config request, key `environments`. Never use the defaults: the default AWS profile has no credentials.
- PROD is closed to kubectl: never run kubectl against it.
- `aws sso login` opens a browser, so Izik runs it himself.
