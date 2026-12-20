package agent

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func registerSnapshotExecutors(a *Agent, cfg RuntimeConfig, lifecycle *sync.Mutex) {
	if cfg.SnapshotHelperImage == "" {
		cfg.SnapshotHelperImage = "ubuntu:24.04"
	}
	a.cfg.Capabilities["snapshot_runtime"] = true
	a.RegisterExecutor("backup.create", func(parent context.Context, command Command) (map[string]any, error) {
		payload, err := parseSnapshotCommand(command)
		if err != nil {
			return nil, err
		}
		policy, err := getWorkerPolicy(command)
		if err != nil {
			return nil, err
		}
		baseImage := cfg.RedroidImage
		if policy.ID != "" {
			baseImage = policy.Image
		}
		ctx, cancel := context.WithTimeout(parent, 12*time.Minute)
		defer cancel()
		target, err := isolatedTarget(ctx, cfg, payload.DeviceID)
		if err != nil {
			return nil, err
		}
		storage, err := loadRuntimeStorage(a.cfg.StateDir, payload.DeviceID, baseImage)
		if err != nil {
			return nil, err
		}
		dir, err := snapshotTempDir(a.cfg.StateDir, "capture-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		if err := captureSnapshot(ctx, cfg, target, storage, payload, dir); err != nil {
			return nil, err
		}
		tag := snapshotTag(cfg, payload.BackupID)
		if _, err := runCommand(ctx, cfg.DockerBinary, "push", tag); err != nil {
			return nil, err
		}
		imageID, err := runCommand(ctx, cfg.DockerBinary, "image", "inspect", "--format", "{{.Id}}", tag)
		if err != nil {
			return nil, err
		}
		baseID, err := runCommand(ctx, cfg.DockerBinary, "image", "inspect", "--format", "{{.Id}}", baseImage)
		if err != nil {
			return nil, err
		}
		if _, err := runCommand(ctx, cfg.DockerBinary, "save", "-o", filepath.Join(dir, "image.tar"), tag); err != nil {
			return nil, err
		}
		manifest := snapshotManifest{Format: payload.Format, Profile: payload.DeviceID, Backup: payload.BackupID, Marker: payload.Marker, BaseImage: strings.TrimSpace(string(baseID)), ImageID: strings.TrimSpace(string(imageID))}
		archivePath := filepath.Join(dir, "snapshot.tar.gz")
		if err := writeSnapshotArchive(archivePath, manifest, dir); err != nil {
			return nil, err
		}
		archive, err := os.Open(archivePath)
		if err != nil {
			return nil, err
		}
		defer archive.Close()
		result, err := a.snapshotTransfer(ctx, command, http.MethodPost, archive)
		if err != nil {
			return nil, err
		}
		result["marker"] = payload.Marker
		result["marker_verified"] = true
		if digest, ok := result["sha256"].(string); ok && len(digest) == 64 {
			cacheErr := saveSnapshotCache(a.cfg.StateDir, dir, digest, manifest)
			result["local_cache"] = cacheErr == nil
			if cacheErr != nil {
				fmt.Fprintln(os.Stderr, "[snapshot] local cache unavailable; S3 artifact retained")
			}
		}
		return result, nil
	})
	a.RegisterExecutor("backup.restore", func(parent context.Context, command Command) (map[string]any, error) {
		started := time.Now()
		payload, err := parseSnapshotCommand(command)
		if err != nil {
			return nil, err
		}
		policy, err := getWorkerPolicy(command)
		if err != nil {
			return nil, err
		}
		baseImage := cfg.RedroidImage
		if policy.ID != "" {
			baseImage = policy.Image
		}
		if !profileIDPattern.MatchString(payload.RestoreID) {
			return nil, fmt.Errorf("invalid restore ID")
		}
		ctx, cancel := context.WithTimeout(parent, 12*time.Minute)
		defer cancel()
		dir, err := snapshotTempDir(a.cfg.StateDir, "restore-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		dataDir := dir
		cacheHit := false
		var manifest snapshotManifest
		if _, statErr := os.Stat(cachePath(a.cfg.StateDir, payload.BackupID)); statErr == nil {
			// The control plane checks that this restore is authorized and its
			// canonical object is still available. Cache contents authenticate
			// against that exact encrypted object digest.
			metadata, err := a.snapshotTransfer(ctx, command, http.MethodHead, nil)
			if err != nil {
				return nil, err
			}
			if metadata["sha256"] != payload.SHA256 {
				return nil, fmt.Errorf("snapshot cache digest no longer matches canonical object")
			}
			cacheDir := filepath.Join(dir, "cache")
			if err := os.Mkdir(cacheDir, 0700); err != nil {
				return nil, err
			}
			cached, err := loadSnapshotCache(a.cfg.StateDir, cacheDir, payload)
			if err == nil {
				if _, inspectErr := runCommand(ctx, cfg.DockerBinary, "image", "inspect", cached.ImageID); inspectErr == nil {
					manifest = cached
					dataDir = cacheDir
					cacheHit = true
				}
			}
		}
		if !cacheHit {
			archivePath := filepath.Join(dir, "snapshot.tar.gz")
			archive, err := os.OpenFile(archivePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return nil, err
			}
			_, err = a.snapshotTransfer(ctx, command, http.MethodGet, archive)
			archive.Close()
			if err != nil {
				return nil, err
			}
			manifest, err = readSnapshotArchive(archivePath, dir)
			if err != nil {
				return nil, err
			}
		}
		baseID, err := runCommand(ctx, cfg.DockerBinary, "image", "inspect", "--format", "{{.Id}}", baseImage)
		if err != nil {
			return nil, err
		}
		if manifest.Format != payload.Format || manifest.Profile != payload.DeviceID || manifest.Backup != payload.BackupID || manifest.Marker != payload.Marker || manifest.BaseImage != strings.TrimSpace(string(baseID)) || !strings.HasPrefix(manifest.ImageID, "sha256:") || len(manifest.ImageID) != 71 {
			return nil, fmt.Errorf("snapshot identity, marker or base image is incompatible")
		}
		name := multiContainerName(payload.DeviceID)
		// A restore may only target a stopped profile. Verify the whole archive
		// and stage a separate volume before touching its current storage.
		present, err := runCommand(ctx, cfg.DockerBinary, "ps", "-a", "--filter", "name=^/"+name+"$", "--format", "{{.Names}}")
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(present)) != "" {
			return nil, fmt.Errorf("restore target still owns a runtime container")
		}
		old, err := loadRuntimeStorage(a.cfg.StateDir, payload.DeviceID, cfg.RedroidImage)
		if err != nil {
			return nil, err
		}
		storage := runtimeStorage{Volume: name + "-data-" + payload.RestoreID, Image: "zelodroid-restored:" + payload.DeviceID + "-" + payload.RestoreID, BaseImage: baseImage}
		committed := false
		defer func() {
			if !committed {
				cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
				defer stop()
				lifecycle.Lock()
				_ = removeIsolatedContainer(cleanup, cfg, name)
				lifecycle.Unlock()
				_ = removeSnapshotVolume(cleanup, cfg, storage.Volume)
				_ = removeSnapshotImage(cleanup, cfg, storage.Image)
			}
		}()
		if _, err := runCommand(ctx, cfg.DockerBinary, "image", "inspect", manifest.ImageID); err != nil {
			if _, err := runCommand(ctx, cfg.DockerBinary, "load", "-i", filepath.Join(dir, "image.tar")); err != nil {
				return nil, err
			}
		}
		if _, err := runCommand(ctx, cfg.DockerBinary, "image", "inspect", manifest.ImageID); err != nil {
			return nil, fmt.Errorf("snapshot OCI image ID did not verify: %w", err)
		}
		if _, err := runCommand(ctx, cfg.DockerBinary, "tag", manifest.ImageID, storage.Image); err != nil {
			return nil, err
		}
		if _, err := runCommand(ctx, cfg.DockerBinary, "tag", manifest.ImageID, snapshotTag(cfg, payload.BackupID)); err != nil {
			return nil, err
		}
		if !cacheHit {
			if _, err := runCommand(ctx, cfg.DockerBinary, "push", snapshotTag(cfg, payload.BackupID)); err != nil {
				return nil, err
			}
		}
		if _, err := runCommand(ctx, cfg.DockerBinary, "volume", "create", storage.Volume); err != nil {
			return nil, err
		}
		if _, err := runCommand(ctx, cfg.DockerBinary, "run", "--rm", "--network", "none", "-v", storage.Volume+":/data", "-v", dataDir+":/work:ro", cfg.SnapshotHelperImage, "tar", "--numeric-owner", "--acls", "--xattrs", "-C", "/data", "-xpf", "/work/data.tar"); err != nil {
			return nil, err
		}
		bootStarted := time.Now()
		ctx = runtimeLeaseContext(ctx, command)
		ctx = context.WithValue(ctx, runtimeOwnerKey{}, a.workerID)
		if err := policy.checkNetwork(ctx, cfg, payload.DeviceID); err != nil {
			return nil, err
		}
		if err := a.checkGatewayEgress(ctx, cfg, payload.DeviceID); err != nil {
			return nil, err
		}
		lifecycle.Lock()
		target, err := createIsolatedContainer(ctx, cfg, payload.DeviceID, storage)
		lifecycle.Unlock()
		if err != nil {
			return nil, err
		}
		if err := waitForBoot(ctx, cfg.ADBBinary, target.serial); err != nil {
			return nil, err
		}
		if err := enforcePhoneNetwork(ctx, cfg, target); err != nil {
			return nil, err
		}
		if err := policy.verify(ctx, cfg, target); err != nil {
			return nil, err
		}
		marker, err := runCommand(ctx, cfg.ADBBinary, "-s", target.serial, "shell", "cat", snapshotMarkerPath)
		if err != nil || strings.TrimSpace(string(marker)) != payload.Marker {
			return nil, fmt.Errorf("restored Android profile marker did not match")
		}
		lifecycle.Lock()
		err = trackRuntime(ctx, a.cfg.StateDir, payload.DeviceID)
		if err == nil {
			err = saveRuntimeStorage(a.cfg.StateDir, payload.DeviceID, storage)
			if err != nil {
				_ = forgetRuntime(a.cfg.StateDir, payload.DeviceID)
			}
		}
		lifecycle.Unlock()
		if err != nil {
			return nil, err
		}
		committed = true
		bootSeconds := time.Since(bootStarted).Seconds()
		if !cacheHit && len(payload.SHA256) == 64 {
			if err := saveSnapshotCache(a.cfg.StateDir, dataDir, payload.SHA256, manifest); err != nil {
				fmt.Fprintln(os.Stderr, "[snapshot] restored snapshot cache unavailable")
			}
		}
		// The previous volume stays intact until the new Android has booted,
		// verified its embedded marker and committed the storage pointer.
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		_ = removeSnapshotVolume(cleanup, cfg, old.Volume)
		if strings.HasPrefix(old.Image, "zelodroid-restored:"+payload.DeviceID+"-") {
			_ = removeSnapshotImage(cleanup, cfg, old.Image)
		}
		result := map[string]any{"marker": payload.Marker, "marker_verified": true, "serial": target.serial, "slot": target.slot, "ready": true, "cache_hit": cacheHit, "boot_seconds": bootSeconds, "restore_seconds": time.Since(started).Seconds()}
		if policy.ID != "" {
			result["policy_id"] = policy.ID
		}
		return result, nil
	})
	a.RegisterExecutor("backup.delete", func(ctx context.Context, command Command) (map[string]any, error) {
		payload, err := parseSnapshotCommand(command)
		if err != nil {
			return nil, err
		}
		if err := deleteRegistryManifest(ctx, cfg, payload.BackupID); err != nil {
			return nil, err
		}
		if err := removeSnapshotImage(ctx, cfg, snapshotTag(cfg, payload.BackupID)); err != nil {
			return nil, err
		}
		if err := os.Remove(cachePath(a.cfg.StateDir, payload.BackupID)); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		return map[string]any{"deleted": true}, nil
	})
	a.RegisterExecutor("device.purge", func(ctx context.Context, command Command) (map[string]any, error) {
		id, err := commandProfile(command)
		if err != nil {
			return nil, err
		}
		name := multiContainerName(id)
		lifecycle.Lock()
		defer lifecycle.Unlock()
		present, err := runCommand(ctx, cfg.DockerBinary, "ps", "-a", "--filter", "name=^/"+name+"$", "--format", "{{.Names}}")
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(present)) != "" {
			return nil, fmt.Errorf("cannot purge a live profile")
		}
		volumes, err := runCommand(ctx, cfg.DockerBinary, "volume", "ls", "--filter", "name="+name+"-data", "--format", "{{.Name}}")
		if err != nil {
			return nil, err
		}
		for _, volume := range strings.Fields(string(volumes)) {
			if volume == name+"-data" || strings.HasPrefix(volume, name+"-data-") {
				if err := removeSnapshotVolume(ctx, cfg, volume); err != nil {
					return nil, err
				}
			}
		}
		images, err := runCommand(ctx, cfg.DockerBinary, "image", "ls", "--filter", "reference=zelodroid-restored:"+id+"-*", "--format", "{{.Repository}}:{{.Tag}}")
		if err != nil {
			return nil, err
		}
		for _, image := range strings.Fields(string(images)) {
			if strings.HasPrefix(image, "zelodroid-restored:"+id+"-") {
				if err := removeSnapshotImage(ctx, cfg, image); err != nil {
					return nil, err
				}
			}
		}
		if err := os.Remove(filepath.Join(a.cfg.StateDir, "runtime-storage", id+".json")); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		return map[string]any{"purged": true}, nil
	})
}

func captureSnapshot(ctx context.Context, cfg RuntimeConfig, target runtimeTarget, storage runtimeStorage, payload snapshotPayload, dir string) (err error) {
	name := multiContainerName(payload.DeviceID)
	if _, err := runCommand(ctx, cfg.ADBBinary, "-s", target.serial, "shell", "echo "+payload.Marker+" > "+snapshotMarkerPath); err != nil {
		return err
	}
	marker, err := runCommand(ctx, cfg.ADBBinary, "-s", target.serial, "shell", "cat", snapshotMarkerPath)
	if err != nil || strings.TrimSpace(string(marker)) != payload.Marker {
		return fmt.Errorf("could not verify capture marker")
	}
	if _, err := runCommand(ctx, cfg.ADBBinary, "-s", target.serial, "shell", "sync"); err != nil {
		return err
	}
	if _, err := runCommand(ctx, cfg.DockerBinary, "pause", name); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, resumeErr := runCommand(cleanup, cfg.DockerBinary, "unpause", name); resumeErr != nil {
			err = fmt.Errorf("snapshot capture could not resume Android: %w", resumeErr)
		}
	}()
	if _, err := runCommand(ctx, cfg.DockerBinary, "commit", "--pause=false", name, snapshotTag(cfg, payload.BackupID)); err != nil {
		return err
	}
	_, err = runCommand(ctx, cfg.DockerBinary, "run", "--rm", "--network", "none", "-v", storage.Volume+":/data:ro", "-v", dir+":/work", cfg.SnapshotHelperImage, "tar", "--numeric-owner", "--acls", "--xattrs", "--sparse", "-C", "/data", "-cpf", "/work/data.tar", ".")
	return err
}
