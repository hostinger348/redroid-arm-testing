// Command agent runs the ZeloDroid worker agent: it enrolls with the control
// plane over mutual TLS, reports health and capabilities, and dispatches
// commands against the local Redroid runtime.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/zelodroid/android-fleet-worker/internal/agent"
	"github.com/zelodroid/control-plane/logredact"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		controlPlane         = flag.String("control-plane", "https://127.0.0.1:8443", "control-plane worker mTLS listener (URL)")
		enrollmentCode       = flag.String("enroll-code", "", "one-time enrollment code from the operator console")
		stateDir             = flag.String("state-dir", defaultStateDir(), "directory for the enrolled certificate, key and CA")
		endpoint             = flag.String("endpoint", "", "this worker's own reachable endpoint (empty = pull-only)")
		caCert               = flag.String("ca-cert", "", "bootstrap CA certificate used to verify the control plane before first enrollment")
		capabilities         = flag.String("capabilities", "", "path to a JSON object describing worker capabilities")
		agentVersion         = flag.String("agent-version", "0.1.0", "agent version reported to the control plane")
		heartbeatInterval    = flag.Duration("heartbeat-interval", 2*time.Second, "heartbeat/poll interval")
		multiProfileCapacity = flag.Int("runtime-slots", 0, "number of provisioned isolated Redroid slots (0 = legacy runtime)")
		binderRoot           = flag.String("binder-root", "/var/lib/fleet/binderfs", "directory of provisioned per-slot binderfs mounts")
		redroidImage         = flag.String("redroid-image", "", "pinned Redroid image reference")
		slotDiskGiB          = flag.Int("slot-disk-gib", 20, "working disk budget per scheduled profile (GiB)")
		snapshotRegistry     = flag.String("snapshot-registry", "", "local OCI registry host:port; enables snapshots")
		snapshotHelper       = flag.String("snapshot-helper-image", "ubuntu:24.04", "helper image with GNU tar for volume checkpoints")
		gatewayImage         = flag.String("gateway-image", "", "per-profile fail-closed gateway image")
		gatewayConfigDir     = flag.String("gateway-config-dir", "", "directory of approved per-profile gateway configurations")
		dataTemplate         = flag.String("data-template", "", "approved sanitized Android data tar template")
		dataTemplateSHA256   = flag.String("data-template-sha256", "", "pinned SHA-256 of the approved data template")
	)
	flag.Parse()
	if *multiProfileCapacity < 0 || *multiProfileCapacity > 100 {
		return fmt.Errorf("runtime-slots must be in the range 0–100")
	}
	if *slotDiskGiB < 1 {
		return fmt.Errorf("slot-disk-gib must be positive")
	}
	if err := agent.ValidateSnapshotRegistry(*snapshotRegistry); err != nil {
		return err
	}
	if *snapshotRegistry != "" && *multiProfileCapacity == 0 {
		return fmt.Errorf("snapshot storage requires isolated runtime slots")
	}
	if (*gatewayImage == "") != (*gatewayConfigDir == "") || (*gatewayImage != "" && *multiProfileCapacity == 0) {
		return fmt.Errorf("gateway isolation requires an image, configuration directory and isolated runtime slots")
	}
	if *multiProfileCapacity > 0 && *gatewayImage == "" {
		return fmt.Errorf("isolated runtime slots require a fail-closed gateway image and approved configuration directory")
	}
	if (*dataTemplate != "") != (*dataTemplateSHA256 != "") || (*dataTemplate != "" && (*multiProfileCapacity == 0 || *redroidImage == "")) {
		return fmt.Errorf("data template requires a pinned image, checksum and isolated runtime")
	}
	if *dataTemplate != "" {
		if err := agent.ValidateDataTemplate(*dataTemplate, *dataTemplateSHA256); err != nil {
			return err
		}
	}

	capabilitiesMap, err := loadCapabilities(*capabilities)
	if err != nil {
		return err
	}
	cfg := agent.Config{
		ControlPlaneURL:   *controlPlane,
		EnrollmentCode:    *enrollmentCode,
		StateDir:          *stateDir,
		Endpoint:          *endpoint,
		CACertFile:        *caCert,
		Capabilities:      capabilitiesMap,
		AgentVersion:      *agentVersion,
		HeartbeatInterval: *heartbeatInterval,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.SetDefault(slog.New(logredact.Handler(slog.NewJSONHandler(os.Stderr, nil))))
	shutdownTrace, err := agent.ConfigureTracing(ctx)
	if err != nil {
		return err
	}
	defer func() {
		traceCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTrace(traceCtx)
	}()
	if err := agent.ValidateRuntimeSlots(ctx, *multiProfileCapacity, *binderRoot); err != nil {
		return err
	}

	instance := agent.New(cfg)
	agent.RegisterRuntime(instance, agent.RuntimeConfig{
		ADBSerial:            envOrDefault("ZELODROID_ADB_SERIAL", "127.0.0.1:5555"),
		MultiProfileCapacity: *multiProfileCapacity,
		BinderRoot:           *binderRoot,
		RedroidImage:         *redroidImage,
		SlotDiskGiB:          *slotDiskGiB,
		SnapshotRegistry:     *snapshotRegistry,
		SnapshotHelperImage:  *snapshotHelper,
		GatewayImage:         *gatewayImage,
		GatewayConfigDir:     *gatewayConfigDir,
		DataTemplate:         *dataTemplate,
		DataTemplateSHA256:   *dataTemplateSHA256,
	})
	return instance.Run(ctx)
}

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func defaultStateDir() string {
	if dir, err := os.UserConfigDir(); err == nil {
		return filepath.Join(dir, "ZeloDroid", "worker-agent")
	}
	return ".zelodroid-agent"
}

func loadCapabilities(path string) (map[string]any, error) {
	if path == "" {
		return map[string]any{}, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read capabilities file: %w", err)
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("capabilities must be a JSON object: %w", err)
	}
	return value, nil
}
