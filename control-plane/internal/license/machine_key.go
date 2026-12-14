package license

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"fmt"

	"github.com/google/uuid"
)

func parseMachineKey(encoded string) (*ecdsa.PublicKey, []byte, error) {
	if len(encoded) != base64.RawURLEncoding.EncodedLen(65) {
		return nil, nil, fmt.Errorf("%w: expected a base64url uncompressed P-256 public key", ErrInvalidInput)
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: invalid machine public key", ErrInvalidInput)
	}
	curve := elliptic.P256()
	x, y := elliptic.Unmarshal(curve, raw)
	if x == nil {
		return nil, nil, fmt.Errorf("%w: invalid P-256 point", ErrInvalidInput)
	}
	return &ecdsa.PublicKey{Curve: curve, X: x, Y: y}, raw, nil
}

func verifyMachineProof(pub *ecdsa.PublicKey, purpose string, challenge uuid.UUID, credential, signature string) bool {
	if challenge == uuid.Nil || len(signature) > base64.RawURLEncoding.EncodedLen(72) {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(signature)
	if err != nil {
		return false
	}
	credentialHash := sha256.Sum256([]byte(credential))
	message := fmt.Sprintf("zelodroid-machine-v1\n%s\n%s\n%x", purpose, challenge, credentialHash)
	digest := sha256.Sum256([]byte(message))
	return ecdsa.VerifyASN1(pub, digest[:], decoded)
}

func machineID(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func machinePurpose(operation, product, version string) string {
	purpose := operation + ":" + product
	if version != "" {
		purpose += ":" + version
	}
	return purpose
}
