package worker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/telemetry"
)

var (
	// ErrEnrollmentInvalid means the enrollment code is wrong, expired or used.
	ErrEnrollmentInvalid = errors.New("enrollment code is invalid, expired or already used")
	// ErrCertificateUnavailable means the worker CA is not configured, so no
	// client certificate can be issued.
	ErrCertificateUnavailable = errors.New("worker certificate authority is not configured")
	// ErrCommandNotFound means a command result referenced an unknown command.
	ErrCommandNotFound = errors.New("worker command not found")
	// ErrNameTaken means a worker with the enrollment name already exists.
	ErrNameTaken = errors.New("a worker with this name already exists")

	enrollmentCodePrefix  = "zwe_"
	enrollmentSecretBytes = 32
)

// Enrollment is a one-time bootstrap code that lets a worker agent register.
// Only the code's SHA-256 digest is stored; the plaintext is returned exactly
// once at creation time.
type Enrollment struct {
	ID                    uuid.UUID  `json:"id"`
	Name                  string     `json:"name"`
	CapacityProfiles      int        `json:"capacity_profiles"`
	ExpiresAt             time.Time  `json:"expires_at"`
	UsedAt                *time.Time `json:"used_at,omitempty"`
	WorkerID              *uuid.UUID `json:"worker_id,omitempty"`
	WorkerStatus          *string    `json:"worker_status,omitempty"`
	WorkerLastHeartbeatAt *time.Time `json:"worker_last_heartbeat_at,omitempty"`
	CreatedAt             time.Time  `json:"created_at"`
}

// EnrolledWorker is the response after a successful worker enrollment.
type EnrolledWorker struct {
	Worker        Worker    `json:"worker"`
	Certificate   string    `json:"certificate"`
	CACertificate string    `json:"ca_certificate"`
	ExpiresAt     time.Time `json:"certificate_expires_at"`
}

// Command is one unit of work dispatched to a worker agent.
type Command struct {
	ID           uuid.UUID       `json:"id"`
	WorkerID     uuid.UUID       `json:"worker_id"`
	Type         string          `json:"type"`
	Payload      json.RawMessage `json:"payload"`
	State        string          `json:"state"`
	Dispatches   int             `json:"dispatches"`
	Result       json.RawMessage `json:"result,omitempty"`
	LastError    *string         `json:"last_error,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
	DispatchedAt *time.Time      `json:"dispatched_at,omitempty"`
	CompletedAt  *time.Time      `json:"completed_at,omitempty"`
}

// HeartbeatInput is the worker agent's periodic health and capability report.
type HeartbeatInput struct {
	Capabilities json.RawMessage
	AgentVersion string
	Architecture string
}

const enrollmentColumns = `id, name, capacity_profiles, expires_at, used_at, worker_id, created_at`

func scanEnrollment(row pgx.Row) (Enrollment, error) {
	var item Enrollment
	err := row.Scan(&item.ID, &item.Name, &item.CapacityProfiles, &item.ExpiresAt,
		&item.UsedAt, &item.WorkerID, &item.CreatedAt)
	return item, err
}

// CreateEnrollment records a one-time enrollment and returns its plaintext code
// once. The code is bound to a fixed name and capacity chosen by the operator.
func (s *Service) CreateEnrollment(ctx context.Context, name string, capacity int, tenantID, createdBy uuid.UUID, ttl time.Duration) (Enrollment, string, error) {
	if ttl <= 0 {
		return Enrollment{}, "", errors.New("enrollment TTL must be positive")
	}
	code, err := generateEnrollmentCode()
	if err != nil {
		return Enrollment{}, "", err
	}
	codeHash := sha256Hex(code)
	var item Enrollment
	err = db.Conn(ctx, s.pool).QueryRow(ctx, `
		INSERT INTO worker_enrollments (code_hash, name, capacity_profiles, created_by, expires_at,tenant_id)
		VALUES ($1, $2, $3, $4, now() + ($5::int * interval '1 second'),$6)
		RETURNING `+enrollmentColumns,
		codeHash, name, capacity, createdBy, int(ttl.Seconds()), tenantID).Scan(
		&item.ID, &item.Name, &item.CapacityProfiles, &item.ExpiresAt,
		&item.UsedAt, &item.WorkerID, &item.CreatedAt)
	if err != nil {
		return Enrollment{}, "", fmt.Errorf("insert enrollment: %w", err)
	}
	return item, code, nil
}

// ListEnrollments returns enrollments for the operator console, newest first,
// including the consuming worker's current status and last heartbeat so the
// enrollment screen can show when a worker has actually come online.
func (s *Service) ListEnrollments(ctx context.Context, tenantID uuid.UUID, limit int) ([]Enrollment, error) {
	if limit < 1 || limit > 200 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT e.id, e.name, e.capacity_profiles, e.expires_at, e.used_at, e.worker_id,
		       e.created_at, w.status, w.last_heartbeat_at
		FROM worker_enrollments e
		LEFT JOIN workers w ON w.id = e.worker_id
		WHERE e.tenant_id=$2 AND NOT EXISTS(SELECT 1 FROM provider_sessions s WHERE s.enrollment_id=e.id)
		ORDER BY e.created_at DESC
		LIMIT $1`, limit, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list enrollments: %w", err)
	}
	defer rows.Close()
	result := make([]Enrollment, 0, limit)
	for rows.Next() {
		var item Enrollment
		if err := rows.Scan(&item.ID, &item.Name, &item.CapacityProfiles, &item.ExpiresAt,
			&item.UsedAt, &item.WorkerID, &item.CreatedAt, &item.WorkerStatus, &item.WorkerLastHeartbeatAt); err != nil {
			return nil, fmt.Errorf("scan enrollment: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate enrollments: %w", err)
	}
	return result, nil
}

// EnrollOptions carries the worker-provided values that complete an enrollment.
type EnrollOptions struct {
	Endpoint     string
	Capabilities json.RawMessage
	AgentVersion string
	Architecture string
}

// Enroll validates a one-time code, signs the worker's CSR into a one-year
// client certificate, and registers the worker. The worker is created offline
// and becomes online on its first successful heartbeat.
func (s *Service) Enroll(ctx context.Context, code, csrPEM string, opts EnrollOptions) (EnrolledWorker, error) {
	if s.ca == nil {
		return EnrolledWorker{}, ErrCertificateUnavailable
	}
	block, _ := pem.Decode([]byte(csrPEM))
	if block == nil {
		return EnrolledWorker{}, errors.New("CSR must be a PEM certificate signing request")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return EnrolledWorker{}, fmt.Errorf("parse CSR: %w", err)
	}

	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return EnrolledWorker{}, fmt.Errorf("begin enroll: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		enrollmentID uuid.UUID
		name         string
		capacity     int
		tenantID     *uuid.UUID
	)
	err = tx.QueryRow(ctx, `
		SELECT id, name, capacity_profiles,tenant_id FROM worker_enrollments
		WHERE code_hash = $1 AND used_at IS NULL AND expires_at > now()
		FOR UPDATE`, sha256Hex(code)).Scan(&enrollmentID, &name, &capacity, &tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return EnrolledWorker{}, ErrEnrollmentInvalid
	}
	if err != nil {
		return EnrolledWorker{}, fmt.Errorf("lock enrollment: %w", err)
	}

	certDER, err := s.ca.IssueClient(csr, name)
	if err != nil {
		return EnrolledWorker{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	fingerprint := Fingerprint(certDER)
	if opts.Capabilities == nil || len(opts.Capabilities) == 0 {
		opts.Capabilities = json.RawMessage(`{}`)
	}
	var object map[string]any
	if err := json.Unmarshal(opts.Capabilities, &object); err != nil || object == nil {
		return EnrolledWorker{}, errors.New("capabilities must be a JSON object")
	}

	worker, err := scanWorker(tx.QueryRow(ctx, `
		INSERT INTO workers
			(name, endpoint, status, capacity_profiles, certificate_sha256, enrolled_at,
			 capabilities, agent_version, architecture,tenant_id)
		VALUES ($1, $2, 'offline', $3, $4, now(), $5, NULLIF($6, ''), NULLIF($7, ''),$8)
		RETURNING `+workerColumns,
		name, opts.Endpoint, capacity, fingerprint, string(opts.Capabilities),
		opts.AgentVersion, opts.Architecture, tenantID))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return EnrolledWorker{}, ErrNameTaken
		}
		return EnrolledWorker{}, fmt.Errorf("insert worker: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE worker_enrollments SET used_at = now(), worker_id = $1 WHERE id = $2`,
		worker.ID, enrollmentID); err != nil {
		return EnrolledWorker{}, fmt.Errorf("mark enrollment used: %w", err)
	}
	var temporary bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM provider_sessions WHERE enrollment_id=$1)`, enrollmentID).Scan(&temporary); err != nil {
		return EnrolledWorker{}, err
	}
	if temporary {
		result, err := tx.Exec(ctx, `UPDATE provider_sessions SET worker_id=$1,updated_at=now() WHERE enrollment_id=$2 AND status='claimed' AND expires_at>now() AND NOT cancel_requested`, worker.ID, enrollmentID)
		if err != nil {
			return EnrolledWorker{}, fmt.Errorf("bind temporary provider worker: %w", err)
		}
		if result.RowsAffected() != 1 {
			return EnrolledWorker{}, ErrEnrollmentInvalid
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return EnrolledWorker{}, fmt.Errorf("commit enroll: %w", err)
	}
	return EnrolledWorker{
		Worker:        worker,
		Certificate:   string(certPEM),
		CACertificate: string(s.ca.CertificatePEM()),
		ExpiresAt:     time.Now().UTC().Add(clientCertTTL),
	}, nil
}

// Authenticate reports whether the presented client certificate belongs to the
// given worker. The control plane trusts the TLS layer to have verified the
// chain; this stores and compares the leaf fingerprint that ties the cert to
// exactly one enrolled worker.
func (s *Service) Authenticate(ctx context.Context, workerID uuid.UUID, certDER []byte) (bool, error) {
	var stored string
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(CASE WHEN EXISTS(SELECT 1 FROM provider_sessions s WHERE s.worker_id=w.id AND s.status IN ('completed','failed','orphaned')) THEN NULL ELSE certificate_sha256 END,'') FROM workers w WHERE id = $1`, workerID).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("load worker certificate: %w", err)
	}
	return stored != "" && stored == Fingerprint(certDER), nil
}

// Heartbeat updates the worker's liveness and capability report and returns the
// worker's next commands. A worker that was offline comes back online; a
// draining or disabled worker keeps that administrative state.
func (s *Service) Heartbeat(ctx context.Context, workerID uuid.UUID, input HeartbeatInput) (Worker, []Command, error) {
	var capabilities *string
	if len(input.Capabilities) > 0 {
		var object map[string]any
		if err := json.Unmarshal(input.Capabilities, &object); err != nil || object == nil {
			return Worker{}, nil, errors.New("capabilities must be a JSON object")
		}
		encoded := string(input.Capabilities)
		capabilities = &encoded
	}

	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return Worker{}, nil, fmt.Errorf("begin heartbeat: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	item, err := scanWorker(tx.QueryRow(ctx, `
		UPDATE workers
		SET status = CASE WHEN status IN ('offline', 'online') THEN 'online' ELSE status END,
		    last_heartbeat_at = now(),
		    capabilities = COALESCE($2::jsonb, capabilities),
		    agent_version = COALESCE(NULLIF($3, ''), agent_version),
		    architecture = COALESCE(NULLIF($4, ''), architecture)
		WHERE id = $1
		RETURNING `+workerColumns,
		workerID, capabilities, input.AgentVersion, input.Architecture))
	if errors.Is(err, pgx.ErrNoRows) {
		return Worker{}, nil, ErrNotFound
	}
	if err != nil {
		return Worker{}, nil, fmt.Errorf("update worker heartbeat: %w", err)
	}

	commands, err := claimCommands(ctx, tx, workerID, 20)
	if err != nil {
		return Worker{}, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Worker{}, nil, fmt.Errorf("commit heartbeat: %w", err)
	}
	return item, commands, nil
}

// ClaimCommands returns and dispatches up to limit pending commands for a
// worker. Previously dispatched commands that were never completed expire.
func (s *Service) ClaimCommands(ctx context.Context, workerID uuid.UUID, limit int) ([]Command, error) {
	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return nil, fmt.Errorf("begin claim commands: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	commands, err := claimCommands(ctx, tx, workerID, limit)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit claim commands: %w", err)
	}
	return commands, nil
}

// CompleteCommand records a worker's command result. The worker id in the path
// must match the command's owner so one worker cannot acknowledge another's work.
func (s *Service) CompleteCommand(ctx context.Context, workerID, commandID uuid.UUID, state string, result json.RawMessage, failure string) (Command, error) {
	if state != "succeeded" && state != "failed" {
		return Command{}, errors.New("command result state must be succeeded or failed")
	}
	var resultValue *string
	if len(result) > 0 {
		encoded := string(result)
		resultValue = &encoded
	}
	var item Command
	var rawJSON []byte
	err := db.Conn(ctx, s.pool).QueryRow(ctx, `
		UPDATE worker_commands
		SET state = $3,
		    result = CASE WHEN $3 = 'succeeded' THEN COALESCE($4::jsonb, '{}'::jsonb) ELSE result END,
		    last_error = NULLIF($5, ''),
		    completed_at = now()
		WHERE id = $1 AND worker_id = $2
		RETURNING id, worker_id, type, payload, state, dispatches, result, last_error,
		          created_at, dispatched_at, completed_at`,
		commandID, workerID, state, resultValue, failure).Scan(
		&item.ID, &item.WorkerID, &item.Type, &rawJSON, &item.State, &item.Dispatches,
		&item.Result, &item.LastError, &item.CreatedAt, &item.DispatchedAt, &item.CompletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Command{}, ErrCommandNotFound
	}
	if err != nil {
		return Command{}, fmt.Errorf("complete command: %w", err)
	}
	item.Payload = json.RawMessage(rawJSON)
	return item, nil
}

// GetCommand returns one command owned by the worker. It is used by the screen
// relay to wait for a command result without trusting client input.
func (s *Service) GetCommand(ctx context.Context, workerID, commandID uuid.UUID) (Command, error) {
	var item Command
	var rawJSON []byte
	err := db.Conn(ctx, s.pool).QueryRow(ctx, `
		SELECT id, worker_id, type, payload, state, dispatches, result, last_error,
		       created_at, dispatched_at, completed_at
		FROM worker_commands
		WHERE id = $1 AND worker_id = $2`,
		commandID, workerID).Scan(
		&item.ID, &item.WorkerID, &item.Type, &rawJSON, &item.State, &item.Dispatches,
		&item.Result, &item.LastError, &item.CreatedAt, &item.DispatchedAt, &item.CompletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Command{}, ErrCommandNotFound
	}
	if err != nil {
		return Command{}, fmt.Errorf("get command: %w", err)
	}
	item.Payload = json.RawMessage(rawJSON)
	return item, nil
}

// EnqueueCommand adds a command for a worker to execute using the shared pool
// (or the caller's ambient transaction).
func (s *Service) EnqueueCommand(ctx context.Context, workerID uuid.UUID, cmdType string, payload any) (Command, error) {
	return s.EnqueueCommandOn(ctx, db.Conn(ctx, s.pool), workerID, cmdType, payload)
}

// EnqueueCommandOn inserts a command through an explicit connection so a domain
// service can make the enqueue atomic with its own transaction.
func (s *Service) EnqueueCommandOn(ctx context.Context, conn db.Connection, workerID uuid.UUID, cmdType string, payload any) (Command, error) {
	if cmdType == "" {
		return Command{}, errors.New("command type is required")
	}
	if payload == nil {
		payload = map[string]any{}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return Command{}, fmt.Errorf("encode command payload: %w", err)
	}
	var object map[string]any
	if json.Unmarshal(encoded, &object) == nil && object != nil {
		telemetry.Annotate(ctx, object)
		encoded, err = json.Marshal(object)
		if err != nil {
			return Command{}, err
		}
	}
	var providerAllowed bool
	if err = conn.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM provider_sessions s WHERE s.worker_id=$1 AND (s.profile_id::text<>COALESCE($2::jsonb->>'device_id','') OR s.status IN ('completed','failed','orphaned','cleanup') OR ($3 NOT IN ('device.stop','backup.create') AND (s.warning_at<=now() OR s.cancel_requested OR s.status IN ('checkpointing','stopping'))) OR ($3='backup.create' AND s.expires_at<=now())))`, workerID, encoded, cmdType).Scan(&providerAllowed); err != nil {
		return Command{}, err
	}
	if !providerAllowed {
		return Command{}, fmt.Errorf("%w: temporary provider lease does not permit command", ErrStateConflict)
	}
	var item Command
	var rawJSON []byte
	err = conn.QueryRow(ctx, `
		INSERT INTO worker_commands (worker_id, type, payload)
		VALUES ($1, $2, $3)
		RETURNING id, worker_id, type, payload, state, dispatches, result, last_error,
		          created_at, dispatched_at, completed_at`,
		workerID, cmdType, string(encoded)).Scan(
		&item.ID, &item.WorkerID, &item.Type, &rawJSON, &item.State, &item.Dispatches,
		&item.Result, &item.LastError, &item.CreatedAt, &item.DispatchedAt, &item.CompletedAt)
	if err != nil {
		return Command{}, fmt.Errorf("enqueue command: %w", err)
	}
	item.Payload = json.RawMessage(rawJSON)
	return item, nil
}

const commandColumns = `id, worker_id, type, payload, state, dispatches,
	COALESCE(result, '{}'::jsonb), last_error, created_at, dispatched_at, completed_at`

func claimCommands(ctx context.Context, tx pgx.Tx, workerID uuid.UUID, limit int) ([]Command, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	// Serialize claims from heartbeat and the explicit claim endpoint. A multi-
	// profile worker may execute different profiles concurrently, but never two
	// commands for the same profile (including start/stop).
	var multiProfile bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE(capabilities @> '{"multi_profile_runtime":true}'::jsonb,false) FROM workers WHERE id=$1 FOR UPDATE`, workerID).Scan(&multiProfile); err != nil {
		return nil, fmt.Errorf("lock worker for claim: %w", err)
	}
	// Expire commands this worker accepted but never completed.
	if _, err := tx.Exec(ctx, `UPDATE worker_commands SET state='expired' WHERE worker_id=$1 AND state='dispatched' AND dispatched_at < now() - interval '15 minutes'`, workerID); err != nil {
		return nil, fmt.Errorf("expire stale commands: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE worker_commands c SET state='expired',last_error='provider session expired',completed_at=now() WHERE c.worker_id=$1 AND c.state IN ('pending','dispatched') AND c.type<>'device.stop' AND EXISTS(SELECT 1 FROM provider_sessions s WHERE s.worker_id=c.worker_id AND s.expires_at<=now())`, workerID); err != nil {
		return nil, err
	}
	selection := `SELECT id FROM worker_commands WHERE worker_id=$1 AND state='pending' ORDER BY created_at,id LIMIT $2 FOR UPDATE SKIP LOCKED`
	if multiProfile {
		selection = `SELECT c.id FROM worker_commands c
			WHERE c.worker_id=$1 AND c.state='pending'
			AND NOT EXISTS (SELECT 1 FROM worker_commands earlier
				WHERE earlier.worker_id=c.worker_id
				AND COALESCE(earlier.payload->>'device_id','')=COALESCE(c.payload->>'device_id','')
				AND (earlier.state='dispatched' OR (earlier.state='pending' AND (earlier.created_at,earlier.id)<(c.created_at,c.id))))
			ORDER BY c.created_at,c.id LIMIT $2 FOR UPDATE OF c SKIP LOCKED`
	}
	rows, err := tx.Query(ctx, `
		UPDATE worker_commands
		SET state = 'dispatched', dispatched_at = now(), dispatches = dispatches + 1
		WHERE id IN (`+selection+`)
		RETURNING `+commandColumns, workerID, limit)
	if err != nil {
		return nil, fmt.Errorf("claim commands: %w", err)
	}
	defer rows.Close()
	commands := make([]Command, 0, limit)
	for rows.Next() {
		var item Command
		var rawJSON []byte
		if err := rows.Scan(&item.ID, &item.WorkerID, &item.Type, &rawJSON, &item.State,
			&item.Dispatches, &item.Result, &item.LastError, &item.CreatedAt,
			&item.DispatchedAt, &item.CompletedAt); err != nil {
			return nil, fmt.Errorf("scan command: %w", err)
		}
		item.Payload = json.RawMessage(rawJSON)
		commands = append(commands, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate claimed commands: %w", err)
	}
	return commands, nil
}

func generateEnrollmentCode() (string, error) {
	secret, err := randomBytes(enrollmentSecretBytes)
	if err != nil {
		return "", err
	}
	return enrollmentCodePrefix + base64.RawURLEncoding.EncodeToString(secret), nil
}

func randomBytes(size int) ([]byte, error) {
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		return nil, fmt.Errorf("read random bytes: %w", err)
	}
	return buffer, nil
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
