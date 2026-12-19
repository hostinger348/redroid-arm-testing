package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/events"
	"github.com/zelodroid/control-plane/internal/httpx"
)

const bindingColumns = `profile_id,account_id,account_label,bound_at,bound_by`

type accountBinding struct {
	ProfileID    uuid.UUID `json:"profile_id"`
	AccountID    string    `json:"account_id"`
	AccountLabel string    `json:"account_label"`
	BoundAt      time.Time `json:"bound_at"`
	BoundBy      uuid.UUID `json:"bound_by"`
}

func scanBinding(row pgx.Row) (accountBinding, error) {
	var b accountBinding
	err := row.Scan(&b.ProfileID, &b.AccountID, &b.AccountLabel, &b.BoundAt, &b.BoundBy)
	return b, err
}

func (a *API) listAccounts(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	rows, err := a.pool.Query(r.Context(), `SELECT `+bindingColumns+` FROM profile_account_bindings WHERE tenant_id=$1 ORDER BY bound_at`, principal.TenantID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer rows.Close()
	bindings := make([]accountBinding, 0)
	for rows.Next() {
		binding, err := scanBinding(rows)
		if err != nil {
			a.mapError(w, r, err)
			return
		}
		bindings = append(bindings, binding)
	}
	if err := rows.Err(); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"accounts": bindings})
}
func (a *API) getAccountBinding(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if _, err := a.profiles.Get(r.Context(), principal.TenantID, id); err != nil {
		a.mapError(w, r, err)
		return
	}
	binding, err := scanBinding(a.pool.QueryRow(r.Context(), `SELECT `+bindingColumns+` FROM profile_account_bindings WHERE tenant_id=$1 AND profile_id=$2`, principal.TenantID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"binding": nil})
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"binding": binding})
}
func (a *API) bindAccount(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var request struct {
		AccountID     string `json:"account_id"`
		AccountLabel  string `json:"account_label"`
		ConfirmShared bool   `json:"confirm_shared"`
	}
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	request.AccountID = strings.TrimSpace(request.AccountID)
	request.AccountLabel = strings.TrimSpace(request.AccountLabel)
	if request.AccountLabel == "" {
		request.AccountLabel = request.AccountID
	}
	if request.AccountID == "" || utf8.RuneCountInString(request.AccountID) > 160 || utf8.RuneCountInString(request.AccountLabel) > 160 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Account ID and label must be valid nonempty values of at most 160 characters.")
		return
	}
	tx, err := db.Begin(r.Context(), a.pool)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	var state string
	err = tx.QueryRow(r.Context(), `SELECT state FROM profiles WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, id, principal.TenantID).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "Profile not found.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if state == "destroyed" {
		httpx.Fail(w, r, http.StatusConflict, "state_conflict", "Destroyed profile cannot be bound.")
		return
	}
	if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, principal.TenantID.String()+":"+request.AccountID); err != nil {
		a.mapError(w, r, err)
		return
	}
	var duplicate bool
	err = tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM profile_account_bindings WHERE tenant_id=$1 AND account_id=$2 AND profile_id<>$3)`, principal.TenantID, request.AccountID, id).Scan(&duplicate)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if duplicate && !request.ConfirmShared {
		httpx.Fail(w, r, http.StatusConflict, "account_already_bound", "Account is already bound. Explicit shared binding confirmation is required.")
		return
	}
	binding, err := scanBinding(tx.QueryRow(r.Context(), `INSERT INTO profile_account_bindings(profile_id,tenant_id,account_id,account_label,bound_by) VALUES($1,$2,$3,$4,$5) ON CONFLICT (profile_id) DO NOTHING RETURNING `+bindingColumns, id, principal.TenantID, request.AccountID, request.AccountLabel, principal.SubjectID))
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, http.StatusConflict, "state_conflict", "Profile already has an account. Unbind it before binding another.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if _, err := events.Publish(r.Context(), tx, principal.TenantID, "device.account.bound", map[string]any{"device_id": id}); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "device.account.bound", "device", id.String(), http.StatusCreated, nil)
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"binding": binding})
}
func (a *API) unbindAccount(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if _, err := a.profiles.Get(r.Context(), principal.TenantID, id); err != nil {
		a.mapError(w, r, err)
		return
	}
	tx, err := db.Begin(r.Context(), a.pool)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(), `DELETE FROM profile_account_bindings WHERE tenant_id=$1 AND profile_id=$2`, principal.TenantID, id); err != nil {
		a.mapError(w, r, err)
		return
	}
	if _, err := events.Publish(r.Context(), tx, principal.TenantID, "device.account.unbound", map[string]any{"device_id": id}); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "device.account.unbound", "device", id.String(), http.StatusOK, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"unbound": true})
}
