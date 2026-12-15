// SPDX-License-Identifier: AGPL-3.0-or-later

package dockerapi

import (
	"encoding/json"
	"testing"
)

func rawConfig(t *testing.T, fields map[string]any) map[string]json.RawMessage {
	t.Helper()
	config := map[string]json.RawMessage{}
	for key, value := range fields {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		config[key] = raw
	}
	return config
}

func TestWithoutImageDefaultsKeepsOnlyWhatTheOperatorSet(t *testing.T) {
	image := rawConfig(t, map[string]any{
		"User":   "nonroot:nonroot",
		"Cmd":    []string{"server"},
		"Env":    []string{"PATH=/usr/bin", "TZ=UTC"},
		"Labels": map[string]string{"org.opencontainers.image.version": "1.0.0"},
	})
	container := rawConfig(t, map[string]any{
		"User":   "nonroot:nonroot",
		"Cmd":    []string{"server", "--verbose"},
		"Env":    []string{"PATH=/usr/bin", "TZ=UTC", "VAULTCTL_DB_HOST=db"},
		"Labels": map[string]string{"org.opencontainers.image.version": "1.0.0", "com.docker.compose.service": "vaultctl"},
	})
	got := withoutImageDefaults(container, image)

	if _, ok := got["User"]; ok {
		t.Error("inherited User kept")
	}
	var cmd, env []string
	var labels map[string]string
	_ = json.Unmarshal(got["Cmd"], &cmd)
	_ = json.Unmarshal(got["Env"], &env)
	_ = json.Unmarshal(got["Labels"], &labels)
	if len(cmd) != 2 {
		t.Errorf("operator Cmd dropped: %v", cmd)
	}
	if len(env) != 1 || env[0] != "VAULTCTL_DB_HOST=db" {
		t.Errorf("env = %v", env)
	}
	if len(labels) != 1 || labels["com.docker.compose.service"] != "vaultctl" {
		t.Errorf("labels = %v", labels)
	}
}
