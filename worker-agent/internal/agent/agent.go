// Package agent implements the ZeloDroid worker agent: an outbound mTLS client
// that enrolls with the control plane, reports health/capability and executes
// dispatched commands against the local Redroid runtime.
package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"go.opentelemetry.io/otel/propagation"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// ErrEnrollmentRequired is returned when no local identity exists and no
// enrollment code was supplied.
var ErrEnrollmentRequired = errors.New("worker is not enrolled and no enrollment code was provided")

// Config is the validated agent configuration.
type Config struct {
	// ControlPlaneURL is the control plane's worker mTLS listener.
	ControlPlaneURL string
	// EnrollmentCode is the one-time code from the operator's enrollment screen.
	EnrollmentCode string
	// StateDir is where the enrolled certificate, key and CA are persisted.
	StateDir string
	// Endpoint is the worker's own reachable address for future push dispatch.
	Endpoint string
	// CACertFile is a bootstrap CA trust anchor used when the worker has not
	// yet enrolled (the enrollment response replaces it with the stored CA).
	CACertFile string
	// Capabilities is the machine-readable capability report.
	Capabilities map[string]any
	// AgentVersion is the running agent's version.
	AgentVersion string
	// HeartbeatInterval is how often the agent reports health and polls commands.
	HeartbeatInterval time.Duration
	// RequestTimeout bounds each individual HTTP call.
	RequestTimeout time.Duration
}

// Agent is the long-running worker process.
type Agent struct {
	cfg               Config
	http              *http.Client
	executors         *ExecutorRegistry
	workerID          string
	now               func() time.Time
	schedulerCapacity func(context.Context) int
	gatewayWatchdog   func(context.Context)
	activeAppium      sync.Map // profile UUID -> active workflow command UUID
	activeSnapshots   sync.Map // profile UUID -> active snapshot command UUID
	telemetryMu       sync.Mutex
	telemetrySamples  []deviceTelemetry
	telemetryRunner   func(context.Context)
	workerLivenessDir string
}

// New builds an agent from config. Failed commands are reported honestly by
// the default executor until host-specific executors are registered.
func New(cfg Config) *Agent {
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = 2 * time.Second
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 15 * time.Second
	}
	if cfg.AgentVersion == "" {
		cfg.AgentVersion = "0.1.0"
	}
	if cfg.Capabilities == nil {
		cfg.Capabilities = map[string]any{}
	}
	// Runtime architecture is a capability the control plane stores; it cannot
	// be chosen by the operator.
	cfg.Capabilities["architecture"] = runtime.GOARCH
	a := &Agent{
		cfg:       cfg,
		executors: NewExecutorRegistry(),
		now:       time.Now,
	}
	// A `ping` health-check command is built in so an operator can confirm the
	// agent is alive and responsive without a provisioned Redroid runtime.
	a.RegisterExecutor("ping", func(_ context.Context, _ Command) (map[string]any, error) {
		return map[string]any{"pong": true, "architecture": runtime.GOARCH}, nil
	})
	return a
}

// RegisterExecutor installs a host-specific command executor (e.g. the Redroid
// runtime registers device.start/stop here once the host is provisioned).
func (a *Agent) RegisterExecutor(commandType string, executor Executor) {
	a.executors.Register(commandType, executor)
}

// Run drives the enrollment-or-load then heartbeat loop until the context ends.
func (a *Agent) Run(ctx context.Context) error {
	identity, err := a.loadIdentity()
	if err != nil {
		return err
	}
	if identity == nil {
		identity, err = a.enroll(ctx)
		if err != nil {
			return err
		}
		if err := a.saveIdentity(identity); err != nil {
			return err
		}
	}
	a.workerID = identity.WorkerID
	a.http, err = a.buildClient(identity, true)
	if err != nil {
		return err
	}
	if a.gatewayWatchdog != nil {
		go a.gatewayWatchdog(ctx)
	}
	if a.telemetryRunner != nil {
		go a.telemetryRunner(ctx)
	}

	return a.heartbeatLoop(ctx)
}

func (a *Agent) buildClient(identity *Identity, withClientCert bool) (*http.Client, error) {
	caPEM := identity.CAPEM
	if len(caPEM) == 0 {
		var err error
		caPEM, err = os.ReadFile(a.cfg.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("read CA certificate (%s): %w", a.cfg.CACertFile, err)
		}
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("CA certificate contains no valid PEM certificate")
	}
	tlsCfg := &tls.Config{RootCAs: caPool, MinVersion: tls.VersionTLS12}
	if withClientCert && len(identity.CertPEM) > 0 {
		pair, err := tls.X509KeyPair(identity.CertPEM, identity.KeyPEM)
		if err != nil {
			return nil, fmt.Errorf("load worker key pair: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{pair}
	}
	return &http.Client{
		Transport: &http.Transport{TLSClientConfig: tlsCfg},
		Timeout:   a.cfg.RequestTimeout,
	}, nil
}

type enrollResponse struct {
	Worker struct {
		ID string `json:"id"`
	} `json:"worker"`
	Certificate   string `json:"certificate"`
	CACertificate string `json:"ca_certificate"`
}

func (a *Agent) enroll(ctx context.Context) (*Identity, error) {
	if a.cfg.EnrollmentCode == "" {
		return nil, ErrEnrollmentRequired
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("generate worker key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: "zelodroid-worker"},
	}, key)
	if err != nil {
		return nil, fmt.Errorf("create CSR: %w", err)
	}
	csrPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER})

	// The enrollment hop authenticates only the server; there is no client
	// certificate yet. The one-time enrollment code is the bootstrap secret.
	client, err := a.buildClient(&Identity{}, false)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"enrollment_code": a.cfg.EnrollmentCode,
		"csr":             string(csrPEM),
		"endpoint":        a.cfg.Endpoint,
		"capabilities":    a.cfg.Capabilities,
		"agent_version":   a.cfg.AgentVersion,
		"architecture":    runtime.GOARCH,
	}
	var response enrollResponse
	if err := a.postJSON(ctx, client, "/v1/workers/enroll", body, &response); err != nil {
		return nil, fmt.Errorf("enroll: %w", err)
	}
	if response.Worker.ID == "" || response.Certificate == "" || response.CACertificate == "" {
		return nil, errors.New("enrollment response was incomplete")
	}
	return &Identity{
		WorkerID: response.Worker.ID,
		CertPEM:  []byte(response.Certificate),
		KeyPEM:   keyPEM,
		CAPEM:    []byte(response.CACertificate),
	}, nil
}

type heartbeatRequest struct {
	Capabilities map[string]any    `json:"capabilities"`
	AgentVersion string            `json:"agent_version"`
	Architecture string            `json:"architecture"`
	Telemetry    []deviceTelemetry `json:"telemetry,omitempty"`
}

type heartbeatResponse struct {
	Worker   map[string]json.RawMessage `json:"worker"`
	Commands []Command                  `json:"commands"`
}

func (a *Agent) heartbeat(ctx context.Context) error {
	if a.schedulerCapacity != nil {
		a.cfg.Capabilities["scheduler_capacity"] = a.schedulerCapacity(ctx)
	}
	request := heartbeatRequest{
		Capabilities: a.cfg.Capabilities,
		AgentVersion: a.cfg.AgentVersion,
		Architecture: runtime.GOARCH,
	}
	a.telemetryMu.Lock()
	request.Telemetry = append([]deviceTelemetry(nil), a.telemetrySamples...)
	a.telemetryMu.Unlock()
	var response heartbeatResponse
	if err := a.postJSON(ctx, a.http, "/v1/workers/"+a.workerID+"/heartbeat", request, &response); err != nil {
		return err
	}
	if a.workerLivenessDir != "" {
		if err := os.MkdirAll(a.workerLivenessDir, 0700); err != nil {
			return err
		}
		// Publish only successful backend heartbeats. The gateway checks the
		// file independently, even if the agent itself dies or loses the DB.
		if err := os.WriteFile(filepath.Join(a.workerLivenessDir, "heartbeat"), []byte("ok\n"), 0600); err != nil {
			return err
		}
	}
	for _, command := range response.Commands {
		if a.cfg.Capabilities["multi_profile_runtime"] == true {
			// The control plane claims at most one command per profile at a time.
			// Keep polling while independent profiles boot or execute workflows.
			go func(command Command) { _ = a.executeCommand(ctx, command) }(command)
			continue
		}
		if err := a.executeCommand(ctx, command); err != nil {
			// A single failed command must not stop the heartbeat loop; the
			// error is already reported back to the control plane.
			_ = err
		}
	}
	return nil
}

func (a *Agent) executeCommand(ctx context.Context, command Command) error {
	ctx, span := commandTrace(ctx, command)
	defer span.End()
	if command.Type == "workflow.run" {
		if id, err := commandProfile(command); err == nil {
			a.activeAppium.Store(id, command.ID)
			defer a.activeAppium.CompareAndDelete(id, command.ID)
		}
	}
	if command.Type == "backup.create" {
		if id, err := commandProfile(command); err == nil {
			a.activeSnapshots.Store(id, command.ID)
			defer a.activeSnapshots.CompareAndDelete(id, command.ID)
		}
	}
	result, runErr := a.executors.Execute(ctx, command)
	report := commandResult{
		State:  "succeeded",
		Result: result,
	}
	if runErr != nil {
		report.State = "failed"
		report.Result = map[string]any{}
		report.Error = runErr.Error()
	}
	logCommand(ctx, command, report.State)
	// Report the result with bounded retries; a transient network failure after
	// execution must not be silently dropped.
	return a.reportCommandResult(ctx, command.ID, report)
}

type commandResult struct {
	State  string         `json:"state"`
	Result map[string]any `json:"result"`
	Error  string         `json:"error"`
}

func (a *Agent) reportCommandResult(ctx context.Context, commandID string, report commandResult) error {
	path := "/v1/workers/" + a.workerID + "/commands/" + commandID + "/result"
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := a.postJSON(ctx, a.http, path, report, nil); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
	}
	return fmt.Errorf("report command result: %w", lastErr)
}

func (a *Agent) heartbeatLoop(ctx context.Context) error {
	ticker := time.NewTicker(a.cfg.HeartbeatInterval)
	defer ticker.Stop()
	retry := a.cfg.HeartbeatInterval
	for {
		if err := a.heartbeat(ctx); err != nil {
			// Back off on failure, but keep trying for the life of the process.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(retry):
			}
			if retry < a.cfg.HeartbeatInterval*4 {
				retry *= 2
			}
			continue
		}
		retry = a.cfg.HeartbeatInterval
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (a *Agent) postJSON(ctx context.Context, client *http.Client, path string, body any, out any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	url := a.cfg.ControlPlaneURL + path
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(encoded))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	propagation.TraceContext{}.Inject(ctx, propagation.HeaderCarrier(request.Header))
	if id, ok := ctx.Value(correlationKey{}).(string); ok && id != "" {
		request.Header.Set("X-Request-ID", id)
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("%s returned %d: %s", url, response.StatusCode, string(responseBody))
	}
	if out != nil {
		if err := json.Unmarshal(responseBody, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// Identity is the persisted enrollment state stored in StateDir.
type Identity struct {
	WorkerID string
	CertPEM  []byte
	KeyPEM   []byte
	CAPEM    []byte
}

func identityPath(stateDir, name string) string {
	return filepath.Join(stateDir, name)
}

func (a *Agent) saveIdentity(identity *Identity) error {
	if err := os.MkdirAll(a.cfg.StateDir, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	if err := os.WriteFile(identityPath(a.cfg.StateDir, "worker.crt"), identity.CertPEM, 0o600); err != nil {
		return fmt.Errorf("write certificate: %w", err)
	}
	if err := os.WriteFile(identityPath(a.cfg.StateDir, "worker.key"), identity.KeyPEM, 0o600); err != nil {
		return fmt.Errorf("write key: %w", err)
	}
	if err := os.WriteFile(identityPath(a.cfg.StateDir, "ca.crt"), identity.CAPEM, 0o644); err != nil {
		return fmt.Errorf("write CA: %w", err)
	}
	if err := os.WriteFile(identityPath(a.cfg.StateDir, "worker.id"), []byte(identity.WorkerID), 0o600); err != nil {
		return fmt.Errorf("write worker id: %w", err)
	}
	return nil
}

func (a *Agent) loadIdentity() (*Identity, error) {
	cert, certErr := os.ReadFile(identityPath(a.cfg.StateDir, "worker.crt"))
	key, keyErr := os.ReadFile(identityPath(a.cfg.StateDir, "worker.key"))
	ca, caErr := os.ReadFile(identityPath(a.cfg.StateDir, "ca.crt"))
	id, idErr := os.ReadFile(identityPath(a.cfg.StateDir, "worker.id"))
	if errors.Is(certErr, os.ErrNotExist) || errors.Is(keyErr, os.ErrNotExist) ||
		errors.Is(caErr, os.ErrNotExist) || errors.Is(idErr, os.ErrNotExist) {
		return nil, nil
	}
	for name, err := range map[string]error{"certificate": certErr, "key": keyErr, "CA": caErr, "worker id": idErr} {
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
	}
	return &Identity{WorkerID: string(id), CertPEM: cert, KeyPEM: key, CAPEM: ca}, nil
}
