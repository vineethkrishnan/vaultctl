//go:build clie2e

// SPDX-License-Identifier: AGPL-3.0-or-later

package clie2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func masterPassword(acct account) []prompt {
	return []prompt{{Contains: "Master password", Answer: acct.Password}}
}

func (c *cli) login(srv *server, acct account) {
	c.t.Helper()
	c.mustRun(masterPassword(acct), "login", "--server", srv.URL, "--email", acct.Email)
}

func (c *cli) unlock(acct account) {
	c.t.Helper()
	output := c.mustRun(masterPassword(acct), "unlock", "--timeout", "5m")
	assertContains(c.t, output, "Vault unlocked")
}

// plain runs vaultctl without a terminal, feeding stdin, the way git invokes
// a credential helper.
func (c *cli) plain(stdin string, args ...string) result {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath, args...)
	cmd.Env = c.env
	cmd.Stdin = strings.NewReader(stdin)
	output, err := cmd.CombinedOutput()
	return result{Output: string(output), ExitCode: exitCode(err)}
}

func assertContains(t *testing.T, output, want string) {
	t.Helper()
	if !strings.Contains(output, want) {
		t.Fatalf("output does not contain %q:\n%s", want, output)
	}
}

func assertNotContains(t *testing.T, output, unwanted string) {
	t.Helper()
	if strings.Contains(output, unwanted) {
		t.Fatalf("output unexpectedly contains %q:\n%s", unwanted, output)
	}
}

func TestLoginStatusLogout(t *testing.T) {
	srv := startServer(t, defaultTTLs)
	acct := registerAccount(t, srv)
	user := newCLI(t)

	assertContains(t, user.mustRun(nil, "status"), "Not logged in.")

	user.login(srv, acct)
	status := user.mustRun(nil, "status")
	assertContains(t, status, "Authenticated as "+acct.Email)
	assertContains(t, status, "Server: "+srv.URL)
	assertContains(t, status, "Vaults: 1")

	assertContains(t, user.mustRun(nil, "logout"), "Logged out.")
	assertContains(t, user.mustRun(nil, "status"), "Not logged in.")
}

func TestLoginRejectsWrongPassword(t *testing.T) {
	srv := startServer(t, defaultTTLs)
	acct := registerAccount(t, srv)
	user := newCLI(t)

	res := user.run([]prompt{{Contains: "Master password", Answer: "not the password"}},
		"login", "--server", srv.URL, "--email", acct.Email)
	if res.ok() {
		t.Fatalf("login with a wrong password succeeded:\n%s", res.Output)
	}
	assertContains(t, user.mustRun(nil, "status"), "Not logged in.")
}

func TestItemLifecycle(t *testing.T) {
	srv := startServer(t, defaultTTLs)
	acct := registerAccount(t, srv)
	user := newCLI(t)
	user.login(srv, acct)
	user.unlock(acct)

	user.mustRun(nil, "create", "--name", "GitHub", "--username", "octo", "--password", "s3cret-pass",
		"--uri", "https://github.com/login", "--totp", "JBSWY3DPEHPK3PXP", "--notes", "work account")

	assertContains(t, user.mustRun(nil, "list"), "GitHub")
	assertContains(t, user.mustRun(nil, "get", "GitHub", "--field", "password"), "s3cret-pass")
	assertContains(t, user.mustRun(nil, "get", "GitHub", "--field", "username"), "octo")

	code := strings.TrimSpace(user.mustRun(nil, "totp", "GitHub"))
	if !regexp.MustCompile(`^\d{6}$`).MatchString(code) {
		t.Fatalf("totp output is not a 6-digit code: %q", code)
	}

	editor := filepath.Join(t.TempDir(), "editor.sh")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\nsed -i 's/octo/octocat/' \"$1\"\n"), 0o700); err != nil {
		t.Fatalf("editor script: %v", err)
	}
	user.withEnv("EDITOR="+editor).mustRun(nil, "edit", "GitHub")
	assertContains(t, user.mustRun(nil, "get", "GitHub", "--field", "username"), "octocat")

	user.mustRun(nil, "delete", "GitHub", "--force")
	assertNotContains(t, user.mustRun(nil, "list"), "GitHub")
	assertContains(t, user.mustRun(nil, "trash", "list"), "GitHub")

	user.mustRun(nil, "trash", "restore", "GitHub")
	assertContains(t, user.mustRun(nil, "list"), "GitHub")

	user.mustRun(nil, "delete", "GitHub", "--force")
	user.mustRun([]prompt{
		{Contains: "Permanently delete", Answer: "y"},
		{Contains: "Master password (confirm this action)", Answer: acct.Password},
	}, "trash", "purge", "GitHub")
	assertNotContains(t, user.mustRun(nil, "trash", "list"), "GitHub")
}

func TestExportAsksToReverifyThePassword(t *testing.T) {
	srv := startServer(t, defaultTTLs)
	acct := registerAccount(t, srv)
	user := newCLI(t)
	user.login(srv, acct)
	user.unlock(acct)
	user.mustRun(nil, "create", "--name", "Backup me", "--password", "p")

	outFile := filepath.Join(t.TempDir(), "export.json")
	output := user.mustRun([]prompt{{Contains: "Master password (confirm this action)", Answer: acct.Password}},
		"export", "--out", outFile)
	assertContains(t, output, "Exported to "+outFile)
	exported, err := os.ReadFile(outFile)
	if err != nil || len(exported) == 0 {
		t.Fatalf("export file missing or empty: %v", err)
	}

	again := user.run([]prompt{{Contains: "Master password (confirm this action)", Answer: acct.Password}},
		"export", "--out", outFile)
	if !again.ok() || again.Answered != 1 {
		t.Fatalf("second export did not re-verify (answered %d prompts, exit %d):\n%s", again.Answered, again.ExitCode, again.Output)
	}
}

func TestLockedVaultPromptsForPassword(t *testing.T) {
	srv := startServer(t, defaultTTLs)
	acct := registerAccount(t, srv)
	user := newCLI(t)
	user.login(srv, acct)
	user.unlock(acct)
	user.mustRun(nil, "create", "--name", "Mail", "--username", "me", "--password", "mail-pass")

	assertContains(t, user.mustRun(nil, "lock"), "Vault locked.")
	assertContains(t, user.mustRun(nil, "status"), "Vault: locked")

	output := user.mustRun(masterPassword(acct), "get", "Mail", "--field", "password")
	assertContains(t, output, "mail-pass")
}

func TestGitCredentialHelper(t *testing.T) {
	srv := startServer(t, defaultTTLs)
	acct := registerAccount(t, srv)
	user := newCLI(t)
	user.login(srv, acct)
	user.unlock(acct)
	user.mustRun(nil, "create", "--name", "Forge", "--username", "git-user", "--password", "git-token",
		"--uri", "https://git.example.test")

	res := user.plain("protocol=https\nhost=git.example.test\n\n", "git-credential", "get")
	if !res.ok() {
		t.Fatalf("git-credential get exited %d:\n%s", res.ExitCode, res.Output)
	}
	assertContains(t, res.Output, "username=git-user\n")
	assertContains(t, res.Output, "password=git-token\n")

	miss := user.plain("protocol=https\nhost=unknown.example.test\n\n", "git-credential", "get")
	assertNotContains(t, miss.Output, "password=")
}

func TestExpiredAccessTokenRefreshesTransparently(t *testing.T) {
	srv := startServer(t, tokenTTLs{access: 2 * time.Second, refresh: time.Hour})
	acct := registerAccount(t, srv)
	user := newCLI(t)
	user.login(srv, acct)
	user.unlock(acct)
	user.mustRun(nil, "create", "--name", "Refresh", "--password", "p")

	for round := 0; round < 3; round++ {
		time.Sleep(3 * time.Second)
		assertContains(t, user.mustRun(nil, "list"), "Refresh")
	}
}

func TestConcurrentCommandsShareOneRefresh(t *testing.T) {
	srv := startServer(t, tokenTTLs{access: 2 * time.Second, refresh: time.Hour})
	acct := registerAccount(t, srv)
	user := newCLI(t)
	user.login(srv, acct)
	user.unlock(acct)
	user.mustRun(nil, "create", "--name", "Parallel", "--password", "p")

	time.Sleep(3 * time.Second)
	const parallel = 4
	results := make([]result, parallel)
	var wg sync.WaitGroup
	for index := range results {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			results[index], _ = user.exec(nil, "list")
		}(index)
	}
	wg.Wait()
	for index, res := range results {
		if !res.ok() {
			t.Errorf("parallel list %d exited %d:\n%s", index, res.ExitCode, res.Output)
		}
	}
	assertContains(t, user.mustRun(nil, "list"), "Parallel")
}

func TestExpiredSessionSaysWhenAndWhy(t *testing.T) {
	srv := startServer(t, tokenTTLs{access: time.Second, refresh: 3 * time.Second})
	acct := registerAccount(t, srv)
	user := newCLI(t)
	user.login(srv, acct)

	time.Sleep(4 * time.Second)
	res := user.run(nil, "list")
	if res.ok() {
		t.Fatalf("list succeeded on an expired session:\n%s", res.Output)
	}
	assertContains(t, res.Output, "session expired")
	assertContains(t, res.Output, "vaultctl login")
	assertContains(t, res.Output, fmt.Sprint(time.Now().UTC().Year()))
}
