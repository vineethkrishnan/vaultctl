//go:build clie2e

// SPDX-License-Identifier: AGPL-3.0-or-later

package clie2e

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
)

const commandTimeout = 90 * time.Second

// cli is one isolated CLI user: its own HOME, config dir and agent socket dir.
// The keychain (Secret Service) is shared by the whole dbus session, which is
// why the tests run sequentially and each one logs in fresh.
type cli struct {
	t   *testing.T
	env []string
}

func newCLI(t *testing.T) *cli {
	t.Helper()
	home := t.TempDir()
	runtimeDir := filepath.Join(home, "run")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatalf("runtime dir: %v", err)
	}
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "cache"),
		"XDG_RUNTIME_DIR=" + runtimeDir,
		"TERM=dumb",
		"NO_COLOR=1",
	}
	if bus := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); bus != "" {
		env = append(env, "DBUS_SESSION_BUS_ADDRESS="+bus)
	}
	c := &cli{t: t, env: env}
	t.Cleanup(func() {
		_, _ = c.exec(nil, "lock")
		_, _ = c.exec(nil, "logout")
	})
	return c
}

func (c *cli) withEnv(extra ...string) *cli {
	return &cli{t: c.t, env: append(append([]string(nil), c.env...), extra...)}
}

type result struct {
	Output   string
	ExitCode int
	Answered int
}

func (r result) ok() bool { return r.ExitCode == 0 }

type prompt struct {
	Contains string
	Answer   string
}

// run executes vaultctl in a pseudo-terminal, answering each prompt in order
// as it appears. With TERM=dumb huh falls back to line prompts, so the real
// interactive path is exercised.
func (c *cli) run(prompts []prompt, args ...string) result {
	c.t.Helper()
	res, err := c.exec(prompts, args...)
	if err != nil {
		c.t.Fatalf("vaultctl %s: %v\n%s", strings.Join(args, " "), err, res.Output)
	}
	return res
}

func (c *cli) mustRun(prompts []prompt, args ...string) string {
	c.t.Helper()
	res := c.run(prompts, args...)
	if !res.ok() {
		c.t.Fatalf("vaultctl %s exited %d:\n%s", strings.Join(args, " "), res.ExitCode, res.Output)
	}
	return res.Output
}

func (c *cli) exec(prompts []prompt, args ...string) (result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath, args...)
	cmd.Env = c.env
	terminal, err := pty.Start(cmd)
	if err != nil {
		return result{}, err
	}
	defer func() { _ = terminal.Close() }()

	output := &lockedBuffer{}
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		_, _ = io.Copy(output, terminal)
	}()

	answered := 0
	searchFrom := 0
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	for {
		select {
		case waitErr := <-exited:
			_ = terminal.Close()
			<-readDone
			return result{Output: cleanOutput(output.String()), ExitCode: exitCode(waitErr), Answered: answered}, contextErr(ctx)
		case <-time.After(50 * time.Millisecond):
			if answered >= len(prompts) {
				continue
			}
			text := output.String()
			index := strings.Index(text[searchFrom:], prompts[answered].Contains)
			if index < 0 {
				continue
			}
			searchFrom += index + len(prompts[answered].Contains)
			if _, err := terminal.Write([]byte(prompts[answered].Answer + "\n")); err != nil {
				return result{Output: text}, err
			}
			answered++
		}
	}
}

func exitCode(waitErr error) int {
	if waitErr == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func contextErr(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("timed out")
	}
	return nil
}

func cleanOutput(raw string) string {
	return strings.ReplaceAll(raw, "\r\n", "\n")
}

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}
