package frontegg

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// RefreshOutcome is what a refresh attempt concluded with, mapped directly
// onto the response's status/validUntil/message fields.
type RefreshOutcome struct {
	Status     string
	ValidUntil time.Time
	Message    string
}

// Refresh rotates the tokens on demand. It serializes with every other
// refresher through the in-process mutex and the ~/.frontegg-refresh.lock
// flock, then re-reads the refresh file inside the lock so a token another
// process just rotated is reused instead of refreshed again. A 400, 401 or 403
// means the refresh token is dead and yields login_needed with a single IdP
// call; network errors and 5xx are retried on the backoff schedule.
func (m *Manager) Refresh(realm config.FronteggRealm) RefreshOutcome {
	outside, err := m.readRefreshToken()
	if err != nil {
		return RefreshOutcome{Status: "error", Message: "cannot read the refresh token file: " + err.Error()}
	}
	if outside == "" {
		return RefreshOutcome{Status: "login_needed", Message: "run the frontegg-init action at the Mac"}
	}

	unlock, err := m.lockTokens()
	if err != nil {
		return RefreshOutcome{Status: "error", Message: err.Error()}
	}
	defer unlock()

	// Inside the lock: the refresh file may have been rotated by another
	// process (or goroutine) while we waited. If the on-disk token is fresh
	// enough, its access token is the result to return — no IdP call needed.
	inside, err := m.readRefreshToken()
	if err != nil {
		return RefreshOutcome{Status: "error", Message: "cannot read the refresh token file: " + err.Error()}
	}
	if inside == "" {
		return RefreshOutcome{Status: "login_needed", Message: "run the frontegg-init action at the Mac"}
	}
	refreshToken := outside
	if inside != outside {
		refreshToken = inside
		if exp, err := m.storedAccessExpiry(); err == nil && exp.After(m.now()) {
			return RefreshOutcome{Status: "refreshed", ValidUntil: exp}
		}
	} else if exp, err := m.storedAccessExpiry(); err == nil && exp.After(m.now()) &&
		m.now().Before(m.lastRefresh.Add(recentRefresh)) {
		// This process refreshed moments ago; the stored pair is still good.
		return RefreshOutcome{Status: "refreshed", ValidUntil: exp}
	}

	var lastErr error
	for attempt := 0; attempt < m.attempts; attempt++ {
		tokens, err := m.tokenRequest(realm.BaseURL, url.Values{
			"grant_type":    {"refresh_token"},
			"client_id":     {realm.ClientID},
			"refresh_token": {refreshToken},
		})
		if err == nil {
			if tokens.RefreshToken == "" {
				return RefreshOutcome{Status: "error", Message: "token response has no refresh_token; offline_access was not granted"}
			}
			if err := m.saveTokens(tokens); err != nil {
				return RefreshOutcome{Status: "error", Message: "cannot persist the refreshed tokens: " + err.Error()}
			}
			m.lastRefresh = m.now()
			exp, err := jwtExp(tokens.AccessToken)
			if err != nil {
				return RefreshOutcome{Status: "error", Message: err.Error()}
			}
			return RefreshOutcome{Status: "refreshed", ValidUntil: time.Unix(exp, 0)}
		}
		var ie *idpError
		if errors.As(err, &ie) && (ie.status == http.StatusBadRequest || ie.status == http.StatusUnauthorized || ie.status == http.StatusForbidden) {
			return RefreshOutcome{Status: "login_needed", Message: "run the frontegg-init action at the Mac"}
		}
		lastErr = err
		if attempt < m.attempts-1 {
			wait := refreshBackoff[len(refreshBackoff)-1]
			if attempt < len(refreshBackoff) {
				wait = refreshBackoff[attempt]
			}
			m.sleep(wait)
		}
	}
	return RefreshOutcome{Status: "error", Message: "refresh failed: " + lastErr.Error()}
}
