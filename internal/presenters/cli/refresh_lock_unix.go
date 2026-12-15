// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build darwin || linux

package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// lockRefresh serialises token refresh across vaultctl processes sharing one
// keychain session; the returned func releases the lock.
func lockRefresh() (func(), error) {
	path, err := sessionPath()
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // G703: fixed path under the user config dir
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, "refresh.lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // G304: fixed path under the user config dir
	if err != nil {
		return nil, fmt.Errorf("open refresh lock: %w", err)
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil { //nolint:gosec // G115: fd fits in int
		_ = file.Close()
		return nil, fmt.Errorf("lock session refresh: %w", err)
	}
	return func() {
		_ = unix.Flock(int(file.Fd()), unix.LOCK_UN) //nolint:gosec // G115: fd fits in int
		_ = file.Close()
	}, nil
}
