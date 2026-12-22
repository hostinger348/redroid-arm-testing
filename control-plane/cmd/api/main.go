// Command api runs the ZeloDroid control-plane HTTP API.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/logredact"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/httpapi"
	"github.com/zelodroid/control-plane/internal/telemetry"
	"github.com/zelodroid/control-plane/internal/worker"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := newLogger(cfg.LogLevel)
	slog.SetDefault(logger)

	key, keyPEM, err := auth.LoadPrivateKeyFile(cfg.JWTPrivateKeyFile)
	if err != nil {
		return err
	}
	issuer, err := auth.NewIssuer(keyPEM, cfg.JWTIssuer, cfg.JWTAudience, cfg.AccessTokenTTL)
	if err != nil {
		return err
	}
	if key.N.BitLen() < 3072 {
		logger.Warn("signing key is smaller than the recommended 3072 bits", slog.Int("bits", key.N.BitLen()))
	}

	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdownTrace, err := telemetry.Configure(rootCtx, "zelodroid-control-plane")
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTrace(ctx)
	}()

	if cfg.AutoMigrate {
		logger.Info("applying embedded migrations", slog.String("database", cfg.SafeDatabaseURL()))
		if err := db.Migrate(rootCtx, cfg.DatabaseURL, "up"); err != nil {
			return fmt.Errorf("auto-migrate: %w", err)
		}
	}

	pool, err := db.Open(rootCtx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.RequireCurrent(rootCtx, pool); err != nil {
		return err
	}

	firebaseVerifier := auth.NewFirebaseCertVerifier(cfg.FirebaseProjectID, cfg.FirebaseCertsURL)
	api := httpapi.New(cfg, pool, logger, issuer, firebaseVerifier)

	workerCA, err := worker.LoadOrCreateCA(cfg.WorkerCACertFile, cfg.WorkerCAKeyFile)
	if err != nil {
		return err
	}
	if cfg.WorkerCACertFile == "" && cfg.WorkerCAKeyFile == "" {
		logger.Warn("worker CA is ephemeral; enrolled workers will not survive a restart",
			slog.String("hint", "set ZELODROID_WORKER_CA_CERT_FILE and ZELODROID_WORKER_CA_KEY_FILE to persist it"))
	}
	api.SetWorkerCA(workerCA)
	go api.MaintainArtifactRetention(rootCtx)
	go api.MaintainFleetScheduler(rootCtx)
	go api.MaintainSnapshotRetention(rootCtx)
	go api.MaintainSLO(rootCtx)
	go api.MaintainProviderSessions(rootCtx)

	server := &http.Server{
		Addr:    cfg.HTTPAddr,
		Handler: api.Router(),
		BaseContext: func(net.Listener) context.Context {
			return rootCtx
		},
		// Bound HTTP header/body reads. Upgraded WebSockets manage their own deadlines.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	var mtlsServer *http.Server
	var mtlsListener net.Listener
	if cfg.WorkerMTLSAddr != "" {
		tlsConfig, err := api.WorkerTLSConfig()
		if err != nil {
			return fmt.Errorf("build worker mTLS config: %w", err)
		}
		mtlsListener, err = tls.Listen("tcp", cfg.WorkerMTLSAddr, tlsConfig)
		if err != nil {
			return fmt.Errorf("listen worker mTLS: %w", err)
		}
		mtlsServer = &http.Server{
			Handler:           api.WorkerRouter(),
			BaseContext:       func(net.Listener) context.Context { return rootCtx },
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       30 * time.Second,
			IdleTimeout:       120 * time.Second,
			MaxHeaderBytes:    1 << 20,
		}
	}

	errCh := make(chan error, 2)
	go func() {
		logger.Info("control plane listening",
			slog.String("addr", cfg.HTTPAddr),
			slog.String("database", cfg.SafeDatabaseURL()),
			slog.String("issuer", cfg.JWTIssuer),
			slog.String("audience", cfg.JWTAudience),
			slog.String("key_id", issuer.KeyID()))
		errCh <- server.ListenAndServe()
	}()
	if mtlsServer != nil {
		go func() {
			logger.Info("worker mTLS listener active", slog.String("addr", cfg.WorkerMTLSAddr))
			errCh <- mtlsServer.Serve(mtlsListener)
		}()
	}

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-rootCtx.Done():
		logger.Info("shutdown requested")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	if mtlsServer != nil {
		if err := mtlsServer.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("worker mTLS shutdown: %w", err)
		}
	}
	logger.Info("control plane stopped")
	return nil
}

func newLogger(level string) *slog.Logger {
	var parsed slog.Level
	switch level {
	case "debug":
		parsed = slog.LevelDebug
	case "warn":
		parsed = slog.LevelWarn
	case "error":
		parsed = slog.LevelError
	default:
		parsed = slog.LevelInfo
	}
	return slog.New(logredact.Handler(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: parsed}))).With("component", "control-plane")
}
