// SPDX-License-Identifier: AGPL-3.0-or-later

package updater

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// Handler serves the updater API on the private compose network. Every
// request needs the shared bearer token the vaultctl server is configured
// with; the updater holds the Docker socket, so it must never be published.
func Handler(updater *Updater, token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/upgrades", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			TargetVersion string `json:"targetVersion"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&request); err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody("invalid JSON body"))
			return
		}
		err := updater.Start(strings.TrimPrefix(request.TargetVersion, "v"))
		switch {
		case errors.Is(err, ErrBusy):
			writeJSON(w, http.StatusConflict, errorBody(err.Error()))
		case errors.Is(err, ErrInvalidTarget):
			writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
		case err != nil:
			writeJSON(w, http.StatusInternalServerError, errorBody(err.Error()))
		default:
			writeJSON(w, http.StatusAccepted, updater.Status())
		}
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, updater.Status())
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	return requireToken(token, mux)
}

func requireToken(token string, next http.Handler) http.Handler {
	expected := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), expected) != 1 {
			writeJSON(w, http.StatusUnauthorized, errorBody("unauthorized"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func errorBody(message string) map[string]string {
	return map[string]string{"error": message}
}
