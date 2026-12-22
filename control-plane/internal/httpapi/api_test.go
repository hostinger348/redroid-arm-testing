package httpapi_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/httpapi"
)

const (
	testProjectID = "zelodroid-test"
	testKeyID     = "test-firebase-key"
)

type testEnvironment struct {
	server           *httptest.Server
	pool             *pgxpool.Pool
	issuer           *auth.Issuer
	api              *httpapi.API
	client           *http.Client
	activations      map[string]string
	adminActivations map[string]string
}

var (
	globalOnce        sync.Once
	globalErr         error
	globalServer      *httptest.Server
	globalPool        *pgxpool.Pool
	globalIssuer      *auth.Issuer
	globalFirebaseKey *rsa.PrivateKey
	globalFirebaseURL string
)

func setupEnvironment(t *testing.T) *testEnvironment {
	t.Helper()
	databaseURL := os.Getenv("ZELODROID_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("ZELODROID_TEST_DATABASE_URL is not set")
	}

	globalOnce.Do(func() {
		globalErr = prepareGlobal(databaseURL)
	})
	if globalErr != nil {
		t.Fatalf("test environment: %v", globalErr)
	}

	if err := truncateAll(globalPool); err != nil {
		t.Fatalf("truncate database: %v", err)
	}
	return &testEnvironment{
		server:           globalServer,
		pool:             globalPool,
		issuer:           globalIssuer,
		client:           &http.Client{Timeout: 15 * time.Second},
		activations:      make(map[string]string),
		adminActivations: make(map[string]string),
	}
}

func prepareGlobal(databaseURL string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	poolConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("parse test database url: %w", err)
	}
	if !strings.HasSuffix(poolConfig.ConnConfig.Database, "_test") {
		return fmt.Errorf("refusing to run destructive tests against database %q (must end in _test)", poolConfig.ConnConfig.Database)
	}
	if err := db.Migrate(ctx, databaseURL, "up"); err != nil {
		return fmt.Errorf("apply test migrations: %w", err)
	}
	pool, err := db.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open test database: %w", err)
	}
	globalPool = pool

	issuerKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return fmt.Errorf("generate issuer key: %w", err)
	}
	issuerPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: mustMarshalPKCS8(issuerKey),
	})
	issuer, err := auth.NewIssuer(issuerPEM, "fleet-auth", "fleet-api", 15*time.Minute)
	if err != nil {
		return fmt.Errorf("build issuer: %w", err)
	}
	globalIssuer = issuer

	firebaseKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return fmt.Errorf("generate firebase key: %w", err)
	}
	globalFirebaseKey = firebaseKey
	certificate, err := selfSignedCertificate(firebaseKey)
	if err != nil {
		return err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate})
	certServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_ = json.NewEncoder(w).Encode(map[string]string{testKeyID: string(certPEM)})
	}))
	// The server lives for the whole test binary; no cleanup is required.
	globalFirebaseURL = certServer.URL

	cfg := config.Config{
		HTTPAddr:          "127.0.0.1:8080",
		DatabaseURL:       databaseURL,
		FirebaseProjectID: testProjectID,
		FirebaseCertsURL:  certServer.URL,
		JWTPrivateKeyFile: "test-key.pem",
		JWTIssuer:         "fleet-auth",
		JWTAudience:       "fleet-api",
		AccessTokenTTL:    15 * time.Minute,
		RefreshTokenTTL:   7 * 24 * time.Hour,
		LeaseTTL:          time.Hour,
		EventPollInterval: 50 * time.Millisecond,
		TenantRateLimit:   10000,
		AuthRateLimit:     10000,
		DeviceRateLimit:   10000,
		LicenseOwnerUID:   "machine-owner",
		EnrollmentTTL:     15 * time.Minute,
		LogLevel:          "error",
		ShutdownTimeout:   time.Second,
		AccessLogDisabled: true,
		AllowQueryToken:   true,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	verifier := auth.NewFirebaseCertVerifier(testProjectID, certServer.URL)
	api := httpapi.New(cfg, pool, logger, issuer, verifier)
	globalServer = httptest.NewServer(api.Router())
	return nil
}

func selfSignedCertificate(key *rsa.PrivateKey) ([]byte, error) {
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "Firebase Test Signer"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		IsCA:         true,
	}
	return x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
}

func mustMarshalPKCS8(key *rsa.PrivateKey) []byte {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		panic(err)
	}
	return der
}

func truncateAll(pool *pgxpool.Pool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	connection, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer connection.Release()
	if _, err := connection.Exec(ctx, `SET session_replication_role = replica`); err != nil {
		return fmt.Errorf("disable audit trigger: %w", err)
	}
	_, err = connection.Exec(ctx, `TRUNCATE operations_notifications,operations_quarantine,operations_incidents,operations_deployments,operations_alerts,operations_slo,operations_uptime,telemetry_http_minute,machine_challenges,
		audit_entries, usage_events, licenses, leases, profiles, workers, events,
		worker_enrollments, worker_commands, backups, restores,
		idempotency_keys, service_account_keys, service_accounts, refresh_tokens,
		revoked_access_tokens, memberships, users, tenants
		RESTART IDENTITY CASCADE`)
	resetErr := error(nil)
	if _, resetErr = connection.Exec(ctx, `SET session_replication_role = DEFAULT`); resetErr != nil {
		return fmt.Errorf("restore audit trigger: %w", resetErr)
	}
	if err != nil {
		return fmt.Errorf("truncate: %w", err)
	}
	return nil
}

func (e *testEnvironment) firebaseToken(t *testing.T, uid string) string {
	t.Helper()
	now := time.Now().UTC()
	claims := jwt.MapClaims{
		"iss":            "https://securetoken.google.com/" + testProjectID,
		"aud":            testProjectID,
		"sub":            uid,
		"iat":            now.Add(-time.Minute).Unix(),
		"auth_time":      now.Add(-time.Minute).Unix(),
		"exp":            now.Add(time.Hour).Unix(),
		"email":          uid + "@example.test",
		"email_verified": true,
		"name":           "Test " + uid,
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = testKeyID
	signed, err := token.SignedString(globalFirebaseKey)
	if err != nil {
		t.Fatalf("sign firebase token: %v", err)
	}
	return signed
}

type seededIdentity struct {
	TenantID    uuid.UUID
	UserID      uuid.UUID
	Role        string
	Token       string
	Certificate string
	LicenseID   uuid.UUID
}

func (e *testEnvironment) seedIdentity(t *testing.T, uid, role string) seededIdentity {
	return e.seedIdentityWithActivationTTL(t, uid, role, time.Hour)
}

func (e *testEnvironment) seedIdentityWithActivationTTL(t *testing.T, uid, role string, activationTTL time.Duration) seededIdentity {
	t.Helper()
	ctx := context.Background()
	slug := "t-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:20]
	var tenantID uuid.UUID
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO tenants (slug, name) VALUES ($1, $1) RETURNING id`, slug).Scan(&tenantID); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	var userID uuid.UUID
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO users (firebase_uid, email, display_name)
		VALUES ($1, $2, $3) RETURNING id`, uid, uid+"@example.test", "Test "+uid).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`,
		tenantID, userID, role); err != nil {
		t.Fatalf("seed membership: %v", err)
	}
	scopes, ok := auth.ScopesForRole(role)
	if !ok {
		t.Fatalf("unknown role %q", role)
	}
	token, _, err := globalIssuer.Issue(userID, tenantID, role, scopes)
	if err != nil {
		t.Fatalf("issue test access token: %v", err)
	}
	identity := seededIdentity{TenantID: tenantID, UserID: userID, Role: role, Token: token}
	identity.Certificate, identity.LicenseID = e.seedClientActivation(t, identity, uid, activationTTL)
	e.activations[token] = identity.Certificate
	if role == "admin" {
		adminCertificate, _ := e.seedAdminActivation(t, identity, uid, activationTTL)
		e.adminActivations[token] = adminCertificate
	}
	return identity
}

func (e *testEnvironment) seedWorker(t *testing.T, name string, capacity int) uuid.UUID {
	t.Helper()
	var workerID uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `
		INSERT INTO workers (name, endpoint, status, capacity_profiles)
		VALUES ($1, $2, 'online', $3)
		RETURNING id`, name, "http://"+name+".test:9000", capacity).Scan(&workerID); err != nil {
		t.Fatalf("seed worker: %v", err)
	}
	return workerID
}

type httpResult struct {
	Status  int
	Body    []byte
	Headers http.Header
}

func (e *testEnvironment) request(t *testing.T, method, path, token string, body any, headers map[string]string) httpResult {
	t.Helper()
	result, err := e.doRequest(method, path, token, body, headers)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return result
}

func (e *testEnvironment) doRequest(method, path, token string, body any, headers map[string]string) (httpResult, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return httpResult{}, fmt.Errorf("encode request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, e.server.URL+path, reader)
	if err != nil {
		return httpResult{}, fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
		if certificate := e.activations[token]; certificate != "" {
			request.Header.Set("X-ZeloDroid-Activation", certificate)
		}
		if adminCertificate := e.adminActivations[token]; adminCertificate != "" {
			request.Header.Set("X-ZeloDroid-Admin-Activation", adminCertificate)
		}
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := e.client.Do(request)
	if err != nil {
		return httpResult{}, err
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		return httpResult{}, fmt.Errorf("read response: %w", err)
	}
	return httpResult{Status: response.StatusCode, Body: responseBody, Headers: response.Header}, nil
}

func decodeBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode response %q: %v", string(body), err)
	}
	return value
}

func eventContents(t *testing.T, body []byte) string {
	t.Helper()
	var envelope struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"request_id"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &envelope)
	if envelope.Error.Code == "" {
		return string(body)
	}
	return envelope.Error.Code + ": " + envelope.Error.Message
}

func websocketURL(server *httptest.Server) string {
	parsed, _ := url.Parse(server.URL)
	parsed.Scheme = "ws"
	parsed.Path = "/v1/events/stream"
	return parsed.String()
}

func TestFirebaseCertificateOutageAndShortCacheLifetime(t *testing.T) {
	e := setupEnvironment(t)
	e.seedIdentity(t, "certificate-retry", "viewer")
	var requests atomic.Int32
	certificate, err := selfSignedCertificate(globalFirebaseKey)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate})
	certServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=5")
		_ = json.NewEncoder(w).Encode(map[string]string{testKeyID: string(certPEM)})
	}))
	t.Cleanup(certServer.Close)
	start := time.Now()
	var advance atomic.Int64
	verifier := auth.NewFirebaseCertVerifier(testProjectID, certServer.URL,
		auth.WithFirebaseClock(func() time.Time { return start.Add(time.Duration(advance.Load())) }))
	api := httpapi.New(config.Config{AuthRateLimit: 30, RefreshTokenTTL: 7 * 24 * time.Hour},
		e.pool, slog.New(slog.NewTextHandler(io.Discard, nil)), e.issuer, verifier)
	e.server = httptest.NewServer(api.Router())
	t.Cleanup(e.server.Close)
	body := map[string]string{"id_token": e.firebaseToken(t, "certificate-retry")}
	exchange := func() httpResult {
		return e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "", body, nil)
	}
	unavailable := exchange()
	requireStatus(t, unavailable, 503)
	if unavailable.Headers.Get("Retry-After") != "5" {
		t.Fatal("missing Firebase retry hint")
	}
	requireStatus(t, exchange(), 503)
	if count := requests.Load(); count != 1 {
		t.Fatalf("outage made %d upstream requests, want 1", count)
	}
	advance.Store(int64(6 * time.Second))
	requireStatus(t, exchange(), 200)
	advance.Store(int64(12 * time.Second))
	requireStatus(t, exchange(), 200)
	if count := requests.Load(); count != 3 {
		t.Fatalf("expired certificate cache made %d upstream requests, want 3 total", count)
	}
}
