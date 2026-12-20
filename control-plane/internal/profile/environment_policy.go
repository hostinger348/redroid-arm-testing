package profile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Select a policy only for this profile's tenant and declared runtime version.
// Staging/canary assignments supersede the active revision on trial profiles.
func (s *Service) selectedPolicy(ctx context.Context, tx pgx.Tx, lease Lease) (uuid.UUID, string, string, int, error) {
	var id uuid.UUID
	var doc, signature string
	var version int
	err := tx.QueryRow(ctx, `SELECT ep.id,ep.document::text,ep.signature,ep.version FROM profiles p JOIN environment_policies ep ON ep.tenant_id=p.tenant_id AND ep.document->>'target_platform'=p.execution_backend AND (ep.document->>'android_version')::int=p.android_version WHERE p.id=$1 AND p.tenant_id=$2 AND (ep.state='active' OR EXISTS(SELECT 1 FROM environment_policy_trials t WHERE t.policy_id=ep.id AND t.profile_id=p.id AND (t.phase=ep.state OR (ep.state='canary' AND t.phase='staging')))) ORDER BY (ep.state<>'active') DESC,ep.version DESC LIMIT 1`, lease.ProfileID, lease.TenantID).Scan(&id, &doc, &signature, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", "", 0, nil
	}
	return id, doc, signature, version, err
}

func (s *Service) rejectLegacyPolicy(ctx context.Context, tx pgx.Tx, lease Lease) error {
	id, _, _, _, err := s.selectedPolicy(ctx, tx, lease)
	if err != nil {
		return err
	}
	if id != uuid.Nil {
		return fmt.Errorf("%w: policy requires an isolated policy-capable worker", ErrStateConflict)
	}
	return nil
}

func (s *Service) AttachEnvironmentPolicy(ctx context.Context, tx pgx.Tx, lease Lease, payload map[string]any) error {
	id, doc, signature, version, err := s.selectedPolicy(ctx, tx, lease)
	if err != nil || id == uuid.Nil {
		return err
	}
	if s.verifyPolicy == nil || !s.verifyPolicy([]byte(fmt.Sprintf("%s\n%s\n%d\n%s", lease.TenantID, id, version, doc)), signature) {
		return fmt.Errorf("%w: invalid environment policy signature", ErrStateConflict)
	}
	var capable bool
	if err = tx.QueryRow(ctx, `SELECT COALESCE(capabilities @> '{"environment_policy":true}'::jsonb,false) FROM workers WHERE id=$1`, lease.WorkerID).Scan(&capable); err != nil {
		return err
	}
	if !capable {
		return fmt.Errorf("%w: selected worker does not support environment policies", ErrStateConflict)
	}
	payload["policy_id"] = id.String()
	payload["environment_policy"] = json.RawMessage(doc)
	return nil
}
