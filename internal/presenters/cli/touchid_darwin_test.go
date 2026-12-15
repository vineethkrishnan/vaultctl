// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build darwin

package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fakeTouchIDHelper = `#!/bin/sh
case "$1" in
  available) exit "${FAKE_TOUCHID_AVAILABLE:-0}" ;;
  wrap) cat ;;
  unwrap) [ -n "$FAKE_TOUCHID_UNWRAP_EXIT" ] && { echo "nope" >&2; exit "$FAKE_TOUCHID_UNWRAP_EXIT"; }; cat ;;
esac
`

func useFakeTouchIDHelper(t *testing.T, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vaultctl-touchid")
	if err := os.WriteFile(path, []byte(fakeTouchIDHelper), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	previous := locateTouchIDHelper
	locateTouchIDHelper = func() (string, error) { return path, nil }
	t.Cleanup(func() { locateTouchIDHelper = previous })
	return path
}

func TestTouchIDWrapAndUnwrapRoundTrip(t *testing.T) {
	useFakeTouchIDHelper(t, 0o700)
	key := bytes.Repeat([]byte{7}, 32)
	envelope, err := touchIDWrap(key)
	if err != nil {
		t.Fatal(err)
	}
	unwrapped, err := touchIDUnwrap(envelope, "unlock your vault")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(unwrapped, key) {
		t.Errorf("unwrapped %x, want %x", unwrapped, key)
	}
	if err := confirmTouchIDUnwraps(envelope, key); err != nil {
		t.Errorf("confirm on a working helper: %v", err)
	}
}

func TestTouchIDHelperExitCodes(t *testing.T) {
	useFakeTouchIDHelper(t, 0o700)

	t.Setenv("FAKE_TOUCHID_AVAILABLE", "3")
	if err := touchIDAvailable(); !errors.Is(err, errTouchIDUnsupported) {
		t.Errorf("exit 3 = %v, want unsupported", err)
	}

	t.Setenv("FAKE_TOUCHID_UNWRAP_EXIT", "4")
	if _, err := touchIDUnwrap([]byte("e"), "unlock your vault"); !errors.Is(err, errTouchIDDeclined) {
		t.Errorf("exit 4 = %v, want declined", err)
	}
	if err := confirmTouchIDUnwraps([]byte("e"), []byte("k")); !errors.Is(err, errTouchIDDeclined) {
		t.Errorf("enable after a declined finger = %v, want declined", err)
	}

	t.Setenv("FAKE_TOUCHID_UNWRAP_EXIT", "5")
	_, err := touchIDUnwrap([]byte("e"), "unlock your vault")
	if err == nil || errors.Is(err, errTouchIDDeclined) || !strings.Contains(err.Error(), "nope") {
		t.Errorf("exit 5 = %v, want a failure carrying the helper's message", err)
	}
}

func TestTouchIDHelperOthersCanWriteIsRefused(t *testing.T) {
	useFakeTouchIDHelper(t, 0o772)
	if _, err := touchIDWrap([]byte("key")); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("group-writable helper accepted: %v", err)
	}
}

func TestConfirmTouchIDRejectsADifferentKey(t *testing.T) {
	useFakeTouchIDHelper(t, 0o700)
	envelope, err := touchIDWrap([]byte("real key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := confirmTouchIDUnwraps(envelope, []byte("other key")); err == nil {
		t.Error("a helper returning the wrong key was accepted")
	}
}
