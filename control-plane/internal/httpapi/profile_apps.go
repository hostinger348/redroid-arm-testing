package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/events"
	"github.com/zelodroid/control-plane/internal/worker"
)

type profileApp struct {
	PackageName string     `json:"package_name"`
	AppID       *string    `json:"app_id,omitempty"`
	Version     *string    `json:"version,omitempty"`
	Source      string     `json:"source"`
	State       string     `json:"state"`
	InstalledAt *time.Time `json:"installed_at,omitempty"`
}

func (a *API) appInventory(ctx context.Context, deviceID uuid.UUID, packages []string) ([]profileApp, error) {
	rows, err := a.pool.Query(ctx, `SELECT package_name,app_id,version,source,state,installed_at FROM profile_apps WHERE profile_id=$1`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := make(map[string]profileApp)
	for rows.Next() {
		var app profileApp
		if err := rows.Scan(&app.PackageName, &app.AppID, &app.Version, &app.Source, &app.State, &app.InstalledAt); err != nil {
			return nil, err
		}
		known[app.PackageName] = app
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := make([]profileApp, 0, len(packages))
	for _, pkg := range packages {
		app, ok := known[pkg]
		if !ok || app.State != "installed" {
			app = profileApp{PackageName: pkg, Source: "unknown", State: "installed"}
		}
		result = append(result, app)
	}
	return result, nil
}

// Apply successful package changes only for the command's own device and
// worker. A repeated or older worker report cannot overwrite a newer result.
func (a *API) applyAppResult(ctx context.Context, command worker.Command) error {
	if command.State != "succeeded" || (command.Type != "apps.install" && command.Type != "apps.uninstall") {
		return nil
	}
	var payload struct {
		DeviceID    uuid.UUID `json:"device_id"`
		PackageName string    `json:"package_name"`
		AppID       string    `json:"app_id"`
		CatalogID   string    `json:"catalog_id"`
		Version     string    `json:"version"`
		Source      string    `json:"source"`
	}
	var result struct {
		PackageName string `json:"package_name"`
		Installed   bool   `json:"installed"`
		Uninstalled bool   `json:"uninstalled"`
	}
	if json.Unmarshal(command.Payload, &payload) != nil || json.Unmarshal(command.Result, &result) != nil || result.PackageName != payload.PackageName || !appPackagePattern.MatchString(payload.PackageName) {
		return fmt.Errorf("invalid app result")
	}
	if command.Type == "apps.install" && !result.Installed || command.Type == "apps.uninstall" && !result.Uninstalled {
		return fmt.Errorf("app operation not confirmed")
	}
	tx, err := db.Begin(ctx, a.pool)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var tenant uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT tenant_id FROM profiles WHERE id=$1`, payload.DeviceID).Scan(&tenant); err != nil {
		return err
	}
	state := "installed"
	var tag pgconn.CommandTag
	if command.Type == "apps.install" {
		if payload.AppID == "" {
			payload.AppID = payload.CatalogID
		}
		if payload.Source != "catalog" && payload.Source != "custom_upload" {
			return fmt.Errorf("invalid app source")
		}
		tag, err = tx.Exec(ctx, `INSERT INTO profile_apps (profile_id,package_name,app_id,version,source,state,installed_at,updated_at,command_id)
		VALUES ($1,$2,$3,$4,$5,'installed',$6,$7,$8)
		ON CONFLICT (profile_id,package_name) DO UPDATE SET app_id=excluded.app_id,version=excluded.version,source=excluded.source,state=excluded.state,installed_at=excluded.installed_at,updated_at=excluded.updated_at,command_id=excluded.command_id
		WHERE profile_apps.command_id<>excluded.command_id AND profile_apps.updated_at<=excluded.updated_at`, payload.DeviceID, payload.PackageName, payload.AppID, payload.Version, payload.Source, command.CompletedAt, command.CreatedAt, command.ID)
	} else {
		state = "uninstalled"
		tag, err = tx.Exec(ctx, `INSERT INTO profile_apps (profile_id,package_name,source,state,updated_at,command_id) VALUES ($1,$2,'unknown','uninstalled',$3,$4)
		ON CONFLICT (profile_id,package_name) DO UPDATE SET state=excluded.state,updated_at=excluded.updated_at,command_id=excluded.command_id
		WHERE profile_apps.command_id<>excluded.command_id AND profile_apps.updated_at<=excluded.updated_at`, payload.DeviceID, payload.PackageName, command.CreatedAt, command.ID)
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		if _, err := events.Publish(ctx, tx, tenant, "device.apps.changed", map[string]any{"device_id": payload.DeviceID, "package_name": payload.PackageName, "state": state}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
