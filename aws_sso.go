package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func cachedSSOExpiry(home, profile string) (time.Time, error) {
	missing := errors.New("no cached SSO session")
	data, err := os.ReadFile(filepath.Join(home, ".aws", "config"))
	if err != nil {
		return time.Time{}, missing
	}
	sections := map[string]map[string]string{}
	section := ""
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			sections[section] = map[string]string{}
		} else if key, value, ok := strings.Cut(line, "="); ok && section != "" {
			sections[section][strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), "\"'")
		}
	}
	name := "profile " + profile
	if profile == "default" {
		name = "default"
	}
	p := sections[name]
	startURL := p["sso_start_url"]
	if startURL == "" {
		startURL = sections["sso-session "+p["sso_session"]]["sso_start_url"]
	}
	if startURL == "" {
		return time.Time{}, missing
	}
	paths, _ := filepath.Glob(filepath.Join(home, ".aws", "sso", "cache", "*.json"))
	var latest time.Time
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var entry struct {
			StartURL    string `json:"startUrl"`
			AccessToken string `json:"accessToken"`
			ExpiresAt   string `json:"expiresAt"`
		}
		if json.Unmarshal(data, &entry) != nil || entry.StartURL != startURL || entry.AccessToken == "" {
			continue
		}
		expiry, err := time.Parse(time.RFC3339, entry.ExpiresAt)
		if err == nil && expiry.After(latest) {
			latest = expiry
		}
	}
	if latest.IsZero() {
		return time.Time{}, missing
	}
	return latest, nil
}

func ssoDuration(d time.Duration) string {
	minutes := int(d / time.Minute)
	if minutes < 60 {
		return fmt.Sprintf("%dm", minutes)
	}
	return fmt.Sprintf("%dh%dm", minutes/60, minutes%60)
}

func ssoTTL(env string, expiry, now time.Time) (string, bool) {
	left := expiry.Sub(now)
	stamp := expiry.UTC().Format("2006-01-02T15:04Z")
	if left <= 0 {
		return fmt.Sprintf("aws-sso (%s): expired %s ago, expires %s", env, ssoDuration(-left), stamp), false
	}
	text := fmt.Sprintf("aws-sso (%s): %s left, expires %s", env, ssoDuration(left), stamp)
	if left < 30*time.Minute {
		text += " (expiring soon)"
	}
	return text, true
}
