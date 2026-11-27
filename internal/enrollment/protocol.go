package enrollment

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/url"
	"strings"

	"migrationagent-windows/internal/inventory"
)

const (
	ReportPath  = "/v1/agent-reports"
	MaxReport   = 8 << 20
	MaxTrustPEM = 4096
)

// Configuration is provisioned only into the private service directory.
type Configuration struct {
	Origin      string `json:"origin"`
	MigrationID string `json:"migrationId"`
	Code        string `json:"code"`
	TrustPEM    string `json:"trustPem,omitempty"`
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

// TrustPool uses the Windows system roots when no certificate is provisioned.
// A provisioned certificate narrows trust to this agent's controller connection.
func TrustPool(trustPEM string) (*x509.CertPool, error) {
	if trustPEM == "" {
		return nil, nil
	}
	if len(trustPEM) > MaxTrustPEM {
		return nil, errors.New("agent trust certificate exceeds the size limit")
	}
	text := strings.TrimSpace(trustPEM)
	block, rest := pem.Decode([]byte(text))
	if !strings.HasPrefix(text, "-----BEGIN CERTIFICATE-----") || block == nil ||
		block.Type != "CERTIFICATE" || len(block.Headers) != 0 || strings.TrimSpace(string(rest)) != "" {
		return nil, errors.New("agent trust requires a single PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, errors.New("invalid agent trust certificate")
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return roots, nil
}
