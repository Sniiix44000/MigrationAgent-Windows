package controller

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"migrationagent-windows/internal/enrollment"
)

type agentIdentity struct {
	CodeHash  string    `json:"codeHash,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	TokenHash string    `json:"tokenHash,omitempty"`
}

func secretHash(secret string) string {
	hash := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(hash[:])
}

func (e *Engine) issueEnrollment(s *state, m *Migration, now time.Time) (*enrollment.Configuration, error) {
	if m.AgentReady || s.Enrollments[m.ID].TokenHash != "" {
		return nil, problem{"l’agent est déjà enrôlé pour cette source"}
	}
	code := enrollment.Secret()
	s.Enrollments[m.ID] = agentIdentity{CodeHash: secretHash(code), ExpiresAt: now.Add(time.Hour)}
	return &enrollment.Configuration{Origin: e.agentOrigin, MigrationID: m.ID, Code: code, TrustPEM: e.agentTrustPEM}, nil
}

func (e *Engine) receiveAgentReport(w http.ResponseWriter, r *http.Request) {
	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !enrollment.ValidSecret(secret) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var report enrollment.Report
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, enrollment.MaxReport))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil || decoder.Decode(new(any)) != io.EOF ||
		report.Inventory.SchemaVersion != 1 || strings.TrimSpace(report.Inventory.Host.WindowsCaption) == "" {
		respond(w, http.StatusBadRequest, map[string]string{"code": "AGENT_INVENTORY_INVALID", "error": "Le rapport d’inventaire est invalide."})
		return
	}
	now := time.Now().UTC()
	hash := secretHash(secret)
	err := e.store.Update(r.Context(), func(s *state) error {
		m := s.Migrations[report.MigrationID]
		if m == nil {
			return errForbidden
		}
		registration := s.Enrollments[m.ID]
		if report.Identity == "" {
			if subtle.ConstantTimeCompare([]byte(registration.TokenHash), []byte(hash)) != 1 {
				return errForbidden
			}
		} else {
			if !enrollment.ValidSecret(report.Identity) || report.Identity == secret || !now.Before(registration.ExpiresAt) ||
				subtle.ConstantTimeCompare([]byte(registration.CodeHash), []byte(hash)) != 1 {
				return errForbidden
			}
			s.Enrollments[m.ID] = agentIdentity{TokenHash: secretHash(report.Identity)}
			s.Audit = append(s.Audit, Event{At: now, Actor: "agent", Step: m.ID, Action: "agent_enrolled"})
		}
		summary := summarizeInventory(report.Inventory, now)
		if m.Inventory == nil || m.Inventory.ObservedAt == nil || !m.Inventory.ObservedAt.After(now) {
			m.Inventory = &summary
		}
		m.AgentReady = true
		return nil
	})
	switch {
	case errors.Is(err, errForbidden):
		w.WriteHeader(http.StatusUnauthorized)
	case err != nil:
		sendError(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (e *Engine) waitForEnrollment(ctx context.Context, migration string) (Metrics, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		var metrics Metrics
		if err := e.store.View(ctx, func(s *state) error {
			if m := s.Migrations[migration]; m != nil && s.Enrollments[migration].TokenHash != "" {
				metrics.Inventory = m.Inventory
			}
			return nil
		}); err != nil {
			return Metrics{}, err
		}
		if metrics.Inventory != nil {
			return metrics, nil
		}
		select {
		case <-ctx.Done():
			return Metrics{}, hookFailure("enrollment_timeout")
		case <-ticker.C:
		}
	}
}
