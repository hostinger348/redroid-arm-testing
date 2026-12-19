package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var packageNamePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*(\.[a-zA-Z][a-zA-Z0-9_]*)*$`)

type appCommandPayload struct {
	DeviceID    string `json:"device_id"`
	PackageName string `json:"package_name"`
	FileSHA256  string `json:"file_sha256"`
	Bundle      string `json:"bundle"`
}

func registerAppExecutors(a *Agent, cfg RuntimeConfig, adb func(context.Context, ...string) ([]byte, error)) {
	target := func(ctx context.Context, command Command) (appCommandPayload, error) {
		var payload appCommandPayload
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return payload, fmt.Errorf("decode app command: %w", err)
		}
		if payload.DeviceID == "" {
			return payload, fmt.Errorf("app command requires device_id")
		}
		// Confirm that the single configured ADB endpoint still belongs to the
		// requested profile before reading or modifying its packages.
		return payload, checkRuntimeTarget(ctx, cfg, payload.DeviceID)
	}

	a.RegisterExecutor("apps.list", func(ctx context.Context, command Command) (map[string]any, error) {
		if _, err := target(ctx, command); err != nil {
			return nil, err
		}
		out, err := adb(ctx, "shell", "pm", "list", "packages", "-3")
		if err != nil {
			return nil, err
		}
		packages := make([]string, 0)
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			name, found := strings.CutPrefix(line, "package:")
			if !found || !packageNamePattern.MatchString(name) {
				return nil, fmt.Errorf("unexpected Android package list output")
			}
			packages = append(packages, name)
		}
		sort.Strings(packages)
		return map[string]any{"packages": packages}, nil
	})

	a.RegisterExecutor("apps.uninstall", func(ctx context.Context, command Command) (map[string]any, error) {
		payload, err := target(ctx, command)
		if err != nil {
			return nil, err
		}
		if !packageNamePattern.MatchString(payload.PackageName) {
			return nil, fmt.Errorf("invalid package name")
		}
		out, err := adb(ctx, "uninstall", payload.PackageName)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(out)) != "Success" {
			return nil, fmt.Errorf("Android did not confirm uninstall")
		}
		return map[string]any{"package_name": payload.PackageName, "uninstalled": true}, nil
	})
	a.RegisterExecutor("apps.install", func(ctx context.Context, command Command) (map[string]any, error) {
		payload, err := target(ctx, command)
		if err != nil {
			return nil, err
		}
		if !packageNamePattern.MatchString(payload.PackageName) || len(payload.FileSHA256) != 64 {
			return nil, fmt.Errorf("invalid APK metadata")
		}
		if a.http == nil || a.workerID == "" || command.ID == "" {
			return nil, fmt.Errorf("APK download needs an enrolled worker")
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.ControlPlaneURL+"/v1/workers/"+a.workerID+"/commands/"+command.ID+"/apk", nil)
		if err != nil {
			return nil, err
		}
		response, err := a.http.Do(request)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("APK download returned HTTP %d", response.StatusCode)
		}
		file, err := os.CreateTemp("", "zelodroid-install-*.apk")
		if err != nil {
			return nil, err
		}
		defer os.Remove(file.Name())
		hash := sha256.New()
		const maxDownloadBytes = 512 << 20
		const maxMemberBytes = 100 << 20
		count, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, maxDownloadBytes+1))
		closeErr := file.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if count == 0 || count > maxDownloadBytes || hex.EncodeToString(hash.Sum(nil)) != payload.FileSHA256 {
			return nil, fmt.Errorf("downloaded APK failed integrity check")
		}
		if _, err := target(ctx, command); err != nil {
			return nil, err
		}
		var out []byte
		if payload.Bundle == "true" {
			raw, err := os.ReadFile(file.Name())
			if err != nil {
				return nil, err
			}
			reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
			if err != nil {
				return nil, fmt.Errorf("split bundle unreadable")
			}
			dir, err := os.MkdirTemp("", "zelodroid-bundle-")
			if err != nil {
				return nil, err
			}
			defer os.RemoveAll(dir)
			var paths []string
			for i, item := range reader.File {
				if !strings.HasSuffix(strings.ToLower(item.Name), ".apk") || item.FileInfo().IsDir() {
					continue
				}
				member, err := item.Open()
				if err != nil {
					return nil, err
				}
				raw, err := io.ReadAll(io.LimitReader(member, maxMemberBytes+1))
				member.Close()
				if err != nil {
					return nil, err
				}
				if len(raw) == 0 || len(raw) > maxMemberBytes {
					return nil, fmt.Errorf("split bundle member exceeds the APK limit")
				}
				path := filepath.Join(dir, fmt.Sprintf("%03d-%s", i, filepath.Base(item.Name)))
				if err := os.WriteFile(path, raw, 0600); err != nil {
					return nil, err
				}
				paths = append(paths, path)
			}
			if len(paths) == 0 {
				return nil, fmt.Errorf("split bundle contains no APKs")
			}
			out, err = adb(ctx, append([]string{"install-multiple", "-r"}, paths...)...)
		} else {
			out, err = adb(ctx, "install", "-r", file.Name())
		}
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(strings.TrimSpace(string(out)), "Success") {
			return nil, fmt.Errorf("Android did not confirm install")
		}
		return map[string]any{"package_name": payload.PackageName, "installed": true}, nil
	})
}

func checkRuntimeTarget(ctx context.Context, cfg RuntimeConfig, deviceID string) error {
	if cfg.MultiProfileCapacity > 0 {
		target, ok := ctx.Value(runtimeTargetKey{}).(runtimeTarget)
		if !ok || target.deviceID != deviceID {
			return fmt.Errorf("requested profile does not match the isolated runtime target")
		}
		return nil
	}
	if deviceID == "" {
		return fmt.Errorf("device_id is required")
	}
	port, err := runCommand(ctx, cfg.DockerBinary, "port", containerName(deviceID), "5555/tcp")
	if err != nil || strings.TrimSpace(string(port)) != cfg.ADBSerial {
		return fmt.Errorf("requested profile is not mapped to the configured ADB endpoint")
	}
	return nil
}
