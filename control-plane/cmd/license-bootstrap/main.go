// Command license-bootstrap is a deliberate operator tool that creates the
// first native license for a machine whose public key the operator supplies
// (e.g. the owner console's persistent browser machine key). It exists because
// native issuance over HTTP requires an already-activated admin, which cannot
// exist before the first admin license. The one-time key is written to -out
// (ACL-restricted secrets directory) and never printed.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/license"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	databaseURL := flag.String("database-url", os.Getenv("ZELODROID_DATABASE_URL"), "PostgreSQL connection URL")
	firebaseUID := flag.String("firebase-uid", "", "customer Firebase UID receiving the license")
	product := flag.String("product", "zelodroid-admin", "zelodroid-client or zelodroid-admin")
	machineKey := flag.String("machine-public-key", "", "base64url uncompressed P-256 public key to bind")
	days := flag.Int("days", 365, "license lifetime in days")
	limits := flag.String("limits", `{"allowedServerCount":1,"allowedWorkerCount":1,"policyManagement":true,"backupRestore":true,"githubProvider":false}`, "limits JSON")
	reason := flag.String("reason", "Operator bootstrap of the first admin license for the owner console.", "audit reason (10-500 chars)")
	out := flag.String("out", "", "path for the one-time key file (required)")
	flag.Parse()

	if *databaseURL == "" || *firebaseUID == "" || *machineKey == "" || *out == "" {
		return fmt.Errorf("-database-url (or ZELODROID_DATABASE_URL), -firebase-uid, -machine-public-key and -out are required")
	}
	if *product != "zelodroid-client" && *product != "zelodroid-admin" {
		return fmt.Errorf("-product must be zelodroid-client or zelodroid-admin")
	}
	if *days < 1 || *days > 3650 {
		return fmt.Errorf("-days must be between 1 and 3650")
	}
	if !json.Valid([]byte(*limits)) {
		return fmt.Errorf("-limits must be valid JSON")
	}
	if _, err := os.Stat(*out); err == nil {
		return fmt.Errorf("%s already exists; refusing to overwrite", *out)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, *databaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	var tenantID uuid.UUID
	if err := pool.QueryRow(ctx, `
		SELECT m.tenant_id FROM memberships m
		JOIN users u ON u.id = m.user_id
		WHERE u.firebase_uid = $1 AND m.status = 'active' AND u.status = 'active'
		ORDER BY m.created_at LIMIT 1`, *firebaseUID).Scan(&tenantID); err != nil {
		return fmt.Errorf("no active membership for %s: %w", *firebaseUID, err)
	}

	repo := license.NewRepository(pool)
	issued, err := repo.Issue(ctx, tenantID, license.IssueInput{
		CustomerFirebaseUID: *firebaseUID,
		Product:             *product,
		Environment:         "staging",
		ExpiresAt:           time.Now().Add(time.Duration(*days) * 24 * time.Hour),
		Limits:              json.RawMessage(*limits),
		Reason:              *reason,
		MachinePublicKey:    *machineKey,
	}, audit.Entry{
		ActorType: "operator", ActorID: "license-bootstrap", Action: "license.issued",
		TargetType: "license", RequestID: uuid.NewString(), IP: netip.MustParseAddr("127.0.0.1"),
		UserAgent: "license-bootstrap", StatusCode: 201,
		Metadata:  map[string]any{"bootstrap": true},
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, []byte(issued.Key+"\n"), 0o600); err != nil {
		return fmt.Errorf("write key file: %w", err)
	}
	fmt.Printf("license %s product %s expires %s\none-time key written to %s (never printed)\n",
		issued.License.ID, issued.License.Product, issued.License.ExpiresAt.Format(time.RFC3339), *out)
	return nil
}