package httpapi

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

const maxAPKBytes = 100 << 20

type apkMetadata struct {
	PackageName     string
	DisplayName     string
	Version         string
	MinAndroid      int
	SignatureSHA256 string
}

var (
	badgingPackage    = regexp.MustCompile(`(?m)^package: name='([^']+)' versionCode='[^']+' versionName='([^']*)'`)
	badgingSDK        = regexp.MustCompile(`(?m)^sdkVersion:'([0-9]+)'`)
	badgingLabel      = regexp.MustCompile(`(?m)^application-label:'([^']*)'`)
	certificateDigest = regexp.MustCompile(`(?m)^Signer #[0-9]+ certificate SHA-256 digest: ([0-9a-fA-F]{64})\s*$`)
)

// inspectAPK uses Android build tools to read the manifest and cryptographically
// verify the existing APK signature. The original bytes are kept intact.
func inspectAPK(ctx context.Context, data []byte) (apkMetadata, error) {
	var metadata apkMetadata
	file, err := os.CreateTemp("", "zelodroid-upload-*.apk")
	if err != nil {
		return metadata, err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	closeErr := file.Close()
	if err != nil {
		return metadata, err
	}
	if closeErr != nil {
		return metadata, closeErr
	}
	out, err := exec.CommandContext(ctx, "aapt", "dump", "badging", file.Name()).Output()
	if err != nil {
		return metadata, fmt.Errorf("APK manifest could not be read: %w", err)
	}
	match := badgingPackage.FindStringSubmatch(string(out))
	if len(match) != 3 || !appPackagePattern.MatchString(match[1]) || match[2] == "" {
		return metadata, fmt.Errorf("APK manifest lacks valid package or version")
	}
	metadata.PackageName, metadata.Version = match[1], match[2]
	metadata.DisplayName = metadata.PackageName
	if label := badgingLabel.FindStringSubmatch(string(out)); len(label) == 2 && label[1] != "" {
		metadata.DisplayName = label[1]
	}
	if min := badgingSDK.FindStringSubmatch(string(out)); len(min) == 2 {
		metadata.MinAndroid, _ = strconv.Atoi(min[1])
	}
	if metadata.MinAndroid < 1 {
		return metadata, fmt.Errorf("APK manifest lacks a numeric minimum SDK")
	}
	signature, err := verifySignerFile(ctx, file.Name())
	if err != nil {
		return metadata, err
	}
	metadata.SignatureSHA256 = signature
	return metadata, nil
}

// verifySignerFile cryptographically verifies an APK on disk and returns its
// single signer certificate SHA-256.
func verifySignerFile(ctx context.Context, path string) (string, error) {
	verified, err := exec.CommandContext(ctx, "apksigner", "verify", "--print-certs", path).Output()
	if err != nil {
		return "", fmt.Errorf("APK signature verification failed: %w", err)
	}
	signers := certificateDigest.FindAllStringSubmatch(string(verified), -1)
	if len(signers) != 1 {
		return "", fmt.Errorf("APK must have one verified signer")
	}
	return strings.ToLower(signers[0][1]), nil
}

// verifySigner verifies split APK bytes that carry no full manifest badging.
func verifySigner(ctx context.Context, data []byte) (string, error) {
	file, err := os.CreateTemp("", "zelodroid-signer-*.apk")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	closeErr := file.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	return verifySignerFile(ctx, file.Name())
}
