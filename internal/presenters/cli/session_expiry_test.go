// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

func TestCheckSessionUsable(t *testing.T) {
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)

	err := checkSessionUsable(&Session{RefreshToken: "rt", RefreshExpiresAt: past})
	var expired *SessionExpiredError
	if !errors.As(err, &expired) || !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("past expiry: err = %v, want SessionExpiredError", err)
	}
	if !strings.Contains(err.Error(), "session expired on "+past[:10]) || !strings.Contains(err.Error(), "vaultctl login") {
		t.Errorf("message does not say when and what to do: %q", err)
	}

	for name, session := range map[string]*Session{
		"future expiry":    {RefreshToken: "rt", RefreshExpiresAt: future},
		"api key":          {APIKey: "pk", RefreshExpiresAt: past},
		"no refresh token": {AccessToken: "at", RefreshExpiresAt: past},
		"unparseable":      {RefreshToken: "rt", RefreshExpiresAt: "soon"},
		"nil":              nil,
	} {
		if err := checkSessionUsable(session); err != nil {
			t.Errorf("%s: err = %v, want nil", name, err)
		}
	}
}

func TestHTTP_ExpiredSessionFailsWithoutARequest(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv(envServer, srv.URL)
	t.Setenv(envAPIKey, "")

	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	_, err := httpGet("/items", &Session{AccessToken: "at", RefreshToken: "rt", RefreshExpiresAt: past})
	if !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("err = %v, want ErrSessionExpired", err)
	}
	if calls.Load() != 0 {
		t.Errorf("server was called %d times for an expired session", calls.Load())
	}
}

func TestHTTP_RefreshAdoptsTokensAnotherProcessRotated(t *testing.T) {
	keyring.MockInit()
	useTempConfig(t)
	var refreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/refresh" {
			refreshCalls.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer at-rotated" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	t.Setenv(envServer, srv.URL)
	t.Setenv(envAPIKey, "")

	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if err := SaveSession(&Session{UserID: "u", AccessToken: "at-rotated", RefreshToken: "rt-rotated", RefreshExpiresAt: future}); err != nil {
		t.Fatalf("seed keychain: %v", err)
	}

	stale := &Session{UserID: "u", AccessToken: "at-old", RefreshToken: "rt-old", RefreshExpiresAt: future}
	if _, err := httpGet("/items", stale); err != nil {
		t.Fatalf("request with a stale in-memory session: %v", err)
	}
	if refreshCalls.Load() != 0 {
		t.Errorf("refreshed %d times instead of adopting the rotated tokens", refreshCalls.Load())
	}
	if stale.RefreshToken != "rt-rotated" {
		t.Errorf("session kept refresh token %q", stale.RefreshToken)
	}
}

func TestHTTP_RefreshRejectedBeforeExpirySaysServerEndedIt(t *testing.T) {
	keyring.MockInit()
	useTempConfig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	t.Setenv(envServer, srv.URL)
	t.Setenv(envAPIKey, "")

	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	_, err := httpGet("/items", &Session{AccessToken: "at", RefreshToken: "rt", RefreshExpiresAt: future})
	if !errors.Is(err, ErrSessionExpired) || !strings.Contains(err.Error(), "ended by the server") {
		t.Errorf("err = %v, want the server-ended message", err)
	}
}

func TestStepUpDetection(t *testing.T) {
	stepUpBody := []byte(`{"error":{"code":"STEP_UP_REQUIRED","message":"reverify"}}`)
	if !isStepUpRequired(http.StatusForbidden, stepUpBody) {
		t.Error("403 STEP_UP_REQUIRED not detected")
	}
	if isStepUpRequired(http.StatusForbidden, []byte(`{"error":{"code":"FORBIDDEN","message":"no"}}`)) {
		t.Error("plain 403 treated as step-up")
	}
	session := &Session{Email: "a@b.c", AccessToken: "at"}
	if !canStepUp(session, "/export") {
		t.Error("password session cannot step up")
	}
	if canStepUp(&Session{APIKey: "pk"}, "/export") || canStepUp(session, "/auth/step-up") || canStepUp(nil, "/export") {
		t.Error("step-up allowed for api key, auth route or nil session")
	}
}

func TestHTTP_AdoptedButExpiredAccessTokenRefreshesAgain(t *testing.T) {
	keyring.MockInit()
	useTempConfig(t)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	var refreshCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/refresh" {
			refreshCalls.Add(1)
			_, _ = w.Write([]byte(`{"accessToken":"at-fresh","refreshToken":"rt-fresh","refreshExpiresAt":"` + future + `"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer at-fresh" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	t.Setenv(envServer, srv.URL)
	t.Setenv(envAPIKey, "")

	if err := SaveSession(&Session{UserID: "u", AccessToken: "at-rotated-expired", RefreshToken: "rt-rotated", RefreshExpiresAt: future}); err != nil {
		t.Fatalf("seed keychain: %v", err)
	}
	stale := &Session{UserID: "u", AccessToken: "at-old", RefreshToken: "rt-old", RefreshExpiresAt: future}
	if _, err := httpGet("/items", stale); err != nil {
		t.Fatalf("request: %v", err)
	}
	if refreshCalls.Load() != 1 || stale.RefreshToken != "rt-fresh" {
		t.Errorf("refresh calls = %d, refresh token = %q; want one real refresh after adopting", refreshCalls.Load(), stale.RefreshToken)
	}
}
