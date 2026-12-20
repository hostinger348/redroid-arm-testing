package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"
)

// mccCountry maps the MCCs used by the current profiles; an unknown MCC is
// skipped rather than guessed, so MVNO and territory codes never fail open.
var mccCountry = map[string]string{
	"234": "GB", "235": "GB",
	"262": "DE",
	"302": "CA",
	"310": "US", "311": "US", "312": "US", "313": "US", "314": "US", "315": "US", "316": "US",
	"404": "IN", "405": "IN", "406": "IN",
	"410": "PK",
	"440": "JP", "441": "JP",
	"505": "AU",
}

// identitySchemaID is the in-repo identity schema. The file is the contract from
// ZeloDroid_Fleet_Engineering_Addendum.md Part 4.2; cross-field rules that JSON
// Schema cannot express live in validateIdentityRules.
const identitySchemaID = "https://zelodroid.local/schemas/device-profile.json"

// IdentityError is one validation failure with a stable field path.
type IdentityError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e IdentityError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return e.Field + ": " + e.Message
}

// IdentityErrors is the complete validation result for one profile.
type IdentityErrors []IdentityError

func (e IdentityErrors) Error() string {
	if len(e) == 0 {
		return ""
	}
	parts := make([]string, 0, len(e))
	for _, item := range e {
		parts = append(parts, item.Error())
	}
	return strings.Join(parts, "; ")
}

// LoadIdentity reads a JSON or YAML identity document into the generic shape
// the JSON Schema validator expects.
func LoadIdentity(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read identity: %w", err)
	}
	var value map[string]any
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("identity file is empty")
	}
	if trimmed[0] == '{' {
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return nil, fmt.Errorf("decode identity JSON: %w", err)
		}
	} else {
		if err := yaml.Unmarshal(trimmed, &value); err != nil {
			return nil, fmt.Errorf("decode identity YAML: %w", err)
		}
	}
	return normalizeIdentity(value), nil
}

// CompileIdentitySchema loads the JSON Schema once so callers can validate many
// profiles without recompiling.
func CompileIdentitySchema(path string) (*jsonschema.Schema, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open identity schema: %w", err)
	}
	defer file.Close()

	document, err := jsonschema.UnmarshalJSON(file)
	if err != nil {
		return nil, fmt.Errorf("decode identity schema: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(identitySchemaID, document); err != nil {
		return nil, fmt.Errorf("register identity schema: %w", err)
	}
	schema, err := compiler.Compile(identitySchemaID)
	if err != nil {
		return nil, fmt.Errorf("compile identity schema: %w", err)
	}
	return schema, nil
}

// ValidateIdentityFile is the convenience path used by the CLI and tests.
func ValidateIdentityFile(profilePath, schemaPath string) IdentityErrors {
	document, err := LoadIdentity(profilePath)
	if err != nil {
		return IdentityErrors{{Message: err.Error()}}
	}
	schema, err := CompileIdentitySchema(schemaPath)
	if err != nil {
		return IdentityErrors{{Message: err.Error()}}
	}
	return ValidateIdentity(document, schema)
}

// ValidateIdentity runs the JSON Schema pass and then the cross-field rules.
func ValidateIdentity(document map[string]any, schema *jsonschema.Schema) IdentityErrors {
	var failures IdentityErrors
	if err := schema.Validate(document); err != nil {
		if validation, ok := err.(*jsonschema.ValidationError); ok {
			output := validation.BasicOutput()
			for _, unit := range output.Errors {
				if unit.Error == nil {
					continue
				}
				failures = append(failures, IdentityError{
					Field:   strings.TrimPrefix(unit.InstanceLocation, "/"),
					Message: unit.Error.String(),
				})
			}
			if len(output.Errors) == 0 && output.Error != nil {
				failures = append(failures, IdentityError{
					Field:   strings.TrimPrefix(output.InstanceLocation, "/"),
					Message: output.Error.String(),
				})
			}
			if len(failures) == 0 {
				failures = append(failures, IdentityError{Message: validation.Error()})
			}
		} else {
			failures = append(failures, IdentityError{Message: err.Error()})
		}
	}
	failures = append(failures, validateIdentityRules(document)...)
	return failures
}

func normalizeIdentity(value map[string]any) map[string]any {
	normalized, _ := normalizeValue(value).(map[string]any)
	if wrapped, ok := normalized["profile"].(map[string]any); ok {
		return wrapped
	}
	return normalized
}

func normalizeValue(value any) any {
	switch typed := value.(type) {
	case map[any]any:
		converted := make(map[string]any, len(typed))
		for key, item := range typed {
			converted[fmt.Sprint(key)] = normalizeValue(item)
		}
		return converted
	case map[string]any:
		converted := make(map[string]any, len(typed))
		for key, item := range typed {
			converted[key] = normalizeValue(item)
		}
		return converted
	case []any:
		converted := make([]any, len(typed))
		for index, item := range typed {
			converted[index] = normalizeValue(item)
		}
		return converted
	default:
		return value
	}
}

var fingerprintPattern = regexp.MustCompile(`^([a-zA-Z0-9_-]+)/([a-zA-Z0-9_-]+)/([a-zA-Z0-9_-]+):([0-9]+(?:\.[0-9]+)*)/([a-zA-Z0-9._-]+)/([0-9]+):([a-z]+)/([a-z-]+)$`)

func validateIdentityRules(document map[string]any) IdentityErrors {
	var failures IdentityErrors
	add := func(field, message string) {
		failures = append(failures, IdentityError{Field: field, Message: message})
	}

	device := objectAt(document, "device")
	secure := objectAt(document, "secure")
	telephony := objectAt(document, "telephony")
	network := objectAt(document, "network")
	display := objectAt(document, "display")
	security := objectAt(document, "security")
	locale := objectAt(document, "locale")

	androidVersion := intAt(document, "android_version")

	fingerprint := stringAt(device, "build_fingerprint")
	if fingerprint != "" {
		lower := strings.ToLower(fingerprint)
		for _, banned := range []string{"generic", "sdk_gphone", "emulator", "test-keys"} {
			if strings.Contains(lower, banned) {
				add("device.build_fingerprint", "fingerprint contains banned marker "+banned)
			}
		}
		match := fingerprintPattern.FindStringSubmatch(fingerprint)
		if match == nil {
			add("device.build_fingerprint", "does not match the Android fingerprint grammar")
		} else {
			brand, product, deviceName, sdk := match[1], match[2], match[3], match[4]
			if brand != stringAt(device, "brand") {
				add("device.build_fingerprint", "brand segment does not match device.brand")
			}
			if product != stringAt(device, "product") {
				add("device.build_fingerprint", "product segment does not match device.product")
			}
			if deviceName != stringAt(device, "device_codename") {
				add("device.build_fingerprint", "device segment does not match device.device_codename")
			}
			if androidVersion > 0 && sdk != strconv.Itoa(androidVersion) {
				add("device.build_fingerprint", "SDK segment does not match android_version")
			}
		}
	}

	if buildType := stringAt(device, "build_type"); buildType != "user" {
		add("device.build_type", "production profiles require build_type=user")
	}
	if tags := stringAt(device, "build_tags"); !strings.Contains(tags, "release-keys") {
		add("device.build_tags", "production profiles require release-keys")
	}

	if imei := stringAt(telephony, "imei"); imei != "" && !luhnValid(imei) {
		add("telephony.imei", "IMEI fails the Luhn check")
	}

	for _, field := range []struct {
		object map[string]any
		key    string
		path   string
	}{
		{network, "wifi_mac_persistent", "network.wifi_mac_persistent"},
		{network, "bluetooth_mac", "network.bluetooth_mac"},
		{secure, "bluetooth_address", "secure.bluetooth_address"},
	} {
		if mac := stringAt(field.object, field.key); mac != "" {
			if err := validateLocallyAdministeredMAC(mac); err != nil {
				add(field.path, err.Error())
			}
		}
	}

	width := intAt(display, "width_px")
	height := intAt(display, "height_px")
	inches := floatAt(display, "physical_size_inches")
	density := intAt(display, "density_dpi")
	if width > 0 && height > 0 && inches > 0 && density > 0 {
		ppi := math.Sqrt(float64(width*width+height*height)) / inches
		if math.Abs(ppi-float64(density)) > 90 {
			add("display.density_dpi", fmt.Sprintf("density %d is inconsistent with %.1f\" %dx%d (%.0f ppi)", density, inches, width, height, ppi))
		}
	}

	if androidVersion > 0 && androidVersion < 13 {
		if root := stringAt(security, "root_status"); root == "unrooted" {
			// Redroid always runs with root available to the host, but the guest
			// can still present an unrooted surface through Magisk hiding.
			_ = root
		}
	}

	if region := stringAt(locale, "region"); region != "" && len(region) != 2 {
		add("locale.region", "must be a two-letter region code")
	}
	if timezone := stringAt(locale, "timezone"); timezone != "" && !strings.Contains(timezone, "/") {
		add("locale.timezone", "must be an IANA timezone such as America/Los_Angeles")
	}

	// Cross-field geography: the profile must describe one place. The proxy
	// country, the reported location, the locale region and the carrier MCC are
	// what an SDK compares against the egress IP, so a mismatch here is the
	// cheapest way to get flagged even when every other layer is correct.
	location := objectAt(document, "location")
	proxy := objectAt(network, "proxy")
	region := stringAt(locale, "region")
	locationCountry := stringAt(location, "country_code")
	proxyCountry := stringAt(proxy, "country_code")
	if locationCountry != "" && region != "" && locationCountry != region {
		add("location.country_code", "must match locale.region")
	}
	if proxyCountry != "" && region != "" && proxyCountry != region {
		add("network.proxy.country_code", "must match locale.region")
	}
	if proxyCountry != "" && locationCountry != "" && proxyCountry != locationCountry {
		add("network.proxy.country_code", "must match location.country_code")
	}
	if mcc := stringAt(telephony, "carrier_mcc"); mcc != "" {
		if country, known := mccCountry[mcc]; known && region != "" && country != region {
			add("telephony.carrier_mcc", "carrier MCC belongs to "+country+", not "+region)
		}
	}
	timezone := stringAt(locale, "timezone")
	if timezone != "" {
		zone, err := time.LoadLocation(timezone)
		if err != nil {
			add("locale.timezone", "is not a loadable IANA timezone")
		} else {
			longitude := floatAt(location, "longitude")
			if longitude != 0 {
				_, offset := time.Now().In(zone).Zone()
				actual := float64(offset) / 3600
				expected := longitude / 15
				if math.Abs(actual-expected) > 4 {
					add("locale.timezone", fmt.Sprintf(
						"offset %.1fh is inconsistent with longitude %.2f", actual, longitude))
				}
			}
		}
	}

	return failures
}

// RetryIdentityCompatible checks the stored profile before scheduling a new
// approved network assignment. Provider observations are checked separately.
func RetryIdentityCompatible(raw []byte, country string) bool {
	var document map[string]any
	if len(country) != 2 || json.Unmarshal(raw, &document) != nil {
		return false
	}
	locale := objectAt(document, "locale")
	location := objectAt(document, "location")
	proxy := objectAt(objectAt(document, "network"), "proxy")
	_, latitude := location["latitude"]
	_, longitude := location["longitude"]
	return latitude && longitude && stringAt(locale, "region") == country && stringAt(locale, "timezone") != "" && stringAt(location, "country_code") == country && stringAt(proxy, "country_code") == country && len(validateIdentityRules(document)) == 0
}

func validateLocallyAdministeredMAC(value string) error {
	parts := strings.Split(value, ":")
	if len(parts) != 6 {
		return fmt.Errorf("must contain six colon-separated octets")
	}
	first, err := strconv.ParseUint(parts[0], 16, 8)
	if err != nil {
		return fmt.Errorf("first octet is not hexadecimal")
	}
	if first&0x01 != 0 {
		return fmt.Errorf("multicast bit must be 0")
	}
	if first&0x02 == 0 {
		return fmt.Errorf("locally-administered bit must be 1")
	}
	return nil
}

func luhnValid(digits string) bool {
	if len(digits) != 15 {
		return false
	}
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		ch := digits[i]
		if ch < '0' || ch > '9' {
			return false
		}
		n := int(ch - '0')
		if double {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
		double = !double
	}
	return sum%10 == 0
}

func objectAt(document map[string]any, key string) map[string]any {
	if value, ok := document[key].(map[string]any); ok {
		return value
	}
	return map[string]any{}
}

func stringAt(document map[string]any, key string) string {
	if value, ok := document[key].(string); ok {
		return value
	}
	return ""
}

func intAt(document map[string]any, key string) int {
	switch value := document[key].(type) {
	case int:
		return value
	case int32:
		return int(value)
	case int64:
		return int(value)
	case uint64:
		return int(value)
	case float64:
		return int(value)
	case json.Number:
		n, _ := value.Int64()
		return int(n)
	}
	return 0
}

func floatAt(document map[string]any, key string) float64 {
	switch value := document[key].(type) {
	case float64:
		return value
	case int:
		return float64(value)
	case json.Number:
		n, _ := value.Float64()
		return n
	}
	return 0
}
