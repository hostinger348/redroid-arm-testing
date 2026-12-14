package license

import (
	"encoding/json"
	"fmt"
)

const (
	ProductClient = "zelodroid-client"
	ProductAdmin  = "zelodroid-admin"
)

// validateLimits uses the same keys and inclusive ranges as the Phase 1 portal.
func validateLimits(product string, raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if len(raw) > 1024 || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return fmt.Errorf("%w: limits must be an object of at most 1024 bytes", ErrInvalidInput)
	}
	type numericLimit struct {
		name     string
		min, max int
	}
	var numbers []numericLimit
	var flags []string
	switch product {
	case ProductClient:
		numbers = []numericLimit{{"maxProfiles", 1, 10000}, {"privateWorkerLimit", 0, 1000}, {"githubMinutes", 0, 10000000}}
	case ProductAdmin:
		numbers = []numericLimit{{"allowedServerCount", 0, 1000}, {"allowedWorkerCount", 0, 1000}}
		flags = []string{"policyManagement", "backupRestore", "githubProvider"}
	default:
		return fmt.Errorf("%w: unsupported product", ErrInvalidInput)
	}
	if len(fields) != len(numbers)+len(flags) {
		return fmt.Errorf("%w: provide exactly the limit fields for the selected product", ErrInvalidInput)
	}
	for _, limit := range numbers {
		var value *int
		if json.Unmarshal(fields[limit.name], &value) != nil || value == nil || *value < limit.min || *value > limit.max {
			return fmt.Errorf("%w: %s must be an integer between %d and %d", ErrInvalidInput, limit.name, limit.min, limit.max)
		}
	}
	for _, flag := range flags {
		var value *bool
		if json.Unmarshal(fields[flag], &value) != nil || value == nil {
			return fmt.Errorf("%w: %s must be a boolean", ErrInvalidInput, flag)
		}
	}
	return nil
}
