// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/zalando/go-keyring"
)

// ErrSessionExpired matches every SessionExpiredError via errors.Is.
var ErrSessionExpired = errors.New("session expired")

// SessionExpiredError means the refresh token can no longer be used and the
// user has to log in again. ExpiredAt is zero when the server ended the
// session before its expiry (logout elsewhere, revocation).
type SessionExpiredError struct {
	ExpiredAt time.Time
}

func (e *SessionExpiredError) Error() string {
	if e.ExpiredAt.IsZero() {
		return "session ended by the server (signed out elsewhere or revoked); run `vaultctl login`"
	}
	return fmt.Sprintf("session expired on %s; run `vaultctl login`", e.ExpiredAt.UTC().Format("2006-01-02 15:04 MST"))
}

func (e *SessionExpiredError) Unwrap() error { return ErrSessionExpired }

func refreshExpiry(session *Session) (time.Time, bool) {
	if session.RefreshExpiresAt == "" {
		return time.Time{}, false
	}
	expiresAt, err := time.Parse(time.RFC3339, session.RefreshExpiresAt)
	if err != nil {
		return time.Time{}, false
	}
	return expiresAt, true
}

// checkSessionUsable fails before any prompt or request when the stored
// refresh token is already past its expiry, so the user is not asked for the
// master password only to be told to log in.
func checkSessionUsable(session *Session) error {
	if session == nil || session.APIKey != "" || session.RefreshToken == "" {
		return nil
	}
	if expiresAt, ok := refreshExpiry(session); ok && !time.Now().Before(expiresAt) {
		return &SessionExpiredError{ExpiredAt: expiresAt}
	}
	return nil
}

func refreshRejectedError(session *Session) error {
	if expiresAt, ok := refreshExpiry(session); ok && !time.Now().Before(expiresAt) {
		return &SessionExpiredError{ExpiredAt: expiresAt}
	}
	return &SessionExpiredError{}
}

// adoptRotatedTokens takes over the tokens another vaultctl process stored
// after rotating the refresh token this process still holds. Presenting the
// old token would look like replay to the server and end the session.
func adoptRotatedTokens(session *Session) (bool, error) {
	stored, err := loadSessionTokens()
	if errors.Is(err, keyring.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if stored.RefreshToken == "" || stored.RefreshToken == session.RefreshToken {
		return false, nil
	}
	session.AccessToken = stored.AccessToken
	session.RefreshToken = stored.RefreshToken
	session.RefreshExpiresAt = stored.RefreshExpiresAt
	return true, nil
}
