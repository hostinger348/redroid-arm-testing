package auth

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

var (
	// ErrInvalidFirebaseToken covers every signature/claim failure.
	ErrInvalidFirebaseToken = errors.New("invalid Firebase ID token")
	// ErrFirebaseCertificatesUnavailable indicates a retryable upstream failure.
	ErrFirebaseCertificatesUnavailable = errors.New("Firebase signing certificates unavailable")
)

// FirebaseIdentity is the verified subset of a Firebase ID token.
type FirebaseIdentity struct {
	UID           string
	Email         string
	DisplayName   string
	Picture       string
	EmailVerified bool
}

// FirebaseVerifier validates a Firebase ID token and returns its identity.
type FirebaseVerifier interface {
	Verify(ctx context.Context, idToken string) (FirebaseIdentity, error)
}

// FirebaseCertVerifier validates Firebase ID tokens against Google's rotating
// x509 certificate endpoint: no service account or private key is required.
type FirebaseCertVerifier struct {
	projectID string
	certsURL  string
	client    *http.Client
	now       func() time.Time

	minRefreshInterval time.Duration

	mu        sync.RWMutex
	keys      map[string]*rsa.PublicKey
	refreshAt time.Time
	lastFetch time.Time
	retryAt   time.Time
}

// FirebaseVerifierOption customises the verifier.
type FirebaseVerifierOption func(*FirebaseCertVerifier)

// WithFirebaseHTTPClient injects an HTTP client (tests use httptest).
func WithFirebaseHTTPClient(client *http.Client) FirebaseVerifierOption {
	return func(v *FirebaseCertVerifier) { v.client = client }
}

// WithFirebaseMinRefreshInterval bounds how often a missing key id can trigger
// a certificate refresh. Tests set this to zero.
func WithFirebaseMinRefreshInterval(interval time.Duration) FirebaseVerifierOption {
	return func(v *FirebaseCertVerifier) { v.minRefreshInterval = interval }
}

// WithFirebaseClock injects the clock used for cache expiry checks.
func WithFirebaseClock(now func() time.Time) FirebaseVerifierOption {
	return func(v *FirebaseCertVerifier) { v.now = now }
}

// NewFirebaseCertVerifier builds a verifier for one Firebase project.
func NewFirebaseCertVerifier(projectID, certsURL string, options ...FirebaseVerifierOption) *FirebaseCertVerifier {
	v := &FirebaseCertVerifier{
		projectID:          projectID,
		certsURL:           certsURL,
		client:             &http.Client{Timeout: 10 * time.Second},
		now:                func() time.Time { return time.Now().UTC() },
		minRefreshInterval: time.Minute,
		keys:               map[string]*rsa.PublicKey{},
	}
	for _, option := range options {
		option(v)
	}
	return v
}

var maxAgePattern = regexp.MustCompile(`max-age=(\d+)`)

// Verify implements FirebaseVerifier.
func (v *FirebaseCertVerifier) Verify(ctx context.Context, idToken string) (FirebaseIdentity, error) {
	if strings.TrimSpace(idToken) == "" {
		return FirebaseIdentity{}, fmt.Errorf("%w: empty token", ErrInvalidFirebaseToken)
	}
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}),
		jwt.WithIssuer("https://securetoken.google.com/"+v.projectID),
		jwt.WithAudience(v.projectID),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithTimeFunc(v.now),
	)
	claims := jwt.MapClaims{}
	_, err := parser.ParseWithClaims(idToken, claims, func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)
		if kid == "" {
			return nil, fmt.Errorf("%w: missing key id", ErrInvalidFirebaseToken)
		}
		key, err := v.key(ctx, kid)
		if err != nil {
			return nil, err
		}
		return key, nil
	})
	if err != nil {
		if errors.Is(err, ErrFirebaseCertificatesUnavailable) {
			return FirebaseIdentity{}, err
		}
		return FirebaseIdentity{}, fmt.Errorf("%w: %v", ErrInvalidFirebaseToken, err)
	}

	audience, _ := claims["aud"].(string)
	issuedAt, _ := claims["iat"].(float64)
	authTime, _ := claims["auth_time"].(float64)
	if audience != v.projectID || issuedAt <= 0 || authTime <= 0 ||
		authTime > float64(v.now().Unix()) || issuedAt > float64(v.now().Unix()) || authTime > issuedAt {
		return FirebaseIdentity{}, ErrInvalidFirebaseToken
	}
	subject, _ := claims["sub"].(string)
	if subject == "" || len(subject) > 128 {
		return FirebaseIdentity{}, fmt.Errorf("%w: invalid subject", ErrInvalidFirebaseToken)
	}
	identity := FirebaseIdentity{UID: subject}
	identity.Email, _ = claims["email"].(string)
	identity.DisplayName, _ = claims["name"].(string)
	identity.Picture, _ = claims["picture"].(string)
	identity.EmailVerified, _ = claims["email_verified"].(bool)
	return identity, nil
}

func (v *FirebaseCertVerifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.RLock()
	key, cached := v.keys[kid]
	fresh := v.now().Before(v.refreshAt)
	v.mu.RUnlock()
	if cached && fresh {
		return key, nil
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if key, cached = v.keys[kid]; cached && v.now().Before(v.refreshAt) {
		return key, nil
	}
	now := v.now()
	if now.Before(v.retryAt) {
		return nil, ErrFirebaseCertificatesUnavailable
	}
	// Throttle unknown key IDs while the cache is fresh. An expired cache
	// must refresh even when Google's max-age was shorter than this interval.
	if now.Before(v.refreshAt) && now.Sub(v.lastFetch) < v.minRefreshInterval {
		return nil, fmt.Errorf("%w: unknown signing key", ErrInvalidFirebaseToken)
	}
	if err := v.refreshLocked(ctx); err != nil {
		if ctx.Err() == nil {
			v.retryAt = v.now().Add(5 * time.Second)
		}
		return nil, fmt.Errorf("%w: %w", ErrFirebaseCertificatesUnavailable, err)
	}
	v.retryAt = time.Time{}
	key, cached = v.keys[kid]
	if !cached {
		return nil, fmt.Errorf("%w: unknown signing key", ErrInvalidFirebaseToken)
	}
	return key, nil
}

func (v *FirebaseCertVerifier) refreshLocked(ctx context.Context) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, v.certsURL, nil)
	if err != nil {
		return fmt.Errorf("build certificate request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	response, err := v.client.Do(request)
	if err != nil {
		return fmt.Errorf("fetch Firebase certificates: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return fmt.Errorf("fetch Firebase certificates: unexpected status %d", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return fmt.Errorf("read Firebase certificates: %w", err)
	}
	var pemByKeyID map[string]string
	if err := json.Unmarshal(raw, &pemByKeyID); err != nil {
		return fmt.Errorf("decode Firebase certificates: %w", err)
	}
	keys := make(map[string]*rsa.PublicKey, len(pemByKeyID))
	for keyID, pemText := range pemByKeyID {
		block, _ := pem.Decode([]byte(pemText))
		if block == nil {
			return fmt.Errorf("decode certificate %s: no PEM block", keyID)
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return fmt.Errorf("parse certificate %s: %w", keyID, err)
		}
		public, ok := certificate.PublicKey.(*rsa.PublicKey)
		if !ok || public.N.BitLen() < 2048 {
			return fmt.Errorf("certificate %s does not contain a usable RSA key", keyID)
		}
		keys[keyID] = public
	}
	if len(keys) == 0 {
		return errors.New("Firebase certificate response contained no keys")
	}
	cacheFor := 15 * time.Minute
	if match := maxAgePattern.FindStringSubmatch(response.Header.Get("Cache-Control")); len(match) == 2 {
		if seconds, err := strconv.Atoi(match[1]); err == nil {
			cacheFor = time.Duration(seconds) * time.Second
		}
	}
	if cacheFor < 5*time.Second {
		cacheFor = 5 * time.Second
	}
	if cacheFor > time.Hour {
		cacheFor = time.Hour
	}
	v.keys = keys
	v.lastFetch = v.now()
	v.refreshAt = v.now().Add(cacheFor)
	return nil
}
