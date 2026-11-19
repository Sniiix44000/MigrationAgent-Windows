package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"migrationagent-windows/internal/inventory"
)

// This test queries real Windows metadata and is opt-in for qualification runs.
func TestWindowsInventoryOverHTTP(t *testing.T) {
	if os.Getenv("MIGRATION_AGENT_INTEGRATION") != "1" {
		t.Skip("set MIGRATION_AGENT_INTEGRATION=1 to query local Windows")
	}

	const token = "integration-test-token"
	server := httptest.NewServer(NewHandler(inventory.NewLocalProvider(os.Stderr), token))
	defer server.Close()

	req, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+"/v1/inventory", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unexpected API status: %s", response.Status)
	}

	var result inventory.Inventory
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.SchemaVersion != 1 || result.Host.WindowsBuild == "" {
		t.Fatalf("invalid schema version or Windows build")
	}
	t.Logf("Windows build %s | disks: %d, partitions: %d, volumes: %d, adapters: %d, features: %d, applications: %d, issues: %d",
		result.Host.WindowsBuild, len(result.Disks), len(result.Partitions), len(result.Volumes),
		len(result.NetworkAdapters), len(result.WindowsFeatures), len(result.Applications), len(result.Issues))
}
