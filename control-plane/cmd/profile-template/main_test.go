package main

import (
	"path/filepath"
	"testing"
)

func emptyDocument() map[string]any {
	return map[string]any{
		"device":      map[string]any{},
		"secure":      map[string]any{},
		"telephony":   map[string]any{},
		"network":     map[string]any{},
		"sensors":     map[string]any{},
		"advertising": map[string]any{},
	}
}

func TestSeedIsDeterministic(t *testing.T) {
	first := emptyDocument()
	second := emptyDocument()
	applySeed(first, "run-1")
	applySeed(second, "run-1")

	for _, field := range []struct {
		section string
		key     string
	}{
		{"device", "serialno"},
		{"telephony", "imei"},
		{"telephony", "meid"},
		{"secure", "android_id"},
		{"secure", "bluetooth_address"},
		{"network", "wifi_mac_persistent"},
		{"network", "bluetooth_mac"},
		{"sensors", "noise_seed"},
		{"advertising", "gaid"},
	} {
		if a, b := stringAt(first, field.section, field.key), stringAt(second, field.section, field.key); a != b {
			t.Fatalf("%s.%s changed for one seed: %q != %q", field.section, field.key, a, b)
		}
	}
}

func TestDifferentSeedsDiffer(t *testing.T) {
	first := emptyDocument()
	second := emptyDocument()
	applySeed(first, "run-1")
	applySeed(second, "run-2")

	for _, field := range []struct {
		section string
		key     string
	}{
		{"device", "serialno"},
		{"telephony", "imei"},
		{"telephony", "meid"},
		{"secure", "android_id"},
		{"network", "wifi_mac_persistent"},
		{"network", "bluetooth_mac"},
		{"sensors", "noise_seed"},
		{"advertising", "gaid"},
	} {
		if a, b := stringAt(first, field.section, field.key), stringAt(second, field.section, field.key); a == b {
			t.Fatalf("%s.%s is shared by two seeds: %q", field.section, field.key, a)
		}
	}
}

func TestIMEIPassesLuhn(t *testing.T) {
	for _, seed := range []string{"run-1", "run-2", "run-3"} {
		document := emptyDocument()
		applySeed(document, seed)
		imei := stringAt(document, "telephony", "imei")
		if len(imei) != 15 {
			t.Fatalf("imei %q has length %d", imei, len(imei))
		}
		sum := 0
		double := false
		for index := len(imei) - 1; index >= 0; index-- {
			digit := int(imei[index] - '0')
			if double {
				digit *= 2
				if digit > 9 {
					digit -= 9
				}
			}
			sum += digit
			double = !double
		}
		if sum%10 != 0 {
			t.Fatalf("imei %q fails the Luhn check", imei)
		}
	}
}

func TestBluetoothAddressMatchesMac(t *testing.T) {
	document := emptyDocument()
	applySeed(document, "run-1")
	if address, mac := stringAt(document, "secure", "bluetooth_address"), stringAt(document, "network", "bluetooth_mac"); address != mac {
		t.Fatalf("bluetooth_address %q != bluetooth_mac %q", address, mac)
	}
}

func TestRegistryRejectsDuplicateValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.jsonl")

	first := emptyDocument()
	applySeed(first, "seed-a")
	if err := register(path, "seed-a", first); err != nil {
		t.Fatalf("register seed-a: %v", err)
	}

	second := emptyDocument()
	applySeed(second, "seed-b")
	second["device"].(map[string]any)["serialno"] = stringAt(first, "device", "serialno")
	if err := register(path, "seed-b", second); err == nil {
		t.Fatal("a duplicated serialno was accepted")
	}
}

func TestRegistryIsIdempotentForOneSeed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.jsonl")

	document := emptyDocument()
	applySeed(document, "seed-a")
	if err := register(path, "seed-a", document); err != nil {
		t.Fatalf("first register: %v", err)
	}
	if err := register(path, "seed-a", document); err != nil {
		t.Fatalf("a repeat allocation for one seed must be accepted: %v", err)
	}
}