// Package config loads and validates every runtime setting before the server
// starts. Missing or malformed values fail fast; nothing is silently defaulted
// except documented development conveniences.
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultHTTPAddr        = "127.0.0.1:8080"
	defaultJWTAudience     = "fleet-api"
	defaultJWTIssuer       = "fleet-auth"
	defaultAccessTTL       = 15 * time.Minute
	defaultRefreshTTL      = 7 * 24 * time.Hour
	defaultShutdownTimeout = 10 * time.Second
	defaultFirebaseCerts   = "https://www.googleapis.com/robot/v1/metadata/x509/securetoken@system.gserviceaccount.com"
	defaultLeaseTTL        = time.Hour
	defaultEventPoll       = time.Second
	defaultTenantRateLimit = 100
	defaultAuthRateLimit   = 30
	defaultDeviceRateLimit = 60
	defaultEnrollmentTTL   = 15 * time.Minute
	defaultCORSOrigins     = "https://zelodroid-cloud.web.app,https://zelodroid-cloud.firebaseapp.com,http://127.0.0.1:5173,http://localhost:5173"
)

var (
	firebaseProjectPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{4,28}[a-z0-9]$`)
)

// Config is the fully validated runtime configuration.
type Config struct {
	HTTPAddr string

	DatabaseURL string

	FirebaseProjectID  string
	LicenseOwnerUID    string
	ActivationVersions []string
	FirebaseCertsURL   string
	JWTPrivateKeyFile  string
	JWTIssuer          string
	JWTAudience        string
	AccessTokenTTL     time.Duration
	RefreshTokenTTL    time.Duration
	LeaseTTL           time.Duration
	EventPollInterval  time.Duration
	TenantRateLimit    int
	AuthRateLimit      int
	DeviceRateLimit    int
	AutoMigrate        bool
	LogLevel           string
	ShutdownTimeout    time.Duration
	AccessLogDisabled  bool
	AllowQueryToken    bool
	AdminMFARequired   bool
	SecretsKeyFile     string
	CORSOrigins        []string

	// Worker-agent mTLS listener and the certificate authority that signs both
	// worker client identities and the listener's server certificate.
	WorkerMTLSAddr   string
	WorkerCACertFile string
	WorkerCAKeyFile  string
	EnrollmentTTL    time.Duration
}

// Load reads configuration from the process environment.
func Load() (Config, error) {
	cfg := Config{
		HTTPAddr:          envOr("ZELODROID_HTTP_ADDR", defaultHTTPAddr),
		DatabaseURL:       os.Getenv("ZELODROID_DATABASE_URL"),
		FirebaseProjectID: os.Getenv("ZELODROID_FIREBASE_PROJECT_ID"),
		LicenseOwnerUID:   strings.TrimSpace(os.Getenv("ZELODROID_LICENSE_OWNER_UID")),
		FirebaseCertsURL:  envOr("ZELODROID_FIREBASE_CERTS_URL", defaultFirebaseCerts),
		JWTPrivateKeyFile: os.Getenv("ZELODROID_JWT_PRIVATE_KEY_FILE"),
		JWTIssuer:         envOr("ZELODROID_JWT_ISSUER", defaultJWTIssuer),
		JWTAudience:       envOr("ZELODROID_JWT_AUDIENCE", defaultJWTAudience),
		LogLevel:          strings.ToLower(envOr("ZELODROID_LOG_LEVEL", "info")),
		WorkerMTLSAddr:    strings.TrimSpace(os.Getenv("ZELODROID_WORKER_MTLS_ADDR")),
		SecretsKeyFile:    strings.TrimSpace(os.Getenv("ZELODROID_SECRETS_KEY_FILE")),
		WorkerCACertFile:  strings.TrimSpace(os.Getenv("ZELODROID_WORKER_CA_CERT_FILE")),
		WorkerCAKeyFile:   strings.TrimSpace(os.Getenv("ZELODROID_WORKER_CA_KEY_FILE")),
	}

	var err error
	if raw := strings.TrimSpace(os.Getenv("ZELODROID_ACTIVATION_VERSIONS")); raw != "" {
		for _, version := range strings.Split(raw, ",") {
			version = strings.TrimSpace(version)
			if !ValidActivationVersion(version) {
				return Config{}, fmt.Errorf("ZELODROID_ACTIVATION_VERSIONS must be a comma-separated list of release versions")
			}
			cfg.ActivationVersions = append(cfg.ActivationVersions, version)
		}
	}
	if cfg.AccessTokenTTL, err = durationEnv("ZELODROID_ACCESS_TTL", defaultAccessTTL); err != nil {
		return Config{}, err
	}
	if cfg.RefreshTokenTTL, err = durationEnv("ZELODROID_REFRESH_TTL", defaultRefreshTTL); err != nil {
		return Config{}, err
	}
	if cfg.LeaseTTL, err = durationEnv("ZELODROID_LEASE_TTL", defaultLeaseTTL); err != nil {
		return Config{}, err
	}
	if cfg.EventPollInterval, err = durationEnv("ZELODROID_EVENT_POLL_INTERVAL", defaultEventPoll); err != nil {
		return Config{}, err
	}
	if cfg.ShutdownTimeout, err = durationEnv("ZELODROID_SHUTDOWN_TIMEOUT", defaultShutdownTimeout); err != nil {
		return Config{}, err
	}
	if cfg.TenantRateLimit, err = intEnv("ZELODROID_TENANT_RATE_LIMIT", defaultTenantRateLimit); err != nil {
		return Config{}, err
	}
	if cfg.AuthRateLimit, err = intEnv("ZELODROID_AUTH_RATE_LIMIT", defaultAuthRateLimit); err != nil {
		return Config{}, err
	}
	if cfg.DeviceRateLimit, err = intEnv("ZELODROID_DEVICE_RATE_LIMIT", defaultDeviceRateLimit); err != nil {
		return Config{}, err
	}
	if cfg.AutoMigrate, err = boolEnv("ZELODROID_AUTO_MIGRATE", false); err != nil {
		return Config{}, err
	}
	if cfg.AccessLogDisabled, err = boolEnv("ZELODROID_DISABLE_ACCESS_LOG", false); err != nil {
		return Config{}, err
	}
	if cfg.AllowQueryToken, err = boolEnv("ZELODROID_ALLOW_QUERY_TOKEN", false); err != nil {
		return Config{}, err
	}
	if cfg.AdminMFARequired, err = boolEnv("ZELODROID_ADMIN_MFA_REQUIRED", false); err != nil {
		return Config{}, err
	}
	corsRaw := envOr("ZELODROID_CORS_ORIGINS", defaultCORSOrigins)
	for _, origin := range strings.Split(corsRaw, ",") {
		origin = strings.TrimSpace(origin)
		if origin == "" {
			continue
		}
		parsed, err := url.Parse(origin)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
			(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
			return Config{}, fmt.Errorf("ZELODROID_CORS_ORIGINS must be comma-separated scheme://host origins: %q", origin)
		}
		cfg.CORSOrigins = append(cfg.CORSOrigins, strings.TrimSuffix(origin, "/"))
	}
	if cfg.EnrollmentTTL, err = durationEnv("ZELODROID_WORKER_ENROLLMENT_TTL", defaultEnrollmentTTL); err != nil {
		return Config{}, err
	}

	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

var activationVersionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,63}$`)

// ValidActivationVersion validates a single release identifier, not a version range.
func ValidActivationVersion(version string) bool {
	return activationVersionPattern.MatchString(version)
}

func (c Config) validate() error {
	if _, _, err := net.SplitHostPort(c.HTTPAddr); err != nil {
		return fmt.Errorf("ZELODROID_HTTP_ADDR must be host:port: %w", err)
	}
	if !c.LoopbackOnly() {
		return fmt.Errorf("ZELODROID_HTTP_ADDR must listen on loopback")
	}
	if c.DatabaseURL == "" {
		return fmt.Errorf("ZELODROID_DATABASE_URL is required")
	}
	parsed, err := url.Parse(c.DatabaseURL)
	if err != nil {
		return fmt.Errorf("ZELODROID_DATABASE_URL is not a valid URL")
	}
	if parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" {
		return fmt.Errorf("ZELODROID_DATABASE_URL must use the postgres:// scheme")
	}
	if parsed.Host == "" {
		return fmt.Errorf("ZELODROID_DATABASE_URL must include a host")
	}
	if strings.TrimPrefix(parsed.Path, "/") == "" {
		return fmt.Errorf("ZELODROID_DATABASE_URL must name a database")
	}
	if !firebaseProjectPattern.MatchString(c.FirebaseProjectID) {
		return fmt.Errorf("ZELODROID_FIREBASE_PROJECT_ID is not a valid Firebase project id")
	}
	certs, err := url.Parse(c.FirebaseCertsURL)
	if err != nil || certs.Host == "" {
		return fmt.Errorf("ZELODROID_FIREBASE_CERTS_URL is not a valid URL")
	}
	if certs.Scheme != "https" && !(certs.Scheme == "http" && isLoopbackHost(certs.Hostname())) {
		return fmt.Errorf("ZELODROID_FIREBASE_CERTS_URL must use HTTPS unless it is a loopback test server")
	}
	if c.JWTPrivateKeyFile == "" {
		return fmt.Errorf("ZELODROID_JWT_PRIVATE_KEY_FILE is required")
	}
	info, err := os.Stat(c.JWTPrivateKeyFile)
	if err != nil {
		return fmt.Errorf("ZELODROID_JWT_PRIVATE_KEY_FILE is not readable: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("ZELODROID_JWT_PRIVATE_KEY_FILE must be a file, not a directory")
	}
	if c.JWTIssuer != defaultJWTIssuer || c.JWTAudience != defaultJWTAudience || c.AccessTokenTTL != defaultAccessTTL {
		return fmt.Errorf("access JWTs require issuer fleet-auth, audience fleet-api and TTL 15m")
	}
	if c.RefreshTokenTTL < c.AccessTokenTTL || c.RefreshTokenTTL > 30*24*time.Hour {
		return fmt.Errorf("ZELODROID_REFRESH_TTL must be >= access TTL and <= 720h")
	}
	if c.LeaseTTL < 5*time.Minute || c.LeaseTTL > 24*time.Hour {
		return fmt.Errorf("ZELODROID_LEASE_TTL must be between 5m and 24h")
	}
	if c.EventPollInterval < 50*time.Millisecond || c.EventPollInterval > 30*time.Second {
		return fmt.Errorf("ZELODROID_EVENT_POLL_INTERVAL must be between 50ms and 30s")
	}
	if c.TenantRateLimit < 1 || c.TenantRateLimit > 100000 {
		return fmt.Errorf("ZELODROID_TENANT_RATE_LIMIT must be between 1 and 100000")
	}
	if c.AuthRateLimit < 1 || c.AuthRateLimit > 100000 {
		return fmt.Errorf("ZELODROID_AUTH_RATE_LIMIT must be between 1 and 100000")
	}
	if c.DeviceRateLimit < 1 || c.DeviceRateLimit > 100000 {
		return fmt.Errorf("ZELODROID_DEVICE_RATE_LIMIT must be between 1 and 100000")
	}
	if c.AllowQueryToken && !c.LoopbackOnly() {
		return fmt.Errorf("ZELODROID_ALLOW_QUERY_TOKEN is only permitted when ZELODROID_HTTP_ADDR is loopback")
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("ZELODROID_LOG_LEVEL must be debug, info, warn or error")
	}
	if c.EnrollmentTTL < time.Minute || c.EnrollmentTTL > 24*time.Hour {
		return fmt.Errorf("ZELODROID_WORKER_ENROLLMENT_TTL must be between 1m and 24h")
	}
	if (c.WorkerCACertFile == "") != (c.WorkerCAKeyFile == "") {
		return fmt.Errorf("ZELODROID_WORKER_CA_CERT_FILE and ZELODROID_WORKER_CA_KEY_FILE must be set together")
	}
	if c.WorkerMTLSAddr != "" {
		if _, _, err := net.SplitHostPort(c.WorkerMTLSAddr); err != nil {
			return fmt.Errorf("ZELODROID_WORKER_MTLS_ADDR must be host:port: %w", err)
		}
	}
	return nil
}

// SafeDatabaseURL removes credentials so the value can be logged.
func (c Config) SafeDatabaseURL() string {
	parsed, err := url.Parse(c.DatabaseURL)
	if err != nil {
		return "<invalid>"
	}
	parsed.User = nil
	parsed.RawQuery = ""
	return parsed.String()
}

// LoopbackOnly reports whether the API listener is restricted to this machine.
func (c Config) LoopbackOnly() bool {
	host, _, err := net.SplitHostPort(c.HTTPAddr)
	if err != nil {
		return false
	}
	if host == "" {
		return false
	}
	return isLoopbackHost(host)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func durationEnv(key string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be a Go duration such as 15m or 168h: %w", key, err)
	}
	return value, nil
}

func boolEnv(key string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false: %w", key, err)
	}
	return value, nil
}

func intEnv(key string, fallback int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", key, err)
	}
	return value, nil
}
