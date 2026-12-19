package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

type workflowPayload struct {
	DeviceID     string `json:"device_id"`
	EvidenceMode string `json:"evidence_mode"`
	Capture      string `json:"capture"`
	Workflow     struct {
		AppPackage  string         `json:"app_package"`
		AppActivity string         `json:"app_activity"`
		Steps       []workflowStep `json:"steps"`
	} `json:"workflow"`
}

type workflowStep struct {
	Action     string `json:"action"`
	X          int    `json:"x"`
	Y          int    `json:"y"`
	X2         int    `json:"x2"`
	Y2         int    `json:"y2"`
	DurationMS int    `json:"duration_ms"`
	Using      string `json:"using"`
	Locator    string `json:"locator"`
	Text       string `json:"text"`
}

type stepResult struct {
	Index      int    `json:"index"`
	Action     string `json:"action"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

type appiumClient struct {
	base, session string
	http          *http.Client
}

var sensitiveLogValue = regexp.MustCompile(`(?i)(authorization|cookie|password|passwd|token|secret|api[_-]?key|credential)\s*[:=]\s*[^\r\n]+`)
var processIDPattern = regexp.MustCompile(`^[0-9]+$`)

func (c *appiumClient) call(ctx context.Context, method, path string, body any, out any) error {
	var data []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		data = encoded
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("Appium request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Appium returned HTTP %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	var envelope struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 140<<20)).Decode(&envelope); err != nil {
		return fmt.Errorf("Appium returned invalid response")
	}
	return json.Unmarshal(envelope.Value, out)
}

func (c *appiumClient) sessionCall(ctx context.Context, method, path string, body any, out any) error {
	return c.call(ctx, method, "/session/"+url.PathEscape(c.session)+path, body, out)
}

func (c *appiumClient) execute(ctx context.Context, step workflowStep) error {
	switch step.Action {
	case "wait":
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(step.DurationMS) * time.Millisecond):
			return nil
		}
	case "tap", "swipe":
		actions := []map[string]any{{"type": "pointerMove", "duration": 0, "origin": "viewport", "x": step.X, "y": step.Y}, {"type": "pointerDown", "button": 0}}
		if step.Action == "swipe" {
			actions = append(actions, map[string]any{"type": "pointerMove", "duration": step.DurationMS, "origin": "viewport", "x": step.X2, "y": step.Y2})
		}
		actions = append(actions, map[string]any{"type": "pointerUp", "button": 0})
		return c.sessionCall(ctx, "POST", "/actions", map[string]any{"actions": []map[string]any{{"type": "pointer", "id": "finger", "parameters": map[string]string{"pointerType": "touch"}, "actions": actions}}}, nil)
	case "type", "assert":
		var element map[string]string
		if err := c.sessionCall(ctx, "POST", "/element", map[string]string{"using": step.Using, "value": step.Locator}, &element); err != nil {
			return err
		}
		id := element["element-6066-11e4-a52e-4f735466cecf"]
		if id == "" {
			return fmt.Errorf("element not found")
		}
		path := "/element/" + url.PathEscape(id)
		if step.Action == "type" {
			return c.sessionCall(ctx, "POST", path+"/value", map[string]any{"text": step.Text, "value": []string{step.Text}}, nil)
		}
		var actual string
		if err := c.sessionCall(ctx, "GET", path+"/text", nil, &actual); err != nil {
			return err
		}
		if actual != step.Text {
			return fmt.Errorf("element text did not match expected value")
		}
		return nil
	default:
		return fmt.Errorf("unsupported workflow action")
	}
}

func (a *Agent) workflowCancelled(ctx context.Context, commandID string) (bool, error) {
	if a.http == nil || a.workerID == "" {
		return false, fmt.Errorf("workflow requires an enrolled worker")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.ControlPlaneURL+"/v1/workers/"+a.workerID+"/commands/"+commandID+"/workflow", nil)
	if err != nil {
		return false, err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("workflow status returned HTTP %d", resp.StatusCode)
	}
	var body struct {
		Cancelled bool `json:"cancelled"`
	}
	err = json.NewDecoder(resp.Body).Decode(&body)
	return body.Cancelled, err
}

func (a *Agent) sendWorkflowArtifact(ctx context.Context, commandID, name, kind string, data []byte) error {
	if len(data) == 0 || len(data) > 100<<20 {
		return fmt.Errorf("invalid evidence size")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.ControlPlaneURL+"/v1/workers/"+a.workerID+"/commands/"+commandID+"/artifacts", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", kind)
	req.Header.Set("X-Artifact-Name", name)
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("artifact upload returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func registerWorkflowExecutor(a *Agent, cfg RuntimeConfig, adb func(context.Context, ...string) ([]byte, error)) {
	a.RegisterExecutor("workflow.run", func(parent context.Context, command Command) (map[string]any, error) {
		var payload workflowPayload
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return nil, err
		}
		if len(payload.Workflow.Steps) < 1 || len(payload.Workflow.Steps) > 100 {
			return nil, fmt.Errorf("invalid workflow length")
		}
		if err := checkRuntimeTarget(parent, cfg, payload.DeviceID); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(parent, 10*time.Minute)
		defer cancel()
		cancelled, err := a.workflowCancelled(ctx, command.ID)
		if err != nil {
			return nil, err
		}
		if cancelled {
			return map[string]any{"state": "cancelled", "steps": []stepResult{}}, nil
		}
		endpoint := os.Getenv("ZELODROID_APPIUM_URL")
		if endpoint == "" {
			endpoint = "http://127.0.0.1:4723"
		}
		parsed, err := url.Parse(endpoint)
		if err != nil || parsed.Scheme != "http" || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost" && parsed.Hostname() != "::1") || parsed.User != nil {
			return nil, fmt.Errorf("Appium endpoint must be local HTTP")
		}
		c := &appiumClient{base: strings.TrimRight(endpoint, "/"), http: &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}}
		caps := map[string]any{"platformName": "Android", "appium:automationName": "UiAutomator2", "appium:udid": runtimeSerial(ctx, cfg), "appium:noReset": true, "appium:newCommandTimeout": 60}
		if target, ok := ctx.Value(runtimeTargetKey{}).(runtimeTarget); ok {
			caps["appium:systemPort"] = 30000 + (target.slot-1)*3
			caps["appium:chromedriverPort"] = 30001 + (target.slot-1)*3
			caps["appium:mjpegServerPort"] = 30002 + (target.slot-1)*3
		}
		if payload.Workflow.AppPackage != "" {
			caps["appium:appPackage"] = payload.Workflow.AppPackage
			caps["appium:appActivity"] = payload.Workflow.AppActivity
		}
		var session struct {
			ID string `json:"sessionId"`
		}
		if err := c.call(ctx, "POST", "/session", map[string]any{"capabilities": map[string]any{"alwaysMatch": caps}}, &session); err != nil {
			return nil, err
		}
		if session.ID == "" {
			return nil, errors.New("Appium did not create a session")
		}
		c.session = session.ID
		defer func() {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer closeCancel()
			_ = c.sessionCall(closeCtx, "DELETE", "", nil, nil)
		}()
		video := payload.EvidenceMode == "failure-capture" || payload.EvidenceMode == "assigned-capture" && strings.Contains(payload.Capture, "video")
		if video {
			if err := c.sessionCall(ctx, "POST", "/appium/start_recording_screen", map[string]any{"options": map[string]any{"timeLimit": "180"}}, nil); err != nil {
				return nil, err
			}
		}
		results := make([]stepResult, 0, len(payload.Workflow.Steps))
		state := "passed"
		for i, step := range payload.Workflow.Steps {
			result := stepResult{Index: i + 1, Action: step.Action, Status: "passed"}
			if state != "passed" {
				result.Status = "skipped"
				results = append(results, result)
				continue
			}
			cancelled, err := a.workflowCancelled(ctx, command.ID)
			if err != nil {
				state = "failed"
				result.Status = "failed"
				result.Error = "Workflow control connection lost"
				results = append(results, result)
				continue
			}
			if cancelled {
				state = "cancelled"
				result.Status = "skipped"
				results = append(results, result)
				continue
			}
			started := time.Now()
			err = c.execute(ctx, step)
			result.DurationMS = time.Since(started).Milliseconds()
			if err != nil {
				state = "failed"
				result.Status = "failed"
				result.Error = err.Error()
			}
			capture := payload.EvidenceMode == "assigned-capture" && strings.Contains(payload.Capture, "screenshots") || payload.EvidenceMode == "failure-capture" && err != nil
			if capture {
				var screenshot string
				if err := c.sessionCall(ctx, "GET", "/screenshot", nil, &screenshot); err == nil {
					raw, err := base64.StdEncoding.DecodeString(screenshot)
					if err == nil {
						err = a.sendWorkflowArtifact(ctx, command.ID, fmt.Sprintf("step-%03d.png", i+1), "image/png", raw)
					}
					if err != nil {
						state = "failed"
						result.Status = "failed"
						result.Error = "Screenshot storage failed"
					}
				} else {
					state = "failed"
					result.Status = "failed"
					result.Error = "Screenshot capture failed"
				}
			}
			results = append(results, result)
		}
		if video {
			var recording string
			err := c.sessionCall(ctx, "POST", "/appium/stop_recording_screen", map[string]any{}, &recording)
			if err == nil && (payload.EvidenceMode == "assigned-capture" || state == "failed") {
				var raw []byte
				raw, err = base64.StdEncoding.DecodeString(recording)
				if err == nil {
					err = a.sendWorkflowArtifact(ctx, command.ID, "screen.mp4", "video/mp4", raw)
				}
			}
			if err != nil {
				state = "failed"
			}
		}
		var driverLog strings.Builder
		for _, result := range results {
			fmt.Fprintf(&driverLog, "step %d %s %s %dms\n", result.Index, result.Action, result.Status, result.DurationMS)
		}
		if err := a.sendWorkflowArtifact(ctx, command.ID, "appium.log", "text/plain", []byte(driverLog.String())); err != nil {
			state = "failed"
		}
		if packageNamePattern.MatchString(payload.Workflow.AppPackage) {
			if pid, err := adb(ctx, "shell", "pidof", payload.Workflow.AppPackage); err == nil && processIDPattern.MatchString(strings.TrimSpace(string(pid))) {
				log, err := adb(ctx, "logcat", "-d", "-t", "100", "--pid="+strings.TrimSpace(string(pid)))
				if err == nil && len(log) > 0 {
					redacted := sensitiveLogValue.ReplaceAll(log, []byte("$1=[REDACTED]"))
					if err := a.sendWorkflowArtifact(ctx, command.ID, "logcat.log", "text/plain", redacted); err != nil {
						state = "failed"
					}
				}
			}
		}
		return map[string]any{"state": state, "steps": results}, nil
	})
}
