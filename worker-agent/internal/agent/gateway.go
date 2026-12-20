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

func gatewayConfig(cfg RuntimeConfig, id string) (string, error) {
	if !profileIDPattern.MatchString(id) {
		return "", fmt.Errorf("invalid gateway profile ID")
	}
	path, err := filepath.Abs(filepath.Join(cfg.GatewayConfigDir, id+".json"))
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", fmt.Errorf("approved private gateway configuration is required for profile")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("gateway configuration unavailable")
	}
	var config struct {
		ProxyIP   string `json:"proxy_ip"`
		ProxyPort int    `json:"proxy_port"`
		DNSIP     string `json:"dns_ip"`
	}
	if json.Unmarshal(data, &config) != nil || net.ParseIP(config.ProxyIP).To4() == nil || net.ParseIP(config.DNSIP).To4() == nil || config.ProxyPort < 1 || config.ProxyPort > 65535 {
		return "", fmt.Errorf("invalid gateway configuration")
	}
	return path, nil
}

func startGateway(ctx context.Context, cfg RuntimeConfig, id string, slot int) error {
	path, err := gatewayConfig(cfg, id)
	if err != nil {
		return err
	}
	name := gatewayName(multiContainerName(id))
	_, err = runCommand(ctx, cfg.DockerBinary, "run", "-d", "--name", name,
		"--label", gatewayLabel+"="+id, "--cap-add", "NET_ADMIN", "--sysctl", "net.ipv4.ip_forward=0",
		"--memory", "200m", "--cpus", "0.25", "-p", "127.0.0.1::5555",
		"-e", "SLOT="+strconv.Itoa(slot), "-v", path+":/run/gateway/config.json:ro", cfg.GatewayImage)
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
func watchGateways(ctx context.Context, cfg RuntimeConfig, lifecycle *sync.Mutex) {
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
		out, err := runCommand(inventory, cfg.DockerBinary, "ps", "-a", "--filter", "label="+gatewayLabel, "--format", `{{.Label "`+gatewayLabel+`"}}`)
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
			if checkGateway(ctx, cfg, phone) == nil {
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
			if checkGateway(ctx, cfg, phone) != nil {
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
