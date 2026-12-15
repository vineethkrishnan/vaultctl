// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestTouchIDEnrollmentBelongsToOneUserAndServer(t *testing.T) {
	t.Setenv("VAULTCTL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv(envServer, "https://vault.example")
	if err := saveTouchIDEnrollment(touchIDEnrollment{
		Version: 1, UserID: "user-1", Server: "https://vault.example", Envelope: []byte(`"sealed"`),
	}); err != nil {
		t.Fatal(err)
	}

	path, err := touchIDPath()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("enrollment mode = %v, want 0600", info.Mode().Perm())
	}

	if _, err := loadTouchIDEnrollment(&Session{UserID: "user-1"}); err != nil {
		t.Fatalf("own enrollment not loaded: %v", err)
	}
	if _, err := loadTouchIDEnrollment(&Session{UserID: "user-2"}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("another user's enrollment was used: %v", err)
	}
	t.Setenv(envServer, "https://other.example")
	if _, err := loadTouchIDEnrollment(&Session{UserID: "user-1"}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("enrollment used for another server: %v", err)
	}

	if err := removeTouchIDEnrollment(); err != nil {
		t.Fatal(err)
	}
	if err := removeTouchIDEnrollment(); err != nil {
		t.Errorf("removing a missing enrollment should succeed: %v", err)
	}
}
