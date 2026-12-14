// Command profile-template materialises a device identity profile from a
// checked-in template. Per-device values (serial, IMEI, Android ID, MACs, GAID,
// sensor seed) are derived deterministically from -seed so a test profile can
// be reproduced exactly.
package main

import (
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

func main() {
	var (
		templatePath = flag.String("template", "", "path to a template profile (json or yaml)")
		model        = flag.String("model", "", "template name under infra/profiles (for example pixel7-a14)")
		seed         = flag.String("seed", "", "deterministic seed; empty keeps the template values")
		outputPath   = flag.String("out", "", "output file (default stdout)")
		format       = flag.String("format", "json", "json or yaml")
	)
	flag.Parse()

	path := *templatePath
	if path == "" && *model != "" {
		path = filepath.Join("..", "..", "infra", "profiles", *model, "profile.json")
	}
	if path == "" {
		fmt.Fprintln(os.Stderr, "usage: profile-template -template FILE|-model NAME [-seed S] [-out FILE] [-format json|yaml]")
		os.Exit(2)
	}

	document, err := profile.LoadIdentity(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *seed != "" {
		applySeed(document, *seed)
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
	secure["android_id"] = deriveHex(seed, "android_id", 16)
	secure["bluetooth_address"] = deriveMAC(seed, "bluetooth_address")
	network["wifi_mac_persistent"] = deriveMAC(seed, "wifi_mac_persistent")
	network["bluetooth_mac"] = deriveMAC(seed, "bluetooth_mac")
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
	for index := 0; index < 14; index++ {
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