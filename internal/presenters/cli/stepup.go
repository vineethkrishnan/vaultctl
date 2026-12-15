// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
)

const stepUpRequiredCode = "STEP_UP_REQUIRED"

func isStepUpRequired(status int, responseBody []byte) bool {
	if status != http.StatusForbidden {
		return false
	}
	var apiErr *APIError
	return errors.As(parseAPIError(status, responseBody), &apiErr) && apiErr.Code == stepUpRequiredCode
}

func canStepUp(session *Session, path string) bool {
	if session == nil || session.APIKey != "" || session.AccessToken == "" || session.Email == "" {
		return false
	}
	return !strings.HasPrefix(path, "/auth/")
}

// stepUp re-verifies the master password for endpoints the server guards
// with a recent-reverification check (export, purge). The elevated token is
// returned for the one retried request and never stored, so no other vaultctl
// process can reuse it.
func stepUp(session *Session) (string, error) {
	derived, err := promptDerivedKeys(session, "Master password (confirm this action)")
	if err != nil {
		return "", err
	}
	defer derived.Zero()

	raw, err := httpPost("/auth/step-up", map[string]string{
		"authHash": base64.StdEncoding.EncodeToString(derived.AuthHash),
	}, session)
	if err != nil {
		return "", err
	}
	var elevated struct {
		AccessToken string `json:"accessToken"`
	}
	if err := unmarshalJSON(raw, &elevated); err != nil {
		return "", err
	}
	return elevated.AccessToken, nil
}
