package httpapi

import (
	"context"
	"crypto/sha256"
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

// These are the 57 catalog titles from the Apps and Automation Addendum. A
// deployment owner supplies independently approved and pinned APK metadata.
var catalogGroups = []struct {
	Category string
	Names    []string
}{
	{"social_messaging", []string{"Facebook", "Facebook Messenger", "Instagram", "WhatsApp", "Telegram", "Snapchat", "Twitter / X", "Threads", "Signal", "Discord", "Reddit", "LinkedIn", "Pinterest", "WeChat", "Line", "Viber", "Skype", "Tinder", "Bumble"}},
	{"content_entertainment", []string{"YouTube", "YouTube Studio", "TikTok", "Netflix", "Spotify", "SoundCloud", "Twitch", "Vimeo", "Deezer", "Amazon Prime Video", "Disney+", "Hulu"}},
	{"business_commerce", []string{"Shopify", "Amazon Seller", "eBay", "Etsy Seller", "AliExpress Seller", "Wish", "Walmart Seller", "Facebook Business Suite", "LinkedIn Sales Navigator"}},
	{"productivity_utilities", []string{"Gmail", "Google Calendar", "Google Drive", "Google Maps", "Google Photos", "Google Play Services", "Google Play Store", "Microsoft Outlook", "Notion", "Slack", "Trello", "Asana", "Zoom", "Google Authenticator"}},
	{"payment_wallet", []string{"Google Wallet", "PayPal", "Stripe Dashboard"}},
}

type approvedAPK struct {
	PackageName     string `json:"package_name"`
	Version         string `json:"version"`
	SignatureSHA256 string `json:"signature_sha256"`
	FileSHA256      string `json:"file_sha256"`
	File            string `json:"file"`
}

func catalogID(name string) string {
	return strings.Trim(strings.NewReplacer(" / ", "-", " ", "-", "+", "-plus").Replace(strings.ToLower(name)), "-")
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
	entries := make([]catalogEntry, 0, 57)
	for _, group := range catalogGroups {
		for _, name := range group.Names {
			entry := catalogEntry{ID: catalogID(name), Name: name, Category: group.Category}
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
			entries = append(entries, entry)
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
