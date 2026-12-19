package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

type scriptPayload struct {
	DeviceID     string `json:"device_id"`
	EvidenceMode string `json:"evidence_mode"`
	Capture      string `json:"capture"`
	Script       struct {
		Name     string `json:"name"`
		Language string `json:"language"`
		Source   string `json:"source"`
	} `json:"script"`
}

// scriptStepLine is the output convention for developer scripts: one JSON
// object per completed step on stdout, everything else is plain log output.
type scriptStepLine struct {
	Step    string `json:"step"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

func registerScriptExecutor(a *Agent, cfg RuntimeConfig, adb func(context.Context, ...string) ([]byte, error)) {
	a.RegisterExecutor("script.run", func(parent context.Context, command Command) (map[string]any, error) {
		var payload scriptPayload
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return nil, err
		}
		if payload.Script.Language != "python" && payload.Script.Language != "javascript" {
			return nil, fmt.Errorf("unsupported script language")
		}
		if len(payload.Script.Source) == 0 || len(payload.Script.Source) > 128<<10 {
			return nil, fmt.Errorf("invalid script source size")
		}
		fmt.Fprintf(os.Stderr, "[script] executor entered device=%s\n", payload.DeviceID)
		if err := checkRuntimeTarget(parent, cfg, payload.DeviceID); err != nil {
			fmt.Fprintf(os.Stderr, "[script] runtime target failed: %v\n", err)
			return nil, err
		}
		fmt.Fprintf(os.Stderr, "[script] runtime target ok\n")
		interpreter, suffix := "node", ".js"
		if payload.Script.Language == "python" {
			suffix = ".py"
			interpreter = "python3"
			if _, err := exec.LookPath(interpreter); err != nil {
				interpreter = "python"
			}
		}
		if _, err := exec.LookPath(interpreter); err != nil {
			return nil, fmt.Errorf("worker runtime not provisioned: %s interpreter missing", payload.Script.Language)
		}
		fmt.Fprintf(os.Stderr, "[script] start %s interpreter=%s\n", payload.Script.Name, interpreter)
		ctx, cancel := context.WithTimeout(parent, 10*time.Minute)
		defer cancel()
		cancelled, err := a.workflowCancelled(ctx, command.ID)
		if err != nil {
			return nil, err
		}
		if cancelled {
			return map[string]any{"state": "cancelled", "steps": []stepResult{}}, nil
		}
		dir, err := os.MkdirTemp("", "zelodroid-script-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		file := dir + string(os.PathSeparator) + "script" + suffix
		if err := os.WriteFile(file, []byte(payload.Script.Source), 0600); err != nil {
			return nil, err
		}
		uploadLog := func(name string, data []byte) error {
			if len(data) == 0 {
				return nil
			}
			return a.sendWorkflowArtifact(ctx, command.ID, name, "text/plain", sensitiveLogValue.ReplaceAll(data, []byte("$1=[REDACTED]")))
		}
		video := payload.EvidenceMode == "failure-capture" || payload.EvidenceMode == "assigned-capture" && strings.Contains(payload.Capture, "video")
		remoteVideo := "/data/local/tmp/zelodroid-script.mp4"
		recordDone := make(chan struct{})
		if video {
			recordCtx, recordCancel := context.WithCancel(ctx)
			defer recordCancel()
			go func() {
				defer close(recordDone)
				_, _ = adb(recordCtx, "shell", "screenrecord", "--time-limit", "180", remoteVideo)
			}()
		}
		processCtx, stopProcess := context.WithCancel(ctx)
		defer stopProcess()
		cmd := exec.CommandContext(processCtx, interpreter, file)
		cmd.Env = append(os.Environ(), "ZELODROID_DEVICE_ID="+payload.DeviceID, "ZELODROID_ADB_SERIAL="+runtimeSerial(ctx, cfg))
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		cancelledByOwner := make(chan bool, 1)
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-processCtx.Done():
					cancelledByOwner <- false
					return
				case <-ticker.C:
					if cancelled, err := a.workflowCancelled(processCtx, command.ID); err == nil && cancelled {
						stopProcess()
						cancelledByOwner <- true
						return
					}
				}
			}
		}()
		fmt.Fprintf(os.Stderr, "[script] interpreter started pid=%d\n", cmd.Process.Pid)
		results := make([]stepResult, 0)
		var stdoutLog strings.Builder
		state := "passed"
		last := time.Now()
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64<<10), 1<<20)
		for scanner.Scan() {
			line := scanner.Bytes()
			stdoutLog.Write(line)
			stdoutLog.WriteByte('\n')
			var step scriptStepLine
			if json.Unmarshal(line, &step) != nil || step.Step == "" || (step.Status != "passed" && step.Status != "failed") {
				continue
			}
			result := stepResult{Index: len(results) + 1, Action: step.Step, Status: step.Status, DurationMS: time.Since(last).Milliseconds(), Error: step.Message}
			last = time.Now()
			if step.Status == "failed" {
				state = "failed"
			}
			capture := payload.EvidenceMode == "assigned-capture" && strings.Contains(payload.Capture, "screenshots") || payload.EvidenceMode == "failure-capture" && step.Status == "failed"
			if capture {
				if shot, err := adb(ctx, "exec-out", "screencap", "-p"); err == nil && len(shot) > 0 {
					if err := a.sendWorkflowArtifact(ctx, command.ID, fmt.Sprintf("step-%03d.png", result.Index), "image/png", shot); err != nil {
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
		if scanErr := scanner.Err(); scanErr != nil {
			state = "failed"
			results = append(results, stepResult{Index: len(results) + 1, Action: "stdout", Status: "failed", Error: fmt.Sprintf("script output read failed: %v", scanErr)})
			stopProcess()
			_ = stdout.Close()
		}
		fmt.Fprintf(os.Stderr, "[script] stdout drained steps=%d state=%s\n", len(results), state)
		if waitErr := cmd.Wait(); waitErr != nil {
			state = "failed"
			code := -1
			if exit, ok := waitErr.(*exec.ExitError); ok {
				code = exit.ExitCode()
			}
			results = append(results, stepResult{Index: len(results) + 1, Action: "exit", Status: "failed", Error: fmt.Sprintf("script exited with code %d", code)})
		}
		stopProcess()
		ownerCancelled := <-cancelledByOwner
		if cancelled, err := a.workflowCancelled(ctx, command.ID); err == nil && cancelled {
			ownerCancelled = true
		}
		if ownerCancelled {
			state = "cancelled"
		}
		if video {
			_, _ = adb(ctx, "shell", "sh", "-c", "kill -2 $(pidof screenrecord)")
			select {
			case <-recordDone:
			case <-time.After(15 * time.Second):
			}
			if payload.EvidenceMode == "assigned-capture" || state == "failed" {
				local := dir + string(os.PathSeparator) + "screen.mp4"
				if _, err := adb(ctx, "pull", remoteVideo, local); err == nil {
					if raw, err := os.ReadFile(local); err == nil && len(raw) > 0 {
						if err := a.sendWorkflowArtifact(ctx, command.ID, "screen.mp4", "video/mp4", raw); err != nil {
							state = "failed"
						}
					}
				} else {
					state = "failed"
				}
			}
			_, _ = adb(ctx, "shell", "rm", "-f", remoteVideo)
		}
		fmt.Fprintf(os.Stderr, "[script] uploading logs state=%s\n", state)
		if err := uploadLog("script-stdout.log", []byte(stdoutLog.String())); err != nil {
			state = "failed"
		}
		if err := uploadLog("script-stderr.log", stderr.Bytes()); err != nil {
			state = "failed"
		}
		if log, err := adb(ctx, "logcat", "-d", "-t", "100"); err == nil && len(log) > 0 {
			if err := uploadLog("logcat.log", log); err != nil {
				state = "failed"
			}
		}
		if ownerCancelled {
			state = "cancelled"
		}
		fmt.Fprintf(os.Stderr, "[script] done state=%s steps=%d\n", state, len(results))
		return map[string]any{"state": state, "steps": results}, nil
	})
}
