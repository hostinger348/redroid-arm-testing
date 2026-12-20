package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/httpx"
	"github.com/zelodroid/control-plane/internal/worker"
)

// createWorkerEnrollment is the operator-side one-time-code generator (T-008).
// The plaintext code is returned exactly once; only its digest is stored.
func (a *API) createWorkerEnrollment(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	var request struct {
		Name             string `json:"name"`
		CapacityProfiles int    `json:"capacity_profiles"`
	}
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	name := strings.TrimSpace(request.Name)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "name must be 1-120 characters.")
		return
	}
	if request.CapacityProfiles < 0 || request.CapacityProfiles > 100000 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "capacity_profiles must be between 0 and 100000.")
		return
	}
	item, code, err := a.workers.CreateEnrollment(r.Context(), name, request.CapacityProfiles, principal.TenantID, principal.SubjectID, a.cfg.EnrollmentTTL)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "worker.enrollment_created", "worker_enrollment", item.ID.String(), http.StatusCreated, map[string]any{
		"name": name,
	})
	w.Header().Set("X-ZeloDroid-One-Time-Secret", "true")
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"enrollment":      item,
		"enrollment_code": code,
	})
}

func (a *API) listWorkerEnrollments(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 200 {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 200.")
			return
		}
		limit = parsed
	}
	items, err := a.workers.ListEnrollments(r.Context(), principal.TenantID, limit)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"enrollments": items})
}

// authenticateWorker requires a client certificate that matches the worker id
// in the path. The TLS listener has already verified the chain against the
// worker CA; here we tie the leaf to exactly one enrolled worker.
func (a *API) authenticateWorker(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		workerID, err := routeID(r, "id")
		if err != nil {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "A valid worker client certificate is required.")
			return
		}
		ok, err := a.workers.Authenticate(r.Context(), workerID, r.TLS.PeerCertificates[0].Raw)
		if err != nil {
			if errors.Is(err, worker.ErrNotFound) {
				httpx.Fail(w, r, http.StatusNotFound, "not_found", "The worker does not exist.")
				return
			}
			a.mapError(w, r, err)
			return
		}
		if !ok {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "The client certificate does not match this worker.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// workerEnroll consumes a one-time enrollment code and signs the worker's CSR
// into its mTLS client identity (T-020/T-065).
func (a *API) workerEnroll(w http.ResponseWriter, r *http.Request) {
	var request struct {
		EnrollmentCode string          `json:"enrollment_code"`
		CSR            string          `json:"csr"`
		Endpoint       string          `json:"endpoint"`
		Capabilities   json.RawMessage `json:"capabilities"`
		AgentVersion   string          `json:"agent_version"`
		Architecture   string          `json:"architecture"`
	}
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if strings.TrimSpace(request.EnrollmentCode) == "" || strings.TrimSpace(request.CSR) == "" {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "enrollment_code and csr are required.")
		return
	}
	if utf8.RuneCountInString(request.Endpoint) > 500 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "endpoint must be at most 500 characters.")
		return
	}
	result, err := a.workers.Enroll(r.Context(), strings.TrimSpace(request.EnrollmentCode), request.CSR, worker.EnrollOptions{
		Endpoint:     strings.TrimSpace(request.Endpoint),
		Capabilities: request.Capabilities,
		AgentVersion: strings.TrimSpace(request.AgentVersion),
		Architecture: strings.TrimSpace(request.Architecture),
	})
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, result)
}

func (a *API) workerHeartbeat(w http.ResponseWriter, r *http.Request) {
	workerID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var request struct {
		Capabilities json.RawMessage   `json:"capabilities"`
		AgentVersion string            `json:"agent_version"`
		Architecture string            `json:"architecture"`
		Telemetry    []deviceTelemetry `json:"telemetry,omitempty"`
	}
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	item, commands, err := a.workers.Heartbeat(r.Context(), workerID, worker.HeartbeatInput{
		Capabilities: request.Capabilities,
		AgentVersion: request.AgentVersion,
		Architecture: request.Architecture,
	})
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := a.recordDeviceTelemetry(r.Context(), workerID, request.Telemetry); err != nil {
		a.logger.Warn("worker telemetry rejected", "worker_id", workerID.String())
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"worker": item, "commands": commands})
}

func (a *API) workerListCommands(w http.ResponseWriter, r *http.Request) {
	workerID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 1 || parsed > 100 {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 100.")
			return
		}
		limit = parsed
	}
	commands, err := a.workers.ClaimCommands(r.Context(), workerID, limit)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"commands": commands})
}

func (a *API) workerCommandResult(w http.ResponseWriter, r *http.Request) {
	workerID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	commandID, err := routeID(r, "command_id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var request struct {
		State  string          `json:"state"`
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	ctx := db.WithTransaction(r.Context(), tx)
	var fenced bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT state='expired' AND last_error IN ($3,'provider session expired','provider session ended') FROM worker_commands WHERE id=$1 AND worker_id=$2 FOR UPDATE),false)`, commandID, workerID, watchdogCommandError).Scan(&fenced); err != nil {
		a.mapError(w, r, err)
		return
	}
	if fenced {
		httpx.WriteJSON(w, http.StatusOK, map[string]bool{"accepted": false})
		return
	}
	command, err := a.workers.CompleteCommand(ctx, workerID, commandID, request.State, request.Result, request.Error)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if applyErr := a.profiles.ApplyRuntimeResult(ctx, tx, command); applyErr != nil {
		a.mapError(w, r, applyErr)
		return
	}
	if applyErr := a.applyAppResult(ctx, command); applyErr != nil {
		a.logger.Warn("app command result rejected", "command_id", command.ID.String(), "error", applyErr)
		httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "App result could not be recorded. Retry.")
		return
	}
	if applyErr := a.applyWorkflowResult(ctx, command); applyErr != nil {
		a.logger.Warn("workflow result rejected", "command_id", command.ID.String(), "error", applyErr)
		httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "Workflow result could not be recorded. Retry.")
		return
	}
	nativeSnapshot, applyErr := a.backups.ApplyNativeResult(ctx, command)
	if applyErr != nil {
		a.mapError(w, r, applyErr)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.mapError(w, r, err)
		return
	}
	// Route the worker's report into the domain state machine. A marker
	// mismatch is a recorded domain outcome, not a transport failure, so it is
	// logged rather than surfaced as an HTTP error.
	if !nativeSnapshot {
		if applyErr := a.backups.ApplyResult(r.Context(), command); applyErr != nil {
			a.logger.Warn("backup command result rejected",
				"command_id", command.ID.String(),
				"type", command.Type,
				"error", applyErr)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"command": command})
}
