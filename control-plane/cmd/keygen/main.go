// Command keygen creates the RSA key used to sign control-plane access tokens.
// The private key must never be committed; the public key is published through
// /.well-known/jwks.json by the API. With -secrets-out it also creates the raw
// 32-byte key file used by the secretstore local provider.
package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	output := flag.String("out", defaultPrivatePath(), "private key output path (empty skips JWT key generation)")
	publicOutput := flag.String("public-out", "", "optional public key output path")
	secretsOutput := flag.String("secrets-out", "", "optional raw 32-byte secretstore key file output path")
	bits := flag.Int("bits", 3072, "RSA key size (minimum 3072)")
	force := flag.Bool("force", false, "overwrite an existing private key")
	flag.Parse()

	if *secretsOutput != "" {
		if err := writeSecretsKey(*secretsOutput, *force); err != nil {
			fmt.Fprintln(os.Stderr, "fatal:", err)
			os.Exit(1)
		}
	}
	if *output == "" {
		return
	}
	if err := run(*output, *publicOutput, *bits, *force); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func writeSecretsKey(output string, force bool) error {
	if _, err := os.Stat(output); err == nil && !force {
		return fmt.Errorf("%s already exists; refusing to overwrite without -force", output)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("generate secrets key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(output), 0o700); err != nil {
		return fmt.Errorf("create key directory: %w", err)
	}
	if err := os.WriteFile(output, key, 0o600); err != nil {
		return fmt.Errorf("write secrets key: %w", err)
	}
	fmt.Printf("secrets key written to %s\n", output)
	return nil
}

func run(output, publicOutput string, bits int, force bool) error {
	if bits < 3072 || bits > 8192 {
		return errors.New("-bits must be between 3072 and 8192")
	}
	if _, err := os.Stat(output); err == nil && !force {
		return fmt.Errorf("%s already exists; refusing to overwrite without -force", output)
	}
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		return fmt.Errorf("generate RSA key: %w", err)
	}
	if err := key.Validate(); err != nil {
		return fmt.Errorf("validate RSA key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("marshal private key: %w", err)
	}
	privatePEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})

	if err := os.MkdirAll(filepath.Dir(output), 0o700); err != nil {
		return fmt.Errorf("create key directory: %w", err)
	}
	if err := os.WriteFile(output, privatePEM, 0o600); err != nil {
		return fmt.Errorf("write private key: %w", err)
	}
	fmt.Printf("private key written to %s\n", output)

	if publicOutput != "" {
		publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			return fmt.Errorf("marshal public key: %w", err)
		}
		publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})
		if err := os.MkdirAll(filepath.Dir(publicOutput), 0o755); err != nil {
			return fmt.Errorf("create public key directory: %w", err)
		}
		if err := os.WriteFile(publicOutput, publicPEM, 0o644); err != nil {
			return fmt.Errorf("write public key: %w", err)
		}
		fmt.Printf("public key written to %s\n", publicOutput)
	}
	return nil
}

func defaultPrivatePath() string {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "control-plane-jwt-private.pem"
	}
	return filepath.Join(cacheDir, "ZeloDroid", "secrets", "control-plane-jwt-private.pem")
}
