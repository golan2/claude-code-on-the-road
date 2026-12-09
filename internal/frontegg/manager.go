// Package frontegg owns the Frontegg OAuth login and refresh flows and the
// ~/.frontegg / ~/.frontegg-refresh token files, behind the frontegg-init,
// frontegg-refresh and frontegg-status actions. All paths and side effects
// are injectable so tests never touch the real home directory, a real
// browser or the real IdP.
package frontegg

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/applog"
	"github.com/golan2/claude-code-on-the-road/internal/config"
)

const (
	// callbackPort is the local port the sign-in callback listens on. The
	// Frontegg OAuth client is registered with
	// http://localhost:8080/auth/callback. Tests use a random port instead.
	callbackPort = 8080
	callbackPath = "/auth/callback"
	// LoginTimeout bounds how long an init waits for the browser to deliver
	// the authorization code to the local callback listener.
	LoginTimeout = 5 * time.Minute
	// httpTimeout bounds every call to the IdP.
	httpTimeout = 30 * time.Second
	// recentRefresh is how long a refresh just done by this process counts as
	// "fresh": a second refresh arriving inside it reuses the stored tokens
	// instead of calling the IdP again. Together with the refresh-file
	// re-read under the flock this is what keeps concurrent refreshers from
	// each burning an IdP call.
	recentRefresh = 30 * time.Second
)

// refreshBackoff is the wait before each retry after a transient (network or
// 5xx) refresh failure: 30s, 60s, 120s, 120s. The last value repeats if
// refreshAttempts is ever configured higher than the schedule.
var refreshBackoff = []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 120 * time.Second}

// Manager owns the Frontegg OAuth login and refresh flows and the
// ~/.frontegg / ~/.frontegg-refresh files. All paths and side effects are
// injectable so tests never touch the real home directory, a real browser or
// the real IdP.
type Manager struct {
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
	logf         applog.Logf
}

// log sends a line to the configured logger, dropping it when the manager has
// none (tests build the struct by hand without one).
func (m *Manager) log(format string, args ...any) {
	if m.logf != nil {
		m.logf(format, args...)
	}
}

// DefaultPaths returns the conventional token file locations in the user's
// home directory.
func DefaultPaths() (access, refresh, lock string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", "", err
	}
	return filepath.Join(home, ".frontegg"),
		filepath.Join(home, ".frontegg-refresh"),
		filepath.Join(home, ".frontegg-refresh.lock"), nil
}

// New builds the production manager from config: the prod and stage realms,
// ~/.frontegg* file paths, a 30-second HTTP client and the macOS "open"
// command as the browser launcher. It returns nil when the frontegg config
// section is absent or the home directory can't be found. logf may be nil.
func New(cfg *config.Config, logf applog.Logf) *Manager {
	if cfg.Frontegg == nil {
		return nil
	}
	access, refresh, lock, err := DefaultPaths()
	if err != nil {
		if logf != nil {
			logf("ERROR: frontegg: %v", err)
		}
		return nil
	}
	realms := map[string]config.FronteggRealm{"prod": cfg.Frontegg.Prod}
	if cfg.Frontegg.Stage.BaseURL != "" {
		realms["stage"] = cfg.Frontegg.Stage
	}
	return &Manager{
		realms:       realms,
		attempts:     cfg.Frontegg.RefreshAttempts,
		accessPath:   access,
		refreshPath:  refresh,
		lockPath:     lock,
		client:       &http.Client{Timeout: httpTimeout},
		openBrowser:  func(u string) error { return exec.Command("open", u).Run() },
		sleep:        time.Sleep,
		writeFile:    writeTokenFile,
		now:          time.Now,
		loginTimeout: LoginTimeout,
		callbackPort: callbackPort,
		logf:         logf,
	}
}

// redirectURI is the OAuth redirect for this manager's callback listener.
func (m *Manager) redirectURI() string {
	return fmt.Sprintf("http://localhost:%d%s", m.callbackPort, callbackPath)
}

// realm resolves a request's realm name ("", "prod" or "stage") to its config.
func (m *Manager) realm(name string) (config.FronteggRealm, error) {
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

// WarnFilePermissions logs a WARNING for each token file that exists with
// permissions wider than 0600. It never fixes the mode itself — the files may
// be intentionally shared, so the warning is advisory only. logf may be nil.
func WarnFilePermissions(accessPath, refreshPath string, logf applog.Logf) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	for _, path := range []string{accessPath, refreshPath} {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		if info.Mode().Perm()&0o077 != 0 {
			logf("WARNING: %s has mode %04o, wider than the expected 0600", path, info.Mode().Perm())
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

// authorizeURL builds the exact authorize URL the browser is sent to.
func authorizeURL(realm config.FronteggRealm, redirectURI, challenge, state string) string {
	return fmt.Sprintf("%s/oauth/authorize?response_type=code&client_id=%s&redirect_uri=%s&scope=openid%%20profile%%20email%%20offline_access&code_challenge=%s&code_challenge_method=S256&state=%s",
		realm.BaseURL, realm.ClientID, url.QueryEscape(redirectURI), challenge, state)
}
