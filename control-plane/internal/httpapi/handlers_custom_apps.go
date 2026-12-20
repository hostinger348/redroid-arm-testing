package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/httpx"
)

const appColumns = `id, package_name, display_name, version, min_android, signature_sha256, file_sha256, file_size_bytes, uploaded_at`

type customApp struct {
	ID                uuid.UUID `json:"id"`
	PackageName       string    `json:"package_name"`
	DisplayName       string    `json:"display_name"`
	Version           string    `json:"version"`
	MinAndroid        int       `json:"min_android_sdk"`
	SignatureSHA256   string    `json:"signature_sha256"`
	FileSHA256        string    `json:"file_sha256"`
	FileSize          int64     `json:"file_size_bytes"`
	UploadedAt        time.Time `json:"uploaded_at"`
	SignatureMismatch bool      `json:"signature_mismatch"`
}

func scanCustomApp(row pgx.Row) (customApp, error) {
	var app customApp
	err := row.Scan(&app.ID, &app.PackageName, &app.DisplayName, &app.Version, &app.MinAndroid,
		&app.SignatureSHA256, &app.FileSHA256, &app.FileSize, &app.UploadedAt)
	return app, err
}

func (a *API) listCustomApps(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	rows, err := a.pool.Query(r.Context(), `SELECT `+appColumns+` FROM custom_apps WHERE tenant_id=$1 ORDER BY uploaded_at DESC,id`, principal.TenantID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer rows.Close()
	apps := make([]customApp, 0)
	for rows.Next() {
		app, err := scanCustomApp(rows)
		if err != nil {
			a.mapError(w, r, err)
			return
		}
		apps = append(apps, app)
	}
	if err = rows.Err(); err != nil {
		a.mapError(w, r, err)
		return
	}
	// A package/version can have more than one verified signer. Surface this
	// explicitly in the library so operators can select the intended build.
	type packageVersion struct{ Package, Version string }
	signatures := make(map[packageVersion]string)
	mismatches := make(map[packageVersion]bool)
	for _, app := range apps {
		key := packageVersion{app.PackageName, app.Version}
		if first, ok := signatures[key]; ok && first != app.SignatureSHA256 {
			mismatches[key] = true
		}
		signatures[key] = app.SignatureSHA256
	}
	for i := range apps {
		apps[i].SignatureMismatch = mismatches[packageVersion{apps[i].PackageName, apps[i].Version}]
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"apps": apps})
}

func readVerifiedAPK(w http.ResponseWriter, r *http.Request) ([]byte, apkMetadata, bool) {
	var empty apkMetadata
	contentType := r.Header.Get("Content-Type")
	isAAB := strings.HasPrefix(contentType, "application/vnd.android.aab")
	if !isAAB && !strings.HasPrefix(contentType, "application/vnd.android.package-archive") {
		httpx.Fail(w, r, http.StatusUnsupportedMediaType, "invalid_request", "Upload an APK (application/vnd.android.package-archive) or an AAB (application/vnd.android.aab).")
		return nil, empty, false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAPKBytes))
	if err != nil || len(data) == 0 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "The APK is empty or exceeds the upload limit.")
		return nil, empty, false
	}
	if isAAB {
		converted, convertErr := convertAAB(r.Context(), data)
		if errors.Is(convertErr, errAABNotConfigured) {
			httpx.Fail(w, r, http.StatusServiceUnavailable, "aab_tools_unavailable", "AAB conversion requires bundletool, java and a deployment keystore.")
			return nil, empty, false
		}
		if convertErr != nil {
			httpx.Fail(w, r, http.StatusUnprocessableEntity, "invalid_aab", "The AAB could not be converted to a universal APK: "+convertErr.Error())
			return nil, empty, false
		}
		data = converted
	}
	for _, tool := range []string{"aapt", "apksigner"} {
		if _, err := exec.LookPath(tool); err != nil {
			httpx.Fail(w, r, http.StatusServiceUnavailable, "apk_tools_unavailable", "Android build tools are not configured.")
			return nil, empty, false
		}
	}
	metadata, err := inspectAPK(r.Context(), data)
	if err != nil {
		httpx.Fail(w, r, http.StatusUnprocessableEntity, "invalid_apk", "APK manifest or signature verification failed.")
		return nil, empty, false
	}
	return data, metadata, true
}

func (a *API) previewCustomApp(w http.ResponseWriter, r *http.Request) {
	data, metadata, ok := readVerifiedAPK(w, r)
	if !ok {
		return
	}
	digest := sha256.Sum256(data)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"app": map[string]any{"package_name": metadata.PackageName, "display_name": metadata.DisplayName, "version": metadata.Version, "min_android_sdk": metadata.MinAndroid, "signature_sha256": metadata.SignatureSHA256, "file_sha256": hex.EncodeToString(digest[:]), "file_size_bytes": len(data)}})
}

func (a *API) uploadCustomApp(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	data, metadata, ok := readVerifiedAPK(w, r)
	if !ok {
		return
	}
	digest := sha256.Sum256(data)
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, principal.TenantID.String()+":"+metadata.PackageName+":"+metadata.Version); err != nil {
		a.mapError(w, r, err)
		return
	}
	app, err := scanCustomApp(tx.QueryRow(r.Context(), `INSERT INTO custom_apps (tenant_id,uploaded_by,uploader_kind,package_name,display_name,version,min_android,signature_sha256,file_sha256,file_size_bytes,apk)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING `+appColumns,
		principal.TenantID, principal.SubjectID, string(principal.Kind), metadata.PackageName, metadata.DisplayName, metadata.Version, metadata.MinAndroid, metadata.SignatureSHA256, hex.EncodeToString(digest[:]), len(data), data))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		httpx.Fail(w, r, http.StatusConflict, "app_exists", "This package version and signature already exist.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM custom_apps WHERE tenant_id=$1 AND package_name=$2 AND version=$3 AND signature_sha256<>$4)`, principal.TenantID, app.PackageName, app.Version, app.SignatureSHA256).Scan(&app.SignatureMismatch); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "app.upload", "custom_app", app.ID.String(), http.StatusCreated, map[string]any{"file_sha256": app.FileSHA256})
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"app": app})
}

func (a *API) deleteCustomApp(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	tag, err := db.Conn(r.Context(), a.pool).Exec(r.Context(), `DELETE FROM custom_apps WHERE id=$1 AND tenant_id=$2 AND ((uploaded_by=$3 AND uploader_kind=$4) OR $5)`, id, principal.TenantID, principal.SubjectID, string(principal.Kind), principal.IsHuman() && principal.Role == "admin")
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "The custom app is not available to this caller.")
		return
	}
	a.recordPrincipalAudit(r, principal, "app.delete", "custom_app", id.String(), http.StatusOK, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (a *API) installDeviceApp(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var request struct {
		AppID string `json:"app_id"`
	}
	if err := httpx.DecodeJSON(w, r, &request); err != nil || request.AppID == "" {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "An app ID is required.")
		return
	}
	workerID, err := a.profiles.ActiveWorkerID(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	payload, err := a.appInstallPayload(r.Context(), db.Conn(r.Context(), a.pool), principal.TenantID, deviceID, request.AppID)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "The requested app has no approved APK available.")
		return
	}
	if errors.Is(err, errInstallAPK) {
		httpx.Fail(w, r, http.StatusUnprocessableEntity, "invalid_apk", "The configured catalog APK failed verification.")
		return
	}
	if errors.Is(err, errPolicyApp) {
		httpx.Fail(w, r, 403, "policy_app_denied", "Application is excluded by the environment policy.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	command, err := a.workers.EnqueueCommand(r.Context(), workerID, "apps.install", payload)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "device.apps.install", "device", deviceID.String(), http.StatusAccepted, map[string]any{"command_id": command.ID.String(), "app_id": request.AppID})
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"command_id": command.ID, "state": command.State})
}

var errInstallAPK = errors.New("catalog APK verification failed")
var errPolicyApp = errors.New("application excluded by environment policy")

func (a *API) appInstallPayload(ctx context.Context, conn db.Connection, tenantID, deviceID uuid.UUID, appID string) (map[string]string, error) {
	payload := map[string]string{"device_id": deviceID.String()}
	if id, parseErr := uuid.Parse(appID); parseErr == nil {
		app, err := scanCustomApp(conn.QueryRow(ctx, `SELECT `+appColumns+` FROM custom_apps WHERE id=$1 AND tenant_id=$2`, id, tenantID))
		if err != nil {
			return nil, err
		}
		payload["app_id"], payload["package_name"], payload["file_sha256"] = app.ID.String(), app.PackageName, app.FileSHA256
		payload["version"] = app.Version
		payload["source"] = "custom_upload"
	} else {
		entry, err := lookupCatalog(appID)
		if err != nil || !entry.Available {
			return nil, pgx.ErrNoRows
		}
		if err := entry.verifyAPK(ctx); err != nil {
			return nil, errInstallAPK
		}
		payload["catalog_id"], payload["package_name"], payload["file_sha256"] = entry.ID, entry.PackageName, entry.FileSHA256
		payload["version"] = entry.Version
		payload["source"] = "catalog"
		if entry.isBundle() {
			payload["bundle"] = "true"
		}
	}
	limits, err := policyLimitsForProfile(ctx, conn, tenantID, deviceID)
	if err != nil {
		return nil, err
	}
	if !limits.permitsApp(payload["package_name"]) {
		return nil, errPolicyApp
	}
	return payload, nil
}

func (a *API) workerDownloadAPK(w http.ResponseWriter, r *http.Request) {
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
	command, err := a.workers.GetCommand(r.Context(), workerID, commandID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if command.Type != "apps.install" || command.State != "dispatched" {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "No active APK download for this command.")
		return
	}
	var payload struct {
		AppID      uuid.UUID `json:"app_id"`
		DeviceID   uuid.UUID `json:"device_id"`
		CatalogID  string    `json:"catalog_id"`
		FileSHA256 string    `json:"file_sha256"`
	}
	if json.Unmarshal(command.Payload, &payload) != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Invalid install command.")
		return
	}
	var data []byte
	if payload.CatalogID != "" {
		var active bool
		err = a.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM leases WHERE profile_id=$1 AND worker_id=$2 AND state='active' AND expires_at>now())`, payload.DeviceID, workerID).Scan(&active)
		if err != nil {
			a.mapError(w, r, err)
			return
		}
		if !active {
			httpx.Fail(w, r, http.StatusNotFound, "not_found", "APK or active lease not found.")
			return
		}
		entry, lookupErr := lookupCatalog(payload.CatalogID)
		if lookupErr != nil || entry.FileSHA256 != payload.FileSHA256 {
			httpx.Fail(w, r, http.StatusNotFound, "not_found", "The pinned catalog APK is no longer available.")
			return
		}
		data, err = entry.readAPK()
		if err != nil {
			httpx.Fail(w, r, http.StatusBadGateway, "apk_unavailable", "The pinned catalog APK could not be read.")
			return
		}
	} else {
		err = a.pool.QueryRow(r.Context(), `SELECT a.apk FROM custom_apps a JOIN profiles p ON p.tenant_id=a.tenant_id JOIN leases l ON l.profile_id=p.id AND l.tenant_id=p.tenant_id WHERE a.id=$1 AND p.id=$2 AND l.worker_id=$3 AND l.state='active' AND l.expires_at>now()`, payload.AppID, payload.DeviceID, workerID).Scan(&data)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "APK or active lease not found.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
