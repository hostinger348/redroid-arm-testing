package httpapi

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/zelodroid/control-plane/internal/httpx"
)

type catalogEntry struct {
	ID              string `json:"app_id"`
	Name            string `json:"display_name"`
	Category        string `json:"category"`
	PackageName     string `json:"package_name,omitempty"`
	Version         string `json:"version,omitempty"`
	SignatureSHA256 string `json:"signature_sha256,omitempty"`
	FileSHA256      string `json:"file_sha256,omitempty"`
	Available       bool   `json:"available"`
	file            string
}

//go:embed catalog_manifest.json
var catalogManifest []byte

type approvedAPK struct {
	PackageName     string `json:"package_name"`
	Version         string `json:"version"`
	SignatureSHA256 string `json:"signature_sha256"`
	FileSHA256      string `json:"file_sha256"`
	File            string `json:"file"`
}

func readCatalog() ([]catalogEntry, error) {
	manifest := os.Getenv("ZELODROID_CATALOG_MANIFEST")
	approved := map[string]approvedAPK{}
	if manifest != "" {
		raw, err := os.ReadFile(manifest)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &approved); err != nil {
			return nil, err
		}
	}
	var defaults struct {
		Version int            `json:"version"`
		Apps    []catalogEntry `json:"apps"`
	}
	if err := json.Unmarshal(catalogManifest, &defaults); err != nil {
		return nil, err
	}
	if defaults.Version != 1 || len(defaults.Apps) != 57 {
		return nil, fmt.Errorf("invalid embedded catalog manifest")
	}
	entries := defaults.Apps
	for i := range entries {
		entry := &entries[i]
		if asset, ok := approved[entry.ID]; ok {
			entry.PackageName = asset.PackageName
			entry.Version = asset.Version
			entry.SignatureSHA256 = strings.ToLower(asset.SignatureSHA256)
			entry.FileSHA256 = strings.ToLower(asset.FileSHA256)
			if !appPackagePattern.MatchString(asset.PackageName) || asset.Version == "" || !validCatalogHash(entry.FileSHA256) || !validCatalogHash(entry.SignatureSHA256) || asset.File == "" {
				return nil, fmt.Errorf("invalid pinned catalog asset %s", entry.ID)
			}
			entry.file = asset.File
			if !filepath.IsAbs(entry.file) {
				entry.file = filepath.Join(filepath.Dir(manifest), asset.File)
			}
			info, err := os.Stat(entry.file)
			entry.Available = err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= maxAPKBytes
		}
	}
	return entries, nil
}
func validCatalogHash(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size
}
func lookupCatalog(id string) (catalogEntry, error) {
	entries, err := readCatalog()
	if err != nil {
		return catalogEntry{}, err
	}
	for _, entry := range entries {
		if entry.ID == id {
			return entry, nil
		}
	}
	return catalogEntry{}, fmt.Errorf("catalog app not found")
}
func (entry catalogEntry) readAPK() ([]byte, error) {
	if !entry.Available {
		return nil, fmt.Errorf("catalog APK is not configured")
	}
	file, err := os.Open(entry.file)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxAPKBytes+1))
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(data)
	if len(data) > maxAPKBytes || hex.EncodeToString(digest[:]) != entry.FileSHA256 {
		return nil, fmt.Errorf("catalog APK checksum mismatch")
	}
	return data, nil
}
func (entry catalogEntry) verifyAPK(ctx context.Context) error {
	data, err := entry.readAPK()
	if err != nil {
		return err
	}
	metadata, err := inspectAPK(ctx, data)
	if err != nil {
		return err
	}
	if metadata.PackageName != entry.PackageName || metadata.Version != entry.Version || metadata.SignatureSHA256 != entry.SignatureSHA256 {
		return fmt.Errorf("catalog APK manifest or signer differs from approved metadata")
	}
	return nil
}
func (a *API) listCatalogApps(w http.ResponseWriter, r *http.Request) {
	entries, err := readCatalog()
	if err != nil {
		httpx.Fail(w, r, http.StatusServiceUnavailable, "catalog_unavailable", "The app catalog configuration is invalid.")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"apps": entries})
}
