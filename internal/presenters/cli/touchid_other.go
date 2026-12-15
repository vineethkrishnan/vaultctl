// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !darwin

package cli

func touchIDAvailable() error { return errTouchIDUnsupported }

func touchIDWrap([]byte) ([]byte, error) { return nil, errTouchIDUnsupported }

func touchIDUnwrap([]byte, string) ([]byte, error) { return nil, errTouchIDUnsupported }
