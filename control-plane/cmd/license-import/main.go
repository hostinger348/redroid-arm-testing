// license-import copies signed Phase 1 metadata into a local tenant without changing authority.
package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/license"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "license import:", err)
		os.Exit(1)
	}
}

func run() error {
	destination := flag.String("tenant", "", "explicit destination tenant UUID")
	project := flag.String("firebase-project", "", "source Firebase project ID")
	environment := flag.String("environment", "", "source environment")
	keyPath := flag.String("public-jwk", "", "path to the trusted Phase 1 public JWK")
	grantsPath := flag.String("grants", "", "path to newline-delimited signed provisioning grants")
	apply := flag.Bool("apply", false, "commit the import; by default changes are rolled back")
	flag.Parse()
	tenantID, err := uuid.Parse(*destination)
	if err != nil || tenantID == uuid.Nil || *project == "" || *keyPath == "" || *grantsPath == "" ||
		(*environment != "staging" && *environment != "production") {
		return errors.New("-tenant, -firebase-project, -environment, -public-jwk and -grants are required")
	}
	dsn := os.Getenv("ZELODROID_DATABASE_URL")
	if dsn == "" {
		return errors.New("ZELODROID_DATABASE_URL is required")
	}
	key, err := readPublicKey(*keyPath)
	if err != nil {
		return err
	}
	grants, err := os.Open(*grantsPath)
	if err != nil {
		return err
	}
	defer grants.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.RequireCurrent(ctx, pool); err != nil {
		return err
	}
	result, err := license.NewRepository(pool).ImportLegacy(ctx, license.LegacyImport{
		TenantID: tenantID, ProjectID: *project, Environment: *environment, PublicKey: key, Apply: *apply,
	}, grants)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}

func readPublicKey(path string) (ed25519.PublicKey, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil {
		return nil, err
	}
	var jwk struct {
		Type    string          `json:"kty"`
		Curve   string          `json:"crv"`
		X       string          `json:"x"`
		Private json.RawMessage `json:"d"`
	}
	if len(content) > 4096 || json.Unmarshal(content, &jwk) != nil ||
		jwk.Type != "OKP" || jwk.Curve != "Ed25519" || jwk.Private != nil {
		return nil, errors.New("expected a public Ed25519 JWK")
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(jwk.X)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("expected a 32-byte Ed25519 public key")
	}
	return ed25519.PublicKey(raw), nil
}
