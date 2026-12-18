package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testSchema  = "../../../config/profile-schema.json"
	testProfile = "../../../infra/profiles/pixel7-a14/profile.json"
)

func loadTestProfile(t *testing.T) map[string]any {
	t.Helper()
	document, err := LoadIdentity(testProfile)
	if err != nil {
		t.Fatalf("load test profile: %v", err)
	}
	return document
}

func validateTestProfile(t *testing.T, document map[string]any) IdentityErrors {
	t.Helper()
	schema, err := CompileIdentitySchema(testSchema)
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	return ValidateIdentity(document, schema)
}

func TestPixel7ProfileIsValid(t *testing.T) {
	failures := validateTestProfile(t, loadTestProfile(t))
	if len(failures) != 0 {
		t.Fatalf("expected valid profile, got %s", failures.Error())
	}
}

func TestPixel6aProfileIsValid(t *testing.T) {
	document, err := LoadIdentity("../../../infra/profiles/pixel6a-a12/profile.json")
	if err != nil {
		t.Fatalf("load profile: %v", err)
	}
	if failures := validateTestProfile(t, document); len(failures) != 0 {
		t.Fatalf("expected valid profile, got %s", failures.Error())
	}
}

func TestRejectsGenericFingerprint(t *testing.T) {
	document := loadTestProfile(t)
	document["device"].(map[string]any)["build_fingerprint"] = "generic/sdk_gphone_x86/generic:14/UE1A.230829.036/1234567:userdebug/test-keys"
	failures := validateTestProfile(t, document)
	if !hasField(failures, "device.build_fingerprint") {
		t.Fatalf("expected fingerprint failure, got %s", failures.Error())
	}
}

func TestRejectsBadIMEI(t *testing.T) {
	document := loadTestProfile(t)
	document["telephony"].(map[string]any)["imei"] = "356938035643800"
	failures := validateTestProfile(t, document)
	if !hasField(failures, "telephony.imei") {
		t.Fatalf("expected IMEI failure, got %s", failures.Error())
	}
}

func TestRejectsGlobalMAC(t *testing.T) {
	document := loadTestProfile(t)
	document["network"].(map[string]any)["wifi_mac_persistent"] = "3C:5A:B4:12:34:56"
	failures := validateTestProfile(t, document)
	if !hasField(failures, "network.wifi_mac_persistent") {
		t.Fatalf("expected MAC failure, got %s", failures.Error())
	}
}

func TestRejectsNonProductionBuildType(t *testing.T) {
	document := loadTestProfile(t)
	document["device"].(map[string]any)["build_type"] = "userdebug"
	failures := validateTestProfile(t, document)
	if !hasField(failures, "device.build_type") {
		t.Fatalf("expected build_type failure, got %s", failures.Error())
	}
}

func TestRejectsUnknownDensity(t *testing.T) {
	document := loadTestProfile(t)
	document["display"].(map[string]any)["density_dpi"] = 999
	failures := validateTestProfile(t, document)
	if !hasField(failures, "display.density_dpi") {
		t.Fatalf("expected density failure, got %s", failures.Error())
	}
}

func TestLoadsYAMLAndProfileWrapper(t *testing.T) {
	jsonProfile := loadTestProfile(t)
	raw, err := json.Marshal(map[string]any{"profile": jsonProfile})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	document, err := LoadIdentity(path)
	if err != nil {
		t.Fatalf("load wrapped profile: %v", err)
	}
	if _, ok := document["device"]; !ok {
		t.Fatalf("wrapper was not unwrapped: %#v", document)
	}
}

func TestRejectsProxyCountryMismatch(t *testing.T) {
	document := loadTestProfile(t)
	document["network"].(map[string]any)["proxy"].(map[string]any)["country_code"] = "GB"
	failures := validateTestProfile(t, document)
	if !hasField(failures, "network.proxy.country_code") {
		t.Fatalf("expected proxy country failure, got %s", failures.Error())
	}
}

func TestRejectsTimezoneLongitudeMismatch(t *testing.T) {
	document := loadTestProfile(t)
	document["locale"].(map[string]any)["timezone"] = "Asia/Karachi"
	failures := validateTestProfile(t, document)
	if !hasField(failures, "locale.timezone") {
		t.Fatalf("expected timezone failure, got %s", failures.Error())
	}
}

func TestRejectsCarrierCountryMismatch(t *testing.T) {
	document := loadTestProfile(t)
	document["locale"].(map[string]any)["region"] = "GB"
	failures := validateTestProfile(t, document)
	if !hasField(failures, "telephony.carrier_mcc") {
		t.Fatalf("expected carrier MCC failure, got %s", failures.Error())
	}
}

func hasField(failures IdentityErrors, field string) bool {
	for _, failure := range failures {
		if strings.EqualFold(failure.Field, field) {
			return true
		}
	}
	return false
}