package frontegg

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/config"
)

// authCallbackResult is what the callback listener delivers: either the
// authorization code or the reason the login failed.
type authCallbackResult struct {
	code string
	err  error
}

// listenForAuthCallback binds 127.0.0.1:port (and [::1]:port on a best-effort
// basis) and serves GET /auth/callback. Only a request whose state matches
// expectedState (compared in constant time) delivers a code; a mismatched
// state gets a 400 page and the listener keeps waiting, an OAuth error
// parameter is reported as an error, and every other path gets 404. The
// returned channel produces exactly one result; close shuts the listeners
// down early.
func listenForAuthCallback(expectedState string, port int, timeout time.Duration) (<-chan authCallbackResult, func(), error) {
	addr4 := fmt.Sprintf("127.0.0.1:%d", port)
	ln4, err := net.Listen("tcp4", addr4)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot listen on %s for the sign-in callback: %w", addr4, err)
	}
	listeners := []net.Listener{ln4}
	if ln6, err := net.Listen("tcp6", fmt.Sprintf("[::1]:%d", port)); err == nil {
		listeners = append(listeners, ln6)
	}

	result := make(chan authCallbackResult, 1)
	var once sync.Once
	send := func(r authCallbackResult) {
		once.Do(func() { result <- r })
	}

	page := func(w http.ResponseWriter, status int, text string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		fmt.Fprintf(w, "<!doctype html><html><body><p>%s</p></body></html>", text)
	}

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != callbackPath {
			page(w, http.StatusNotFound, "not found")
			return
		}
		q := r.URL.Query()
		if e := q.Get("error"); e != "" {
			desc := q.Get("error_description")
			page(w, http.StatusOK, "Sign-in failed. You can close this tab.")
			if desc == "" {
				send(authCallbackResult{err: fmt.Errorf("authorization failed: %s", e)})
			} else {
				send(authCallbackResult{err: fmt.Errorf("authorization failed: %s (%s)", e, desc)})
			}
			return
		}
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(expectedState)) != 1 {
			page(w, http.StatusBadRequest, "State mismatch. This callback does not match the sign-in in progress.")
			return
		}
		code := q.Get("code")
		if code == "" {
			page(w, http.StatusBadRequest, "Missing authorization code.")
			return
		}
		page(w, http.StatusOK, "Signed in. You can close this tab.")
		send(authCallbackResult{code: code})
	})}
	for _, l := range listeners {
		go srv.Serve(l) // Serve returns ErrServerClosed/err-on-close; nothing to do with it.
	}
	timer := time.AfterFunc(timeout, func() {
		send(authCallbackResult{err: errors.New("timed out waiting for the sign-in callback")})
	})

	closeFn := func() {
		timer.Stop()
		for _, l := range listeners {
			l.Close()
		}
	}
	return result, closeFn, nil
}

// idpError is a non-200 reply from the token endpoint. Only the error and
// error_description fields are surfaced — never the raw body.
type idpError struct {
	status      int
	code        string
	description string
}

func (e *idpError) Error() string {
	switch {
	case e.description != "" && e.code != "":
		return e.code + ": " + e.description
	case e.description != "":
		return e.description
	case e.code != "":
		return e.code
	default:
		return fmt.Sprintf("HTTP %d", e.status)
	}
}

// tokens is the token endpoint's success payload.
type tokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
}

// tokenRequest POSTs a form to {baseURL}/oauth/token and decodes the JSON
// body. Non-200 responses come back as *idpError.
func (m *Manager) tokenRequest(baseURL string, form url.Values) (*tokens, error) {
	resp, err := m.client.PostForm(baseURL+"/oauth/token", form)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read token response: %w", err)
	}
	var parsed struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		ExpiresIn        int    `json:"expires_in"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &parsed)
	if resp.StatusCode != http.StatusOK {
		return nil, &idpError{status: resp.StatusCode, code: parsed.Error, description: parsed.ErrorDescription}
	}
	if parsed.AccessToken == "" {
		return nil, errors.New("token response has no access_token")
	}
	return &tokens{
		AccessToken:  parsed.AccessToken,
		RefreshToken: parsed.RefreshToken,
		ExpiresIn:    parsed.ExpiresIn,
	}, nil
}

// saveTokens persists a fresh token pair: the refresh token file first (the
// rotate-on-use token must hit disk before the access token is ever trusted),
// then the access token file that existing readers consume.
func (m *Manager) saveTokens(t *tokens) error {
	if t.RefreshToken == "" {
		return errors.New("token response has no refresh_token; offline_access was not granted")
	}
	if err := m.writeFile(m.refreshPath, []byte(t.RefreshToken+"\n")); err != nil {
		return err
	}
	return m.writeFile(m.accessPath, []byte(t.AccessToken+"\n"))
}

// lockTokens takes the in-process mutex, then the ~/.frontegg-refresh.lock
// flock, which together guard the token files. The returned func releases
// both. Every writer of the token files takes it: refresh and the save step of
// a login. The lock is never held while waiting for the browser.
func (m *Manager) lockTokens() (func(), error) {
	m.refreshMu.Lock()
	lockFile, err := os.OpenFile(m.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		m.refreshMu.Unlock()
		return nil, fmt.Errorf("cannot open the refresh lock file: %w", err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		lockFile.Close()
		m.refreshMu.Unlock()
		return nil, fmt.Errorf("cannot take the refresh lock: %w", err)
	}
	return func() {
		syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		lockFile.Close()
		m.refreshMu.Unlock()
	}, nil
}

// persistLogin writes the tokens of a finished login under lockTokens, so a
// refresh running at the same time cannot interleave its writes with these:
// the two files always come from the same pair.
func (m *Manager) persistLogin(t *tokens) error {
	unlock, err := m.lockTokens()
	if err != nil {
		return err
	}
	defer unlock()
	return m.saveTokens(t)
}

// readRefreshToken returns the stored refresh token, or "" when the file is
// missing or empty.
func (m *Manager) readRefreshToken() (string, error) {
	data, err := os.ReadFile(m.refreshPath)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// storedAccessExpiry returns the exp of the access token on disk.
func (m *Manager) storedAccessExpiry() (time.Time, error) {
	data, err := os.ReadFile(m.accessPath)
	if err != nil {
		return time.Time{}, err
	}
	token, err := extractToken(string(data))
	if err != nil {
		return time.Time{}, err
	}
	exp, err := jwtExp(token)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(exp, 0), nil
}

// Login runs the full authorization-code + PKCE flow against realm: it opens
// the user's browser at the authorize URL, waits for the callback on the
// manager's callback port, exchanges the code and persists both tokens. The
// listener starts before the browser opens so no code can be missed. If the
// browser can't be opened the URL is written to the GoApp log — never to any
// response — and onBrowserFailed is invoked; the listener keeps waiting anyway
// because the user can still open the logged URL by hand.
func (m *Manager) Login(realm config.FronteggRealm, onBrowserFailed func()) (time.Time, error) {
	verifier, err := randomURLString(32) // 43 base64url chars, inside the 43-128 PKCE range
	if err != nil {
		return time.Time{}, err
	}
	state, err := randomURLString(16)
	if err != nil {
		return time.Time{}, err
	}
	resultCh, closeFn, err := listenForAuthCallback(state, m.callbackPort, m.loginTimeout)
	if err != nil {
		return time.Time{}, err
	}
	defer closeFn()

	authURL := authorizeURL(realm, m.redirectURI(), pkceChallenge(verifier), state)
	if err := m.openBrowser(authURL); err != nil {
		m.log("ERROR: frontegg: could not open a browser (%v); sign in manually at %s", err, authURL)
		if onBrowserFailed != nil {
			onBrowserFailed()
		}
	}

	res := <-resultCh
	if res.err != nil {
		return time.Time{}, res.err
	}

	tokens, err := m.tokenRequest(realm.BaseURL, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {realm.ClientID},
		"code":          {res.code},
		"code_verifier": {verifier},
		"redirect_uri":  {m.redirectURI()},
	})
	if err != nil {
		return time.Time{}, err
	}
	if err := m.persistLogin(tokens); err != nil {
		return time.Time{}, err
	}
	exp, err := jwtExp(tokens.AccessToken)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(exp, 0), nil
}
