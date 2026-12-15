// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeStatusSource struct {
	raw string
	err error
}

func (f fakeStatusSource) Status(context.Context) ([]byte, error) {
	return []byte(f.raw), f.err
}

func TestUpgradeStatusHidesTheFailedContainerLog(t *testing.T) {
	handlers := &UpgradeHandlers{StatusSource: fakeStatusSource{
		raw: `{"state":"rolled_back","fromVersion":"1.0.0","toVersion":"1.1.0","error":"container stopped","failureLog":"dsn=postgres://user:secret@db","log":["a"]}`,
	}}
	recorder := httptest.NewRecorder()
	handlers.HandleStatus(recorder, httptest.NewRequest(http.MethodGet, "/updates/status", nil))

	body := recorder.Body.String()
	if recorder.Code != http.StatusOK || !strings.Contains(body, `"state":"rolled_back"`) || !strings.Contains(body, `"fromVersion":"1.0.0"`) {
		t.Fatalf("%d %s", recorder.Code, body)
	}
	if strings.Contains(body, "secret") || strings.Contains(body, "failureLog") {
		t.Errorf("failure log leaked: %s", body)
	}
}

func TestUpgradeStatusWithoutUpdaterIs404AndUnreachableIs502(t *testing.T) {
	recorder := httptest.NewRecorder()
	(&UpgradeHandlers{}).HandleStatus(recorder, httptest.NewRequest(http.MethodGet, "/updates/status", nil))
	if recorder.Code != http.StatusNotFound {
		t.Errorf("no updater: %d", recorder.Code)
	}
	recorder = httptest.NewRecorder()
	(&UpgradeHandlers{StatusSource: fakeStatusSource{err: errors.New("dial tcp: refused")}}).HandleStatus(recorder, httptest.NewRequest(http.MethodGet, "/updates/status", nil))
	if recorder.Code != http.StatusBadGateway {
		t.Errorf("unreachable: %d", recorder.Code)
	}
}
