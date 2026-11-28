# Frontegg sign-in (frontegg-* actions)

Prod REST calls need a Frontegg JWT in `~/.frontegg`. GoApp keeps it current.

Never read `~/.frontegg` or `~/.frontegg-refresh` with a shell command. It returns the token to you. Ask GoApp instead.

To ask, send an action request (see `actions.md`):
```json
{ "action": "frontegg-init, frontegg-refresh or frontegg-status", "args": { "realm": "prod or stage, optional, default prod" }, "brief": "string, required, at most 7 words" }
```
`frontegg-status` takes no args. GoApp answers `NNNNN_action_response.json` with a `status`. It never contains a token. `result` may have `validUntil` or `refreshFileAge`, and `message` explains an error.

- **`frontegg-init`** signs in. A browser window opens on Izik's Mac, so tell him first. It can take up to five minutes. Statuses: `signed_in` (with `validUntil`), or `error` with a `message`. A second `frontegg-init` while one runs gets `error`. If the browser does not open, the sign-in URL is in the GoApp log on the Mac. A sign-in done by hand from that URL still returns `signed_in`.
- **`frontegg-refresh`** renews the token now. Send it when a prod call fails with 401. Statuses: `refreshed` (with `validUntil`), `login_needed` (send `frontegg-init`), or `error`.
- **`frontegg-status`** reads the token's expiry without calling the IdP. Statuses: `valid` or `expired` (both with `validUntil`), or `missing`.

There is no automatic refresh. Send `frontegg-refresh` yourself when a call fails.

The old `NNNNN_frontegg_request.json` is removed. GoApp ignores it, so never send one.
