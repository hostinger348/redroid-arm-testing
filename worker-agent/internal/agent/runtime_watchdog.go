package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const runtimeLeaseLabel = "com.zelodroid.runtime-lease"
const runtimeWorkerLabel = "com.zelodroid.runtime-worker"

type runtimeLeaseKey struct{}
type runtimeOwnerKey struct{}
type runtimeRecoveryKey struct{}
type runtimeRecovery struct {
	Attempt int
	Country string
}

type runtimeWatchRecord struct {
	DeviceID       string     `json:"device_id"`
	LeaseID        string     `json:"lease_id"`
	Reason         string     `json:"reason,omitempty"`
	Removed        bool       `json:"removed,omitempty"`
	Attempt        int        `json:"attempt_number,omitempty"`
	Country        string     `json:"expected_country,omitempty"`
	RetryAvailable bool       `json:"retry_available,omitempty"`
	PendingSince   *time.Time `json:"pending_since,omitempty"`
	EgressIP       string     `json:"egress_ip,omitempty"`
}

func runtimeLeaseContext(ctx context.Context, command Command) context.Context {
	var payload struct {
		LeaseID string `json:"lease_id"`
		Attempt int    `json:"attempt_number"`
		Country string `json:"expected_country"`
	}
	if json.Unmarshal(command.Payload, &payload) == nil && profileIDPattern.MatchString(payload.LeaseID) {
		ctx = context.WithValue(ctx, runtimeLeaseKey{}, payload.LeaseID)
		return context.WithValue(ctx, runtimeRecoveryKey{}, runtimeRecovery{Attempt: payload.Attempt, Country: payload.Country})
	}
	return ctx
}

func runtimeWatchPath(stateDir, id string) string {
	return filepath.Join(stateDir, "runtime-watchdog", id+".json")
}

func saveRuntimeWatch(stateDir string, record runtimeWatchRecord) error {
	path := runtimeWatchPath(stateDir, record.DeviceID)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".watch-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func trackRuntime(ctx context.Context, stateDir, id string) error {
	lease, ok := ctx.Value(runtimeLeaseKey{}).(string)
	if !ok {
		return nil
	}
	selection, _ := ctx.Value(runtimeRecoveryKey{}).(runtimeRecovery)
	return saveRuntimeWatch(stateDir, runtimeWatchRecord{DeviceID: id, LeaseID: lease, Attempt: max(1, selection.Attempt), Country: selection.Country})
}

func (a *Agent) recordIdentityLeak(ctx context.Context, cfg RuntimeConfig, id, ip string) error {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	lease, _, err := inspectWatchedRuntime(probe, cfg, id)
	if err != nil || lease == "" {
		return fmt.Errorf("identity incident missing runtime lease")
	}
	record := runtimeWatchRecord{DeviceID: id, LeaseID: lease, Attempt: 1}
	if data, err := os.ReadFile(runtimeWatchPath(a.cfg.StateDir, id)); err == nil {
		var previous runtimeWatchRecord
		if json.Unmarshal(data, &previous) == nil && previous.LeaseID == lease {
			record = previous
		}
	}
	record.Reason = "identity_leak"
	record.EgressIP = ip
	record.RetryAvailable = false
	record.Removed = false
	return saveRuntimeWatch(a.cfg.StateDir, record)
}

func forgetRuntime(stateDir, id string) error {
	err := os.Remove(runtimeWatchPath(stateDir, id))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func markStoppedRuntime(ctx context.Context, stateDir, id string) error {
	lease, ok := ctx.Value(runtimeLeaseKey{}).(string)
	if !ok {
		return forgetRuntime(stateDir, id)
	}
	now := time.Now().UTC()
	return saveRuntimeWatch(stateDir, runtimeWatchRecord{DeviceID: id, LeaseID: lease, Reason: "normal_stop", Removed: true, PendingSince: &now})
}

// A concurrent normal stop must not overwrite an already-confirmed P0
// observation or release its lease before the incident is recorded.
func (a *Agent) finishStoppedRuntime(ctx context.Context, id string) error {
	data, err := os.ReadFile(runtimeWatchPath(a.cfg.StateDir, id))
	if err == nil {
		var record runtimeWatchRecord
		if json.Unmarshal(data, &record) == nil && record.Reason == "identity_leak" {
			record.Removed = true
			if err := saveRuntimeWatch(a.cfg.StateDir, record); err != nil {
				return err
			}
			if err := a.postJSON(ctx, a.http, "/v1/workers/"+a.workerID+"/runtime-failures", record, nil); err != nil {
				return err
			}
			return forgetRuntime(a.cfg.StateDir, id)
		}
	}
	return markStoppedRuntime(ctx, a.cfg.StateDir, id)
}

func retryVolumeName(id, lease string) string { return multiContainerName(id) + "-data-retry-" + lease }

func removeRetryVolume(ctx context.Context, cfg RuntimeConfig, id, lease string) error {
	if !profileIDPattern.MatchString(id) || !profileIDPattern.MatchString(lease) {
		return fmt.Errorf("invalid retry volume identity")
	}
	name := retryVolumeName(id, lease)
	out, err := runCommand(ctx, cfg.DockerBinary, "volume", "ls", "--filter", "name="+name, "--format", "{{.Name}}")
	if err != nil {
		return err
	}
	for _, volume := range strings.Fields(string(out)) {
		if volume == name {
			_, err = runCommand(ctx, cfg.DockerBinary, "volume", "rm", name)
			return err
		}
	}
	return nil
}

func cleanupTrackedRetry(ctx context.Context, cfg RuntimeConfig, stateDir, id string) error {
	data, err := os.ReadFile(runtimeWatchPath(stateDir, id))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var record runtimeWatchRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return err
	}
	if record.Attempt == 2 {
		return removeRetryVolume(ctx, cfg, id, record.LeaseID)
	}
	return nil
}

func inspectWatchedRuntime(ctx context.Context, cfg RuntimeConfig, id string) (string, string, error) {
	out, err := runCommand(ctx, cfg.DockerBinary, "ps", "-a", "--filter", "name=^/"+multiContainerName(id)+"$", "--format", `{{.Label "`+runtimeLeaseLabel+`"}} {{.State}}`)
	if err != nil {
		return "", "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return "", "missing", nil
	}
	if len(fields) != 2 || !profileIDPattern.MatchString(fields[0]) {
		return "", "", fmt.Errorf("unmanaged runtime inventory")
	}
	return fields[0], fields[1], nil
}

// Persist a failure before tearing anything down. A restarted worker resumes
// cleanup and acknowledgement using the exact lease rather than a profile name
// alone. Reporting a failure never depends on the ordinary command poll loop.
func (a *Agent) watchRuntimes(ctx context.Context, cfg RuntimeConfig, lifecycle *sync.Mutex) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	lastADB := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		checkADB := time.Since(lastADB) >= 30*time.Second
		if checkADB {
			lastADB = time.Now()
			if lifecycle.TryLock() {
				a.reconcileUntrackedRuntimes(ctx, cfg)
				lifecycle.Unlock()
			}
		}
		paths, err := filepath.Glob(filepath.Join(a.cfg.StateDir, "runtime-watchdog", "*.json"))
		if err != nil {
			continue
		}
		for _, path := range paths {
			if !lifecycle.TryLock() {
				continue
			}
			a.inspectRuntimeRecord(ctx, cfg, path, checkADB)
			lifecycle.Unlock()
		}
	}
}

// A runtime may survive a worker crash between container creation and the
// durable readiness record. Recover its lease from Docker's immutable label
// and clean it up after the normal startup grace period if no start completes.
func (a *Agent) reconcileUntrackedRuntimes(ctx context.Context, cfg RuntimeConfig) {
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := runCommand(probe, cfg.DockerBinary, "ps", "-a", "--filter", "label="+runtimeLeaseLabel, "--filter", "label="+runtimeWorkerLabel+"="+a.workerID, "--format", `{{.Names}} {{.Label "`+runtimeLeaseLabel+`"}}`)
	if err != nil {
		return
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		id := strings.TrimPrefix(fields[0], "zelodroid-")
		if !profileIDPattern.MatchString(id) || !profileIDPattern.MatchString(fields[1]) {
			continue
		}
		data, err := os.ReadFile(runtimeWatchPath(a.cfg.StateDir, id))
		if err == nil {
			var previous runtimeWatchRecord
			if json.Unmarshal(data, &previous) != nil || previous.DeviceID != id || previous.LeaseID == fields[1] {
				continue
			}
		} else if !os.IsNotExist(err) {
			continue
		}
		// The ready journal might never have been written for a retry. The
		// mounted Docker volume identifies the retry without guessing.
		mount, err := runCommand(probe, cfg.DockerBinary, "inspect", "--format", `{{range .Mounts}}{{if eq .Destination "/data"}}{{.Name}}{{end}}{{end}}`, fields[0])
		if err != nil {
			continue
		}
		attempt := 1
		if strings.TrimSpace(string(mount)) == retryVolumeName(id, fields[1]) {
			attempt = 2
		}
		country := ""
		if cfg.GatewayImage != "" && attempt == 1 {
			if _, primary, err := readGatewayConfig(cfg, id, false); err == nil {
				country = primary.Country
			}
		}
		now := time.Now().UTC()
		_ = saveRuntimeWatch(a.cfg.StateDir, runtimeWatchRecord{DeviceID: id, LeaseID: fields[1], Attempt: attempt, Country: country, PendingSince: &now})
	}
}

func appiumHealthy(ctx context.Context) bool {
	endpoint := os.Getenv("ZELODROID_APPIUM_URL")
	if endpoint == "" {
		endpoint = "http://127.0.0.1:4723"
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "http" || (parsed.Hostname() != "localhost" && parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "::1") {
		return false
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/status", nil)
	if err != nil {
		return false
	}
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	return response.StatusCode == http.StatusOK
}

func (a *Agent) inspectRuntimeRecord(ctx context.Context, cfg RuntimeConfig, path string, checkADB bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var record runtimeWatchRecord
	if json.Unmarshal(data, &record) != nil || !profileIDPattern.MatchString(record.DeviceID) || !profileIDPattern.MatchString(record.LeaseID) {
		return
	}
	if record.Reason == "normal_stop" && record.PendingSince != nil && time.Since(*record.PendingSince) < 15*time.Second {
		return
	}
	probe, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	lease, state, err := inspectWatchedRuntime(probe, cfg, record.DeviceID)
	if err != nil {
		return
	}
	if lease != "" && lease != record.LeaseID {
		return
	}
	if record.Removed && state == "running" {
		return
	}
	if record.Reason == "" {
		// Capture deliberately pauses Android, so its ADB health is not a
		// liveness failure until the managed capture operation has ended.
		_, capturing := a.activeSnapshots.Load(record.DeviceID)
		if record.PendingSince != nil {
			if time.Since(*record.PendingSince) < 2*time.Minute {
				return
			}
			record.Reason = "startup_interrupted"
		}
		if record.Reason == "" {
			switch {
			case state != "running" && !(state == "paused" && capturing):
				record.Reason = "phone_unavailable"
			case cfg.GatewayImage != "":
				out, err := runCommand(probe, cfg.DockerBinary, "ps", "--filter", "name=^/"+gatewayName(multiContainerName(record.DeviceID))+"$", "--format", "{{.Names}}")
				if err != nil {
					return
				}
				if strings.TrimSpace(string(out)) == "" {
					record.Reason = "gateway_heartbeat_lost"
				}
			}
		}
		if record.Reason == "" && checkADB && !capturing {
			target, err := isolatedTarget(probe, cfg, record.DeviceID)
			if err != nil {
				return
			} // gateway liveness is independently fenced by the five-second watchdog
			out, err := runCommand(probe, cfg.ADBBinary, "-s", target.serial, "shell", "getprop", "sys.boot_completed")
			if err != nil || strings.TrimSpace(string(out)) != "1" {
				record.Reason = "adb_unavailable"
			}
			if record.Reason == "" {
				if _, active := a.activeAppium.Load(record.DeviceID); active && !appiumHealthy(probe) {
					record.Reason = "appium_unavailable"
				}
			}
		}
		if record.Reason == "" {
			return
		}
		slog.WarnContext(ctx, "runtime_watchdog_failure", "device_id", record.DeviceID, "lease_id", record.LeaseID, "reason", record.Reason)
		if record.Attempt == 1 {
			_, err := retryGatewayConfig(cfg, record.DeviceID, record.Country)
			record.RetryAvailable = err == nil
		}
		if err := saveRuntimeWatch(a.cfg.StateDir, record); err != nil {
			return
		}
	}
	if !record.Removed {
		cleanup, stop := context.WithTimeout(ctx, 20*time.Second)
		err := removeIsolatedContainer(cleanup, cfg, multiContainerName(record.DeviceID))
		if err == nil && record.Attempt == 2 {
			err = removeRetryVolume(cleanup, cfg, record.DeviceID, record.LeaseID)
		}
		stop()
		if err != nil {
			return
		}
		record.Removed = true
		if err := saveRuntimeWatch(a.cfg.StateDir, record); err != nil {
			return
		}
	}
	report, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	if err := a.postJSON(report, a.http, "/v1/workers/"+a.workerID+"/runtime-failures", record, nil); err == nil {
		_ = forgetRuntime(a.cfg.StateDir, record.DeviceID)
	}
}

// A boot/canary failure can occur before a readiness journal exists. Only
// report it after inventory proves the phone and gateway are gone, so the
// scheduler may safely release the lease and select an approved retry.
func (a *Agent) reportFailedStart(ctx context.Context, cfg RuntimeConfig, id string, lifecycle *sync.Mutex) {
	lease, ok := ctx.Value(runtimeLeaseKey{}).(string)
	if !ok || a.http == nil || a.workerID == "" {
		return
	}
	selection, _ := ctx.Value(runtimeRecoveryKey{}).(runtimeRecovery)
	probe, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	lifecycle.Lock()
	defer lifecycle.Unlock()
	_, state, err := inspectWatchedRuntime(probe, cfg, id)
	if err != nil || state != "missing" {
		return
	}
	if cfg.GatewayImage != "" {
		out, err := runCommand(probe, cfg.DockerBinary, "ps", "-a", "--filter", "name=^/"+gatewayName(multiContainerName(id))+"$", "--format", "{{.Names}}")
		if err != nil || strings.TrimSpace(string(out)) != "" {
			return
		}
	}
	if selection.Attempt == 2 && removeRetryVolume(probe, cfg, id, lease) != nil {
		return
	}
	record := runtimeWatchRecord{DeviceID: id, LeaseID: lease, Reason: "runtime_start_failed", Removed: true, Attempt: max(1, selection.Attempt), Country: selection.Country}
	if record.Attempt == 1 {
		_, err := retryGatewayConfig(cfg, id, record.Country)
		record.RetryAvailable = err == nil
	}
	if err := saveRuntimeWatch(a.cfg.StateDir, record); err != nil {
		return
	}
	if err := a.postJSON(probe, a.http, "/v1/workers/"+a.workerID+"/runtime-failures", record, nil); err == nil {
		_ = forgetRuntime(a.cfg.StateDir, id)
	}
}
