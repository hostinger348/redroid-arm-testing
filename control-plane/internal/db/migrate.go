package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/zelodroid/control-plane/migrations"
)

// ErrSchemaMissing means the goose bookkeeping table does not exist yet.
var ErrSchemaMissing = errors.New("database schema has not been migrated")

// SchemaOutdatedError is returned when the database is behind the embedded
// migrations. The API refuses to serve traffic against an unknown schema.
type SchemaOutdatedError struct {
	Current int64
	Latest  int64
}

func (e *SchemaOutdatedError) Error() string {
	return fmt.Sprintf("database schema version %d is behind required version %d; run cmd/migrate -direction up", e.Current, e.Latest)
}

// Migrate applies schema changes. Valid directions are up, down, status,
// version and reset (down to zero, then up).
func Migrate(ctx context.Context, databaseURL, direction string) error {
	sqlDB, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return fmt.Errorf("open migration connection: %w", err)
	}
	defer sqlDB.Close()

	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("set goose dialect: %w", err)
	}

	switch direction {
	case "up":
		return goose.UpContext(ctx, sqlDB, ".")
	case "down":
		return goose.DownContext(ctx, sqlDB, ".")
	case "status":
		return goose.StatusContext(ctx, sqlDB, ".")
	case "version":
		version, err := goose.GetDBVersionContext(ctx, sqlDB)
		if err != nil {
			return err
		}
		fmt.Printf("goose: version %d\n", version)
		return nil
	case "reset":
		if err := goose.DownToContext(ctx, sqlDB, ".", 0); err != nil {
			return err
		}
		return goose.UpContext(ctx, sqlDB, ".")
	default:
		return fmt.Errorf("unknown migration direction %q", direction)
	}
}

// CurrentVersion returns the newest applied goose version.
func CurrentVersion(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var version int64
	err := pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(version_id), 0)
		FROM goose_db_version
		WHERE is_applied`).Scan(&version)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
			return 0, ErrSchemaMissing
		}
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return version, nil
}

// LatestVersion is the highest migration number embedded in this binary.
func LatestVersion() (int64, error) {
	entries, err := migrations.FS.ReadDir(".")
	if err != nil {
		return 0, fmt.Errorf("read embedded migrations: %w", err)
	}
	var latest int64
	for _, entry := range entries {
		name := entry.Name()
		underscore := strings.IndexByte(name, '_')
		if underscore <= 0 {
			continue
		}
		version, err := strconv.ParseInt(name[:underscore], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("migration %q has an invalid numeric prefix: %w", name, err)
		}
		if version > latest {
			latest = version
		}
	}
	if latest == 0 {
		return 0, errors.New("no embedded migrations found")
	}
	return latest, nil
}

// RequireCurrent fails unless every embedded migration has been applied.
func RequireCurrent(ctx context.Context, pool *pgxpool.Pool) error {
	latest, err := LatestVersion()
	if err != nil {
		return err
	}
	current, err := CurrentVersion(ctx, pool)
	if err != nil {
		return err
	}
	if current < latest {
		return &SchemaOutdatedError{Current: current, Latest: latest}
	}
	return nil
}
