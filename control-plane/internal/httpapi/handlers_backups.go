package httpapi

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
)

func (a *API) createBackup(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	item, err := a.backups.Create(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "device.backup_created", "device", deviceID.String(), http.StatusCreated, map[string]any{
		"backup_id": item.ID.String(),
	})
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"backup": item})
}

func (a *API) listBackups(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 1 || parsed > 200 {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 200.")
			return
		}
		limit = parsed
	}
	items, err := a.backups.List(r.Context(), principal.TenantID, deviceID, limit)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"backups": items})
}

func (a *API) restoreBackup(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	backupID, err := routeID(r, "backup_id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	item, err := a.backups.Restore(r.Context(), principal.TenantID, deviceID, backupID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "device.backup_restored", "device", deviceID.String(), http.StatusCreated, map[string]any{
		"backup_id":  backupID.String(),
		"restore_id": item.ID.String(),
	})
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"restore": item})
}

// exportBackup streams the encrypted checkpoint artifact of a completed
// backup. Capture itself is worker-side (Phase 8); until a worker reports a
// storage reference and digest the export fails closed.
func (a *API) exportBackup(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	backupID, err := routeID(r, "backup_id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	item, err := a.backups.Get(r.Context(), principal.TenantID, deviceID, backupID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if item.State != "completed" {
		httpx.Fail(w, r, http.StatusConflict, "snapshot_not_completed", "The snapshot is not completed.")
		return
	}
	if item.StorageRef == nil || item.SHA256 == nil {
		httpx.Fail(w, r, http.StatusConflict, "snapshot_artifact_missing", "The snapshot artifact has not been captured by a worker.")
		return
	}
	ref, err := url.Parse(*item.StorageRef)
	if err != nil || ref.Scheme != "s3" || ref.Host == "" || strings.TrimPrefix(ref.Path, "/") == "" {
		httpx.Fail(w, r, http.StatusConflict, "snapshot_ref_invalid", "The snapshot storage reference is not an S3 object.")
		return
	}
	store, err := configuredArtifactStore()
	if err != nil || store == nil {
		httpx.Fail(w, r, http.StatusServiceUnavailable, "artifact_unavailable", "S3 artifact storage is not available.")
		return
	}
	if ref.Host != store.bucket {
		httpx.Fail(w, r, http.StatusConflict, "snapshot_store_mismatch", "The snapshot lives outside the configured artifact bucket.")
		return
	}
	data, err := store.get(r.Context(), strings.TrimPrefix(ref.Path, "/"), *item.SHA256)
	if err != nil {
		httpx.Fail(w, r, http.StatusBadGateway, "artifact_unavailable", "Snapshot could not be retrieved or verified.")
		return
	}
	a.recordPrincipalAudit(r, principal, "device.snapshot_exported", "device", deviceID.String(), http.StatusOK, map[string]any{
		"backup_id":  backupID.String(),
		"size_bytes": len(data),
	})
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+backupID.String()+`.zelo"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-ZeloDroid-Sha256", *item.SHA256)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (a *API) listRestores(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 1 || parsed > 200 {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 200.")
			return
		}
		limit = parsed
	}
	items, err := a.backups.ListRestores(r.Context(), principal.TenantID, deviceID, limit)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"restores": items})
}
