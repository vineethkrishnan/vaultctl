// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// UpdaterExecutor drives the vaultctl updater sidecar. It relays the
// updater's progress until the updater is about to stop this server; the
// browser then follows the outcome through Status once a server is back.
type UpdaterExecutor struct {
	URL          string
	Token        string
	Target       func(ctx context.Context) (string, error)
	Client       *http.Client
	PollInterval time.Duration
}

type updaterStatus struct {
	State      string   `json:"state"`
	Log        []string `json:"log"`
	Error      string   `json:"error"`
	ServerDown bool     `json:"serverDown"`
}

func (e *UpdaterExecutor) client() *http.Client {
	if e.Client != nil {
		return e.Client
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func (e *UpdaterExecutor) Execute(ctx context.Context) <-chan Event {
	ch := make(chan Event, 64)
	go func() {
		defer close(ch)
		target, err := e.Target(ctx)
		if err != nil {
			ch <- Event{Type: EventError, Msg: fmt.Sprintf("no update to apply: %v", err)}
			return
		}
		ch <- Event{Type: EventLog, Msg: fmt.Sprintf("Upgrading to vaultctl %s", target)}
		body, _ := json.Marshal(map[string]string{"targetVersion": target})
		raw, status, err := e.call(ctx, http.MethodPost, "/v1/upgrades", body)
		if err != nil {
			ch <- Event{Type: EventError, Msg: fmt.Sprintf("updater unreachable: %v", err)}
			return
		}
		if status != http.StatusAccepted {
			ch <- Event{Type: EventError, Msg: fmt.Sprintf("updater refused the upgrade (%d): %s", status, updaterError(raw))}
			return
		}
		e.relay(ctx, ch)
	}()
	return ch
}

func (e *UpdaterExecutor) relay(ctx context.Context, ch chan<- Event) {
	interval := e.PollInterval
	if interval == 0 {
		interval = time.Second
	}
	sent := 0
	for {
		raw, status, err := e.call(ctx, http.MethodGet, "/v1/status", nil)
		if err != nil || status != http.StatusOK {
			ch <- Event{Type: EventError, Msg: fmt.Sprintf("lost contact with the updater: %v", err)}
			return
		}
		var current updaterStatus
		if err := json.Unmarshal(raw, &current); err != nil {
			ch <- Event{Type: EventError, Msg: "unreadable updater status"}
			return
		}
		if sent > len(current.Log) {
			sent = 0
		}
		for _, line := range current.Log[sent:] {
			ch <- Event{Type: EventLog, Msg: line}
		}
		sent = len(current.Log)
		switch {
		case current.ServerDown:
			ch <- Event{Type: EventRestarting, Msg: "Restarting the server; this page reconnects on its own."}
			return
		case current.State != "running":
			ch <- Event{Type: EventError, Code: "UPGRADE_ABORTED", Msg: current.Error}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// Status returns the updater's status document unchanged.
func (e *UpdaterExecutor) Status(ctx context.Context) ([]byte, error) {
	raw, status, err := e.call(ctx, http.MethodGet, "/v1/status", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("updater status %d: %s", status, updaterError(raw))
	}
	return raw, nil
}

func (e *UpdaterExecutor) call(ctx context.Context, method, path string, body []byte) ([]byte, int, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(e.URL, "/")+path, reader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+e.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return raw, resp.StatusCode, err
}

func updaterError(raw []byte) string {
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil && body.Error != "" {
		return body.Error
	}
	return strings.TrimSpace(string(raw))
}
