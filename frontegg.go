package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// extractFronteggToken pulls the bare JWT out of the three accepted
// ~/.frontegg file shapes: the bare JWT, {"token":"<jwt>"}, or an
// "Authorization: Bearer <jwt>" line. Returned errors are written so they read
// correctly when prefixed with the file's path (e.g. "is empty").
func extractFronteggToken(content string) (string, error) {
	token := strings.TrimSpace(content)
	if strings.HasPrefix(token, "{") {
		var wrapped struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal([]byte(token), &wrapped); err != nil {
			return "", fmt.Errorf("is not valid JSON: %w", err)
		}
		token = strings.TrimSpace(wrapped.Token)
	}
	token = strings.TrimSpace(strings.TrimPrefix(token, "Authorization:"))
	token = strings.TrimSpace(strings.TrimPrefix(token, "Bearer"))
	if token == "" {
		return "", errors.New("is empty")
	}
	if len(strings.Split(token, ".")) != 3 {
		return "", errors.New("does not hold a JWT")
	}
	return token, nil
}

// jwtExp reads the exp claim out of a JWT's payload segment without verifying
// the signature. Returned errors read correctly when prefixed with a label
// (e.g. "does not hold a JWT").
func jwtExp(token string) (int64, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0, errors.New("does not hold a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0, fmt.Errorf("JWT payload is not base64: %w", err)
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp == 0 {
		return 0, errors.New("JWT has no exp claim")
	}
	return claims.Exp, nil
}

// fronteggTokenStatus reads the Frontegg JWT saved in path and reports how
// long it is still valid. The file may hold the bare JWT, JSON
// {"token":"<jwt>"}, or an "Authorization: Bearer <jwt>" line. It fails if the
// file is missing, empty or not a JWT, or if the token has expired.
func fronteggTokenStatus(path string, now time.Time) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s not readable: %w", path, err)
	}
	token, err := extractFronteggToken(string(data))
	if err != nil {
		return "", fmt.Errorf("%s %s", path, err)
	}
	exp, err := jwtExp(token)
	if err != nil {
		return "", fmt.Errorf("%s %s", path, err)
	}
	left := time.Unix(exp, 0).Sub(now)
	if left <= 0 {
		return "", fmt.Errorf("token expired %s ago", (-left).Round(time.Minute))
	}
	return fmt.Sprintf("token valid for another %s", left.Round(time.Minute)), nil
}
