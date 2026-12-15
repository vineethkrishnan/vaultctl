// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/vineethkrishnan/vaultctl/internal/infrastructure/dockerapi"
	"github.com/vineethkrishnan/vaultctl/internal/infrastructure/upgrade/updater"
)

const minUpdaterTokenLength = 32

func newUpdaterCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "updater",
		Short: "Run the upgrade sidecar that swaps the server container and rolls back on failure",
		Long: `Runs next to the vaultctl server with access to the Docker socket. The server
calls it when an admin presses "Update now"; it backs up the database, starts
the new image, and restores the previous container and database when the new
version does not come up healthy.

Configured with VAULTCTL_UPDATER_* environment variables; see the in-app
upgrade section of the configuration docs.`,
		Hidden: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			token := os.Getenv("VAULTCTL_UPDATER_TOKEN")
			if len(token) < minUpdaterTokenLength {
				return fmt.Errorf("VAULTCTL_UPDATER_TOKEN must be at least %d characters", minUpdaterTokenLength)
			}
			healthTimeout, err := envDuration("VAULTCTL_UPDATER_HEALTH_TIMEOUT", 3*time.Minute)
			if err != nil {
				return err
			}
			docker := dockerapi.New(envOr("VAULTCTL_UPDATER_DOCKER_SOCKET", "/var/run/docker.sock"))
			instance, err := updater.New(docker, updater.Config{
				AppContainer:  envOr("VAULTCTL_UPDATER_APP_CONTAINER", "vaultctl-api"),
				DBContainer:   envOr("VAULTCTL_UPDATER_DB_CONTAINER", "vaultctl-db"),
				DataDir:       envOr("VAULTCTL_UPDATER_DATA_DIR", "/data"),
				HealthTimeout: healthTimeout,
			})
			if err != nil {
				return err
			}
			server := &http.Server{
				Addr:              envOr("VAULTCTL_UPDATER_LISTEN", ":8090"),
				Handler:           updater.Handler(instance, token),
				ReadHeaderTimeout: 10 * time.Second,
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			go func() {
				<-ctx.Done()
				shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = server.Shutdown(shutdown)
			}()
			slog.Info("updater.listening", "addr", server.Addr)
			if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		},
	}
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) (time.Duration, error) {
	value := os.Getenv(key)
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return parsed, nil
}
