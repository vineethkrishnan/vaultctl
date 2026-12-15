// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/vineethkrishnan/vaultctl/internal/infrastructure/upgrade"
)

// UpgradeHandlers serves the in-app one-click upgrade endpoint.
// The endpoint is only registered when an Executor is configured
// (VAULTCTL_UPGRADE_HOOK_URL or VAULTCTL_UPGRADE_HOOK_SCRIPT).
type UpgradeHandlers struct {
	Executor upgrade.Executor
	// StatusSource is set when an updater sidecar runs the upgrade; it
	// reports the outcome after this server has been restarted.
	StatusSource interface {
		Status(ctx context.Context) ([]byte, error)
	}
}

// HandleStatus reports the updater's last upgrade (running, succeeded,
// rolled back or failed). 404 when no updater is configured.
//
// @Summary In-app upgrade outcome
// @Description State of the last upgrade run by the updater sidecar, read by the web UI after the server restarts.
// @Tags System
// @Produce json
// @Security BearerAuth
// @Success 200 {object} UpgradeOutcome
// @Failure 403 {object} ErrorBody
// @Failure 404 {object} ErrorBody "no updater configured"
// @Failure 502 {object} ErrorBody "updater unreachable"
// @Router /updates/status [get]
func (h *UpgradeHandlers) HandleStatus(w http.ResponseWriter, r *http.Request) {
	if h.StatusSource == nil {
		writeCodedError(w, http.StatusNotFound, "NOT_FOUND", "no updater configured")
		return
	}
	raw, err := h.StatusSource.Status(r.Context())
	if err != nil {
		writeCodedError(w, http.StatusBadGateway, "UPDATER_UNREACHABLE", err.Error())
		return
	}
	var outcome UpgradeOutcome
	if err := json.Unmarshal(raw, &outcome); err != nil {
		writeCodedError(w, http.StatusBadGateway, "UPDATER_UNREACHABLE", "unreadable updater status")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, outcome)
}

// UpgradeOutcome is the part of the updater status the browser sees. The
// failed container's log stays on the updater for the operator, since
// server output can carry connection details.
type UpgradeOutcome struct {
	State       string    `json:"state"`
	FromVersion string    `json:"fromVersion,omitempty"`
	ToVersion   string    `json:"toVersion,omitempty"`
	Step        string    `json:"step,omitempty"`
	StartedAt   time.Time `json:"startedAt,omitzero"`
	FinishedAt  time.Time `json:"finishedAt,omitzero"`
	Log         []string  `json:"log,omitempty"`
	Error       string    `json:"error,omitempty"`
}

// HandleApply streams the upgrade process as SSE events over the response body.
// The client uses fetch() + ReadableStream (not EventSource) because EventSource
// only supports GET. The handler is guarded by requireAdmin + requireStepUp in
// the router - no additional auth check is needed here.
//
// Event shape: {"type":"log","msg":"..."} | {"type":"restarting","msg":"..."} | {"type":"error","msg":"..."}
//
// @Summary Apply in-app upgrade
// @Description Triggers the configured upgrade hook and streams progress as newline-delimited JSON events. The server will become temporarily unreachable once the "restarting" event is sent.
// @Tags System
// @Produce text/event-stream
// @Security BearerAuth
// @Success 200
// @Failure 403 {object} ErrorBody
// @Failure 503 {object} ErrorBody "upgrade not configured"
// @Router /updates/apply [post]
func (h *UpgradeHandlers) HandleApply(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, ErrorBody{})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no") // disable Nginx buffering

	sendEvent := func(ev upgrade.Event) bool {
		b, _ := json.Marshal(ev)
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	for ev := range h.Executor.Execute(r.Context()) {
		if !sendEvent(ev) {
			return
		}
		if ev.Type == upgrade.EventRestarting || ev.Type == upgrade.EventError {
			return
		}
	}
}

func writeCodedError(w http.ResponseWriter, status int, code, message string) {
	var body ErrorBody
	body.Error.Code = code
	body.Error.Message = message
	writeJSON(w, status, body)
}
