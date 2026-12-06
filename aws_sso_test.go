package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSSOFixture(t *testing.T, home, configText string, expiry time.Time) {
	t.Helper()
	dir := filepath.Join(home, ".aws", "sso", "cache")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".aws", "config"), []byte(configText), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(name, start string, exp time.Time) {
		data, _ := json.Marshal(map[string]string{"startUrl": start, "accessToken": "fixture-private-value", "expiresAt": exp.Format(time.RFC3339)})
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.json", "https://unrelated.example", expiry.Add(time.Hour))
	write("b.json", "https://sso.example/start", expiry)
}

func TestSSO_TTL(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 16, 0, 0, time.UTC)
	assert := func(t *testing.T, duration time.Duration, want string, valid bool) {
		t.Helper()
		text, ok := ssoTTL("stg", now.Add(duration), now)
		if text != want || ok != valid {
			t.Fatalf("TTL = %q, %v", text, ok)
		}
	}
	t.Run("when_minutes_only_then_formats_minutes", func(t *testing.T) {
		assert(t, 47*time.Minute, "aws-sso (stg): 47m left, expires 2026-12-03T11:03Z", true)
	})
	t.Run("when_hours_then_formats_hours_and_minutes", func(t *testing.T) {
		assert(t, 192*time.Minute, "aws-sso (stg): 3h12m left, expires 2026-12-03T13:28Z", true)
	})
	t.Run("when_under_30_minutes_then_warns_but_passes", func(t *testing.T) {
		assert(t, 29*time.Minute, "aws-sso (stg): 29m left, expires 2026-12-03T10:45Z (expiring soon)", true)
	})
	t.Run("when_expired_then_fails", func(t *testing.T) {
		assert(t, -47*time.Minute, "aws-sso (stg): expired 47m ago, expires 2026-12-03T09:29Z", false)
	})
	t.Run("when_exactly_30_minutes_then_no_warning", func(t *testing.T) {
		text, ok := ssoTTL("stg", now.Add(30*time.Minute), now)
		if !ok || strings.Contains(text, "soon") {
			t.Fatal("unexpected warning")
		}
	})
}

func TestSSO_CachedExpiry(t *testing.T) {
	expiry := time.Date(2026, 12, 3, 13, 28, 0, 0, time.UTC)
	t.Run("when_direct_profile_then_matches_start_URL_only", func(t *testing.T) {
		home := t.TempDir()
		writeSSOFixture(t, home, "[profile p]\nsso_start_url = https://sso.example/start\n", expiry)
		got, err := cachedSSOExpiry(home, "p")
		if err != nil || !got.Equal(expiry) {
			t.Fatal("incorrect cache expiry")
		}
	})
	t.Run("when_session_profile_then_resolves_session", func(t *testing.T) {
		home := t.TempDir()
		writeSSOFixture(t, home, "[profile p]\nsso_session = shared\n[sso-session shared]\nsso_start_url = https://sso.example/start\n", expiry)
		got, err := cachedSSOExpiry(home, "p")
		if err != nil || !got.Equal(expiry) {
			t.Fatal("incorrect session expiry")
		}
	})
	t.Run("when_cache_missing_then_fails", func(t *testing.T) {
		_, err := cachedSSOExpiry(t.TempDir(), "p")
		if err == nil || err.Error() != "no cached SSO session" {
			t.Fatal("expected missing session")
		}
	})
	t.Run("when_no_matching_entry_then_fails", func(t *testing.T) {
		home := t.TempDir()
		writeSSOFixture(t, home, "[profile p]\nsso_start_url = https://missing.example\n", expiry)
		if _, err := cachedSSOExpiry(home, "p"); err == nil {
			t.Fatal("expected missing session")
		}
	})
}
