package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const gatewayLabel = "com.zelodroid.gateway-profile"

func gatewayName(phone string) string { return phone + "-gateway" }

type gatewaySettings struct {
	ProxyIP          string `json:"proxy_ip"`
	ProxyPort        int    `json:"proxy_port"`
	DNSIP            string `json:"dns_ip"`
	Country          string `json:"country_code"`
	EgressIP         string `json:"egress_ip"`
	VerificationIP   string `json:"verification_ip"`
	VerificationHost string `json:"verification_host"`
	VerificationPath string `json:"verification_path"`
}

func readGatewayConfig(cfg RuntimeConfig, id string, retry bool) (string, gatewaySettings, error) {
	var config gatewaySettings
	if !profileIDPattern.MatchString(id) {
		return "", config, fmt.Errorf("invalid gateway profile ID")
	}
	suffix := ".json"
	if retry {
		suffix = ".retry.json"
	}
	path, err := filepath.Abs(filepath.Join(cfg.GatewayConfigDir, id+suffix))
	if err != nil {
		return "", config, err
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", config, fmt.Errorf("approved private gateway configuration is required for profile")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", config, fmt.Errorf("gateway configuration unavailable")
	}
	if json.Unmarshal(data, &config) != nil || net.ParseIP(config.ProxyIP).To4() == nil || net.ParseIP(config.DNSIP).To4() == nil || config.ProxyPort < 1 || config.ProxyPort > 65535 {
		return "", config, fmt.Errorf("invalid gateway configuration")
	}
	return path, config, nil
}

func retryGatewayConfig(cfg RuntimeConfig, id, country string) (string, error) {
	if cfg.GatewayImage == "" || len(country) != 2 {
		return "", fmt.Errorf("approved retry network is unavailable")
	}
	_, primary, err := readGatewayConfig(cfg, id, false)
	if err != nil {
		return "", err
	}
	path, alternate, err := readGatewayConfig(cfg, id, true)
	if err != nil {
		return "", err
	}
	if primary.Country != country || alternate.Country != country || net.ParseIP(primary.EgressIP).To4() == nil || net.ParseIP(alternate.EgressIP).To4() == nil || primary.EgressIP == alternate.EgressIP || primary.DNSIP == alternate.DNSIP || (primary.ProxyIP == alternate.ProxyIP && primary.ProxyPort == alternate.ProxyPort) {
		return "", fmt.Errorf("retry requires a distinct approved egress and DNS in the profile country")
	}
	if net.ParseIP(alternate.VerificationIP).To4() == nil || alternate.VerificationHost == "" || !strings.HasPrefix(alternate.VerificationPath, "/") || strings.ContainsAny(alternate.VerificationHost+alternate.VerificationPath, "\r\n\t ") {
		return "", fmt.Errorf("retry requires an approved HTTPS egress verification endpoint")
	}
	return path, nil
}

func startGateway(ctx context.Context, cfg RuntimeConfig, id string, slot int) error {
	selection, _ := ctx.Value(runtimeRecoveryKey{}).(runtimeRecovery)
	path, _, err := readGatewayConfig(cfg, id, false)
	if selection.Attempt == 2 {
		path, err = retryGatewayConfig(cfg, id, selection.Country)
	}
	if err != nil {
		return err
	}
	name := gatewayName(multiContainerName(id))
	args := []string{"run", "-d", "--name", name,
		"--label", gatewayLabel + "=" + id, "--cap-add", "NET_ADMIN", "--sysctl", "net.ipv4.ip_forward=0",
		"--memory", "200m", "--cpus", "0.25", "-p", "127.0.0.1::5555",
		"-e", "SLOT=" + strconv.Itoa(slot), "-e", "PROFILE_ID=" + id, "-v", path + ":/run/gateway/config.json:ro"}
	if owner, ok := ctx.Value(runtimeOwnerKey{}).(string); ok && profileIDPattern.MatchString(owner) {
		args = append(args, "--label", runtimeWorkerLabel+"="+owner)
	}
	if selection.Attempt == 2 {
		args = append(args, "-e", "VERIFY_EGRESS=1")
	}
	if cfg.WorkerLivenessDir != "" {
		path, err := filepath.Abs(cfg.WorkerLivenessDir)
		if err != nil {
			return err
		}
		args = append(args, "-v", path+":/run/worker-liveness:ro", "-e", "WORKER_LIVENESS_FILE=/run/worker-liveness/heartbeat", "-e", "WORKER_LIVENESS_TTL="+strconv.FormatInt(int64(cfg.WorkerLivenessTTL.Seconds()), 10))
	}
	args = append(args, cfg.GatewayImage)
	_, err = runCommand(ctx, cfg.DockerBinary, args...)
	return err
}

func connectGateway(ctx context.Context, cfg RuntimeConfig, phone string, slot int) error {
	pid := func(name string) (string, error) {
		out, err := runCommand(ctx, cfg.DockerBinary, "inspect", "--format", "{{.State.Pid}}", name)
		if err != nil {
			return "", err
		}
		value := strings.TrimSpace(string(out))
		if n, err := strconv.Atoi(value); err != nil || n < 2 {
			return "", fmt.Errorf("runtime namespace unavailable")
		}
		return value, nil
	}
	gwPID, err := pid(gatewayName(phone))
	if err != nil {
		return err
	}
	phonePID, err := pid(phone)
	if err != nil {
		return err
	}
	if _, err := runCommand(ctx, cfg.DockerBinary, "run", "--rm", "--privileged", "--pid", "host", "--network", "host", "--entrypoint", "/usr/local/bin/link.sh", cfg.GatewayImage, strconv.Itoa(slot), gwPID, phonePID); err != nil {
		return err
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if err := checkGateway(ctx, cfg, phone); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	diagnostics, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if logs, err := runCommand(diagnostics, cfg.DockerBinary, "logs", "--tail", "30", gatewayName(phone)); err == nil {
		fmt.Fprintln(os.Stderr, "[gateway] startup logs:", string(logs))
	}
	if state, err := runCommand(diagnostics, cfg.DockerBinary, "inspect", "--format", "{{.State.Status}} {{.State.ExitCode}}", gatewayName(phone)); err == nil {
		fmt.Fprintln(os.Stderr, "[gateway] startup state:", strings.TrimSpace(string(state)))
	}
	return fmt.Errorf("gateway did not pass the upstream DNS canary")
}

func checkGateway(ctx context.Context, cfg RuntimeConfig, phone string) error {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err := runCommand(probe, cfg.DockerBinary, "exec", gatewayName(phone), "python3", "-c", `import os,urllib.request; urllib.request.urlopen('http://10.0.'+os.environ['SLOT']+'.1:8080/health',timeout=1).close()`)
	if err != nil {
		return fmt.Errorf("profile gateway or approved upstream unavailable")
	}
	return nil
}

type gatewayObservation struct {
	Healthy      bool   `json:"healthy"`
	IdentityLeak bool   `json:"identity_leak"`
	EgressIP     string `json:"egress_ip"`
}

func observeGateway(ctx context.Context, cfg RuntimeConfig, phone string) (gatewayObservation, error) {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := runCommand(probe, cfg.DockerBinary, "exec", gatewayName(phone), "python3", "-c", `import json,os,urllib.request,urllib.error
try:
 r=urllib.request.urlopen('http://10.0.'+os.environ['SLOT']+'.1:8080/health',timeout=1)
except urllib.error.HTTPError as e:
 r=e
data=json.loads(r.read()); data['healthy']=r.code==200; print(json.dumps(data))`)
	var observation gatewayObservation
	if err != nil {
		return observation, err
	}
	err = json.Unmarshal(out, &observation)
	return observation, err
}

func (a *Agent) checkGatewayEgress(ctx context.Context, cfg RuntimeConfig, id string) error {
	if cfg.GatewayImage == "" {
		return nil
	}
	selection, _ := ctx.Value(runtimeRecoveryKey{}).(runtimeRecovery)
	_, settings, err := readGatewayConfig(cfg, id, selection.Attempt == 2)
	if err != nil {
		return err
	}
	if settings.EgressIP == "" {
		return nil
	}
	ip := net.ParseIP(settings.EgressIP)
	if ip == nil {
		return fmt.Errorf("invalid approved egress IP")
	}
	lease, ok := ctx.Value(runtimeLeaseKey{}).(string)
	if !ok {
		return fmt.Errorf("egress check requires active lease")
	}
	return a.postJSON(ctx, a.http, "/v1/workers/"+a.workerID+"/egress-check", map[string]string{"device_id": id, "lease_id": lease, "egress_ip": ip.String()}, nil)
}

func enforcePhoneNetwork(ctx context.Context, cfg RuntimeConfig, target runtimeTarget) error {
	if cfg.GatewayImage == "" {
		return nil
	}
	phone := multiContainerName(target.deviceID)
	out, err := runCommand(ctx, cfg.DockerBinary, "inspect", "--format", "{{.State.Pid}}", phone)
	if err != nil {
		return err
	}
	pid := strings.TrimSpace(string(out))
	if number, err := strconv.Atoi(pid); err != nil || number < 2 {
		return fmt.Errorf("phone namespace unavailable")
	}
	_, err = runCommand(ctx, cfg.DockerBinary, "run", "--rm", "--privileged", "--pid", "host", "--network", "host", "--entrypoint", "/usr/local/bin/phone-lockdown.sh", cfg.GatewayImage, pid, strconv.Itoa(target.slot))
	if err != nil {
		return err
	}
	return checkGateway(ctx, cfg, phone)
}

func removeGateway(ctx context.Context, cfg RuntimeConfig, phone string) error {
	name := gatewayName(phone)
	id := strings.TrimPrefix(phone, "zelodroid-")
	out, err := runCommand(ctx, cfg.DockerBinary, "ps", "-a", "--filter", "name=^/"+name+"$", "--format", `{{.Label "`+gatewayLabel+`"}}`)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) == "" {
		return nil
	}
	if !profileIDPattern.MatchString(id) || strings.TrimSpace(string(out)) != id {
		return fmt.Errorf("refusing to remove unmanaged gateway")
	}
	_, err = runCommand(ctx, cfg.DockerBinary, "rm", "-f", name)
	return err
}

// The worker monitors the gateway from the host. A failed heartbeat results in
// removing the gateway namespace and therefore both ends of the virtual cable.
func watchGateways(ctx context.Context, cfg RuntimeConfig, lifecycle *sync.Mutex, owner string, identityLeak func(context.Context, string, string) error) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	missing := make(map[string]time.Time)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		inventory, cancel := context.WithTimeout(ctx, 3*time.Second)
		out, err := runCommand(inventory, cfg.DockerBinary, "ps", "-a", "--filter", "label="+gatewayLabel, "--filter", "label="+runtimeWorkerLabel+"="+owner, "--format", `{{.Label "`+gatewayLabel+`"}}`)
		cancel()
		if err != nil {
			continue
		}
		seen := make(map[string]bool)
		for _, id := range strings.Fields(string(out)) {
			if !profileIDPattern.MatchString(id) {
				continue
			}
			seen[id] = true
			phone := multiContainerName(id)
			observation, err := observeGateway(ctx, cfg, phone)
			if err == nil && observation.IdentityLeak && net.ParseIP(observation.EgressIP) != nil {
				if !lifecycle.TryLock() {
					continue
				}
				if err := identityLeak(ctx, id, observation.EgressIP); err == nil {
					cleanup, stop := context.WithTimeout(ctx, 5*time.Second)
					_ = removeGateway(cleanup, cfg, phone)
					stop()
				}
				lifecycle.Unlock()
				continue
			}
			if err == nil && observation.Healthy {
				delete(missing, id)
				continue
			}
			if missing[id].IsZero() {
				missing[id] = time.Now()
				continue
			}
			if time.Since(missing[id]) < 10*time.Second {
				continue
			}
			// Don't interfere with a starting/stopping runtime. Recheck under
			// the same lifecycle lock before taking destructive action.
			if !lifecycle.TryLock() {
				continue
			}
			latest, probeErr := observeGateway(ctx, cfg, phone)
			if probeErr == nil && latest.IdentityLeak && net.ParseIP(latest.EgressIP) != nil {
				if err := identityLeak(ctx, id, latest.EgressIP); err != nil {
					lifecycle.Unlock()
					continue
				}
			}
			if probeErr != nil || !latest.Healthy {
				cleanup, stop := context.WithTimeout(ctx, 5*time.Second)
				if removeGateway(cleanup, cfg, phone) == nil {
					delete(missing, id)
				}
				stop()
			}
			lifecycle.Unlock()
		}
		for id := range missing {
			if !seen[id] {
				delete(missing, id)
			}
		}
	}
}
