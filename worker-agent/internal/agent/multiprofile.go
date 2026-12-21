package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"go.opentelemetry.io/otel"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const slotLabel = "com.zelodroid.runtime-slot"

var profileIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type runtimeTargetKey struct{}

type runtimeTarget struct {
	deviceID string
	serial   string
	slot     int
}

func runtimeSerial(ctx context.Context, cfg RuntimeConfig) string {
	if target, ok := ctx.Value(runtimeTargetKey{}).(runtimeTarget); ok {
		return target.serial
	}
	return cfg.ADBSerial
}

func commandProfile(command Command) (string, error) {
	var payload struct {
		DeviceID string `json:"device_id"`
	}
	if err := json.Unmarshal(command.Payload, &payload); err != nil || !profileIDPattern.MatchString(payload.DeviceID) {
		return "", fmt.Errorf("isolated runtime requires a valid profile UUID")
	}
	return payload.DeviceID, nil
}

func multiContainerName(id string) string { return "zelodroid-" + id }

// ValidateRuntimeSlots verifies the host provisioning before advertising
// capacity to the scheduler. Each slot's mount is checked again at allocation.
func ValidateRuntimeSlots(ctx context.Context, capacity int, root string) error {
	seen := make(map[string]int)
	for slot := 1; slot <= capacity; slot++ {
		if err := validateBinderSlot(ctx, root, slot); err != nil {
			return err
		}
		binder := filepath.Join(root, strconv.Itoa(slot))
		out, err := runCommand(ctx, "stat", "-c", "%d", binder)
		if err != nil {
			return err
		}
		device := strings.TrimSpace(string(out))
		if device == "" || seen[device] != 0 {
			return fmt.Errorf("runtime slots %d and %d do not have distinct binderfs superblocks", seen[device], slot)
		}
		seen[device] = slot
	}
	return nil
}

func validateBinderSlot(ctx context.Context, root string, slot int) error {
	binder := filepath.Join(root, strconv.Itoa(slot))
	if _, err := runCommand(ctx, "mountpoint", "-q", binder); err != nil {
		return fmt.Errorf("runtime slot %d has no isolated binderfs mount: %w", slot, err)
	}
	for _, node := range []string{"binder", "hwbinder", "vndbinder"} {
		if _, err := runCommand(ctx, "test", "-c", filepath.Join(binder, node)); err != nil {
			return fmt.Errorf("runtime slot %d missing binder device %s", slot, node)
		}
	}
	return nil
}

func isolatedTarget(ctx context.Context, cfg RuntimeConfig, id string) (runtimeTarget, error) {
	name := multiContainerName(id)
	out, err := runCommand(ctx, cfg.DockerBinary, "inspect", "--format", `{{index .Config.Labels "`+slotLabel+`"}} {{.State.Running}}`, name)
	if err != nil {
		return runtimeTarget{}, fmt.Errorf("profile runtime unavailable: %w", err)
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 || fields[1] != "true" {
		return runtimeTarget{}, fmt.Errorf("profile runtime is not running")
	}
	slot, err := strconv.Atoi(fields[0])
	if err != nil || slot < 1 || slot > cfg.MultiProfileCapacity {
		return runtimeTarget{}, fmt.Errorf("profile has no valid reserved runtime slot")
	}
	portOwner := name
	if cfg.GatewayImage != "" {
		portOwner = gatewayName(name)
		if err := checkGateway(ctx, cfg, name); err != nil {
			return runtimeTarget{}, err
		}
	}
	port, err := runCommand(ctx, cfg.DockerBinary, "port", portOwner, "5555/tcp")
	if err != nil {
		return runtimeTarget{}, err
	}
	serial := strings.TrimSpace(string(port))
	host, value, err := net.SplitHostPort(serial)
	if err != nil || host != "127.0.0.1" {
		return runtimeTarget{}, fmt.Errorf("profile ADB endpoint is not a private loopback port")
	}
	number, err := strconv.Atoi(value)
	if err != nil || number < 1 || number > 65535 {
		return runtimeTarget{}, fmt.Errorf("profile has an invalid ADB port")
	}
	return runtimeTarget{deviceID: id, serial: serial, slot: slot}, nil
}

// Docker container labels persist the host slot reservation across agent
// restarts. A single mutex serializes allocation and destruction on this host.
func registerMultiProfileRuntime(a *Agent, cfg RuntimeConfig) {
	if cfg.BinderRoot == "" {
		cfg.BinderRoot = "/var/lib/fleet/binderfs"
	}
	if cfg.GatewayImage != "" && a.cfg.StateDir != "" {
		cfg.WorkerLivenessDir = filepath.Join(a.cfg.StateDir, "gateway-liveness")
		cfg.WorkerLivenessTTL = max(15*time.Second, 3*a.cfg.HeartbeatInterval)
		a.workerLivenessDir = cfg.WorkerLivenessDir
	}
	a.cfg.Capabilities["multi_profile_runtime"] = true
	a.cfg.Capabilities["environment_policy"] = true
	a.cfg.Capabilities["runtime_capacity"] = cfg.MultiProfileCapacity
	a.cfg.Capabilities["network_isolation"] = cfg.GatewayImage != ""
	a.schedulerCapacity = func(ctx context.Context) int { return availableSchedulerCapacity(ctx, cfg) }
	var lifecycle sync.Mutex
	a.gatewayWatchdog = func(ctx context.Context) {
		if cfg.GatewayImage != "" {
			go watchGateways(ctx, cfg, &lifecycle, a.workerID, func(ctx context.Context, id, ip string) error { return a.recordIdentityLeak(ctx, cfg, id, ip) })
		}
		a.watchRuntimes(ctx, cfg, &lifecycle)
	}
	a.telemetryRunner = func(ctx context.Context) { a.sampleTelemetry(ctx, cfg) }

	// Existing app, screen, input and automation executors share precisely the
	// same target resolution. No request can fall back to the legacy serial.
	for kind, executor := range a.executors.handlers {
		if kind == "ping" || kind == "device.start" || kind == "device.stop" {
			continue
		}
		a.RegisterExecutor(kind, func(ctx context.Context, command Command) (map[string]any, error) {
			id, err := commandProfile(command)
			if err != nil {
				return nil, err
			}
			target, err := isolatedTarget(ctx, cfg, id)
			if err != nil {
				return nil, err
			}
			return executor(context.WithValue(ctx, runtimeTargetKey{}, target), command)
		})
	}
	a.RegisterExecutor("device.start", func(ctx context.Context, command Command) (map[string]any, error) {
		started := time.Now()
		ctx = runtimeLeaseContext(ctx, command)
		ctx = context.WithValue(ctx, runtimeOwnerKey{}, a.workerID)
		id, err := commandProfile(command)
		if err != nil {
			return nil, err
		}
		name := multiContainerName(id)
		policy, err := getWorkerPolicy(command)
		if err != nil {
			return nil, err
		}
		if err = policy.checkNetwork(ctx, cfg, id); err != nil {
			return nil, err
		}
		baseImage := cfg.RedroidImage
		if policy.ID != "" {
			baseImage = policy.Image
		}
		storage, err := loadRuntimeStorage(a.cfg.StateDir, id, baseImage)
		if err != nil {
			return nil, err
		}
		if storage.BaseImage == "" && storage.Image != baseImage && cfg.RedroidImage == baseImage {
			storage.BaseImage = baseImage
		}
		if storage.BaseImage != "" && storage.BaseImage != baseImage {
			return nil, fmt.Errorf("restored storage base image is incompatible with selected runtime")
		}
		if policy.ID != "" && storage.Image != baseImage && storage.BaseImage != baseImage {
			return nil, fmt.Errorf("restored storage requires policy compatibility verification before boot")
		}
		selection, _ := ctx.Value(runtimeRecoveryKey{}).(runtimeRecovery)
		if err := a.checkGatewayEgress(ctx, cfg, id); err != nil {
			a.reportFailedStart(ctx, cfg, id, &lifecycle)
			return nil, err
		}
		complete := false
		if selection.Attempt == 2 {
			if _, err := retryGatewayConfig(cfg, id, selection.Country); err != nil {
				return nil, err
			}
			lease, _ := ctx.Value(runtimeLeaseKey{}).(string)
			storage = runtimeStorage{Volume: retryVolumeName(id, lease), Image: baseImage}
			defer func() {
				if !complete {
					cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					_ = removeRetryVolume(cleanup, cfg, id, lease)
				}
			}()
		}
		lifecycle.Lock()
		spawnCtx, spawnSpan := otel.Tracer("zelodroid/worker").Start(ctx, "spawn")
		target, err := createIsolatedContainer(spawnCtx, cfg, id, storage)
		spawnSpan.End()
		lifecycle.Unlock()
		if err != nil {
			a.reportFailedStart(ctx, cfg, id, &lifecycle)
			return nil, err
		}
		bootCtx, bootSpan := otel.Tracer("zelodroid/worker").Start(ctx, "boot")
		err = waitForBoot(bootCtx, cfg.ADBBinary, target.serial)
		bootSpan.End()
		if err != nil {
			fmt.Fprintf(os.Stderr, "[runtime] boot did not complete device=%s serial=%s\n", id, target.serial)
		}
		if err == nil {
			err = enforcePhoneNetwork(ctx, cfg, target)
		}
		if err == nil {
			err = policy.verify(ctx, cfg, target)
		}
		if err == nil {
			lifecycle.Lock()
			err = trackRuntime(ctx, a.cfg.StateDir, id)
			lifecycle.Unlock()
		}
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			lifecycle.Lock()
			removeErr := removeIsolatedContainer(cleanup, cfg, name)
			lifecycle.Unlock()
			if removeErr != nil {
				return nil, fmt.Errorf("%v; cleanup: %w", err, removeErr)
			}
			a.reportFailedStart(ctx, cfg, id, &lifecycle)
			return nil, err
		}
		complete = true
		result := map[string]any{"container": name, "serial": target.serial, "slot": target.slot, "ready": true, "boot_seconds": time.Since(started).Seconds()}
		if policy.ID != "" {
			result["policy_id"] = policy.ID
		}
		return result, nil
	})
	a.RegisterExecutor("device.stop", func(ctx context.Context, command Command) (map[string]any, error) {
		ctx = runtimeLeaseContext(ctx, command)
		id, err := commandProfile(command)
		if err != nil {
			return nil, err
		}
		lifecycle.Lock()
		defer lifecycle.Unlock()
		name := multiContainerName(id)
		if target, err := isolatedTarget(ctx, cfg, id); err == nil {
			_, _ = runCommand(ctx, cfg.ADBBinary, "disconnect", target.serial)
		}
		if err := removeIsolatedContainer(ctx, cfg, name); err != nil {
			return nil, err
		}
		if err := cleanupTrackedRetry(ctx, cfg, a.cfg.StateDir, id); err != nil {
			return nil, err
		}
		if err := a.finishStoppedRuntime(ctx, id); err != nil {
			return nil, err
		}
		return map[string]any{"container": name, "stopped": true}, nil
	})
	a.RegisterExecutor("device.restart", func(ctx context.Context, command Command) (map[string]any, error) {
		if _, err := a.executors.handlers["device.stop"](ctx, command); err != nil {
			return nil, err
		}
		return a.executors.handlers["device.start"](ctx, command)
	})
	a.RegisterExecutor("device.health", func(ctx context.Context, command Command) (map[string]any, error) {
		id, err := commandProfile(command)
		if err != nil {
			return nil, err
		}
		target, err := isolatedTarget(ctx, cfg, id)
		if err != nil {
			return nil, err
		}
		out, err := runCommand(ctx, cfg.ADBBinary, "-s", target.serial, "shell", "getprop", "sys.boot_completed")
		if err != nil || strings.TrimSpace(string(out)) != "1" {
			return nil, fmt.Errorf("warm profile is not healthy")
		}
		return map[string]any{"ready": true}, nil
	})
	if cfg.SnapshotRegistry != "" {
		registerSnapshotExecutors(a, cfg, &lifecycle)
	}
}

func availableSchedulerCapacity(ctx context.Context, cfg RuntimeConfig) int {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	var available int64
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "MemAvailable:" {
			available, _ = strconv.ParseInt(fields[1], 10, 64)
			break
		}
	}
	containers, err := runCommand(ctx, cfg.DockerBinary, "ps", "-a", "--filter", "label="+slotLabel, "--format", "{{.Names}}")
	if err != nil {
		return 0
	}
	active := len(strings.Fields(string(containers)))
	root, err := runCommand(ctx, cfg.DockerBinary, "info", "--format", "{{.DockerRootDir}}")
	if err != nil {
		return 0
	}
	disk, err := runCommand(ctx, "df", "-Pk", strings.TrimSpace(string(root)))
	if err != nil {
		return 0
	}
	lines := strings.Split(strings.TrimSpace(string(disk)), "\n")
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		return 0
	}
	free, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil {
		return 0
	}
	diskBudget := cfg.SlotDiskGiB
	if diskBudget < 1 {
		diskBudget = 20
	}
	// Keep one GiB for the host; active containers already account for their
	// working memory and disk. Two CPU cores and 2GiB are reserved per slot.
	return min(cfg.MultiProfileCapacity, runtime.NumCPU()/2, active+int(max(int64(0), available-(1<<20))/(2<<20)), active+int(free/(int64(diskBudget)<<20)))
}

func removeIsolatedContainer(ctx context.Context, cfg RuntimeConfig, name string) error {
	if cfg.GatewayImage != "" {
		if err := removeGateway(ctx, cfg, name); err != nil {
			return err
		}
	}
	matching, err := runCommand(ctx, cfg.DockerBinary, "ps", "-a", "--filter", "name=^/"+name+"$", "--format", `{{.Names}} {{.Label "`+slotLabel+`"}}`)
	if err != nil {
		return err
	}
	fields := strings.Fields(string(matching))
	if len(fields) == 0 {
		return nil
	}
	if len(fields) != 2 || fields[0] != name {
		return fmt.Errorf("refusing to remove a container without a managed runtime slot")
	}
	slot, err := strconv.Atoi(fields[1])
	if err != nil || slot < 1 || slot > cfg.MultiProfileCapacity {
		return fmt.Errorf("refusing to remove a container with an invalid runtime slot")
	}
	_, err = runCommand(ctx, cfg.DockerBinary, "rm", "-f", name)
	return err
}

func createIsolatedContainer(ctx context.Context, cfg RuntimeConfig, id string, storage runtimeStorage) (runtimeTarget, error) {
	name := multiContainerName(id)
	containers, err := runCommand(ctx, cfg.DockerBinary, "ps", "-a", "--filter", "label="+slotLabel, "--format", `{{.Names}} {{.Label "`+slotLabel+`"}}`)
	if err != nil {
		return runtimeTarget{}, err
	}
	used := make(map[int]bool)
	for _, line := range strings.Split(strings.TrimSpace(string(containers)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return runtimeTarget{}, fmt.Errorf("invalid runtime slot inventory")
		}
		if fields[0] == name {
			return runtimeTarget{}, fmt.Errorf("profile already has a runtime container")
		}
		slot, err := strconv.Atoi(fields[1])
		if err != nil || slot < 1 || slot > cfg.MultiProfileCapacity || used[slot] {
			return runtimeTarget{}, fmt.Errorf("invalid or duplicate runtime slot reservation")
		}
		used[slot] = true
	}
	for slot := 1; slot <= cfg.MultiProfileCapacity; slot++ {
		if used[slot] {
			continue
		}
		binder := filepath.Join(cfg.BinderRoot, strconv.Itoa(slot))
		if err := validateBinderSlot(ctx, cfg.BinderRoot, slot); err != nil {
			return runtimeTarget{}, err
		}
		if err := seedRuntimeVolume(ctx, cfg, storage); err != nil {
			return runtimeTarget{}, err
		}
		args := []string{"run", "-d", "--privileged", "--name", name, "--label", slotLabel + "=" + strconv.Itoa(slot), "--cpus", "2", "--memory", "2g"}
		if lease, ok := ctx.Value(runtimeLeaseKey{}).(string); ok {
			args = append(args, "--label", runtimeLeaseLabel+"="+lease)
		}
		if owner, ok := ctx.Value(runtimeOwnerKey{}).(string); ok && profileIDPattern.MatchString(owner) {
			args = append(args, "--label", runtimeWorkerLabel+"="+owner)
		}
		if cfg.GatewayImage != "" {
			if err := startGateway(ctx, cfg, id, slot); err != nil {
				return runtimeTarget{}, err
			}
			args = append(args, "--network", "none")
		} else {
			args = append(args, "-p", "127.0.0.1::5555")
		}
		args = append(args, "-v", storage.Volume+":/data", "-v", binder+":/dev/binderfs")
		for _, node := range []string{"binder", "hwbinder", "vndbinder"} {
			args = append(args, "-v", filepath.Join(binder, node)+":/dev/"+node)
		}
		args = append(args, storage.Image, "androidboot.use_memfd=true", "androidboot.redroid_gpu_mode=guest", "androidboot.redroid_width=1080", "androidboot.redroid_height=2400", "androidboot.redroid_fps=15")
		if _, err := runCommand(ctx, cfg.DockerBinary, args...); err != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if removeErr := removeIsolatedContainer(cleanup, cfg, name); removeErr != nil {
				return runtimeTarget{}, fmt.Errorf("%v; cleanup: %w", err, removeErr)
			}
			return runtimeTarget{}, err
		}
		if cfg.GatewayImage != "" {
			if err := connectGateway(ctx, cfg, name, slot); err != nil {
				cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if removeErr := removeIsolatedContainer(cleanup, cfg, name); removeErr != nil {
					return runtimeTarget{}, fmt.Errorf("%v; cleanup: %w", err, removeErr)
				}
				return runtimeTarget{}, err
			}
		}
		target, err := isolatedTarget(ctx, cfg, id)
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			removeErr := removeIsolatedContainer(cleanup, cfg, name)
			if removeErr != nil {
				return runtimeTarget{}, fmt.Errorf("%v; cleanup: %w", err, removeErr)
			}
			return runtimeTarget{}, err
		}
		return target, nil
	}
	return runtimeTarget{}, fmt.Errorf("all isolated runtime slots are reserved")
}
