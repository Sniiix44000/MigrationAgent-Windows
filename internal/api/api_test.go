package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"migrationagent-windows/internal/inventory"
)

type collector func(context.Context) (inventory.Inventory, error)

func (c collector) Collect(ctx context.Context) (inventory.Inventory, error) {
	return c(ctx)
}

func TestInventoryRequiresBearerToken(t *testing.T) {
	var calls atomic.Int32
	handler := NewHandler(collector(func(context.Context) (inventory.Inventory, error) {
		calls.Add(1)
		return inventory.Inventory{SchemaVersion: 1}, nil
	}), "fixture-token")

	for _, tc := range []struct {
		auth   string
		status int
	}{
		{"", http.StatusUnauthorized},
		{"Bearer wrong", http.StatusUnauthorized},
		{"Bearer fixture-token", http.StatusOK},
	} {
		req := httptest.NewRequest("GET", "/v1/inventory", nil)
		req.Header.Set("Authorization", tc.auth)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != tc.status || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d headers=%v", res.Code, res.Header())
		}
		if res.Code == http.StatusOK {
			var result inventory.Inventory
			if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil || result.SchemaVersion != 1 {
				t.Fatalf("invalid inventory response %q (%v)", res.Body.String(), err)
			}
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("collect called %d times", calls.Load())
	}
}

func TestInventoryDoesNotExposeProviderErrors(t *testing.T) {
	handler := NewHandler(collector(func(context.Context) (inventory.Inventory, error) {
		return inventory.Inventory{}, errors.New("private provider details")
	}), "fixture-token")
	req := httptest.NewRequest("GET", "/v1/inventory", nil)
	req.Header.Set("Authorization", "Bearer fixture-token")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)

	if res.Code != http.StatusInternalServerError ||
		!strings.Contains(res.Body.String(), "inventory_collection_failed") ||
		strings.Contains(res.Body.String(), "private provider details") {
		t.Fatalf("status=%d body=%q", res.Code, res.Body.String())
	}
}
