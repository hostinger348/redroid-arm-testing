package license

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/db"
)

type legacyClaims struct {
	LicenseID      uuid.UUID       `json:"licenseId"`
	CommandID      uuid.UUID       `json:"commandId"`
	CustomerUID    string          `json:"customerUid"`
	ProjectID      string          `json:"projectId"`
	Product        string          `json:"product"`
	Environment    string          `json:"environment"`
	Status         string          `json:"status"`
	Revision       int             `json:"revision"`
	Version        int             `json:"version"`
	Kind           string          `json:"kind"`
	Activation     string          `json:"activation"`
	MachineBinding json.RawMessage `json:"machineBinding"`
	Limits         json.RawMessage `json:"limits"`
	CreatedAt      time.Time       `json:"createdAt"`
	jwt.RegisteredClaims
}

type LegacyImport struct {
	TenantID    uuid.UUID
	ProjectID   string
	Environment string
	PublicKey   ed25519.PublicKey
	Apply       bool
}

type LegacyImportResult struct {
	Written   int  `json:"written"`
	Unchanged int  `json:"unchanged"`
	Applied   bool `json:"applied"`
}

func legacyKeyID(key ed25519.PublicKey) string {
	x := base64.RawURLEncoding.EncodeToString(key)
	digest := sha256.Sum256([]byte(x))
	return hex.EncodeToString(digest[:12])
}

func (options LegacyImport) parse(raw string) (legacyClaims, error) {
	var claims legacyClaims
	// These are historical records. Check signature and scope even for expired
	// and revoked grants; import does not make them activation credentials.
	parser := jwt.NewParser(jwt.WithValidMethods([]string{"EdDSA"}), jwt.WithoutClaimsValidation())
	kid := legacyKeyID(options.PublicKey)
	_, err := parser.ParseWithClaims(raw, &claims, func(token *jwt.Token) (any, error) {
		if token.Header["kid"] != kid || token.Header["typ"] != "ZD-GRANT+JWT" {
			return nil, fmt.Errorf("unexpected legacy key ID or token type")
		}
		return options.PublicKey, nil
	})
	if err != nil {
		return legacyClaims{}, fmt.Errorf("verify legacy signature: %w", err)
	}
	if claims.Version != 1 || claims.Kind != "provisioning-grant" || claims.Activation != "not-activated" ||
		string(claims.MachineBinding) != "null" || claims.ProjectID != options.ProjectID ||
		claims.Environment != options.Environment || claims.Issuer != "zelodroid-local-issuer" ||
		len(claims.Audience) != 1 || claims.Audience[0] != "zelodroid-provisioning-grant" {
		return legacyClaims{}, fmt.Errorf("legacy grant scope does not match the import")
	}
	if claims.LicenseID == uuid.Nil || claims.CommandID == uuid.Nil || claims.Revision < 1 ||
		claims.ExpiresAt == nil || claims.IssuedAt == nil || claims.NotBefore == nil || claims.CreatedAt.IsZero() ||
		!claims.ExpiresAt.After(claims.NotBefore.Time) || claims.IssuedAt.Before(claims.NotBefore.Time) ||
		claims.ExpiresAt.Year() > 9999 || claims.IssuedAt.Year() > 9999 || claims.CreatedAt.After(claims.IssuedAt.Time.Add(time.Second)) {
		return legacyClaims{}, fmt.Errorf("legacy grant is missing valid identity, revision or timestamp claims")
	}
	switch claims.Status {
	case "issued", "suspended", "revoked":
	default:
		return legacyClaims{}, fmt.Errorf("unknown legacy grant state")
	}
	if err := validateLimits(claims.Product, claims.Limits); err != nil {
		return legacyClaims{}, err
	}
	return claims, nil
}

// ImportLegacy stages authenticated historical records in one transaction.
// It never imports an activation digest or changes the issuing authority.
func (r *Repository) ImportLegacy(ctx context.Context, options LegacyImport, input io.Reader) (LegacyImportResult, error) {
	result := LegacyImportResult{Applied: options.Apply}
	if options.TenantID == uuid.Nil || options.ProjectID == "" ||
		(options.Environment != "staging" && options.Environment != "production") ||
		len(options.PublicKey) != ed25519.PublicKeySize {
		return result, ErrInvalidInput
	}
	tx, err := db.Begin(ctx, r.pool)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	// Serialize imports for the same destination tenant before processing the batch.
	var tenantID uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, options.TenantID).Scan(&tenantID); err != nil {
		return result, fmt.Errorf("lock destination tenant: %w", err)
	}
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 15000)
	kid := legacyKeyID(options.PublicKey)
	for line := 1; scanner.Scan(); line++ {
		raw := scanner.Text()
		claims, err := options.parse(raw)
		if err != nil {
			return result, fmt.Errorf("line %d: %w", line, err)
		}
		var revokedAt *time.Time
		if claims.Status == "revoked" {
			revokedAt = &claims.IssuedAt.Time
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO licenses (id,tenant_id,customer_firebase_uid,product,environment,status,revision,
				expires_at,limits,signed_grant,key_id,source,revoked_at,created_at)
			SELECT $1,$2,u.firebase_uid,$4,$5,$6,$7,$8,$9,$10,$11,'local-issuer',$12,$13
			FROM users u JOIN memberships m ON m.user_id=u.id
			WHERE m.tenant_id=$2 AND u.firebase_uid=$3
			ON CONFLICT (id) DO UPDATE SET status=EXCLUDED.status, revision=EXCLUDED.revision,
				signed_grant=EXCLUDED.signed_grant, revoked_at=EXCLUDED.revoked_at
			WHERE licenses.source='local-issuer' AND licenses.tenant_id=EXCLUDED.tenant_id
			  AND licenses.customer_firebase_uid=EXCLUDED.customer_firebase_uid AND licenses.product=EXCLUDED.product
			  AND licenses.environment=EXCLUDED.environment AND licenses.key_id=EXCLUDED.key_id
			  AND licenses.limits=EXCLUDED.limits AND licenses.expires_at=EXCLUDED.expires_at
			  AND licenses.created_at=EXCLUDED.created_at AND licenses.status<>'revoked'
			  AND licenses.revision<EXCLUDED.revision`,
			claims.LicenseID, tenantID, claims.CustomerUID, claims.Product, claims.Environment, claims.Status,
			claims.Revision, claims.ExpiresAt.Time, claims.Limits, raw, kid, revokedAt, claims.CreatedAt)
		if err != nil {
			return result, fmt.Errorf("line %d: store legacy grant: %w", line, err)
		}
		if tag.RowsAffected() == 0 {
			var identical bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM licenses
				JOIN users ON users.firebase_uid=licenses.customer_firebase_uid
				JOIN memberships ON memberships.user_id=users.id AND memberships.tenant_id=licenses.tenant_id
				WHERE licenses.id=$1 AND licenses.tenant_id=$2 AND licenses.source='local-issuer'
				  AND licenses.signed_grant=$3)`, claims.LicenseID, tenantID, raw).Scan(&identical)
			if err != nil {
				return result, err
			}
			if !identical {
				return result, fmt.Errorf("line %d: conflicting or stale grant, or missing customer membership", line)
			}
			result.Unchanged++
			continue
		}
		if err := audit.NewRecorder(r.pool).Record(db.WithTransaction(ctx, tx), audit.Entry{
			TenantID: &tenantID, ActorType: "system", ActorID: kid, Action: "license.legacy_imported",
			TargetType: "license", TargetID: claims.LicenseID.String(),
			Metadata: map[string]any{"revision": claims.Revision, "command_id": claims.CommandID, "firebase_project_id": options.ProjectID},
		}); err != nil {
			return result, err
		}
		result.Written++
	}
	if err := scanner.Err(); err != nil {
		return result, fmt.Errorf("read legacy grants: %w", err)
	}
	if result.Written+result.Unchanged == 0 {
		return result, fmt.Errorf("no legacy grants provided")
	}
	if options.Apply {
		return result, tx.Commit(ctx)
	}
	return result, tx.Rollback(ctx)
}
