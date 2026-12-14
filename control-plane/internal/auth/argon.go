package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2 parameters for service-account secrets. These follow OWASP's
// Argon2id guidance (64 MiB, 3 iterations, 4 lanes).
const (
	argonMemoryKiB  = 64 * 1024
	argonIterations = 3
	argonThreads    = 4
	argonKeyLength  = 32
	argonSaltLength = 16
)

var (
	// ErrInvalidHash means the stored PHC string is malformed or uses unsafe
	// parameters. It is never treated as a successful verification.
	ErrInvalidHash = errors.New("invalid argon2id hash")
)

// HashSecret returns an Argon2id PHC string for a high-entropy secret.
func HashSecret(secret string) (string, error) {
	if len(secret) < 16 {
		return "", errors.New("secret must be at least 16 characters")
	}
	salt := make([]byte, argonSaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	hash := argon2.IDKey([]byte(secret), salt, argonIterations, argonMemoryKiB, argonThreads, argonKeyLength)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemoryKiB, argonIterations, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash)), nil
}

// VerifySecret compares a secret with a stored PHC string in constant time.
func VerifySecret(encoded, secret string) (bool, error) {
	params, salt, hash, err := decodeHash(encoded)
	if err != nil {
		return false, err
	}
	candidate := argon2.IDKey([]byte(secret), salt, params.iterations, params.memory, params.threads, uint32(len(hash)))
	return subtle.ConstantTimeCompare(hash, candidate) == 1, nil
}

type argonParams struct {
	memory     uint32
	iterations uint32
	threads    uint8
}

func decodeHash(encoded string) (argonParams, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	var params argonParams
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &params.memory, &params.iterations, &params.threads); err != nil {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	// Bound stored parameters so a corrupted row cannot trigger a memory bomb.
	if params.memory < 8*1024 || params.memory > 256*1024 ||
		params.iterations < 1 || params.iterations > 10 ||
		params.threads < 1 || params.threads > 16 {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	hash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(hash) < 16 || len(hash) > 64 {
		return argonParams{}, nil, nil, ErrInvalidHash
	}
	return params, salt, hash, nil
}

// dummyHash is verified when an API key id is unknown so failure timing does
// not reveal whether a key exists. It is generated once at process start and
// never exported.
var dummyHash = func() string {
	encoded, err := HashSecret("zelodroid-timing-equalisation-secret")
	if err != nil {
		panic("argon2 dummy hash: " + err.Error())
	}
	return encoded
}()
