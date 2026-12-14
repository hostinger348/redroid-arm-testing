package auth

import (
	"encoding/json"
	"errors"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const activationAudience = "zelodroid-machine"
const activationType = "ZD-ACTIVATION+JWT"

var ErrInvalidCertificate = errors.New("invalid or expired activation certificate")

type ActivationClaims struct {
	TenantID    uuid.UUID       `json:"tenant"`
	LicenseID   uuid.UUID       `json:"license_id"`
	BindingID   uuid.UUID       `json:"binding_id"`
	Product     string          `json:"product"`
	Environment string          `json:"environment"`
	Revision    int             `json:"revision"`
	Limits      json.RawMessage `json:"limits"`
	jwt.RegisteredClaims
}

func (i *Issuer) SignActivation(claims ActivationClaims) (string, error) {
	claims.Issuer = i.issuer
	claims.Audience = jwt.ClaimStrings{activationAudience}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = i.keyID
	token.Header["typ"] = activationType
	return token.SignedString(i.private)
}

func (i *Issuer) ParseActivation(raw string) (ActivationClaims, error) {
	var claims ActivationClaims
	parser := jwt.NewParser(jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(i.issuer),
		jwt.WithAudience(activationAudience), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	_, err := parser.ParseWithClaims(raw, &claims, func(token *jwt.Token) (any, error) {
		if token.Header["kid"] != i.keyID || token.Header["typ"] != activationType {
			return nil, ErrInvalidCertificate
		}
		return i.public, nil
	})
	if err != nil || claims.IssuedAt == nil || claims.NotBefore == nil || len(claims.Audience) != 1 ||
		claims.BindingID == uuid.Nil || claims.LicenseID == uuid.Nil || claims.TenantID == uuid.Nil ||
		claims.Revision < 1 || claims.Subject == "" {
		return ActivationClaims{}, ErrInvalidCertificate
	}
	return claims, nil
}
