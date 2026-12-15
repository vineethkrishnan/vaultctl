// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !darwin && !linux

package cli

func lockRefresh() (func(), error) {
	return func() {}, nil
}
