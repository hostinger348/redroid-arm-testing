package auth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
)

// Policy signatures bind the tenant, policy revision and immutable document.
func (i *Issuer) SignPolicy(document []byte) (string, error) {
	hash := sha256.Sum256(append([]byte("ZeloDroid environment policy v1\x00"), document...))
	signature, err := rsa.SignPKCS1v15(rand.Reader, i.private, crypto.SHA256, hash[:])
	if err != nil {
		return "", err
	}
	return i.keyID + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

func (i *Issuer) VerifyPolicy(document []byte, signature string) bool {
	prefix := i.keyID + "."
	if len(signature) <= len(prefix) || signature[:len(prefix)] != prefix {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(signature[len(prefix):])
	if err != nil {
		return false
	}
	hash := sha256.Sum256(append([]byte("ZeloDroid environment policy v1\x00"), document...))
	return rsa.VerifyPKCS1v15(i.public, crypto.SHA256, hash[:], raw) == nil
}
