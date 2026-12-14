package profile

import (
	"context"

	"github.com/google/uuid"
)

// Availability reports whether an observability surface is readable right now
// and, when it is not, why. It stays truthful instead of inventing values that
// only a worker runtime could produce.
type Availability struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
}

// Observability is the truthful read contract behind the T-005 detail screen.
// Telemetry, logs and backup report as unavailable until a worker runtime
// (Phase 5) can produce them; the active session comes from the real lease row
// so the UI can show a session timer without fabrication.
type Observability struct {
	DeviceID  uuid.UUID    `json:"device_id"`
	Lease     *Lease       `json:"lease,omitempty"`
	Telemetry Availability `json:"telemetry"`
	Logs      Availability `json:"logs"`
	Backup    Availability `json:"backup"`
}

// Observability returns the current, honest observability snapshot for one
// tenant-owned device.
func (s *Service) Observability(ctx context.Context, tenantID, profileID uuid.UUID) (Observability, error) {
	if _, err := s.Get(ctx, tenantID, profileID); err != nil {
		return Observability{}, err
	}
	active, err := s.leases.ActiveLease(ctx, tenantID, profileID)
	if err != nil {
		return Observability{}, err
	}
	unavailable := Availability{Available: false, Reason: "worker_required"}
	return Observability{
		DeviceID:  profileID,
		Lease:     active,
		Telemetry: unavailable,
		Logs:      unavailable,
		Backup:    unavailable,
	}, nil
}
