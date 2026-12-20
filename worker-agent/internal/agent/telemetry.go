package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type correlationKey struct{}

func ConfigureTracing(ctx context.Context) (func(context.Context) error, error) {
	options := []sdktrace.TracerProviderOption{sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", "zelodroid-worker")))}
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "" {
		exporter, err := otlptracehttp.New(ctx)
		if err != nil {
			return nil, err
		}
		options = append(options, sdktrace.WithBatcher(exporter))
	}
	provider := sdktrace.NewTracerProvider(options...)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return provider.Shutdown, nil
}

func commandTrace(ctx context.Context, command Command) (context.Context, trace.Span) {
	var payload struct {
		Parent    string `json:"_traceparent"`
		RequestID string `json:"_request_id"`
		DeviceID  string `json:"device_id"`
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(command.Payload, &payload)
	if payload.Parent != "" {
		ctx = propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": payload.Parent})
	}
	ctx = context.WithValue(ctx, correlationKey{}, payload.RequestID)
	stage := command.Type
	switch command.Type {
	case "device.start":
		stage = "device.start"
	case "device.stop":
		stage = "teardown"
	case "apps.install":
		stage = "install"
	case "workflow.run", "script.run":
		stage = "test"
	case "backup.restore":
		stage = "restore"
	}
	return otel.Tracer("zelodroid/worker").Start(ctx, stage, trace.WithAttributes(attribute.String("command.id", command.ID), attribute.String("device.id", payload.DeviceID), attribute.String("session.id", payload.SessionID), attribute.String("request.id", payload.RequestID)))
}

func logCommand(ctx context.Context, command Command, state string) {
	var payload struct {
		DeviceID  string `json:"device_id"`
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(command.Payload, &payload)
	id, _ := ctx.Value(correlationKey{}).(string)
	slog.InfoContext(ctx, "worker_command", "component", "worker", "command_id", command.ID, "command_type", command.Type, "device_id", payload.DeviceID, "session_id", payload.SessionID, "request_id", id, "trace_id", trace.SpanContextFromContext(ctx).TraceID().String(), "state", state)
}

type deviceTelemetry struct {
	DeviceID         string    `json:"device_id"`
	LeaseID          string    `json:"lease_id"`
	ObservedAt       time.Time `json:"observed_at"`
	CPUSeconds       float64   `json:"cpu_seconds"`
	MemoryBytes      int64     `json:"memory_bytes"`
	RXBytes          int64     `json:"rx_bytes"`
	TXBytes          int64     `json:"tx_bytes"`
	GatewayLatencyMS *float64  `json:"gateway_latency_ms"`
	GatewayUp        bool      `json:"gateway_up"`
}

func (a *Agent) sampleTelemetry(ctx context.Context, cfg RuntimeConfig) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		a.collectTelemetry(ctx, cfg)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *Agent) collectTelemetry(ctx context.Context, cfg RuntimeConfig) {
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := runCommand(probe, cfg.DockerBinary, "ps", "--filter", "label="+runtimeWorkerLabel+"="+a.workerID, "--filter", "label="+runtimeLeaseLabel, "--format", `{{.Names}} {{.Label "`+runtimeLeaseLabel+`"}}`)
	if err != nil {
		return
	}
	var samples []deviceTelemetry
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		id := strings.TrimPrefix(fields[0], "zelodroid-")
		lease := fields[1]
		if !profileIDPattern.MatchString(id) || !profileIDPattern.MatchString(lease) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-slots }()
			sample, err := readRuntimeTelemetry(ctx, cfg, id, lease)
			if err == nil {
				mu.Lock()
				samples = append(samples, sample)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	a.telemetryMu.Lock()
	a.telemetrySamples = samples
	a.telemetryMu.Unlock()
}

func readRuntimeTelemetry(ctx context.Context, cfg RuntimeConfig, id, lease string) (deviceTelemetry, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	s := deviceTelemetry{DeviceID: id, LeaseID: lease, ObservedAt: time.Now().UTC()}
	name := multiContainerName(id)
	out, err := runCommand(ctx, cfg.DockerBinary, "inspect", "--format", "{{.State.Pid}}", name)
	if err != nil {
		return s, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid < 2 {
		return s, fmt.Errorf("invalid runtime pid")
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return s, err
	}
	var cgroup string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "0::/") {
			cgroup = strings.TrimPrefix(line, "0::/")
			break
		}
	}
	if cgroup == "" {
		return s, fmt.Errorf("cgroup v2 unavailable")
	}
	root := filepath.Join("/sys/fs/cgroup", cgroup)
	cpu, err := os.ReadFile(filepath.Join(root, "cpu.stat"))
	if err != nil {
		return s, err
	}
	for _, line := range strings.Split(string(cpu), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "usage_usec" {
			value, e := strconv.ParseUint(fields[1], 10, 64)
			if e != nil {
				return s, e
			}
			s.CPUSeconds = float64(value) / 1e6
		}
	}
	memory, err := os.ReadFile(filepath.Join(root, "memory.current"))
	if err != nil {
		return s, err
	}
	s.MemoryBytes, err = strconv.ParseInt(strings.TrimSpace(string(memory)), 10, 64)
	if err != nil {
		return s, err
	}
	network, err := runCommand(ctx, cfg.DockerBinary, "exec", name, "cat", "/proc/net/dev")
	if err != nil {
		return s, err
	}
	for _, line := range strings.Split(string(network), "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "lo" {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) < 16 {
			continue
		}
		rx, e := strconv.ParseInt(fields[0], 10, 64)
		if e != nil {
			return s, e
		}
		tx, e := strconv.ParseInt(fields[8], 10, 64)
		if e != nil {
			return s, e
		}
		s.RXBytes += rx
		s.TXBytes += tx
	}
	if cfg.GatewayImage != "" {
		out, err := runCommand(ctx, cfg.DockerBinary, "exec", gatewayName(name), "python3", "-c", `import os,urllib.request; print(urllib.request.urlopen('http://10.0.'+os.environ['SLOT']+'.1:8080/health',timeout=2).read().decode())`)
		if err == nil {
			var health struct {
				LatencyMS float64 `json:"latency_ms"`
			}
			if json.Unmarshal(out, &health) == nil {
				s.GatewayUp = true
				s.GatewayLatencyMS = &health.LatencyMS
			}
		}
	}
	return s, nil
}
