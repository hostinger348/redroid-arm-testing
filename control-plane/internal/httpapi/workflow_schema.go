package httpapi

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"
)

type workflowDefinition struct {
	Name            string         `json:"name" yaml:"name"`
	AppPackage      string         `json:"app_package,omitempty" yaml:"app_package,omitempty"`
	AppActivity     string         `json:"app_activity,omitempty" yaml:"app_activity,omitempty"`
	RequiresUnbound bool           `json:"requires_unbound,omitempty" yaml:"requires_unbound,omitempty"`
	Steps           []workflowStep `json:"steps" yaml:"steps"`
}

type workflowStep struct {
	Action     string `json:"action" yaml:"action"`
	X          int    `json:"x,omitempty" yaml:"x,omitempty"`
	Y          int    `json:"y,omitempty" yaml:"y,omitempty"`
	X2         int    `json:"x2,omitempty" yaml:"x2,omitempty"`
	Y2         int    `json:"y2,omitempty" yaml:"y2,omitempty"`
	DurationMS int    `json:"duration_ms,omitempty" yaml:"duration_ms,omitempty"`
	Locator    string `json:"locator,omitempty" yaml:"locator,omitempty"`
	Using      string `json:"using,omitempty" yaml:"using,omitempty"`
	Text       string `json:"text,omitempty" yaml:"text,omitempty"`
}

// scriptDefinition is a developer-supplied Python or JavaScript automation
// script (Addendum 11.1). It follows the same lease, parallel, evidence and
// retention rules as a YAML workflow.
type scriptDefinition struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	Language        string `json:"language"`
	Source          string `json:"source"`
	RequiresUnbound bool   `json:"requires_unbound,omitempty"`
}

func parseScript(name, language, source string, requiresUnbound bool) (scriptDefinition, error) {
	value := scriptDefinition{Name: name, Kind: "script", Language: language, Source: source, RequiresUnbound: requiresUnbound}
	if strings.TrimSpace(name) == "" || len(name) > 120 {
		return value, errors.New("script requires a name of 1-120 characters")
	}
	if language != "python" && language != "javascript" {
		return value, errors.New("script language must be python or javascript")
	}
	if len(source) == 0 || len(source) > 128<<10 {
		return value, errors.New("script source must be 1-128 KiB")
	}
	return value, nil
}

func parseWorkflow(raw string) (workflowDefinition, error) {
	var value workflowDefinition
	if len(raw) == 0 || len(raw) > 128<<10 {
		return value, errors.New("workflow YAML must be 1-128 KiB")
	}
	decoder := yaml.NewDecoder(strings.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&value); err != nil {
		return value, fmt.Errorf("invalid workflow YAML: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return value, errors.New("workflow must contain one YAML document")
	}
	if strings.TrimSpace(value.Name) == "" || len(value.Name) > 120 || len(value.Steps) == 0 || len(value.Steps) > 100 {
		return value, errors.New("workflow requires a name and 1-100 steps")
	}
	if value.AppPackage != "" && !appPackagePattern.MatchString(value.AppPackage) {
		return value, errors.New("invalid app package")
	}
	if (value.AppPackage == "") != (value.AppActivity == "") {
		return value, errors.New("provide both app_package and app_activity, or neither")
	}
	for i, step := range value.Steps {
		valid := false
		switch step.Action {
		case "tap":
			valid = step.X >= 0 && step.Y >= 0
		case "swipe":
			valid = step.X >= 0 && step.Y >= 0 && step.X2 >= 0 && step.Y2 >= 0 && step.DurationMS > 0 && step.DurationMS <= 10000
		case "wait":
			valid = step.DurationMS >= 0 && step.DurationMS <= 30000
		case "type", "assert":
			valid = (step.Using == "id" || step.Using == "accessibility id" || step.Using == "xpath") && step.Locator != "" && len(step.Locator) <= 1000 && len(step.Text) <= 4000
		}
		if !valid {
			return value, fmt.Errorf("invalid workflow step %d", i+1)
		}
	}
	return value, nil
}
