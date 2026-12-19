// Command profile-template materialises a device identity profile from a
// checked-in template. Per-device values (serial, IMEI, MEID, Android ID, MACs,
// GAID, sensor seed) are derived deterministically from -seed so a test profile
// can be reproduced exactly. With -registry, a value that another seed already
// owns is rejected, which is what keeps instances from sharing an identity.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zelodroid/control-plane/internal/profile"
	"go.yaml.in/yaml/v3"
)

// imeiTAC keeps the first eight digits plausible for the profile model; only
// the serial part and the Luhn digit change per seed.
const imeiTAC = "35693803"

type registryRow struct {
	Seed      string `json:"seed"`
	Serialno  string `json:"serialno"`
	IMEI      string `json:"imei"`
	MEID      string `json:"meid"`
	AndroidID string `json:"android_id"`
	GAID      string `json:"gaid"`
	WiFiMAC   string `json:"wifi_mac"`
	Bluetooth string `json:"bluetooth_mac"`
}

func main() {
	var (
		templatePath = flag.String("template", "", "path to a template profile (json or yaml)")
		model        = flag.String("model", "", "template name under infra/profiles (for example pixel7-a14)")
		seed         = flag.String("seed", "", "deterministic seed; empty keeps the template values")
		registryPath = flag.String("registry", "", "JSONL registry that rejects a value another seed already owns")
		outputPath   = flag.String("out", "", "output file (default stdout)")
		format       = flag.String("format", "json", "json or yaml")
	)
	flag.Parse()

	path := *templatePath
	if path == "" && *model != "" {
		path = filepath.Join("..", "..", "infra", "profiles", *model, "profile.json")
	}
	if path == "" {
		fmt.Fprintln(os.Stderr, "usage: profile-template -template FILE|-model NAME [-seed S] [-registry FILE] [-out FILE] [-format json|yaml]")
		os.Exit(2)
	}
	if *registryPath != "" && *seed == "" {
		fmt.Fprintln(os.Stderr, "-registry needs -seed")
		os.Exit(2)
	}

	document, err := profile.LoadIdentity(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *seed != "" {
		applySeed(document, *seed)
		if *registryPath != "" {
			if err := register(*registryPath, *seed, document); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
	}

	var encoded []byte
	switch strings.ToLower(*format) {
	case "json":
		encoded, err = json.MarshalIndent(document, "", "  ")
	case "yaml", "yml":
		encoded, err = yaml.Marshal(document)
	default:
		fmt.Fprintf(os.Stderr, "unknown format %q (use json or yaml)\n", *format)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	encoded = append(encoded, '\n')

	if *outputPath == "" {
		os.Stdout.Write(encoded)
		return
	}
	if err := os.MkdirAll(filepath.Dir(*outputPath), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outputPath, encoded, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "wrote %s\n", *outputPath)
}

func applySeed(document map[string]any, seed string) {
	device := ensureObject(document, "device")
	secure := ensureObject(document, "secure")
	telephony := ensureObject(document, "telephony")
	network := ensureObject(document, "network")
	sensors := ensureObject(document, "sensors")
	advertising := ensureObject(document, "advertising")

	device["serialno"] = deriveAlphanumeric(seed, "serialno", 12)
	telephony["imei"] = deriveIMEI(seed)
	telephony["meid"] = strings.ToUpper(deriveHex(seed, "meid", 14))
	secure["android_id"] = deriveHex(seed, "android_id", 16)
	network["wifi_mac_persistent"] = deriveMAC(seed, "wifi_mac_persistent")
	network["bluetooth_mac"] = deriveMAC(seed, "bluetooth_mac")
	// A real phone reports the same address through Settings.Secure and the
	// network block, so both keys share one derivation.
	secure["bluetooth_address"] = deriveMAC(seed, "bluetooth_mac")
	sensors["noise_seed"] = deriveHex(seed, "noise_seed", 16)
	advertising["gaid"] = deriveUUIDv4(seed)
}

func ensureObject(document map[string]any, key string) map[string]any {
	if value, ok := document[key].(map[string]any); ok {
		return value
	}
	value := map[string]any{}
	document[key] = value
	return value
}

func digest(seed, field string) []byte {
	sum := sha256.Sum256([]byte(seed + ":" + field))
	return sum[:]
}

func deriveAlphanumeric(seed, field string, length int) string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ0123456789"
	raw := digest(seed, field)
	out := make([]byte, length)
	for index := range out {
		out[index] = alphabet[int(raw[index])%len(alphabet)]
	}
	return string(out)
}

func deriveHex(seed, field string, length int) string {
	raw := digest(seed, field)
	encoded := hex.EncodeToString(raw)
	return encoded[:length]
}

func deriveMAC(seed, field string) string {
	raw := digest(seed, field)
	// Bit 1 (locally administered) set, bit 0 (unicast) clear.
	first := byte(0x02) | (raw[0] & 0xFC)
	return fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X", first, raw[1], raw[2], raw[3], raw[4], raw[5])
}

func deriveIMEI(seed string) string {
	raw := digest(seed, "imei")
	digits := make([]byte, 15)
	copy(digits, imeiTAC)
	for index := len(imeiTAC); index < 14; index++ {
		digits[index] = '0' + raw[index]%10
	}
	// Luhn check digit: double every second digit from the right of the
	// 14-digit payload, then choose the digit that makes the sum mod 10 zero.
	sum := 0
	double := true
	for index := 13; index >= 0; index-- {
		value := int(digits[index] - '0')
		if double {
			value *= 2
			if value > 9 {
				value -= 9
			}
		}
		sum += value
		double = !double
	}
	digits[14] = '0' + byte((10-sum%10)%10)
	return string(digits)
}

func deriveUUIDv4(seed string) string {
	raw := digest(seed, "gaid")
	raw[6] = (raw[6] & 0x0F) | 0x40
	raw[8] = (raw[8] & 0x3F) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}

func stringAt(document map[string]any, section, key string) string {
	object, ok := document[section].(map[string]any)
	if !ok {
		return ""
	}
	value, ok := object[key].(string)
	if !ok {
		return ""
	}
	return value
}

func register(path, seed string, document map[string]any) error {
	row := registryRow{
		Seed:      seed,
		Serialno:  stringAt(document, "device", "serialno"),
		IMEI:      stringAt(document, "telephony", "imei"),
		MEID:      stringAt(document, "telephony", "meid"),
		AndroidID: stringAt(document, "secure", "android_id"),
		GAID:      stringAt(document, "advertising", "gaid"),
		WiFiMAC:   stringAt(document, "network", "wifi_mac_persistent"),
		Bluetooth: stringAt(document, "network", "bluetooth_mac"),
	}
	rows, err := readRegistry(path)
	if err != nil {
		return err
	}
	fields := []struct{ name, value string }{
		{"serialno", row.Serialno},
		{"imei", row.IMEI},
		{"meid", row.MEID},
		{"android_id", row.AndroidID},
		{"gaid", row.GAID},
		{"wifi_mac", row.WiFiMAC},
		{"bluetooth_mac", row.Bluetooth},
	}
	for _, existing := range rows {
		if existing.Seed == seed {
			// Idempotent: the same seed must reproduce the same identity.
			for _, field := range fields {
				if valueOf(existing, field.name) != field.value {
					return fmt.Errorf("seed %q already owns a different %s", seed, field.name)
				}
			}
			return nil
		}
		for _, field := range fields {
			if field.value == "" {
				continue
			}
			if valueOf(existing, field.name) == field.value {
				return fmt.Errorf("duplicate %s %q is already owned by seed %q", field.name, field.value, existing.Seed)
			}
		}
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := file.Write(append(encoded, '\n')); err != nil {
		return err
	}
	return nil
}

func readRegistry(path string) ([]registryRow, error) {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var rows []registryRow
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var row registryRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("registry line %q: %w", line, err)
		}
		rows = append(rows, row)
	}
	return rows, scanner.Err()
}

func valueOf(row registryRow, field string) string {
	switch field {
	case "serialno":
		return row.Serialno
	case "imei":
		return row.IMEI
	case "meid":
		return row.MEID
	case "android_id":
		return row.AndroidID
	case "gaid":
		return row.GAID
	case "wifi_mac":
		return row.WiFiMAC
	case "bluetooth_mac":
		return row.Bluetooth
	}
	return ""
}
