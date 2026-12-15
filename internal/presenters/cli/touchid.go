// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

var (
	errTouchIDUnsupported = errors.New("touch id unlock is only available on macOS with a secure enclave")
	errTouchIDDeclined    = errors.New("touch id was cancelled or not recognised")
)

type touchIDEnrollment struct {
	Version  int             `json:"version"`
	UserID   string          `json:"userId"`
	Server   string          `json:"server"`
	Envelope json.RawMessage `json:"envelope"`
}

func touchIDPath() (string, error) {
	path, err := sessionPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "touchid.json"), nil
}

func loadTouchIDEnrollment(session *Session) (*touchIDEnrollment, error) {
	path, err := touchIDPath()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path) //nolint:gosec // path is under the user's own config dir
	if err != nil {
		return nil, err
	}
	var enrollment touchIDEnrollment
	if err := json.Unmarshal(raw, &enrollment); err != nil {
		return nil, err
	}
	if enrollment.UserID != session.UserID || enrollment.Server != ServerURL() {
		return nil, os.ErrNotExist
	}
	return &enrollment, nil
}

func saveTouchIDEnrollment(enrollment touchIDEnrollment) error {
	path, err := touchIDPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(enrollment)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func removeTouchIDEnrollment() error {
	path, err := touchIDPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// stretchedKeyForUnlock prefers Touch ID when this user enrolled it and falls
// back to the master password. A Touch ID key that no longer opens the vault
// (master password changed) drops the enrollment so the next unlock does not
// ask for a finger first again.
func stretchedKeyForUnlock(session *Session) ([]byte, error) {
	enrollment, err := loadTouchIDEnrollment(session)
	if err != nil {
		return promptStretchedKey(session)
	}
	stretchedKey, err := touchIDUnwrap(enrollment.Envelope, "unlock your vault")
	if err != nil {
		if !errors.Is(err, errTouchIDDeclined) {
			_, _ = fmt.Fprintf(os.Stderr, "Touch ID unavailable (%v); using the master password.\n", err)
		}
		return promptStretchedKey(session)
	}
	keys, err := unlockKeys(session, stretchedKey)
	if err != nil {
		zeroBytes(stretchedKey)
		_ = removeTouchIDEnrollment()
		_, _ = fmt.Fprintln(os.Stderr, "Touch ID enrollment is out of date (master password changed?); removed it. Run `vaultctl touchid enable` again.")
		return promptStretchedKey(session)
	}
	keys.Zero()
	return stretchedKey, nil
}

func newTouchIDCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "touchid",
		Short: "Unlock with Touch ID instead of typing the master password (macOS)",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "enable",
		Short: "Confirm the master password once and let Touch ID unlock from now on",
		RunE: func(cmd *cobra.Command, _ []string) error {
			session, err := requirePasswordSession()
			if err != nil {
				return err
			}
			if err := touchIDAvailable(); err != nil {
				return err
			}
			stretchedKey, err := promptStretchedKey(session)
			if err != nil {
				return err
			}
			defer zeroBytes(stretchedKey)
			keys, err := unlockKeys(session, stretchedKey)
			if err != nil {
				return err
			}
			keys.Zero()
			envelope, err := touchIDWrap(stretchedKey)
			if err != nil {
				return err
			}
			if err := confirmTouchIDUnwraps(envelope, stretchedKey); err != nil {
				return err
			}
			if err := saveTouchIDEnrollment(touchIDEnrollment{
				Version: 1, UserID: session.UserID, Server: ServerURL(), Envelope: envelope,
			}); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Touch ID unlock enabled.")
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "disable",
		Short: "Forget the Touch ID enrollment",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := removeTouchIDEnrollment(); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Touch ID unlock disabled.")
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show whether Touch ID unlock is set up",
		RunE: func(cmd *cobra.Command, _ []string) error {
			session, err := requirePasswordSession()
			if err != nil {
				return err
			}
			availability := "available"
			if err := touchIDAvailable(); err != nil {
				availability = err.Error()
			}
			enrolled := "not enabled"
			if _, err := loadTouchIDEnrollment(session); err == nil {
				enrolled = "enabled"
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Touch ID: %s, %s\n", enrolled, availability)
			return nil
		},
	})
	return cmd
}

// confirmTouchIDUnwraps asks for a finger once while enabling, so a helper or
// enclave that cannot give the key back fails here and not at the next unlock.
func confirmTouchIDUnwraps(envelope, stretchedKey []byte) error {
	unwrapped, err := touchIDUnwrap(envelope, "turn on Touch ID unlock")
	if err != nil {
		return err
	}
	defer zeroBytes(unwrapped)
	if subtle.ConstantTimeCompare(unwrapped, stretchedKey) != 1 {
		return errors.New("touch id returned a different key; not enabled")
	}
	return nil
}

func requirePasswordSession() (*Session, error) {
	session, err := LoadSession()
	if err != nil {
		return nil, err
	}
	if session.APIKey != "" {
		return nil, errors.New("touch id needs a master-password session, not VAULTCTL_API_KEY")
	}
	return session, nil
}
