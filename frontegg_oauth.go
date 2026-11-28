package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/config"
)

const (
	// fronteggCallbackPort is the local port the sign-in callback listens on.
	// The Frontegg OAuth client is registered with
	// http://localhost:8080/auth/callback. Tests use a random port instead.
	fronteggCallbackPort = 8080
	fronteggCallbackPath = "/auth/callback"
	// fronteggLoginTimeout bounds how long an init waits for the browser to
	// deliver the authorization code to the local callback listener.
	fronteggLoginTimeout = 5 * time.Minute
	// fronteggInitMaxAge is how old an init request file may be when picked
	// up before it is refused: a stale init means the sign-in intent is long
	// past, so opening a browser now would only confuse.
	fronteggInitMaxAge = 10 * time.Minute
	// fronteggHTTPTimeout bounds every call to the IdP.
	fronteggHTTPTimeout = 30 * time.Second
	// fronteggRecentRefresh is how long a refresh just done by this process
	// counts as "fresh": a second refresh arriving inside it reuses the stored
	// tokens instead of calling the IdP again. Together with the refresh-file
	// re-read under the flock this is what keeps concurrent refreshers from
	// each burning an IdP call.
	fronteggRecentRefresh = 30 * time.Second
)

// fronteggRefreshBackoff is the wait before each retry after a transient
// (network or 5xx) refresh failure: 30s, 60s, 120s, 120s. The last value
// repeats if refreshAttempts is ever configured higher than the schedule.
var fronteggRefreshBackoff = []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 120 * time.Second}

// fronteggManager owns the Frontegg OAuth login and refresh flows and the
// ~/.frontegg / ~/.frontegg-refresh files. All paths and side effects are
// injectable so tests never touch the real home directory, a real browser or
// the real IdP.
type fronteggManager struct {
	realms       map[string]config.FronteggRealm
	attempts     int
	accessPath   string
	refreshPath  string
	lockPath     string
	client       *http.Client
	openBrowser  func(url string) error
	sleep        func(time.Duration)
	writeFile    func(path string, data []byte) error
	now          func() time.Time
	loginTimeout time.Duration
	callbackPort int
	loginRunning atomic.Bool
	refreshMu    sync.Mutex
	lastRefresh  time.Time
}

// defaultFronteggPaths returns the conventional token file locations in the
// user's home directory.
func defaultFronteggPaths() (access, refresh, lock string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", "", err
	}
	return filepath.Join(home, ".frontegg"),
		filepath.Join(home, ".frontegg-refresh"),
		filepath.Join(home, ".frontegg-refresh.lock"), nil
}

// newFronteggManager builds the production manager from config: the prod and
// stage realms, ~/.frontegg* file paths, a 30-second HTTP client and the
// macOS "open" command as the browser launcher. It returns nil when the
// frontegg config section is absent or the home directory can't be found.
func newFronteggManager(cfg *config.Config) *fronteggManager {
	if cfg.Frontegg == nil {
		return nil
	}
	access, refresh, lock, err := defaultFronteggPaths()
	if err != nil {
		log.Printf("ERROR: frontegg: %v", err)
		return nil
	}
	realms := map[string]config.FronteggRealm{"prod": cfg.Frontegg.Prod}
	if cfg.Frontegg.Stage.BaseURL != "" {
		realms["stage"] = cfg.Frontegg.Stage
	}
	return &fronteggManager{
		realms:       realms,
		attempts:     cfg.Frontegg.RefreshAttempts,
		accessPath:   access,
		refreshPath:  refresh,
		lockPath:     lock,
		client:       &http.Client{Timeout: fronteggHTTPTimeout},
		openBrowser:  func(u string) error { return exec.Command("open", u).Run() },
		sleep:        time.Sleep,
		writeFile:    writeTokenFile,
		now:          time.Now,
		loginTimeout: fronteggLoginTimeout,
		callbackPort: fronteggCallbackPort,
	}
}

// redirectURI is the OAuth redirect for this manager's callback listener.
func (m *fronteggManager) redirectURI() string {
	return fmt.Sprintf("http://localhost:%d%s", m.callbackPort, fronteggCallbackPath)
}

// realm resolves a request's realm name ("", "prod" or "stage") to its config.
func (m *fronteggManager) realm(name string) (config.FronteggRealm, error) {
	if name == "" {
		name = "prod"
	}
	realm, ok := m.realms[name]
	if !ok {
		names := make([]string, 0, len(m.realms))
		for n := range m.realms {
			names = append(names, n)
		}
		return config.FronteggRealm{}, fmt.Errorf("unknown realm %q, known: %s", name, strings.Join(names, ", "))
	}
	return realm, nil
}

// warnFronteggFilePermissions logs a WARNING for each token file that exists
// with permissions wider than 0600. It never fixes the mode itself — the
// files may be intentionally shared, so the warning is advisory only.
func warnFronteggFilePermissions(accessPath, refreshPath string) {
	for _, path := range []string{accessPath, refreshPath} {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if info.Mode().Perm()&0o077 != 0 {
			log.Printf("WARNING: %s has mode %04o, wider than the expected 0600", path, info.Mode().Perm())
		}
	}
}

// writeTokenFile writes a token file at mode 0600. os.WriteFile applies its
// mode only when it creates the file, so an existing file keeps its old mode;
// the chmod comes first so the token is never written to a wider file. A
// crash mid-write means logging in again, which is accepted.
func writeTokenFile(path string, data []byte) error {
	if err := os.Chmod(path, 0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// randomURLString returns n random bytes base64url-encoded without padding.
func randomURLString(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// pkceChallenge returns the S256 code challenge for verifier.
func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// fronteggAuthorizeURL builds the exact authorize URL the browser is sent to.
func fronteggAuthorizeURL(realm config.FronteggRealm, redirectURI, challenge, state string) string {
	return fmt.Sprintf("%s/oauth/authorize?response_type=code&client_id=%s&redirect_uri=%s&scope=openid%%20profile%%20email%%20offline_access&code_challenge=%s&code_challenge_method=S256&state=%s",
		realm.BaseURL, realm.ClientID, url.QueryEscape(redirectURI), challenge, state)
}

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
		if r.Method != http.MethodGet || r.URL.Path != fronteggCallbackPath {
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

// fronteggTokens is the token endpoint's success payload.
type fronteggTokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
}

// tokenRequest POSTs a form to {baseURL}/oauth/token and decodes the JSON
// body. Non-200 responses come back as *idpError.
func (m *fronteggManager) tokenRequest(baseURL string, form url.Values) (*fronteggTokens, error) {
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
	return &fronteggTokens{
		AccessToken:  parsed.AccessToken,
		RefreshToken: parsed.RefreshToken,
		ExpiresIn:    parsed.ExpiresIn,
	}, nil
}

// saveTokens persists a fresh token pair: the refresh token file first (the
// rotate-on-use token must hit disk before the access token is ever trusted),
// then the access token file that existing readers consume.
func (m *fronteggManager) saveTokens(tokens *fronteggTokens) error {
	if tokens.RefreshToken == "" {
		return errors.New("token response has no refresh_token; offline_access was not granted")
	}
	if err := m.writeFile(m.refreshPath, []byte(tokens.RefreshToken+"\n")); err != nil {
		return err
	}
	return m.writeFile(m.accessPath, []byte(tokens.AccessToken+"\n"))
}

// lockTokens takes the in-process mutex, then the ~/.frontegg-refresh.lock
// flock, which together guard the token files. The returned func releases
// both. Every writer of the token files takes it: refresh and the save step of
// a login. The lock is never held while waiting for the browser.
func (m *fronteggManager) lockTokens() (func(), error) {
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
func (m *fronteggManager) persistLogin(tokens *fronteggTokens) error {
	unlock, err := m.lockTokens()
	if err != nil {
		return err
	}
	defer unlock()
	return m.saveTokens(tokens)
}

// readRefreshToken returns the stored refresh token, or "" when the file is
// missing or empty.
func (m *fronteggManager) readRefreshToken() (string, error) {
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
func (m *fronteggManager) storedAccessExpiry() (time.Time, error) {
	data, err := os.ReadFile(m.accessPath)
	if err != nil {
		return time.Time{}, err
	}
	token, err := extractFronteggToken(string(data))
	if err != nil {
		return time.Time{}, err
	}
	exp, err := jwtExp(token)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(exp, 0), nil
}

// login runs the full authorization-code + PKCE flow against realm: it opens
// the user's browser at the authorize URL, waits for the callback on the
// manager's callback port, exchanges the code and persists both tokens. The listener
// starts before the browser opens so no code can be missed. If the browser
// can't be opened the URL is written to the GoApp log — never to any response
// — and onBrowserFailed is invoked; the listener keeps waiting anyway because
// the user can still open the logged URL by hand.
func (m *fronteggManager) login(realm config.FronteggRealm, onBrowserFailed func()) (time.Time, error) {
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

	authURL := fronteggAuthorizeURL(realm, m.redirectURI(), pkceChallenge(verifier), state)
	if err := m.openBrowser(authURL); err != nil {
		log.Printf("ERROR: frontegg: could not open a browser (%v); sign in manually at %s", err, authURL)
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

// refreshOutcome is what a refresh attempt concluded with, mapped directly
// onto the response's status/validUntil/message fields.
type refreshOutcome struct {
	status     string
	validUntil time.Time
	message    string
}

// refresh rotates the tokens on demand. It serializes with every other
// refresher through the in-process mutex and the ~/.frontegg-refresh.lock
// flock, then re-reads the refresh file inside the lock so a token another
// process just rotated is reused instead of refreshed again. A 400, 401 or 403 means
// the refresh token is dead and yields login_needed with a single IdP call;
// network errors and 5xx are retried on the backoff schedule.
func (m *fronteggManager) refresh(realm config.FronteggRealm) refreshOutcome {
	outside, err := m.readRefreshToken()
	if err != nil {
		return refreshOutcome{status: "error", message: "cannot read the refresh token file: " + err.Error()}
	}
	if outside == "" {
		return refreshOutcome{status: "login_needed", message: "run the frontegg-init action at the Mac"}
	}

	unlock, err := m.lockTokens()
	if err != nil {
		return refreshOutcome{status: "error", message: err.Error()}
	}
	defer unlock()

	// Inside the lock: the refresh file may have been rotated by another
	// process (or goroutine) while we waited. If the on-disk token is fresh
	// enough, its access token is the result to return — no IdP call needed.
	inside, err := m.readRefreshToken()
	if err != nil {
		return refreshOutcome{status: "error", message: "cannot read the refresh token file: " + err.Error()}
	}
	if inside == "" {
		return refreshOutcome{status: "login_needed", message: "run the frontegg-init action at the Mac"}
	}
	refreshToken := outside
	if inside != outside {
		refreshToken = inside
		if exp, err := m.storedAccessExpiry(); err == nil && exp.After(m.now()) {
			return refreshOutcome{status: "refreshed", validUntil: exp}
		}
	} else if exp, err := m.storedAccessExpiry(); err == nil && exp.After(m.now()) &&
		m.now().Before(m.lastRefresh.Add(fronteggRecentRefresh)) {
		// This process refreshed moments ago; the stored pair is still good.
		return refreshOutcome{status: "refreshed", validUntil: exp}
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
				return refreshOutcome{status: "error", message: "token response has no refresh_token; offline_access was not granted"}
			}
			if err := m.saveTokens(tokens); err != nil {
				return refreshOutcome{status: "error", message: "cannot persist the refreshed tokens: " + err.Error()}
			}
			m.lastRefresh = m.now()
			exp, err := jwtExp(tokens.AccessToken)
			if err != nil {
				return refreshOutcome{status: "error", message: err.Error()}
			}
			return refreshOutcome{status: "refreshed", validUntil: time.Unix(exp, 0)}
		}
		var ie *idpError
		if errors.As(err, &ie) && (ie.status == http.StatusBadRequest || ie.status == http.StatusUnauthorized || ie.status == http.StatusForbidden) {
			return refreshOutcome{status: "login_needed", message: "run the frontegg-init action at the Mac"}
		}
		lastErr = err
		if attempt < m.attempts-1 {
			wait := fronteggRefreshBackoff[len(fronteggRefreshBackoff)-1]
			if attempt < len(fronteggRefreshBackoff) {
				wait = fronteggRefreshBackoff[attempt]
			}
			m.sleep(wait)
		}
	}
	return refreshOutcome{status: "error", message: "refresh failed: " + lastErr.Error()}
}

// statusReport is the read-only snapshot the status action answers with. It
// never calls the IdP.
type statusReport struct {
	status         string
	validUntil     time.Time
	refreshFileAge time.Duration
}

func (m *fronteggManager) status() statusReport {
	var rep statusReport
	if info, err := os.Stat(m.refreshPath); err == nil {
		rep.refreshFileAge = m.now().Sub(info.ModTime()).Round(time.Second)
	}
	exp, err := m.storedAccessExpiry()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		rep.status = "missing"
	case err != nil:
		rep.status = "missing"
		log.Printf("ERROR: frontegg status: %v", err)
	case exp.After(m.now()):
		rep.status = "valid"
		rep.validUntil = exp
	default:
		rep.status = "expired"
		rep.validUntil = exp
	}
	return rep
}
