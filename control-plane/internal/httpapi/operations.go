package httpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
)

func rollbackDecision(now time.Time, deployed *time.Time) (string, string) {
	if deployed == nil || now.Sub(*deployed) > 180*time.Minute {
		return "investigate", "No deployment within the last 180 minutes."
	}
	if now.Sub(*deployed) <= 60*time.Minute {
		return "rollback", "Identity leak detected within 60 minutes of deployment."
	}
	return "compare_pending", "Identity leak detected 60–180 minutes after deployment; compare stack frames with the change set."
}

func recordIdentityIncident(ctx context.Context, tx pgx.Tx, tenant, profileID, leaseID uuid.UUID, ip string) error {
	var deployed *time.Time
	var revision *string
	err := tx.QueryRow(ctx, `SELECT revision,completed_at FROM operations_deployments WHERE completed_at<=now() ORDER BY completed_at DESC LIMIT 1`).Scan(&revision, &deployed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	decision, rationale := rollbackDecision(time.Now().UTC(), deployed)
	var incident uuid.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO operations_incidents(tenant_id,profile_id,lease_id,egress_ip,deploy_revision,rollback_decision,rationale) VALUES($1,$2,$3,$4::inet,$5,$6,$7) RETURNING id`, tenant, profileID, leaseID, ip, revision, decision, rationale).Scan(&incident); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO operations_quarantine(egress_ip,incident_id,expires_at) VALUES($1::inet,$2,now()+interval '24 hours') ON CONFLICT(egress_ip) DO UPDATE SET incident_id=EXCLUDED.incident_id,expires_at=GREATEST(operations_quarantine.expires_at,EXCLUDED.expires_at)`, ip, incident); err != nil {
		return err
	}
	return queueOperationsNotice(ctx, tx, map[string]any{"type": "p0_identity_leak", "incident_id": incident, "tenant_id": tenant, "device_id": profileID, "decision": decision, "rationale": rationale, "tenant_disclosure_due_at": time.Now().UTC().Add(24 * time.Hour)})
}

func (a *API) workerEgressCheck(w http.ResponseWriter, r *http.Request) {
	worker, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	var request struct {
		DeviceID uuid.UUID `json:"device_id"`
		LeaseID  uuid.UUID `json:"lease_id"`
		IP       string    `json:"egress_ip"`
	}
	if err := httpx.DecodeJSON(w, r, &request); err != nil || net.ParseIP(request.IP) == nil || request.DeviceID == uuid.Nil || request.LeaseID == uuid.Nil {
		httpx.Fail(w, r, 400, "invalid_request", "Valid runtime lease and egress IP required.")
		return
	}
	var permitted bool
	if err := a.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM leases WHERE id=$1 AND profile_id=$2 AND worker_id=$3 AND state='active' AND expires_at>now()) AND NOT EXISTS(SELECT 1 FROM operations_quarantine WHERE egress_ip=$4::inet AND expires_at>now())`, request.LeaseID, request.DeviceID, worker, net.ParseIP(request.IP).String()).Scan(&permitted); err != nil {
		a.mapError(w, r, err)
		return
	}
	if !permitted {
		httpx.Fail(w, r, 409, "egress_unavailable", "Egress assignment is quarantined or lease is inactive.")
		return
	}
	httpx.WriteJSON(w, 200, map[string]bool{"allowed": true})
}

func (a *API) operationStatus(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	ctx := r.Context()
	var slo, incidents, alerts json.RawMessage
	if err := a.pool.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(s) ORDER BY indicator,dimension),'[]'::jsonb) FROM operations_slo s`).Scan(&slo); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := a.pool.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_object('id',id,'profile_id',profile_id,'egress_ip',host(egress_ip),'detected_at',detected_at,'rollback_decision',rollback_decision,'rationale',rationale,'postmortem',postmortem,'prevention',prevention,'tenant_notified_at',tenant_notified_at,'regression_sessions',regression_sessions,'regression_leaks',regression_leaks,'resolved_at',resolved_at,'rollback_revision',rollback_revision,'rollback_completed_at',rollback_completed_at) ORDER BY detected_at DESC),'[]'::jsonb) FROM (SELECT * FROM operations_incidents WHERE tenant_id=$1 ORDER BY detected_at DESC LIMIT 100) i`, principal.TenantID).Scan(&incidents); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := a.pool.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(x) ORDER BY opened_at DESC),'[]'::jsonb) FROM operations_alerts x WHERE resolved_at IS NULL`).Scan(&alerts); err != nil {
		a.mapError(w, r, err)
		return
	}
	frozen, err := a.releaseFrozen(ctx)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"slo": slo, "incidents": incidents, "alerts": alerts, "deployment_frozen": frozen})
}

func (a *API) incidentTriage(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	var request struct {
		Overlap        *bool  `json:"stack_overlap"`
		Postmortem     string `json:"postmortem"`
		Prevention     string `json:"prevention"`
		TenantNotified bool   `json:"tenant_notified"`
	}
	if err := httpx.DecodeJSON(w, r, &request); err != nil || len(request.Postmortem) > 20000 || len(request.Prevention) > 20000 {
		httpx.Fail(w, r, 400, "invalid_request", "Invalid incident triage.")
		return
	}
	var decision, rationale *string
	if request.Overlap != nil {
		d, m := "investigate", "Stack frames do not overlap the deployment change set."
		if *request.Overlap {
			d, m = "rollback", "Stack frames overlap the deployment change set."
		}
		decision = &d
		rationale = &m
	}
	result, err := a.pool.Exec(r.Context(), `UPDATE operations_incidents SET rollback_decision=CASE WHEN rollback_decision='compare_pending' THEN COALESCE($3,rollback_decision) ELSE rollback_decision END,rationale=CASE WHEN rollback_decision='compare_pending' THEN COALESCE($4,rationale) ELSE rationale END,postmortem=COALESCE(NULLIF($5,''),postmortem),prevention=COALESCE(NULLIF($6,''),prevention),tenant_notified_at=CASE WHEN $7 THEN COALESCE(tenant_notified_at,now()) ELSE tenant_notified_at END WHERE id=$1 AND tenant_id=$2 AND resolved_at IS NULL`, id, principal.TenantID, decision, rationale, strings.TrimSpace(request.Postmortem), strings.TrimSpace(request.Prevention), request.TenantNotified)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if result.RowsAffected() == 0 {
		httpx.Fail(w, r, 404, "not_found", "Open incident not found.")
		return
	}
	a.recordAudit(r, principal.TenantID, "user", principal.SubjectID.String(), "operations.incident_triaged", "incident", id.String(), 200, nil)
	httpx.WriteJSON(w, 200, map[string]bool{"updated": true})
}

func (a *API) releaseFrozen(ctx context.Context) (bool, error) {
	var frozen bool
	err := a.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM operations_incidents WHERE resolved_at IS NULL) OR EXISTS(SELECT 1 FROM operations_alerts WHERE resolved_at IS NULL)`).Scan(&frozen)
	return frozen, err
}

func operationsAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := os.Getenv("ZELODROID_OPERATIONS_TOKEN")
		if token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			httpx.Fail(w, r, 401, "unauthenticated", "Operations token required.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *API) deploymentGate(w http.ResponseWriter, r *http.Request) {
	frozen, err := a.releaseFrozen(r.Context())
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]bool{"deployment_frozen": frozen})
}

func (a *API) recordDeployment(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Revision    string     `json:"revision"`
		CompletedAt time.Time  `json:"completed_at"`
		Action      string     `json:"action"`
		IncidentID  *uuid.UUID `json:"incident_id,omitempty"`
	}
	if err := httpx.DecodeJSON(w, r, &request); err != nil || strings.TrimSpace(request.Revision) == "" || len(request.Revision) > 128 || request.CompletedAt.IsZero() || request.CompletedAt.After(time.Now().Add(time.Minute)) || (request.Action != "deploy" && request.Action != "rollback" && request.Action != "critical") {
		httpx.Fail(w, r, 400, "invalid_request", "Valid deployment revision, completion time and action required.")
		return
	}
	frozen, err := a.releaseFrozen(r.Context())
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if frozen && request.Action == "deploy" {
		httpx.Fail(w, r, 409, "deployment_frozen", "Non-critical deployment is frozen.")
		return
	}
	if request.IncidentID != nil && (request.Action != "rollback" || *request.IncidentID == uuid.Nil) {
		httpx.Fail(w, r, 400, "invalid_request", "Incident completion requires a rollback action.")
		return
	}
	ctx := r.Context()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if request.IncidentID != nil {
		result, err := tx.Exec(ctx, `UPDATE operations_incidents SET rollback_revision=$2,rollback_completed_at=$3 WHERE id=$1 AND resolved_at IS NULL AND rollback_decision='rollback' AND detected_at<=$3`, *request.IncidentID, request.Revision, request.CompletedAt)
		if err != nil {
			a.mapError(w, r, err)
			return
		}
		if result.RowsAffected() == 0 {
			httpx.Fail(w, r, 409, "rollback_unrecorded", "Open rollback-required incident and a completion time after detection are required.")
			return
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO operations_deployments(revision,completed_at) VALUES($1,$2) ON CONFLICT(revision) DO UPDATE SET completed_at=GREATEST(operations_deployments.completed_at,EXCLUDED.completed_at)`, request.Revision, request.CompletedAt); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 201, map[string]bool{"recorded": true})
}

func (a *API) incidentRegression(w http.ResponseWriter, r *http.Request) {
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	var request struct {
		Sessions int    `json:"sessions"`
		Leaks    int    `json:"leaks"`
		Evidence string `json:"evidence_reference"`
	}
	if err := httpx.DecodeJSON(w, r, &request); err != nil || request.Sessions < 1000 || request.Leaks != 0 || strings.TrimSpace(request.Evidence) == "" || len(request.Evidence) > 500 {
		httpx.Fail(w, r, 400, "invalid_request", "A verified reference to at least 1000 zero-leak chaos sessions is required.")
		return
	}
	result, err := a.pool.Exec(r.Context(), `UPDATE operations_incidents SET regression_sessions=$2,regression_leaks=$3,regression_reference=$4,resolved_at=now() WHERE id=$1 AND resolved_at IS NULL AND NULLIF(postmortem,'') IS NOT NULL AND NULLIF(prevention,'') IS NOT NULL AND tenant_notified_at IS NOT NULL AND rollback_decision<>'compare_pending' AND (rollback_decision<>'rollback' OR rollback_completed_at IS NOT NULL)`, id, request.Sessions, request.Leaks, request.Evidence)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if result.RowsAffected() == 0 {
		httpx.Fail(w, r, 409, "incident_unresolved", "Incident triage, postmortem, prevention, tenant disclosure and any required rollback completion must be recorded.")
		return
	}
	httpx.WriteJSON(w, 200, map[string]bool{"resolved": true})
}

// Notifications are durable and only dispatched to an explicitly configured
// webhook. Failures preserve the outbox and use bounded retry backoff.
func (a *API) deliverOperationsNotifications(ctx context.Context) {
	endpoint := os.Getenv("ZELODROID_OPERATIONS_WEBHOOK_URL")
	if endpoint == "" {
		return
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1"))) {
		a.logger.Warn("operations notification endpoint invalid")
		return
	}
	for i := 0; i < 10; i++ {
		if err := a.deliverOneNotice(ctx, endpoint); err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				a.logger.Warn("operations notification pending")
			}
			return
		}
	}
}
func (a *API) deliverOneNotice(ctx context.Context, endpoint string) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var id uuid.UUID
	var payload []byte
	var attempts int
	if err := tx.QueryRow(ctx, `SELECT id,payload,attempts FROM operations_notifications WHERE delivered_at IS NULL AND next_attempt_at<=now() ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&id, &payload, &attempts); err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", id.String())
	if token := os.Getenv("ZELODROID_OPERATIONS_WEBHOOK_TOKEN"); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	ok := false
	if err == nil {
		response.Body.Close()
		ok = response.StatusCode >= 200 && response.StatusCode < 300
	}
	if ok {
		_, err = tx.Exec(ctx, `UPDATE operations_notifications SET delivered_at=now(),attempts=attempts+1 WHERE id=$1`, id)
	} else {
		delay := min(3600, 60*(1<<min(attempts, 6)))
		_, err = tx.Exec(ctx, `UPDATE operations_notifications SET attempts=attempts+1,next_attempt_at=now()+$2::int*interval '1 second' WHERE id=$1`, id, delay)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
