package enrollment

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"

	"migrationagent-windows/internal/inventory"
)

const (
	ReportPath = "/v1/agent-reports"
	MaxReport  = 8 << 20
)

// Configuration is provisioned only into the private service directory.
type Configuration struct {
	Origin      string `json:"origin"`
	MigrationID string `json:"migrationId"`
	Code        string `json:"code"`
}

type Report struct {
	MigrationID string              `json:"migrationId"`
	Identity    string              `json:"identity,omitempty"`
	Inventory   inventory.Inventory `json:"inventory"`
}

func Secret() string {
	return base64.RawURLEncoding.EncodeToString(randBytes())
}

func randBytes() []byte {
	value := make([]byte, 32)
	_, _ = rand.Read(value)
	return value
}

func ValidSecret(value string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(decoded) == 32
}

func HTTPSOrigin(value string) (string, error) {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("an HTTPS controller origin is required")
	}
	return strings.TrimSuffix(u.String(), "/"), nil
}
