package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const dataTemplateLabel = "com.zelodroid.data-template"

func ValidateDataTemplate(path, digest string) error {
	expected, err := hex.DecodeString(digest)
	if err != nil || len(expected) != sha256.Size {
		return fmt.Errorf("invalid data template SHA-256")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("approved data template file is unavailable")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err = io.Copy(hash, file); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != strings.ToLower(digest) {
		return fmt.Errorf("data template checksum mismatch")
	}
	return nil
}

func seedRuntimeVolume(ctx context.Context, cfg RuntimeConfig, storage runtimeStorage) error {
	if cfg.DataTemplate == "" {
		return nil
	}
	if cfg.SnapshotHelperImage == "" {
		cfg.SnapshotHelperImage = "ubuntu:24.04"
	}
	volumes, err := runCommand(ctx, cfg.DockerBinary, "volume", "ls", "--format", "{{.Name}}")
	if err != nil {
		return err
	}
	for _, name := range strings.Fields(string(volumes)) {
		if name == storage.Volume {
			label, err := runCommand(ctx, cfg.DockerBinary, "volume", "inspect", "--format", `{{index .Labels "`+dataTemplateLabel+`"}}`, name)
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(label)) == "" || strings.TrimSpace(string(label)) == "<no value>" {
				return nil
			}
			_, err = runCommand(ctx, cfg.DockerBinary, "run", "--rm", "--network", "none", "-v", name+":/data:ro", cfg.SnapshotHelperImage, "test", "-f", "/data/.zelodroid-template-ready")
			return err
		}
	}
	if storage.Image != cfg.RedroidImage {
		return fmt.Errorf("data template is incompatible with selected image")
	}
	if err = ValidateDataTemplate(cfg.DataTemplate, cfg.DataTemplateSHA256); err != nil {
		return err
	}
	path, err := filepath.Abs(cfg.DataTemplate)
	if err != nil {
		return err
	}
	if _, err = runCommand(ctx, cfg.DockerBinary, "volume", "create", "--label", dataTemplateLabel+"="+cfg.DataTemplateSHA256, storage.Volume); err != nil {
		return err
	}
	_, err = runCommand(ctx, cfg.DockerBinary, "run", "--rm", "--network", "none", "-v", storage.Volume+":/data", "-v", path+":/template.tar:ro", cfg.SnapshotHelperImage, "sh", "-ec", "tar --numeric-owner --acls --xattrs -C /data -xpf /template.tar && touch /data/.zelodroid-template-ready")
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = runCommand(cleanup, cfg.DockerBinary, "volume", "rm", storage.Volume)
		return err
	}
	return nil
}
