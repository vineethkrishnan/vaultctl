// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build darwin

package cli

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	touchIDHelperName      = "vaultctl-touchid"
	touchIDHelperEnv       = "VAULTCTL_TOUCHID_HELPER"
	touchIDExitUnavailable = 3
	touchIDExitDeclined    = 4
)

// touchIDHelper finds the Secure Enclave helper next to the vaultctl binary.
// It must belong to the current user or root and be writable by nobody else,
// because whoever can replace it receives the stretched key on enable.
func touchIDHelper() (string, error) {
	path := os.Getenv(touchIDHelperEnv)
	if path == "" {
		self, err := os.Executable()
		if err != nil {
			return "", err
		}
		if self, err = filepath.EvalSymlinks(self); err != nil {
			return "", err
		}
		path = filepath.Join(filepath.Dir(self), touchIDHelperName+".app", "Contents", "MacOS", "vaultctl")
		if _, err := os.Stat(path); err != nil {
			path = filepath.Join(filepath.Dir(self), touchIDHelperName)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%w: %s not found", errTouchIDUnsupported, touchIDHelperName)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || (int(stat.Uid) != os.Getuid() && stat.Uid != 0) || info.Mode().Perm()&0o022 != 0 {
		return "", fmt.Errorf("refusing %s: it must be owned by you or root and not writable by others", path)
	}
	return path, nil
}

func runTouchIDHelper(stdin []byte, args ...string) ([]byte, error) {
	helper, err := touchIDHelper()
	if err != nil {
		return nil, err
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(helper, args...) //nolint:gosec // helper path is validated above
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		switch exitErr.ExitCode() {
		case touchIDExitUnavailable:
			return nil, fmt.Errorf("%w: %s", errTouchIDUnsupported, strings.TrimSpace(stderr.String()))
		case touchIDExitDeclined:
			return nil, errTouchIDDeclined
		}
		return nil, fmt.Errorf("%s %s: %s", touchIDHelperName, args[0], strings.TrimSpace(stderr.String()))
	}
	if err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

func touchIDAvailable() error {
	_, err := runTouchIDHelper(nil, "available")
	return err
}

func touchIDWrap(stretchedKey []byte) ([]byte, error) {
	return runTouchIDHelper([]byte(base64.StdEncoding.EncodeToString(stretchedKey)), "wrap")
}

func touchIDUnwrap(envelope []byte, reason string) ([]byte, error) {
	encoded, err := runTouchIDHelper(envelope, "unwrap", reason)
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
}
