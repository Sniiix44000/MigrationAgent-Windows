package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"

	"migrationagent-windows/internal/inventory"
)

func NewHandler(provider inventory.Provider, token string) http.Handler {
	mux := http.NewServeMux()
	activeCollection := make(chan struct{}, 1)
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /v1/inventory", func(w http.ResponseWriter, r *http.Request) {
		select {
		case activeCollection <- struct{}{}:
			defer func() { <-activeCollection }()
		default:
			w.Header().Set("Retry-After", "5")
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "inventory_busy"})
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), inventory.CollectionTimeout)
		defer cancel()
		result, err := provider.Collect(ctx)
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			writeJSON(w, http.StatusGatewayTimeout, map[string]string{"code": "inventory_timeout"})
		case err != nil:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "inventory_collection_failed"})
		default:
			writeJSON(w, http.StatusOK, result)
		}
	})

	expected := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		scheme, value, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		presented := sha256.Sum256([]byte(value))
		if token == "" || !strings.EqualFold(scheme, "Bearer") ||
			subtle.ConstantTimeCompare(presented[:], expected[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
