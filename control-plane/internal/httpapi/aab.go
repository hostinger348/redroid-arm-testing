package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

var errAABNotConfigured = errors.New("AAB conversion is not configured")

// convertAAB turns an uploaded Android App Bundle into a universal APK with
// bundletool, signed by the deployment keystore (Addendum Part 2.2). The
// converted APK then follows the same metadata and signature verification as
// a direct APK upload.
func convertAAB(ctx context.Context, data []byte) ([]byte, error) {
	jar := os.Getenv("ZELODROID_BUNDLETOOL_JAR")
	keystore := os.Getenv("ZELODROID_AAB_KEYSTORE")
	storePass := os.Getenv("ZELODROID_AAB_KEYSTORE_PASSWORD")
	alias := os.Getenv("ZELODROID_AAB_KEY_ALIAS")
	keyPass := os.Getenv("ZELODROID_AAB_KEY_PASSWORD")
	if keyPass == "" {
		keyPass = storePass
	}
	if jar == "" || keystore == "" || storePass == "" || alias == "" {
		return nil, errAABNotConfigured
	}
	if _, err := exec.LookPath("java"); err != nil {
		return nil, errAABNotConfigured
	}
	if info, err := os.Stat(jar); err != nil || info.IsDir() {
		return nil, errAABNotConfigured
	}
	if info, err := os.Stat(keystore); err != nil || info.IsDir() {
		return nil, errAABNotConfigured
	}
	dir, err := os.MkdirTemp("", "zelodroid-aab-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	bundle := dir + string(os.PathSeparator) + "bundle.aab"
	apks := dir + string(os.PathSeparator) + "universal.apks"
	if err := os.WriteFile(bundle, data, 0600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	args := []string{"-jar", jar, "build-apks",
		"--bundle=" + bundle, "--output=" + apks, "--mode=universal",
		"--ks=" + keystore, "--ks-pass=pass:" + storePass,
		"--ks-key-alias=" + alias, "--key-pass=pass:" + keyPass}
	// Older bundletool releases embed an x86-64 Linux aapt2 executable. Allow
	// deployments on ARM64 to supply the matching native build explicitly.
	if configured := os.Getenv("ZELODROID_AAB_AAPT2"); configured != "" {
		aapt2, err := exec.LookPath(configured)
		if err != nil {
			return nil, fmt.Errorf("%w: configured aapt2 is unavailable", errAABNotConfigured)
		}
		args = append(args, "--aapt2="+aapt2)
	}
	cmd := exec.CommandContext(ctx, "java", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		detail = strings.ReplaceAll(detail, storePass, "[REDACTED]")
		detail = strings.ReplaceAll(detail, keyPass, "[REDACTED]")
		if len(detail) > 1200 {
			detail = detail[len(detail)-1200:]
		}
		return nil, fmt.Errorf("bundletool conversion failed: %s", detail)
	}
	reader, err := zip.OpenReader(apks)
	if err != nil {
		return nil, fmt.Errorf("bundletool output unreadable")
	}
	defer reader.Close()
	for _, item := range reader.File {
		if item.Name != "universal.apk" {
			continue
		}
		file, err := item.Open()
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(file, maxAPKBytes+1))
		file.Close()
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 || len(raw) > maxAPKBytes {
			return nil, fmt.Errorf("universal APK exceeds the upload limit")
		}
		return raw, nil
	}
	return nil, fmt.Errorf("bundletool produced no universal APK")
}
