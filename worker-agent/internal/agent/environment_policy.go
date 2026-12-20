package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type workerEnvironmentPolicy struct {
	ID             string
	Image          string `json:"image_digest"`
	AndroidVersion int    `json:"android_version"`
	BrowserVersion string `json:"browser_version"`
	Environment    struct {
		GPUMode    string            `json:"gpu_mode"`
		Locale     string            `json:"locale"`
		Timezone   string            `json:"timezone"`
		Properties map[string]string `json:"properties"`
	} `json:"environment_config"`
	Network struct {
		Country string `json:"country_code"`
		DNSIP   string `json:"dns_ip"`
	} `json:"network_policy"`
}

var workerPolicyImage = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9./:_-]*@sha256:[a-f0-9]{64}$`)

func getWorkerPolicy(command Command) (workerEnvironmentPolicy, error) {
	var request struct {
		ID     string                  `json:"policy_id"`
		Policy workerEnvironmentPolicy `json:"environment_policy"`
	}
	if err := json.Unmarshal(command.Payload, &request); err != nil {
		return workerEnvironmentPolicy{}, err
	}
	if request.ID == "" {
		return workerEnvironmentPolicy{}, nil
	}
	if !profileIDPattern.MatchString(request.ID) || !workerPolicyImage.MatchString(request.Policy.Image) || request.Policy.AndroidVersion < 8 || request.Policy.AndroidVersion > 16 {
		return workerEnvironmentPolicy{}, fmt.Errorf("invalid environment policy")
	}
	request.Policy.ID = request.ID
	return request.Policy, nil
}

func (p workerEnvironmentPolicy) checkNetwork(ctx context.Context, cfg RuntimeConfig, id string) error {
	if p.ID == "" {
		return nil
	}
	if cfg.GatewayImage == "" {
		return fmt.Errorf("environment policy requires the isolated gateway")
	}
	selection, _ := ctx.Value(runtimeRecoveryKey{}).(runtimeRecovery)
	_, network, err := readGatewayConfig(cfg, id, selection.Attempt == 2)
	if err != nil {
		return err
	}
	if (p.Network.Country != "" && p.Network.Country != network.Country) || (p.Network.DNSIP != "" && p.Network.DNSIP != network.DNSIP) {
		return fmt.Errorf("gateway configuration does not match environment policy")
	}
	return nil
}

func (p workerEnvironmentPolicy) verify(ctx context.Context, cfg RuntimeConfig, target runtimeTarget) error {
	if p.ID == "" {
		return nil
	}
	checks := map[string]string{"ro.build.version.release": strconv.Itoa(p.AndroidVersion), "persist.sys.locale": p.Environment.Locale, "persist.sys.timezone": p.Environment.Timezone}
	for property, want := range p.Environment.Properties {
		if _, reserved := checks[property]; reserved {
			return fmt.Errorf("reserved environment property %s", property)
		}
		checks[property] = want
	}
	for property, want := range checks {
		if want == "" {
			continue
		}
		raw, err := runCommand(ctx, cfg.ADBBinary, "-s", target.serial, "shell", "getprop", property)
		if err != nil {
			return err
		}
		got := strings.TrimSpace(string(raw))
		if property == "ro.build.version.release" {
			got = strings.Split(got, ".")[0]
		}
		if got != want {
			return fmt.Errorf("environment policy property %s mismatch", property)
		}
	}
	if p.BrowserVersion != "" {
		raw, err := runCommand(ctx, cfg.ADBBinary, "-s", target.serial, "shell", "dumpsys", "webviewupdate")
		if err != nil {
			return err
		}
		matched := false
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.Contains(line, "Current WebView package") && strings.Contains(line, " "+p.BrowserVersion+")") {
				matched = true
			}
		}
		if !matched {
			return fmt.Errorf("environment policy WebView version mismatch")
		}
	}
	return nil
}
