// SPDX-License-Identifier: AGPL-3.0-or-later

package updater

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type State string

const (
	StateIdle       State = "idle"
	StateRunning    State = "running"
	StateSucceeded  State = "succeeded"
	StateAborted    State = "aborted"
	StateRolledBack State = "rolled_back"
	StateFailed     State = "failed"
)

const maxLogLines = 200

// Status is what the web client shows while an upgrade runs and after the
// server restarts; it is persisted so the result survives an updater restart.
type Status struct {
	State       State     `json:"state"`
	FromVersion string    `json:"fromVersion,omitempty"`
	ToVersion   string    `json:"toVersion,omitempty"`
	Step        string    `json:"step,omitempty"`
	StartedAt   time.Time `json:"startedAt,omitempty"`
	FinishedAt  time.Time `json:"finishedAt,omitempty"`
	Log         []string  `json:"log,omitempty"`
	Error       string    `json:"error,omitempty"`
	FailureLog  string    `json:"failureLog,omitempty"`
	Backup      string    `json:"backup,omitempty"`
	// ServerDown tells the vaultctl server its own container is about to
	// stop, so it can hand the browser over to polling.
	ServerDown bool `json:"serverDown,omitempty"`
}

func (s Status) Finished() bool {
	return s.State != StateRunning
}

type statusStore struct {
	mu     sync.Mutex
	path   string
	status Status
	now    func() time.Time
}

func openStatusStore(path string, now func() time.Time) (*statusStore, error) {
	store := &statusStore{path: path, now: now, status: Status{State: StateIdle}}
	raw, err := os.ReadFile(path) //nolint:gosec // operator-configured data dir
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &store.status); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if store.status.State == StateRunning {
		store.status.State = StateFailed
		store.status.Error = "the updater stopped while an upgrade was running; check both containers before retrying"
		store.status.FinishedAt = now()
		if err := store.persistLocked(); err != nil {
			return nil, err
		}
	}
	return store, nil
}

func (s *statusStore) get() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.status
	status.Log = append([]string(nil), s.status.Log...)
	return status
}

func (s *statusStore) begin(target string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status.State == StateRunning {
		return ErrBusy
	}
	s.status = Status{State: StateRunning, ToVersion: target, StartedAt: s.now()}
	return s.persistLocked()
}

func (s *statusStore) update(change func(*Status)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.status)
	_ = s.persistLocked()
}

func (s *statusStore) step(step string) {
	s.update(func(status *Status) {
		status.Step = step
		status.Log = append(status.Log, s.now().UTC().Format(time.TimeOnly)+" "+step)
		if overflow := len(status.Log) - maxLogLines; overflow > 0 {
			status.Log = status.Log[overflow:]
		}
	})
}

func (s *statusStore) finish(state State, reason string) {
	s.update(func(status *Status) {
		status.State = state
		status.Error = reason
		status.FinishedAt = s.now()
	})
}

func (s *statusStore) persistLocked() error {
	raw, err := json.MarshalIndent(s.status, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
