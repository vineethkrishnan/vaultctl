// SPDX-License-Identifier: AGPL-3.0-or-later

package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func fakeUpdater(t *testing.T, statuses []updaterStatus, acceptStatus int) (*httptest.Server, *atomic.Value) {
	t.Helper()
	var polls atomic.Int32
	var target atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/upgrades":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			target.Store(body["targetVersion"])
			w.WriteHeader(acceptStatus)
			_, _ = w.Write([]byte(`{"error":"an upgrade is already running"}`))
		case "/v1/status":
			index := min(int(polls.Add(1))-1, len(statuses)-1)
			_ = json.NewEncoder(w).Encode(statuses[index])
		}
	}))
	t.Cleanup(server.Close)
	return server, &target
}

func collect(executor *UpdaterExecutor) []Event {
	var events []Event
	for event := range executor.Execute(context.Background()) {
		events = append(events, event)
	}
	return events
}

func newExecutor(url string) *UpdaterExecutor {
	return &UpdaterExecutor{
		URL: url, Token: "secret", PollInterval: time.Millisecond,
		Target: func(context.Context) (string, error) { return "1.2.0", nil },
	}
}

func TestUpdaterExecutorRelaysLogUntilServerGoesDown(t *testing.T) {
	server, target := fakeUpdater(t, []updaterStatus{
		{State: "running", Log: []string{"a"}},
		{State: "running", Log: []string{"a", "b"}},
		{State: "running", Log: []string{"a", "b", "c"}, ServerDown: true},
	}, http.StatusAccepted)
	events := collect(newExecutor(server.URL))

	if target.Load() != "1.2.0" {
		t.Errorf("target = %v", target.Load())
	}
	var logs []string
	for _, event := range events[1:] {
		if event.Type == EventLog {
			logs = append(logs, event.Msg)
		}
	}
	if len(logs) != 3 || logs[0] != "a" || logs[2] != "c" {
		t.Errorf("logs = %v", logs)
	}
	if last := events[len(events)-1]; last.Type != EventRestarting {
		t.Errorf("last event = %+v", last)
	}
}

func TestUpdaterExecutorReportsAbortBeforeRestart(t *testing.T) {
	server, _ := fakeUpdater(t, []updaterStatus{{State: "aborted", Error: "database backup: disk full"}}, http.StatusAccepted)
	events := collect(newExecutor(server.URL))
	last := events[len(events)-1]
	if last.Type != EventError || last.Code != "UPGRADE_ABORTED" || last.Msg != "database backup: disk full" {
		t.Errorf("last event = %+v", last)
	}
}

func TestUpdaterExecutorSurfacesRefusal(t *testing.T) {
	server, _ := fakeUpdater(t, nil, http.StatusConflict)
	events := collect(newExecutor(server.URL))
	if last := events[len(events)-1]; last.Type != EventError || last.Msg != "updater refused the upgrade (409): an upgrade is already running" {
		t.Errorf("last event = %+v", last)
	}
}

func TestUpdaterExecutorNeedsATarget(t *testing.T) {
	executor := newExecutor("http://127.0.0.1:1")
	executor.Target = func(context.Context) (string, error) { return "", errors.New("already on the latest release") }
	events := collect(executor)
	if len(events) != 1 || events[0].Type != EventError {
		t.Errorf("events = %+v", events)
	}
}
