// SPDX-License-Identifier: AGPL-3.0-or-later

package dockerapi

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestOlderAPIVersion(t *testing.T) {
	cases := map[string]string{
		"1.53": "1.51",
		"1.51": "1.51",
		"1.44": "1.44",
		"1.9":  "1.9",
		"2.0":  "1.51",
		"":     "1.51",
		"x.y":  "1.51",
	}
	for engine, want := range cases {
		if got := olderAPIVersion(engine, "1.51"); got != want {
			t.Errorf("olderAPIVersion(%q) = %q, want %q", engine, got, want)
		}
	}
}

func TestClientUsesTheNegotiatedAPIVersion(t *testing.T) {
	for engine, want := range map[string]string{"1.53": "/v1.51/containers/app/json", "1.44": "/v1.44/containers/app/json"} {
		dir, err := os.MkdirTemp("", "dk")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		socket := filepath.Join(dir, "d.sock")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var paths []string
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			w.Header().Set("Api-Version", engine)
			if r.URL.Path == "/_ping" {
				_, _ = w.Write([]byte("OK"))
				return
			}
			_, _ = w.Write([]byte(`{"Id":"app","Config":{}}`))
		})}
		go func() { _ = server.Serve(listener) }()

		client := New(socket)
		for range 2 {
			if _, err := client.InspectContainer(context.Background(), "app"); err != nil {
				t.Fatal(err)
			}
		}
		_ = server.Close()

		mu.Lock()
		got := paths
		mu.Unlock()
		if len(got) != 3 || got[0] != "/_ping" || got[1] != want || got[2] != want {
			t.Errorf("engine %s: requests = %v, want one ping then %s twice", engine, got, want)
		}
	}
}
