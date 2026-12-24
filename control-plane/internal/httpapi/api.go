// Package httpapi wires the REST surface. Every handler authorises against the
// authenticated principal, never against tenant information in the request.
package httpapi

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/backup"
	"github.com/zelodroid/control-plane/internal/buildinfo"
	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/events"
	"github.com/zelodroid/control-plane/internal/httpx"
	"github.com/zelodroid/control-plane/internal/license"
	"github.com/zelodroid/control-plane/internal/profile"
	"github.com/zelodroid/control-plane/internal/provider"
	"github.com/zelodroid/control-plane/internal/worker"
	"github.com/zelodroid/control-plane/secretstore"
)

// API holds every dependency shared by the handlers.
type API struct {
	cfg                   config.Config
	pool                  *pgxpool.Pool
	logger                *slog.Logger
	issuer                *auth.Issuer
	firebase              auth.FirebaseVerifier
	auth                  *auth.Service
	profiles              *profile.Service
	workers               *worker.Service
	backups               *backup.Service
	events                *events.Store
	licenses              *license.Repository
	audit                 *audit.Recorder
	limiter               *rateLimiter
	workerCA              *worker.CA
	started               time.Time
	now                   func() time.Time
	githubProvider        provider.Adapter
	providerRepository    string
	providerWorkflow      string
	providerRef           string
	providerCallbackToken string
}

// New builds the API graph. All dependencies are already validated by config.
func New(cfg config.Config, pool *pgxpool.Pool, logger *slog.Logger, issuer *auth.Issuer, firebase auth.FirebaseVerifier) *API {
	api := &API{
		cfg:      cfg,
		pool:     pool,
		logger:   logger,
		issuer:   issuer,
		firebase: firebase,
		auth:     auth.NewService(pool, issuer, cfg.RefreshTokenTTL, cfg.AdminMFARequired),
		profiles: profile.NewService(pool, cfg.LeaseTTL),
		workers:  worker.NewService(pool),
		events:   events.NewStore(pool),
		licenses: license.NewRepository(pool),
		audit:    audit.NewRecorder(pool),
		limiter:  newRateLimiter(),
		started:  time.Now().UTC(),
		now:      func() time.Time { return time.Now().UTC() },
	}
	api.licenses.OwnerUID = cfg.LicenseOwnerUID
	api.backups = backup.NewService(pool, api.workers, cfg.LeaseTTL)
	api.backups.SetPolicyResolver(api.profiles.AttachEnvironmentPolicy)
	if cfg.SecretsKeyFile != "" {
		provider, err := secretstore.NewLocalFileProvider(cfg.SecretsKeyFile)
		if err != nil {
			panic(fmt.Sprintf("httpapi: secrets provider: %v", err))
		}
		api.auth.SetSecretsProvider(provider)
	}
	if issuer != nil {
		api.profiles.SetPolicyVerifier(issuer.VerifyPolicy)
	}
	if token := os.Getenv("ZELODROID_GITHUB_PROVIDER_TOKEN"); token != "" {
		api.ConfigureGitHubProvider(provider.NewGitHub(token), os.Getenv("ZELODROID_GITHUB_PROVIDER_REPOSITORY"), os.Getenv("ZELODROID_GITHUB_PROVIDER_WORKFLOW"), os.Getenv("ZELODROID_GITHUB_PROVIDER_REF"), os.Getenv("ZELODROID_GITHUB_PROVIDER_CALLBACK_TOKEN"))
	}
	return api
}

// SetWorkerCA attaches the certificate authority used to issue worker client
// identities. It is required before the worker mTLS listener can be served.
func (a *API) SetWorkerCA(ca *worker.CA) {
	a.workerCA = ca
	a.workers.SetCA(ca)
}

// workerMTLSServerHosts derives SANs for the mTLS listener from its address,
// always including the loopback names local agents use during local runs.
func workerMTLSServerHosts(addr string) (dnsNames []string, ips []string) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = ""
	}
	if host == "" || host == "localhost" {
		dnsNames = append(dnsNames, "localhost")
		ips = append(ips, "127.0.0.1")
		return dnsNames, ips
	}
	if parsed := net.ParseIP(host); parsed != nil {
		ips = append(ips, host)
	} else {
		dnsNames = append(dnsNames, host)
	}
	return dnsNames, ips
}

// WorkerTLSConfig builds the mTLS listener's TLS configuration: the server
// presents a certificate signed by the worker CA and requires a client
// certificate chained to that CA.
func (a *API) WorkerTLSConfig() (*tls.Config, error) {
	if a.workerCA == nil {
		return nil, errors.New("worker certificate authority is not configured")
	}
	dnsNames, ips := workerMTLSServerHosts(a.cfg.WorkerMTLSAddr)
	pair, err := a.workerCA.IssueServer("zelodroid-control-plane", dnsNames, ips)
	if err != nil {
		return nil, err
	}
	// The enrollment route must stay reachable without a certificate (the worker
	// obtains its identity there), so the TLS layer only verifies a certificate
	// when one is presented. The authenticateWorker middleware enforces the
	// requirement on every other route.
	return &tls.Config{
		Certificates: []tls.Certificate{*pair},
		ClientCAs:    a.workerCA.CertPool(),
		ClientAuth:   tls.VerifyClientCertIfGiven,
		MinVersion:   tls.VersionTLS12,
	}, nil
}

// WorkerRouter returns the worker-agent route set. It is served on the mTLS
// listener and authenticates workers against their issued client certificate.
func (a *API) WorkerRouter() http.Handler {
	router := chi.NewRouter()
	router.Use(
		httpx.RequestID,
		a.traceHTTP,
		httpx.Observe(a.recordHTTP),
		httpx.SecurityHeaders,
		httpx.Recoverer(a.logger),
		httpx.AccessLog(a.logger, a.cfg.AccessLogDisabled),
	)
	// Enrollment is authenticated by the one-time code rather than a client
	// certificate; the TLS layer still protects the code in transit.
	router.With(a.limitAuthIP).Post("/v1/workers/enroll", a.workerEnroll)
	router.With(a.limitAuthIP).Post("/v1/providers/github/{id}/claim", a.claimProviderSession)

	router.Group(func(r chi.Router) {
		r.Use(a.authenticateWorker)
		r.Post("/v1/workers/{id}/heartbeat", a.workerHeartbeat)
		r.Post("/v1/workers/{id}/runtime-failures", a.workerRuntimeFailure)
		r.Post("/v1/workers/{id}/egress-check", a.workerEgressCheck)
		r.Get("/v1/workers/{id}/commands", a.workerListCommands)
		r.Get("/v1/workers/{id}/commands/{command_id}/apk", a.workerDownloadAPK)
		r.Get("/v1/workers/{id}/commands/{command_id}/workflow", a.workerWorkflowStatus)
		r.Post("/v1/workers/{id}/commands/{command_id}/artifacts", a.workerWorkflowArtifact)
		r.Post("/v1/workers/{id}/commands/{command_id}/snapshot", a.workerUploadSnapshot)
		r.Get("/v1/workers/{id}/commands/{command_id}/snapshot", a.workerDownloadSnapshot)
		r.Head("/v1/workers/{id}/commands/{command_id}/snapshot", a.workerDownloadSnapshot)
		r.Post("/v1/workers/{id}/commands/{command_id}/result", a.workerCommandResult)
	})
	router.NotFound(func(w http.ResponseWriter, r *http.Request) {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "The requested resource does not exist.")
	})
	return router
}

// Router returns the complete handler tree.
func (a *API) Router() http.Handler {
	router := chi.NewRouter()
	router.Use(
		a.cors,
		httpx.RequestID,
		a.traceHTTP,
		httpx.Observe(a.recordHTTP),
		httpx.SecurityHeaders,
		httpx.Recoverer(a.logger),
		httpx.AccessLog(a.logger, a.cfg.AccessLogDisabled),
	)

	// Probes intentionally live outside /v1 so orchestrators can use either path.
	router.Get("/health", a.health)
	router.Get("/.well-known/jwks.json", a.jwks)
	router.Get("/owner/licenses/machines", machineDashboard)
	router.Get("/owner/licenses/machines.js", machineDashboardScript)

	router.Route("/v1", func(r chi.Router) {
		r.Get("/health", a.health)
		r.Get("/health/ready", a.readiness)
		r.Get("/health/metrics", a.metrics)
		r.With(operationsAuth).Get("/operations/deployment-gate", a.deploymentGate)
		r.With(operationsAuth).Post("/operations/deployments", a.recordDeployment)
		r.With(operationsAuth).Post("/operations/incidents/{id}/regression", a.incidentRegression)
		r.Get("/auth/jwks.json", a.jwks)
		r.With(a.limitAuthIP).Post("/auth/firebase/exchange", a.exchangeFirebase)
		r.With(a.limitAuthIP).Post("/auth/refresh", a.refresh)
		r.With(a.limitAuthIP).Post("/activation/challenge", a.machineChallenge)
		r.With(a.limitAuthIP).Post("/activation/submit", a.activateMachine)
		r.With(a.limitAuthIP).Post("/activation/verify", a.verifyMachine)

		r.Group(func(r chi.Router) {
			r.Use(a.authenticate, a.auditServiceAccount, a.limitTenant)

			r.With(a.checkOptionalClientEntitlement).Get("/auth/me", a.me)
			r.With(a.idempotency).Post("/auth/logout", a.logout)

			r.With(a.requireHumanAdmin).Get("/auth/mfa/status", a.mfaStatus)
			r.With(a.requireHumanAdmin).Post("/auth/mfa/totp/setup", a.totpSetup)
			r.With(a.requireHumanAdmin).Post("/auth/mfa/totp/confirm", a.totpConfirm)
			r.With(a.requireHumanAdmin).Post("/auth/mfa/totp/disable", a.totpDisable)

			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFactor, a.idempotency).Post("/auth/service-accounts", a.createServiceAccount)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement).Get("/auth/service-accounts", a.listServiceAccounts)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFactor, a.idempotency).Post("/auth/service-accounts/{id}/rotate", a.rotateServiceAccount)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFactor, a.idempotency).Delete("/auth/service-accounts/{id}", a.revokeServiceAccount)

			r.With(a.requireHumanAdmin, a.requireAdminEntitlement).Get("/workers/enrollments", a.listWorkerEnrollments)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement).Get("/operations/status", a.operationStatus)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFeature("policyManagement")).Get("/policies", a.listPolicies)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFeature("policyManagement"), a.requireAdminFactor, a.idempotency).Post("/policies", a.createPolicy)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFeature("policyManagement"), a.requireAdminFactor, a.idempotency).Post("/policies/{id}/transition", a.transitionPolicy)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFeature("githubProvider")).Get("/providers/github", a.getProviderConnection)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFeature("githubProvider"), a.requireAdminFactor, a.idempotency).Post("/providers/github", a.saveProviderConnection)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFactor, a.idempotency).Post("/operations/incidents/{id}/triage", a.incidentTriage)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFactor, a.idempotency).Post("/workers/enrollments", a.createWorkerEnrollment)

			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFactor, a.idempotency).Post("/licenses", a.issueLicense)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement).Get("/licenses/{id}", a.getLicense)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFactor, a.idempotency).Post("/licenses/{id}/suspend", a.changeLicenseStatus("suspended"))
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFactor, a.idempotency).Post("/licenses/{id}/revoke", a.changeLicenseStatus("revoked"))
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireLicenseOwner, a.requireAdminFactor, a.idempotency).Post("/licenses/{id}/machine-transfer", a.transferMachine)
			r.With(a.requireHumanAdmin, a.requireAdminEntitlement, a.requireAdminFactor, a.idempotency).Post("/customers", a.provisionCustomer)

			r.Group(func(r chi.Router) {
				r.Use(a.limitDevice, a.requireClientEntitlement)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices", a.listDevices)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/provider-sessions", a.listProviderSessions)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/provider-sessions", a.createProviderSession)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/provider-sessions/{id}/stop", a.stopProviderSession)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}", a.getDevice)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/state", a.getDeviceState)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/observability", a.getDeviceObservability)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/screen/frame", a.screenFrame)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/logs", a.deviceLogs)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/apps", a.listDeviceApps)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/apps/commands/{command_id}", a.getAppCommand)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/apps/custom", a.listCustomApps)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/apps", a.listCatalogApps)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/accounts", a.listAccounts)
				r.With(a.requireScope(auth.ScopeSessionRun), a.idempotency).Post("/tests/run", a.startWorkflow)
				r.With(a.requireScope(auth.ScopeSessionRead)).Get("/fleets/selectors", a.listFleetSelectors)
				r.With(a.requireScope(auth.ScopeSessionRun), a.idempotency).Post("/fleets/run", a.startWorkflow)
				r.With(a.requireScope(auth.ScopeSessionRead)).Get("/tests/runs/{id}", a.getWorkflowRun)
				r.With(a.requireScope(auth.ScopeSessionRead)).Get("/tests/runs/{id}/results", a.getWorkflowRun)
				r.With(a.requireScope(auth.ScopeSessionRun), a.idempotency).Delete("/tests/runs/{id}", a.cancelWorkflow)
				r.With(a.requireScope(auth.ScopeSessionRead)).Get("/sessions", a.listWorkflowSessions)
				r.With(a.requireScope(auth.ScopeSessionRun), a.idempotency).Post("/sessions", a.startWorkflow)
				r.With(a.requireScope(auth.ScopeSessionRun), a.idempotency).Delete("/sessions/{id}", a.cancelWorkflow)
				r.With(a.requireScope(auth.ScopeArtifactRead)).Get("/runs/{id}/artifacts", a.listRunArtifacts)
				r.With(a.requireScope(auth.ScopeArtifactRead)).Get("/runs/{id}/artifacts/{artifact_id}", a.downloadRunArtifact)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/account", a.getAccountBinding)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/devices/{id}/account", a.bindAccount)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Delete("/devices/{id}/account", a.unbindAccount)
				r.With(a.requireScope(auth.ScopeDeviceWrite)).Post("/apps/custom", a.uploadCustomApp)
				r.With(a.requireScope(auth.ScopeDeviceWrite)).Post("/apps/custom/preview", a.previewCustomApp)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Delete("/apps/custom/{id}", a.deleteCustomApp)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/devices/{id}/apps/install", a.installDeviceApp)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Delete("/devices/{id}/apps/{app_id}", a.uninstallDeviceApp)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/devices/{id}/input", a.inputCommand)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/devices", a.createDevice)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/devices/{id}/start", a.startDevice)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/devices/{id}/stop", a.stopDevice)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/devices/{id}/restart", a.restartDevice)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Delete("/devices/{id}", a.destroyDevice)

				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/backups", a.listBackups)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/restores", a.listRestores)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/devices/{id}/backups", a.createBackup)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/devices/{id}/backups/{backup_id}/restore", a.restoreBackup)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/backups/{backup_id}/export", a.exportBackup)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/snapshots", a.listBackups)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/devices/{id}/snapshots", a.createBackup)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Post("/devices/{id}/snapshots/{backup_id}/restore", a.restoreBackup)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/devices/{id}/snapshots/{backup_id}/export", a.exportBackup)
				r.With(a.requireScope(auth.ScopeDeviceWrite), a.idempotency).Delete("/devices/{id}/snapshots/{backup_id}", a.deleteSnapshot)

				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/health/workers", a.healthWorkers)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/health/devices", a.healthDevices)
				r.With(a.requireScope(auth.ScopeDeviceRead)).Get("/events/stream", a.eventStream)
			})
		})
	})

	router.NotFound(func(w http.ResponseWriter, r *http.Request) {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "The requested resource does not exist.")
	})
	router.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		httpx.Fail(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "The method is not supported for this resource.")
	})
	return router
}

type databaseHealth struct {
	Status        string `json:"status"`
	SchemaVersion int64  `json:"schema_version,omitempty"`
}

type healthResponse struct {
	Status        string         `json:"status"`
	Version       string         `json:"version"`
	Commit        string         `json:"commit"`
	UptimeSeconds int64          `json:"uptime_seconds"`
	Time          time.Time      `json:"time"`
	Database      databaseHealth `json:"database"`
}

func (a *API) health(w http.ResponseWriter, r *http.Request) {
	response := healthResponse{
		Status:        "ok",
		Version:       buildinfo.Version,
		Commit:        buildinfo.Commit,
		UptimeSeconds: int64(time.Since(a.started).Seconds()),
		Time:          a.now(),
		Database:      databaseHealth{Status: "ok"},
	}
	status := http.StatusOK
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := a.pool.Ping(ctx); err != nil {
		response.Status = "degraded"
		response.Database.Status = "unavailable"
		status = http.StatusServiceUnavailable
	} else if err := db.RequireCurrent(ctx, a.pool); err != nil {
		response.Status = "degraded"
		response.Database.Status = "outdated"
		status = http.StatusServiceUnavailable
	} else if version, err := db.CurrentVersion(ctx, a.pool); err == nil {
		response.Database.SchemaVersion = version
	}
	httpx.WriteJSON(w, status, response)
}

func (a *API) jwks(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, a.issuer.JWKS())
}
