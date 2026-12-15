//go:build clie2e

// SPDX-License-Identifier: AGPL-3.0-or-later

package clie2e

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const optInEnv = "VAULTCTL_CLI_E2E"

var (
	binaryPath string
	repoRoot   string
)

// TestMain refuses to run outside Linux: the CLI keeps its session in the OS
// keychain under a fixed name, and on macOS that is the developer's real
// login keychain.
func TestMain(m *testing.M) {
	if os.Getenv(optInEnv) != "1" {
		fmt.Printf("clie2e: skipped, set %s=1 (Linux only, see Makefile test-cli-e2e)\n", optInEnv)
		os.Exit(0)
	}
	if runtime.GOOS != "linux" {
		fmt.Println("clie2e: refusing to run on", runtime.GOOS, "- it would overwrite the real keychain session; use make test-cli-e2e")
		os.Exit(1)
	}
	os.Exit(run(m))
}

func run(m *testing.M) int {
	workDir, err := os.MkdirTemp("", "vaultctl-clie2e-")
	if err != nil {
		fmt.Println("clie2e:", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	repoRoot, err = findRepoRoot()
	if err != nil {
		fmt.Println("clie2e:", err)
		return 1
	}
	binaryPath = filepath.Join(workDir, "vaultctl")
	build := exec.Command("go", "build", "-o", binaryPath, "./cmd/server")
	build.Dir = repoRoot
	if output, err := build.CombinedOutput(); err != nil {
		fmt.Printf("clie2e: build failed: %v\n%s", err, output)
		return 1
	}
	defer stopAgents()

	migrate := exec.Command(binaryPath, "migrate", "up")
	migrate.Env = serverEnv(0, defaultTTLs)
	if output, err := migrate.CombinedOutput(); err != nil {
		fmt.Printf("clie2e: migrate failed: %v\n%s", err, output)
		return 1
	}
	return m.Run()
}

func findRepoRoot() (string, error) {
	output, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		return "", err
	}
	gomod := strings.TrimSpace(string(output))
	if gomod == "" || gomod == os.DevNull {
		return "", fmt.Errorf("not inside the vaultctl module")
	}
	return filepath.Dir(gomod), nil
}

func stopAgents() {
	_ = exec.Command("pkill", "-f", binaryPath+" agent").Run()
}

type tokenTTLs struct {
	access  time.Duration
	refresh time.Duration
}

var defaultTTLs = tokenTTLs{access: 15 * time.Minute, refresh: 168 * time.Hour}

func serverEnv(port int, ttls tokenTTLs) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"VAULTCTL_ENV=development",
		"VAULTCTL_DB_HOST=" + envOr("VAULTCTL_DB_HOST", "localhost"),
		"VAULTCTL_DB_PORT=" + envOr("VAULTCTL_DB_PORT", "5432"),
		"VAULTCTL_DB_USER=" + envOr("VAULTCTL_DB_USER", "vaultctl"),
		"VAULTCTL_DB_PASSWORD=" + envOr("VAULTCTL_DB_PASSWORD", "vaultctl"),
		"VAULTCTL_DB_NAME=" + envOr("VAULTCTL_DB_NAME", "vaultctl"),
		"VAULTCTL_DB_SSL_MODE=disable",
		"VAULTCTL_JWT_SECRET_CURRENT=clie2e-jwt-secret-at-least-32-bytes-ok",
		"VAULTCTL_SERVER_PEPPER=clie2e-server-pepper-32-bytes-ok",
		"VAULTCTL_ENUMERATION_PEPPER=clie2e-enum-pepper-32-bytes-ok",
		"VAULTCTL_DATA_ENCRYPTION_KEY=LBrXjzRmKOwYu7V5rHYqStuwJ7pSu8+Wt4w5cKfYk5A=",
		"VAULTCTL_REGISTRATION_MODE=open",
		"VAULTCTL_RATE_LIMIT_RPM=100000",
		"VAULTCTL_AUTH_RATE_LIMIT_PER_EMAIL=1000",
		"VAULTCTL_JWT_ACCESS_TTL=" + ttls.access.String(),
		"VAULTCTL_JWT_REFRESH_TTL=" + ttls.refresh.String(),
	}
	if port > 0 {
		env = append(env,
			fmt.Sprintf("VAULTCTL_PORT=%d", port),
			fmt.Sprintf("VAULTCTL_BASE_URL=http://127.0.0.1:%d", port),
		)
	}
	return env
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

type server struct {
	URL string
	log *lockedBuffer
}

// startServer runs a dedicated `vaultctl server` for one test so each test
// picks its own token lifetimes; all servers share the migrated database.
func startServer(t *testing.T, ttls tokenTTLs) *server {
	t.Helper()
	port := freePort(t)
	log := &lockedBuffer{}
	cmd := exec.Command(binaryPath, "server")
	cmd.Env = serverEnv(port, ttls)
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("server log:\n%s", log.String())
		}
	})

	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for {
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, url+"/api/v1/health", nil)
		if response, err := http.DefaultClient.Do(request); err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return &server{URL: url, log: log}
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("server did not become healthy:\n%s", log.String())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().(*net.TCPAddr).Port
}
