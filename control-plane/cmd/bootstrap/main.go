// Command bootstrap provisions the first local tenant and administrator. It is
// a deliberate operator tool, not an HTTP endpoint: there is no self-service
// tenant creation in Phase 2.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	databaseURL := flag.String("database-url", os.Getenv("ZELODROID_DATABASE_URL"), "PostgreSQL connection URL")
	slug := flag.String("tenant-slug", "", "tenant slug (lowercase letters, digits, hyphens)")
	tenantName := flag.String("tenant-name", "", "display name (defaults to the slug)")
	firebaseUID := flag.String("firebase-uid", "", "Firebase user UID to grant access to")
	email := flag.String("email", "", "user email recorded for display")
	displayName := flag.String("display-name", "", "user display name")
	role := flag.String("role", "admin", "admin, tester or viewer")
	flag.Parse()

	if *databaseURL == "" || *slug == "" || *firebaseUID == "" {
		fmt.Fprintln(os.Stderr, "fatal: -database-url (or ZELODROID_DATABASE_URL), -tenant-slug and -firebase-uid are required")
		os.Exit(1)
	}
	if *role != "admin" && *role != "tester" && *role != "viewer" {
		fmt.Fprintln(os.Stderr, "fatal: -role must be admin, tester or viewer")
		os.Exit(1)
	}
	if *tenantName == "" {
		*tenantName = *slug
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := run(ctx, *databaseURL, *slug, *tenantName, *firebaseUID, *email, *displayName, *role); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, databaseURL, slug, tenantName, firebaseUID, email, displayName, role string) error {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var tenantID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO tenants (slug, name)
		VALUES ($1, $2)
		ON CONFLICT (slug) DO UPDATE SET name = EXCLUDED.name
		RETURNING id`, strings.ToLower(slug), tenantName).Scan(&tenantID)
	if err != nil {
		return fmt.Errorf("upsert tenant: %w", err)
	}

	var userID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO users (firebase_uid, email, display_name)
		VALUES ($1, $2, $3)
		ON CONFLICT (firebase_uid) DO UPDATE SET
			email = CASE WHEN EXCLUDED.email <> '' THEN EXCLUDED.email ELSE users.email END,
			display_name = CASE WHEN EXCLUDED.display_name <> '' THEN EXCLUDED.display_name ELSE users.display_name END
		RETURNING id`, firebaseUID, email, displayName).Scan(&userID)
	if err != nil {
		return fmt.Errorf("upsert user: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO memberships (tenant_id, user_id, role)
		VALUES ($1, $2, $3)
		ON CONFLICT (tenant_id, user_id) DO UPDATE SET role = EXCLUDED.role, status = 'active'`,
		tenantID, userID, role); err != nil {
		return fmt.Errorf("upsert membership: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	fmt.Printf("tenant_id=%s\nuser_id=%s\nfirebase_uid=%s\nrole=%s\n", tenantID, userID, firebaseUID, role)
	return nil
}
