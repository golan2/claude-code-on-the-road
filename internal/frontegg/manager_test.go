package frontegg

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golan2/claude-code-on-the-road/internal/actions"
	"github.com/golan2/claude-code-on-the-road/internal/config"
	"github.com/golan2/claude-code-on-the-road/internal/protocol"
	"github.com/golan2/claude-code-on-the-road/internal/response"
)

// testJWT builds an unsigned JWT whose payload carries the given exp.
func testJWT(exp int64) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(fmt.Sprintf(`{"exp":%d}`, exp))) + ".sig"
}

// freeTestPort returns a free local TCP port that is never 8080, the production
// callback port, so a test can bind its callback listener while a live GoApp
// login is using 8080.
func freeTestPort(t *testing.T) int {
	t.Helper()
	for {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		if port != callbackPort {
			return port
		}
	}
}

// testManager returns a manager whose files live in a temp dir and whose IdP
// is the given httptest server's URL. Real sleeps and browser launches are
// replaced by the caller.
func testManager(t *testing.T, baseURL string) *Manager {
	t.Helper()
	dir := t.TempDir()
	return &Manager{
		callbackPort: freeTestPort(t),
		realms:       map[string]config.FronteggRealm{"prod": {BaseURL: baseURL, ClientID: "test-client"}},
		attempts:     5,
		accessPath:   filepath.Join(dir, ".frontegg"),
		refreshPath:  filepath.Join(dir, ".frontegg-refresh"),
		lockPath:     filepath.Join(dir, ".frontegg-refresh.lock"),
		client:       &http.Client{Timeout: 5 * time.Second},
		openBrowser:  func(string) error { return nil },
		sleep:        func(time.Duration) {},
		writeFile:    writeTokenFile,
		now:          time.Now,
		loginTimeout: 30 * time.Second,
	}
}

// dispatchActionRequest runs one NNNNN_action_request.json through a registry
// carrying only this package's actions and writes the response file, standing
// in for the poller's processActionRequest.
func dispatchActionRequest(mgr *Manager, folder, ordinal, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var resp actions.Response
	req, err := actions.ParseRequest(data)
	if err != nil {
		resp = actions.Response{Status: "error", Message: err.Error()}
	} else {
		registry := actions.NewRegistry()
		Register(registry, &config.Config{}, mgr)
		resp = registry.Dispatch(context.Background(), actions.Env{Folder: folder, Ordinal: ordinal, RequestPath: path}, req)
	}
	return response.NewWriter(nil).Write(protocol.ActionResponsePathFor(path), &resp)
}

// processActionRequest is dispatchActionRequest for the test goroutine itself.
func processActionRequest(t *testing.T, mgr *Manager, folder, ordinal, path string) {
	t.Helper()
	if err := dispatchActionRequest(mgr, folder, ordinal, path); err != nil {
		t.Fatal(err)
	}
}

// idpStub serves POST /oauth/token, counts calls and returns the queued
// responses in order (repeating the last one).
type idpStub struct {
	calls     atomic.Int32
	mu        sync.Mutex
	responses []idpStubResponse
	grantSeen []string
}

type idpStubResponse struct {
	status int
	body   string
}

func (s *idpStub) handler(w http.ResponseWriter, r *http.Request) {
	s.calls.Add(1)
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.grantSeen = append(s.grantSeen, string(body))
	idx := int(s.calls.Load()) - 1
	if idx >= len(s.responses) {
		idx = len(s.responses) - 1
	}
	resp := s.responses[idx]
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.status)
	fmt.Fprint(w, resp.body)
}

func okTokenBody(t *testing.T, refreshToken string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"access_token":  testJWT(time.Now().Add(8 * time.Hour).Unix()),
		"refresh_token": refreshToken,
		"expires_in":    28800,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestJwtExp(t *testing.T) {
	t.Run("when_jwt_has_exp_then_parsed", func(t *testing.T) {
		exp, err := jwtExp(testJWT(1_700_000_000))
		if err != nil || exp != 1_700_000_000 {
			t.Fatalf("exp = %d, err = %v", exp, err)
		}
	})
	t.Run("when_malformed_then_error", func(t *testing.T) {
		for _, in := range []string{"garbage", "a.b", "a.b.c.d", "x.!!!.y", "x." + base64.RawURLEncoding.EncodeToString([]byte("not json")) + ".y"} {
			if _, err := jwtExp(in); err == nil {
				t.Errorf("jwtExp(%q) succeeded", in)
			}
		}
	})
	t.Run("when_exp_missing_then_error", func(t *testing.T) {
		enc := base64.RawURLEncoding.EncodeToString
		token := enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(`{"sub":"me"}`)) + ".sig"
		if _, err := jwtExp(token); err == nil || !strings.Contains(err.Error(), "exp") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestWriteTokenFile(t *testing.T) {
	t.Run("when_target_was_0644_then_result_is_0600", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ".frontegg")
		if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := writeTokenFile(path, []byte("new\n")); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %04o", info.Mode().Perm())
		}
		data, _ := os.ReadFile(path)
		if string(data) != "new\n" {
			t.Fatalf("content = %q", data)
		}
	})

	t.Run("when_target_missing_then_created_at_0600", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ".frontegg-refresh")
		if err := writeTokenFile(path, []byte("r\n")); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %04o", info.Mode().Perm())
		}
	})
}

func TestSaveTokensOrder(t *testing.T) {
	t.Run("when_second_write_fails_then_refresh_file_written_first", func(t *testing.T) {
		mgr := testManager(t, "http://unused")
		var order []string
		mgr.writeFile = func(path string, data []byte) error {
			order = append(order, filepath.Base(path))
			if len(order) == 2 {
				return fmt.Errorf("disk full")
			}
			return writeTokenFile(path, data)
		}
		err := mgr.saveTokens(&tokens{AccessToken: "a", RefreshToken: "r"})
		if err == nil {
			t.Fatal("want error")
		}
		if len(order) != 2 || order[0] != ".frontegg-refresh" || order[1] != ".frontegg" {
			t.Fatalf("write order = %v", order)
		}
		data, rerr := os.ReadFile(mgr.refreshPath)
		if rerr != nil || string(data) != "r\n" {
			t.Fatalf("refresh file = %q, err = %v", data, rerr)
		}
	})
}

func TestFronteggRefresh(t *testing.T) {
	realm := config.FronteggRealm{BaseURL: "", ClientID: "test-client"} // BaseURL patched per test

	writeRefresh := func(t *testing.T, mgr *Manager, token string) {
		t.Helper()
		if err := writeTokenFile(mgr.refreshPath, []byte(token+"\n")); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("when_refresh_rotates_then_new_refresh_token_persisted", func(t *testing.T) {
		stub := &idpStub{responses: []idpStubResponse{{200, okTokenBody(t, "rotated-refresh")}}}
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		defer srv.Close()
		mgr := testManager(t, srv.URL)
		realm.BaseURL = srv.URL
		writeRefresh(t, mgr, "old-refresh")

		out := mgr.Refresh(realm)
		if out.Status != "refreshed" {
			t.Fatalf("outcome = %+v", out)
		}
		data, err := os.ReadFile(mgr.refreshPath)
		if err != nil || strings.TrimSpace(string(data)) != "rotated-refresh" {
			t.Fatalf("refresh file = %q, err = %v", data, err)
		}
		access, err := os.ReadFile(mgr.accessPath)
		if err != nil || !strings.HasPrefix(string(access), "eyJ") {
			t.Fatalf("access file = %q, err = %v", access, err)
		}
	})

	for _, code := range []int{400, 401, 403} {
		t.Run(fmt.Sprintf("when_idp_returns_%d_then_login_needed_with_one_call", code), func(t *testing.T) {
			stub := &idpStub{responses: []idpStubResponse{{code, `{"error":"invalid_grant","error_description":"refresh token expired"}`}}}
			srv := httptest.NewServer(http.HandlerFunc(stub.handler))
			defer srv.Close()
			mgr := testManager(t, srv.URL)
			realm.BaseURL = srv.URL
			writeRefresh(t, mgr, "dead-refresh")

			out := mgr.Refresh(realm)
			if out.Status != "login_needed" || !strings.Contains(out.Message, "init") {
				t.Fatalf("outcome = %+v", out)
			}
			if stub.calls.Load() != 1 {
				t.Fatalf("IdP calls = %d", stub.calls.Load())
			}
		})
	}

	t.Run("when_idp_returns_403_then_no_retry_delay_and_refresh_lock_is_free_after", func(t *testing.T) {
		stub := &idpStub{responses: []idpStubResponse{{403, `{"error":"forbidden"}`}}}
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		defer srv.Close()
		mgr := testManager(t, srv.URL)
		realm.BaseURL = srv.URL
		writeRefresh(t, mgr, "refused-refresh")
		var delays []time.Duration
		mgr.sleep = func(d time.Duration) { delays = append(delays, d) }

		out := mgr.Refresh(realm)
		if out.Status != "login_needed" {
			t.Fatalf("outcome = %+v", out)
		}
		if stub.calls.Load() != 1 {
			t.Fatalf("IdP calls = %d, want 1", stub.calls.Load())
		}
		if len(delays) != 0 {
			t.Fatalf("refresh slept %v before giving up; a 403 must not wait", delays)
		}
		// refresh has returned, so the lock must be free: taking it must not
		// block. A leaked lock would hang here, so the check runs with a timeout.
		taken := make(chan struct{})
		go func() {
			if unlock, err := mgr.lockTokens(); err == nil {
				unlock()
			}
			close(taken)
		}()
		select {
		case <-taken:
		case <-time.After(time.Second):
			t.Fatal("refresh lock still held after a 403")
		}
	})

	t.Run("when_idp_returns_429_then_retries_with_backoff", func(t *testing.T) {
		stub := &idpStub{responses: []idpStubResponse{{429, `{"error":"slow_down"}`}, {200, okTokenBody(t, "after-429")}}}
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		defer srv.Close()
		mgr := testManager(t, srv.URL)
		realm.BaseURL = srv.URL
		writeRefresh(t, mgr, "throttled-refresh")
		var delays []time.Duration
		mgr.sleep = func(d time.Duration) { delays = append(delays, d) }

		out := mgr.Refresh(realm)
		if out.Status != "refreshed" {
			t.Fatalf("outcome = %+v", out)
		}
		if stub.calls.Load() != 2 {
			t.Fatalf("IdP calls = %d, want 2", stub.calls.Load())
		}
		if len(delays) != 1 || delays[0] != refreshBackoff[0] {
			t.Fatalf("delays = %v, want [%v]", delays, refreshBackoff[0])
		}
	})

	t.Run("when_5xx_then_retries_and_succeeds", func(t *testing.T) {
		stub := &idpStub{responses: []idpStubResponse{{500, `{"error":"server_error"}`}, {502, `{}`}, {200, okTokenBody(t, "new-refresh")}}}
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		defer srv.Close()
		mgr := testManager(t, srv.URL)
		realm.BaseURL = srv.URL
		writeRefresh(t, mgr, "old-refresh")
		var sleeps []time.Duration
		mgr.sleep = func(d time.Duration) { sleeps = append(sleeps, d) }

		out := mgr.Refresh(realm)
		if out.Status != "refreshed" {
			t.Fatalf("outcome = %+v", out)
		}
		if stub.calls.Load() != 3 {
			t.Fatalf("IdP calls = %d", stub.calls.Load())
		}
		if len(sleeps) != 2 || sleeps[0] != 30*time.Second || sleeps[1] != 60*time.Second {
			t.Fatalf("sleeps = %v", sleeps)
		}
	})

	t.Run("when_5xx_persists_then_error", func(t *testing.T) {
		stub := &idpStub{responses: []idpStubResponse{{503, `{"error":"unavailable"}`}}}
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		defer srv.Close()
		mgr := testManager(t, srv.URL)
		realm.BaseURL = srv.URL
		mgr.attempts = 2
		writeRefresh(t, mgr, "old-refresh")
		var sleeps int
		mgr.sleep = func(time.Duration) { sleeps++ }

		out := mgr.Refresh(realm)
		if out.Status != "error" {
			t.Fatalf("outcome = %+v", out)
		}
		if stub.calls.Load() != 2 || sleeps != 1 {
			t.Fatalf("calls = %d, sleeps = %d", stub.calls.Load(), sleeps)
		}
	})

	t.Run("when_two_concurrent_refreshes_then_one_idp_call", func(t *testing.T) {
		stub := &idpStub{responses: []idpStubResponse{{200, okTokenBody(t, "rotated")}}}
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		defer srv.Close()
		mgr := testManager(t, srv.URL)
		realm.BaseURL = srv.URL
		writeRefresh(t, mgr, "old-refresh")

		var wg sync.WaitGroup
		outs := make([]RefreshOutcome, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				outs[i] = mgr.Refresh(realm)
			}(i)
		}
		wg.Wait()
		if stub.calls.Load() != 1 {
			t.Fatalf("IdP calls = %d", stub.calls.Load())
		}
		for i, out := range outs {
			if out.Status != "refreshed" {
				t.Fatalf("outcome %d = %+v", i, out)
			}
		}
	})

	t.Run("when_refresh_file_missing_then_login_needed", func(t *testing.T) {
		mgr := testManager(t, "http://unused")
		out := mgr.Refresh(realm)
		if out.Status != "login_needed" {
			t.Fatalf("outcome = %+v", out)
		}
	})
}

func TestListenForAuthCallback(t *testing.T) {
	t.Run("when_wrong_state_then_400_and_keeps_waiting", func(t *testing.T) {
		port := freeTestPort(t)
		base := fmt.Sprintf("http://127.0.0.1:%d", port)
		ch, closeFn, err := listenForAuthCallback("the-right-state", port, 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer closeFn()

		resp, err := http.Get(base + "/auth/callback?state=wrong&code=abc")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("wrong state status = %d", resp.StatusCode)
		}

		resp, err = http.Get(base + "/other")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("other path status = %d", resp.StatusCode)
		}

		resp, err = http.Get(base + "/auth/callback?state=the-right-state&code=abc")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("right state status = %d", resp.StatusCode)
		}

		select {
		case res := <-ch:
			if res.err != nil || res.code != "abc" {
				t.Fatalf("result = %+v", res)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no callback result")
		}
	})
}

// waitForAuthURL polls until the fake browser has been handed the authorize URL.
func waitForAuthURL(t *testing.T, got *string, mu *sync.Mutex) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		u := *got
		mu.Unlock()
		if u != "" {
			return u
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("browser was never asked to open the authorize URL")
	return ""
}

// completeLogin drives the real callback listener the way a browser would. The
// port comes from the authorize URL's redirect_uri, so it is the test's port.
func completeLogin(t *testing.T, authURL, code string) {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := url.Parse(u.Query().Get("redirect_uri"))
	if err != nil {
		t.Fatal(err)
	}
	state := u.Query().Get("state")
	callback := "http://127.0.0.1:" + redirect.Port() + "/auth/callback?state=" + url.QueryEscape(state) + "&code=" + url.QueryEscape(code)
	resp, err := http.Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("callback status = %d", resp.StatusCode)
	}
}

// writeFronteggActionFile allows stale-request tests to control pickup age
// without touching the watch folder or any production token files.
func writeFronteggActionFile(t *testing.T, folder, ordinal, body string, age time.Duration) string {
	t.Helper()
	path := filepath.Join(folder, ordinal+"_action_request.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if age > 0 {
		past := time.Now().Add(-age)
		if err := os.Chtimes(path, past, past); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// fronteggActionTestResponse decodes the wire envelope with a typed result so
// tests verify metadata stays nested rather than leaking into the envelope.
type fronteggActionTestResponse struct {
	Action  string `json:"action"`
	Status  string `json:"status"`
	Message string `json:"message"`

	Result *actionResult `json:"result"`
}

// readFronteggActionResponse reads the action response bytes as well as its
// metadata so callers can check that secrets never reach the wire.
func readFronteggActionResponse(t *testing.T, requestPath string) (fronteggActionTestResponse, []byte) {
	t.Helper()
	respPath := strings.Replace(requestPath, "_request.json", "_response.json", 1)
	data, err := os.ReadFile(respPath)
	if err != nil {
		t.Fatal(err)
	}
	var resp fronteggActionTestResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"eyJ", `"access_token"`, `"refresh_token"`, `"state"`, `"code"`, "/oauth/authorize", "authcode", "first-refresh", "manual-refresh", "rotated"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("action response contains secret material %q: %s", secret, data)
		}
	}
	return resp, data
}

// TestActionRunner_FronteggInit preserves the browser-login behavior through
// the action protocol, including stale requests and concurrent login refusal.
func TestActionRunner_FronteggInit(t *testing.T) {
	t.Run("when_login_completes_then_signed_in_response", func(t *testing.T) {
		stub := &idpStub{responses: []idpStubResponse{{200, okTokenBody(t, "first-refresh")}}}
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		defer srv.Close()
		mgr := testManager(t, srv.URL)

		var mu sync.Mutex
		var authURL string
		mgr.openBrowser = func(u string) error {
			mu.Lock()
			authURL = u
			mu.Unlock()
			return nil
		}

		folder := t.TempDir()
		path := writeFronteggActionFile(t, folder, "00007", `{"action":"frontegg-init","brief":"sign in"}`, 0)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = dispatchActionRequest(mgr, folder, "00007", path)
		}()

		u := waitForAuthURL(t, &authURL, &mu)
		if !strings.HasPrefix(u, srv.URL+"/oauth/authorize?") || !strings.Contains(u, "code_challenge=") || !strings.Contains(u, "offline_access") {
			t.Fatalf("authorize URL = %q", u)
		}
		completeLogin(t, u, "authcode")
		<-done

		resp, raw := readFronteggActionResponse(t, path)
		if resp.Status != "signed_in" || resp.Result == nil || resp.Result.ValidUntil == "" {
			t.Fatalf("response = %+v", resp)
		}
		if strings.Contains(string(raw), "eyJ") {
			t.Fatalf("response contains a JWT: %s", raw)
		}
		if len(stub.grantSeen) != 1 || !strings.Contains(string(stub.grantSeen[0]), "grant_type=authorization_code") ||
			!strings.Contains(string(stub.grantSeen[0]), "code_verifier=") {
			t.Fatalf("token calls = %v", stub.grantSeen)
		}
	})

	t.Run("when_second_init_while_one_runs_then_login_already_in_progress", func(t *testing.T) {
		stub := &idpStub{responses: []idpStubResponse{{200, okTokenBody(t, "r")}}}
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		defer srv.Close()
		mgr := testManager(t, srv.URL)

		var mu sync.Mutex
		var authURL string
		mgr.openBrowser = func(u string) error {
			mu.Lock()
			authURL = u
			mu.Unlock()
			return nil
		}

		folder := t.TempDir()
		first := writeFronteggActionFile(t, folder, "00001", `{"action":"frontegg-init","brief":"sign in"}`, 0)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = dispatchActionRequest(mgr, folder, "00001", first)
		}()
		u := waitForAuthURL(t, &authURL, &mu)

		second := writeFronteggActionFile(t, folder, "00002", `{"action":"frontegg-init","brief":"sign in"}`, 0)
		processActionRequest(t, mgr, folder, "00002", second)
		resp, _ := readFronteggActionResponse(t, second)
		if resp.Status != "error" || resp.Message != "login already in progress" {
			t.Fatalf("response = %+v", resp)
		}

		completeLogin(t, u, "authcode")
		<-done
	})

	t.Run("when_request_older_than_10_minutes_then_refused_without_browser", func(t *testing.T) {
		mgr := testManager(t, "http://unused")
		browserCalled := false
		mgr.openBrowser = func(string) error { browserCalled = true; return nil }

		folder := t.TempDir()
		path := writeFronteggActionFile(t, folder, "00003", `{"action":"frontegg-init","brief":"sign in"}`, 15*time.Minute)
		processActionRequest(t, mgr, folder, "00003", path)
		resp, _ := readFronteggActionResponse(t, path)
		if resp.Status != "error" || !strings.Contains(resp.Message, "10 minutes") {
			t.Fatalf("response = %+v", resp)
		}
		if browserCalled {
			t.Fatal("browser was opened for a stale init")
		}
	})

	t.Run("when_browser_fails_to_open_then_response_points_at_log", func(t *testing.T) {
		mgr := testManager(t, "http://unused")
		mgr.loginTimeout = 100 * time.Millisecond
		mgr.openBrowser = func(string) error { return fmt.Errorf("no browser") }

		folder := t.TempDir()
		path := writeFronteggActionFile(t, folder, "00004", `{"action":"frontegg-init","brief":"sign in"}`, 0)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = dispatchActionRequest(mgr, folder, "00004", path)
		}()
		// The callback listener keeps waiting even with no browser (the user
		// could still open the logged URL by hand); the short loginTimeout
		// ends it here.
		<-done
		resp, raw := readFronteggActionResponse(t, path)
		if resp.Status != "error" || !strings.Contains(resp.Message, "browser did not open") {
			t.Fatalf("response = %+v", resp)
		}
		if strings.Contains(string(raw), "http") || strings.Contains(string(raw), "eyJ") {
			t.Fatalf("response leaks URL or token: %s", raw)
		}
	})

	t.Run("when_browser_fails_but_manual_sign_in_completes_then_signed_in", func(t *testing.T) {
		stub := &idpStub{responses: []idpStubResponse{{200, okTokenBody(t, "manual-refresh")}}}
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		defer srv.Close()
		mgr := testManager(t, srv.URL)

		var mu sync.Mutex
		var authURL string
		mgr.openBrowser = func(u string) error {
			mu.Lock()
			authURL = u
			mu.Unlock()
			return fmt.Errorf("no browser")
		}

		folder := t.TempDir()
		path := writeFronteggActionFile(t, folder, "00005", `{"action":"frontegg-init","brief":"sign in"}`, 0)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = dispatchActionRequest(mgr, folder, "00005", path)
		}()

		// The browser never opened, so the user signs in by hand with the
		// URL from the log. The callback arrives and the login succeeds.
		u := waitForAuthURL(t, &authURL, &mu)
		completeLogin(t, u, "authcode")
		<-done

		resp, raw := readFronteggActionResponse(t, path)
		if resp.Status != "signed_in" || resp.Result == nil || resp.Result.ValidUntil == "" || resp.Message != "" {
			t.Fatalf("response = %+v, want signed_in with no message", resp)
		}
		if strings.Contains(string(raw), "browser") {
			t.Fatalf("successful sign-in mentions the browser: %s", raw)
		}
	})
}

// tokensFor returns a token pair whose access token is a valid-looking JWT.
func tokensFor(refresh string) *tokens {
	return &tokens{AccessToken: testJWT(time.Now().Add(time.Hour).Unix()), RefreshToken: refresh}
}

// assertBlocked fails the test if a login save finishes while the lock it
// needs is still held by someone else.
func assertBlocked(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("login save finished while the token lock was held (err %v)", err)
	case <-time.After(150 * time.Millisecond):
	}
}

// TestPersistLoginLocking uses no browser, port or IdP: persistLogin is the
// save step of a login, and it must wait for the same locks refresh holds.
func TestPersistLoginLocking(t *testing.T) {
	t.Run("when_this_process_holds_the_token_lock_then_login_save_waits", func(t *testing.T) {
		mgr := testManager(t, "http://unused")
		unlock, err := mgr.lockTokens()
		if err != nil {
			t.Fatal(err)
		}
		tokens := tokensFor("login-refresh")
		done := make(chan error, 1)
		go func() { done <- mgr.persistLogin(tokens) }()

		assertBlocked(t, done)
		if _, err := os.Stat(mgr.refreshPath); err == nil {
			t.Fatal("refresh file was written while the lock was held")
		}
		unlock()

		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got, _ := mgr.readRefreshToken(); got != "login-refresh" {
			t.Errorf("refresh file = %q, want login-refresh", got)
		}
		if got, _ := os.ReadFile(mgr.accessPath); strings.TrimSpace(string(got)) != tokens.AccessToken {
			t.Error("access file does not hold the login's access token")
		}
	})

	t.Run("when_another_process_holds_the_lock_file_then_login_save_waits", func(t *testing.T) {
		// A second manager on the same files has its own in-process mutex, so
		// only the flock can make it wait. That is the cross-process case.
		mgr := testManager(t, "http://unused")
		other := &Manager{
			accessPath:  mgr.accessPath,
			refreshPath: mgr.refreshPath,
			lockPath:    mgr.lockPath,
			writeFile:   writeTokenFile,
		}
		unlock, err := mgr.lockTokens()
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- other.persistLogin(tokensFor("other-process")) }()

		assertBlocked(t, done)
		unlock()

		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got, _ := mgr.readRefreshToken(); got != "other-process" {
			t.Errorf("refresh file = %q, want other-process", got)
		}
	})
}

// TestActionRunner_FronteggStatus checks local-only metadata and strict
// arguments through the same response files PC reads.
func TestActionRunner_FronteggStatus(t *testing.T) {
	t.Run("when_status_then_no_idp_calls", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
		defer srv.Close()
		mgr := testManager(t, srv.URL)

		folder := t.TempDir()
		path := writeFronteggActionFile(t, folder, "00005", `{"action":"frontegg-status","brief":"inspect tokens"}`, 0)
		processActionRequest(t, mgr, folder, "00005", path)
		resp, _ := readFronteggActionResponse(t, path)
		if resp.Status != "missing" || resp.Result != nil {
			t.Fatalf("response = %+v", resp)
		}
		if calls.Load() != 0 {
			t.Fatalf("IdP calls = %d", calls.Load())
		}
	})

	t.Run("when_token_expired_then_expired_with_valid_until", func(t *testing.T) {
		mgr := testManager(t, "http://unused")
		if err := writeTokenFile(mgr.accessPath, []byte(testJWT(time.Now().Add(-time.Hour).Unix())+"\n")); err != nil {
			t.Fatal(err)
		}
		folder := t.TempDir()
		path := writeFronteggActionFile(t, folder, "00009", `{"action":"frontegg-status","brief":"inspect tokens"}`, 0)
		processActionRequest(t, mgr, folder, "00009", path)
		resp, _ := readFronteggActionResponse(t, path)
		if resp.Status != "expired" || resp.Result == nil || resp.Result.ValidUntil == "" || resp.Result.RefreshFileAge != "" {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_token_valid_then_valid_with_age", func(t *testing.T) {
		mgr := testManager(t, "http://unused")
		if err := writeTokenFile(mgr.accessPath, []byte(testJWT(time.Now().Add(time.Hour).Unix())+"\n")); err != nil {
			t.Fatal(err)
		}
		if err := writeTokenFile(mgr.refreshPath, []byte("r\n")); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-time.Hour)
		if err := os.Chtimes(mgr.refreshPath, past, past); err != nil {
			t.Fatal(err)
		}
		folder := t.TempDir()
		path := writeFronteggActionFile(t, folder, "00008", `{"action":"frontegg-status","brief":"inspect tokens"}`, 0)
		processActionRequest(t, mgr, folder, "00008", path)
		resp, _ := readFronteggActionResponse(t, path)
		if resp.Status != "valid" || resp.Result == nil || resp.Result.ValidUntil == "" || resp.Result.RefreshFileAge == "" {
			t.Fatalf("response = %+v", resp)
		}
	})
}

// TestActionRunner_FronteggRefresh ensures refresh status and metadata survive
// the action envelope without exposing credentials to PC.
func TestActionRunner_FronteggRefresh(t *testing.T) {
	t.Run("when_refresh_succeeds_then_response_has_no_token", func(t *testing.T) {
		stub := &idpStub{responses: []idpStubResponse{{200, okTokenBody(t, "rotated")}}}
		srv := httptest.NewServer(http.HandlerFunc(stub.handler))
		defer srv.Close()
		mgr := testManager(t, srv.URL)
		if err := writeTokenFile(mgr.refreshPath, []byte("old\n")); err != nil {
			t.Fatal(err)
		}
		folder := t.TempDir()
		path := writeFronteggActionFile(t, folder, "00006", `{"action":"frontegg-refresh","brief":"refresh tokens"}`, 0)
		processActionRequest(t, mgr, folder, "00006", path)
		resp, raw := readFronteggActionResponse(t, path)
		if resp.Status != "refreshed" || resp.Result == nil || resp.Result.ValidUntil == "" {
			t.Fatalf("response = %+v", resp)
		}
		if strings.Contains(string(raw), "eyJ") {
			t.Fatalf("response contains a JWT: %s", raw)
		}
	})
}

// TestRunAction covers the realm resolution and missing-token outcomes the
// root wiring test used to check through newActionRegistry.
func TestRunAction(t *testing.T) {
	env := actions.Env{}
	dispatch := func(t *testing.T, req *actions.Request) actions.Response {
		t.Helper()
		registry := actions.NewRegistry()
		Register(registry, &config.Config{}, testManager(t, "http://unused"))
		return registry.Dispatch(context.Background(), env, req)
	}

	t.Run("when_refresh_has_unknown_realm_then_error", func(t *testing.T) {
		resp := dispatch(t, &actions.Request{Action: "frontegg-refresh", Args: json.RawMessage(`{"realm":"unknown"}`)})
		if resp.Status != "error" || !strings.Contains(resp.Message, "unknown realm") {
			t.Fatalf("response = %+v", resp)
		}
	})

	t.Run("when_refresh_token_missing_then_login_needed_with_action_message", func(t *testing.T) {
		resp := dispatch(t, &actions.Request{Action: "frontegg-refresh"})
		if resp.Status != "login_needed" || resp.Message != "run the frontegg-init action at the Mac" || resp.Result != nil {
			t.Fatalf("response = %+v", resp)
		}
	})
}
