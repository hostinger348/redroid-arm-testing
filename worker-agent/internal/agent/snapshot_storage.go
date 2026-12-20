package agent

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const snapshotMarkerPath = "/data/local/tmp/zelodroid-snapshot-marker"
const maxSnapshotArchive int64 = 5 << 30
const maxSnapshotExtract int64 = 12 << 30

type runtimeStorage struct {
	Volume    string `json:"volume"`
	Image     string `json:"image"`
	BaseImage string `json:"base_image,omitempty"`
}
type snapshotManifest struct {
	Format    string `json:"format"`
	Profile   string `json:"profile"`
	Backup    string `json:"backup"`
	Marker    string `json:"marker"`
	BaseImage string `json:"base_image"`
	ImageID   string `json:"image_id"`
}
type snapshotPayload struct {
	DeviceID  string `json:"device_id"`
	BackupID  string `json:"backup_id"`
	RestoreID string `json:"restore_id"`
	Marker    string `json:"marker"`
	Format    string `json:"snapshot_format"`
	SHA256    string `json:"sha256"`
}

func ValidateSnapshotRegistry(registry string) error {
	if registry == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(registry)
	number, parseErr := strconv.Atoi(port)
	if err != nil || parseErr != nil || number < 1 || number > 65535 || (host != "127.0.0.1" && host != "localhost") {
		return fmt.Errorf("snapshot registry must be a local loopback host and port")
	}
	return nil
}

func loadRuntimeStorage(stateDir, id, baseImage string) (runtimeStorage, error) {
	storage := runtimeStorage{Volume: multiContainerName(id) + "-data", Image: baseImage}
	if stateDir == "" {
		return storage, nil
	}
	data, err := os.ReadFile(filepath.Join(stateDir, "runtime-storage", id+".json"))
	if os.IsNotExist(err) {
		return storage, nil
	}
	if err != nil {
		return runtimeStorage{}, err
	}
	if err := json.Unmarshal(data, &storage); err != nil {
		return runtimeStorage{}, err
	}
	if !strings.HasPrefix(storage.Volume, multiContainerName(id)+"-data-") || !strings.HasPrefix(storage.Image, "zelodroid-restored:"+id+"-") {
		return runtimeStorage{}, fmt.Errorf("invalid profile storage mapping")
	}
	return storage, nil
}

func saveRuntimeStorage(stateDir, id string, storage runtimeStorage) error {
	if stateDir == "" {
		return fmt.Errorf("worker state directory is required for restore")
	}
	dir := filepath.Join(stateDir, "runtime-storage")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, "storage-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := json.NewEncoder(file).Encode(storage); err != nil {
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
	return os.Rename(file.Name(), filepath.Join(dir, id+".json"))
}

func snapshotTempDir(stateDir, prefix string) (string, error) {
	if stateDir == "" {
		return "", fmt.Errorf("worker state directory is required for snapshot staging")
	}
	dir := filepath.Join(stateDir, "snapshot-staging")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return os.MkdirTemp(dir, prefix)
}

func parseSnapshotCommand(command Command) (snapshotPayload, error) {
	var payload snapshotPayload
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		return payload, err
	}
	if !profileIDPattern.MatchString(payload.DeviceID) || !profileIDPattern.MatchString(payload.BackupID) || payload.Format != "oci-data-v1" {
		return payload, fmt.Errorf("invalid snapshot command")
	}
	if command.Type != "backup.delete" {
		if len(payload.Marker) != 64 {
			return payload, fmt.Errorf("invalid snapshot marker")
		}
		for _, c := range payload.Marker {
			if !strings.ContainsRune("0123456789abcdef", c) {
				return payload, fmt.Errorf("invalid snapshot marker")
			}
		}
	}
	return payload, nil
}

func snapshotTag(cfg RuntimeConfig, backup string) string {
	return cfg.SnapshotRegistry + "/zelodroid/" + backup + ":v1"
}

func writeSnapshotArchive(path string, manifest snapshotManifest, dir string) error {
	return writeSnapshotBundle(path, manifest, dir, []string{"image.tar", "data.tar"})
}

func writeSnapshotBundle(path string, manifest snapshotManifest, dir string, parts []string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	compressed, err := gzip.NewWriterLevel(file, gzip.BestSpeed)
	if err != nil {
		return err
	}
	defer compressed.Close()
	archive := tar.NewWriter(compressed)
	defer archive.Close()
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if err := archive.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0600, Size: int64(len(data))}); err != nil {
		return err
	}
	if _, err := archive.Write(data); err != nil {
		return err
	}
	for _, name := range parts {
		part, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		stat, err := part.Stat()
		if err == nil {
			err = archive.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: stat.Size()})
		}
		if err == nil {
			_, err = io.Copy(archive, part)
		}
		part.Close()
		if err != nil {
			return err
		}
	}
	if err := archive.Close(); err != nil {
		return err
	}
	if err := compressed.Close(); err != nil {
		return err
	}
	return file.Close()
}

func readSnapshotArchive(path, dir string) (snapshotManifest, error) {
	return readSnapshotBundle(path, dir, true)
}

func readSnapshotBundle(path, dir string, requireImage bool) (snapshotManifest, error) {
	var manifest snapshotManifest
	file, err := os.Open(path)
	if err != nil {
		return manifest, err
	}
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return manifest, err
	}
	defer compressed.Close()
	archive := tar.NewReader(compressed)
	seen := map[string]bool{}
	var total int64
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return manifest, err
		}
		if header.Typeflag != tar.TypeReg || seen[header.Name] || header.Size < 0 || header.Size > maxSnapshotArchive {
			return manifest, fmt.Errorf("invalid snapshot archive entry")
		}
		seen[header.Name] = true
		total += header.Size
		if total > maxSnapshotExtract {
			return manifest, fmt.Errorf("snapshot extraction size exceeded")
		}
		switch header.Name {
		case "manifest.json":
			if header.Size > 16<<10 {
				return manifest, fmt.Errorf("snapshot manifest too large")
			}
			if err := json.NewDecoder(archive).Decode(&manifest); err != nil {
				return manifest, err
			}
		case "image.tar", "data.tar":
			part, err := os.OpenFile(filepath.Join(dir, header.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return manifest, err
			}
			_, err = io.Copy(part, archive)
			part.Close()
			if err != nil {
				return manifest, err
			}
		default:
			return manifest, fmt.Errorf("unexpected snapshot archive entry")
		}
	}
	if !seen["manifest.json"] || (requireImage && !seen["image.tar"]) || !seen["data.tar"] {
		return manifest, fmt.Errorf("snapshot archive is incomplete")
	}
	return manifest, nil
}

func (a *Agent) snapshotTransfer(ctx context.Context, command Command, method string, file *os.File) (map[string]any, error) {
	var body io.Reader
	if method == http.MethodPost {
		body = file
	}
	request, err := http.NewRequestWithContext(ctx, method, a.cfg.ControlPlaneURL+"/v1/workers/"+a.workerID+"/commands/"+command.ID+"/snapshot", body)
	if err != nil {
		return nil, err
	}
	if method == http.MethodPost {
		stat, err := file.Stat()
		if err != nil {
			return nil, err
		}
		request.ContentLength = stat.Size()
		request.Header.Set("Content-Type", "application/octet-stream")
	}
	client := *a.http
	client.Timeout = 0
	resp, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 201 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("snapshot transfer returned HTTP %d: %s", resp.StatusCode, data)
	}
	if method == http.MethodHead {
		return map[string]any{"sha256": resp.Header.Get("X-ZeloDroid-Sha256")}, nil
	}
	if method == http.MethodPost {
		var result map[string]any
		err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&result)
		return result, err
	}
	size, err := io.Copy(file, io.LimitReader(resp.Body, maxSnapshotArchive+1))
	if err != nil || size > maxSnapshotArchive || resp.ContentLength >= 0 && size != resp.ContentLength {
		return nil, fmt.Errorf("snapshot download was incomplete or too large")
	}
	return nil, nil
}

func removeSnapshotVolume(ctx context.Context, cfg RuntimeConfig, name string) error {
	out, err := runCommand(ctx, cfg.DockerBinary, "volume", "ls", "--filter", "name="+name, "--format", "{{.Name}}")
	if err != nil {
		return err
	}
	for _, value := range strings.Fields(string(out)) {
		if value == name {
			_, err = runCommand(ctx, cfg.DockerBinary, "volume", "rm", name)
			if err != nil {
				remaining, checkErr := runCommand(ctx, cfg.DockerBinary, "volume", "ls", "--filter", "name="+name, "--format", "{{.Name}}")
				if checkErr == nil && !slices.Contains(strings.Fields(string(remaining)), name) {
					return nil
				}
			}
			return err
		}
	}
	return nil
}

func removeSnapshotImage(ctx context.Context, cfg RuntimeConfig, tag string) error {
	out, err := runCommand(ctx, cfg.DockerBinary, "image", "ls", "--filter", "reference="+tag, "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil {
		return err
	}
	for _, value := range strings.Fields(string(out)) {
		if value == tag {
			_, err := runCommand(ctx, cfg.DockerBinary, "image", "rm", "-f", tag)
			if err != nil {
				remaining, checkErr := runCommand(ctx, cfg.DockerBinary, "image", "ls", "--filter", "reference="+tag, "--format", "{{.Repository}}:{{.Tag}}")
				if checkErr == nil && !slices.Contains(strings.Fields(string(remaining)), tag) {
					return nil
				}
			}
			return err
		}
	}
	return nil
}

func deleteRegistryManifest(ctx context.Context, cfg RuntimeConfig, backupID string) error {
	endpoint := "http://" + cfg.SnapshotRegistry + "/v2/zelodroid/" + backupID + "/manifests/"
	client := &http.Client{Timeout: 10 * time.Second}
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, endpoint+"v1", nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json")
	resp, err := client.Do(request)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode == 404 {
		return nil
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("registry manifest lookup returned %d", resp.StatusCode)
	}
	digest := resp.Header.Get("Docker-Content-Digest")
	if !strings.HasPrefix(digest, "sha256:") || len(digest) != 71 {
		return fmt.Errorf("invalid registry manifest digest")
	}
	request, err = http.NewRequestWithContext(ctx, http.MethodDelete, endpoint+digest, nil)
	if err != nil {
		return err
	}
	resp, err = client.Do(request)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 202 && resp.StatusCode != 404 {
		return fmt.Errorf("registry manifest deletion returned %d", resp.StatusCode)
	}
	return nil
}
