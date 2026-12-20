package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"github.com/zalando/go-keyring"
	"go.yaml.in/yaml/v3"
)

type client struct {
	base, format string
	quiet        bool
	http         *http.Client
	session      credential
}
type credential struct {
	Access    string    `json:"access_token"`
	Refresh   string    `json:"refresh_token"`
	ExpiresIn int64     `json:"expires_in"`
	ExpiresAt time.Time `json:"expires_at"`
}
type responseError struct {
	Status  int
	Message string
}

func (e responseError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message) }

func main() {
	if err := rootCommand().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		var httpErr responseError
		if errors.As(err, &httpErr) {
			switch httpErr.Status {
			case 400, 422:
				os.Exit(2)
			case 401:
				os.Exit(3)
			case 403:
				os.Exit(4)
			case 404:
				os.Exit(5)
			}
		}
		os.Exit(1)
	}
}

func rootCommand() *cobra.Command {
	c := &client{http: &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}}
	root := &cobra.Command{Use: "fleet", Short: "Operate ZeloDroid Android profiles", SilenceUsage: true, SilenceErrors: true, Version: "0.1.0"}
	root.PersistentFlags().StringVar(&c.base, "url", envOr("FLEET_API_URL", "http://127.0.0.1:8080"), "Control plane URL")
	root.PersistentFlags().StringVar(&c.format, "format", "table", "Output format: table, json, yaml")
	root.PersistentFlags().BoolVar(&c.quiet, "quiet", false, "Suppress output")
	root.PersistentPreRunE = func(_ *cobra.Command, _ []string) error {
		u, err := url.Parse(c.base)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1"))) {
			return fmt.Errorf("API URL must use HTTPS or local loopback HTTP")
		}
		if c.format != "table" && c.format != "json" && c.format != "yaml" {
			return fmt.Errorf("unknown output format %q", c.format)
		}
		return nil
	}
	root.AddCommand(c.authCommands(), c.deviceCommands(), c.appCommands(), c.serviceCommands(), c.accountCommands(), c.testCommands(), c.snapshotCommands(), c.logCommand(), c.scriptCommands())
	return root
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
func (c *client) stored() (credential, error) {
	var value credential
	raw, err := keyring.Get("ZeloDroid Fleet", c.base)
	if err != nil {
		return value, fmt.Errorf("no saved CLI session: run fleet auth login or set FLEET_API_KEY")
	}
	err = json.Unmarshal([]byte(raw), &value)
	return value, err
}
func (c *client) save(value credential) error {
	value.ExpiresAt = time.Now().Add(time.Duration(value.ExpiresIn) * time.Second)
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := keyring.Set("ZeloDroid Fleet", c.base, string(raw)); err != nil {
		return fmt.Errorf("store CLI session in OS credential manager: %w", err)
	}
	c.session = value
	return nil
}
func (c *client) token(ctx context.Context) (string, error) {
	if value := os.Getenv("FLEET_API_KEY"); value != "" {
		return value, nil
	}
	if value := os.Getenv("FLEET_ACCESS_TOKEN"); value != "" {
		return value, nil
	}
	if c.session.Access == "" {
		value, err := c.stored()
		if err != nil {
			return "", err
		}
		c.session = value
	}
	if time.Until(c.session.ExpiresAt) < time.Minute {
		if err := c.refresh(ctx); err != nil {
			return "", err
		}
	}
	return c.session.Access, nil
}
func (c *client) refresh(ctx context.Context) error {
	value := c.session
	if value.Refresh == "" {
		var err error
		value, err = c.stored()
		if err != nil {
			return err
		}
	}
	var updated credential
	err := c.request(ctx, "POST", "/auth/refresh", map[string]string{"refresh_token": value.Refresh}, false, &updated)
	if err != nil {
		return err
	}
	return c.save(updated)
}

// aabPayload marks an Android App Bundle upload so the request carries the
// AAB content type and the control plane converts it with bundletool.
type aabPayload []byte

func (c *client) request(ctx context.Context, method, path string, body any, authenticated bool, out any) error {
	var reader io.Reader
	contentType := "application/json"
	if apk, ok := body.([]byte); ok {
		reader = bytes.NewReader(apk)
		contentType = "application/vnd.android.package-archive"
	} else if aab, ok := body.(aabPayload); ok {
		reader = bytes.NewReader(aab)
		contentType = "application/vnd.android.aab"
	} else if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.base, "/")+"/v1"+path, reader)
	if err != nil {
		return err
	}
	if authenticated {
		token, err := c.token(ctx)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if activation := os.Getenv("FLEET_ACTIVATION"); activation != "" {
		req.Header.Set("X-ZeloDroid-Activation", activation)
	}
	if activation := os.Getenv("FLEET_ADMIN_ACTIVATION"); activation != "" {
		req.Header.Set("X-ZeloDroid-Admin-Activation", activation)
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if method == "POST" || method == "DELETE" {
		req.Header.Set("Idempotency-Key", uuid.NewString())
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var detail struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&detail)
		return responseError{resp.StatusCode, detail.Error.Message}
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
func (c *client) emit(value any) error {
	if c.quiet {
		return nil
	}
	switch c.format {
	case "json":
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(value)
	case "yaml":
		return yaml.NewEncoder(os.Stdout).Encode(value)
	default:
		if object, ok := value.(map[string]any); ok {
			keys := make([]string, 0, len(object))
			for key := range object {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				fmt.Printf("%-20s %v\n", key, object[key])
			}
			return nil
		}
		fmt.Fprintln(os.Stdout, value)
		return nil
	}
}
func (c *client) call(cmd *cobra.Command, method, path string, body any) error {
	var value any
	if err := c.request(cmd.Context(), method, path, body, true, &value); err != nil {
		return err
	}
	return c.emit(value)
}
func (c *client) endpoint(use, method string, path func([]string) string, args cobra.PositionalArgs) *cobra.Command {
	return &cobra.Command{Use: use, Args: args, RunE: func(cmd *cobra.Command, args []string) error { return c.call(cmd, method, path(args), nil) }}
}
func fixed(path string) func([]string) string { return func(_ []string) string { return path } }
func devicePath(args []string) string         { return "/devices/" + url.PathEscape(args[0]) }

func (c *client) authCommands() *cobra.Command {
	group := &cobra.Command{Use: "auth"}
	group.AddCommand(c.endpoint("whoami", "GET", fixed("/auth/me"), cobra.NoArgs))
	login := &cobra.Command{Use: "login", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		idToken := os.Getenv("FLEET_FIREBASE_ID_TOKEN")
		if idToken == "" {
			return errors.New("FLEET_FIREBASE_ID_TOKEN is required")
		}
		var value credential
		if err := c.request(cmd.Context(), "POST", "/auth/firebase/exchange", map[string]string{"id_token": idToken, "tenant_id": os.Getenv("FLEET_TENANT_ID"), "mfa_code": os.Getenv("FLEET_MFA_CODE")}, false, &value); err != nil {
			return err
		}
		if err := c.save(value); err != nil {
			return err
		}
		return c.emit(map[string]any{"signed_in": true})
	}}
	logout := &cobra.Command{Use: "logout", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		value, err := c.stored()
		if err != nil {
			return err
		}
		c.session = value
		if err := c.request(cmd.Context(), "POST", "/auth/logout", map[string]string{"refresh_token": value.Refresh}, true, nil); err != nil {
			return err
		}
		if err := keyring.Delete("ZeloDroid Fleet", c.base); err != nil {
			return err
		}
		return c.emit(map[string]any{"signed_out": true})
	}}
	tokens := &cobra.Command{Use: "token"}
	tokens.AddCommand(&cobra.Command{Use: "refresh", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if err := c.refresh(cmd.Context()); err != nil {
			return err
		}
		return c.emit(map[string]any{"refreshed": true})
	}})
	group.AddCommand(login, logout, tokens)
	return group
}
func (c *client) deviceCommands() *cobra.Command {
	group := &cobra.Command{Use: "device"}
	group.AddCommand(c.endpoint("list", "GET", fixed("/devices"), cobra.NoArgs), c.endpoint("show <profile-id>", "GET", devicePath, cobra.ExactArgs(1)))
	for _, action := range []string{"start", "stop", "restart"} {
		group.AddCommand(c.endpoint(action+" <profile-id>", "POST", func(args []string) string { return devicePath(args) + "/" + action }, cobra.ExactArgs(1)))
	}
	group.AddCommand(c.endpoint("destroy <profile-id>", "DELETE", devicePath, cobra.ExactArgs(1)))
	var name string
	var android int
	var purpose string
	var capabilities []string
	create := &cobra.Command{Use: "create", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return c.call(cmd, "POST", "/devices", map[string]any{"name": name, "android_version": android, "execution_backend": "redroid-arm", "purpose": purpose, "capabilities": capabilities})
	}}
	create.Flags().StringVar(&name, "name", "", "Profile name")
	_ = create.MarkFlagRequired("name")
	create.Flags().IntVar(&android, "android", 14, "Android version")
	create.Flags().StringVar(&purpose, "purpose", "general", "Profile purpose")
	create.Flags().StringSliceVar(&capabilities, "capability", nil, "Declared profile capabilities")
	group.AddCommand(create)
	return group
}
func (c *client) appCommands() *cobra.Command {
	group := &cobra.Command{Use: "app"}
	var profile string
	var custom bool
	list := &cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if profile != "" {
			return c.call(cmd, "GET", "/devices/"+url.PathEscape(profile)+"/apps", nil)
		}
		if custom {
			return c.call(cmd, "GET", "/apps/custom", nil)
		}
		return c.call(cmd, "GET", "/apps", nil)
	}}
	list.Flags().StringVar(&profile, "profile", "", "List installed apps for this profile")
	list.Flags().BoolVar(&custom, "custom", false, "List the tenant custom app library")
	group.AddCommand(list)
	upload := &cobra.Command{Use: "upload <file.apk|file.aab>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		data, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		payload := any(data)
		if filepath.Ext(args[0]) == ".aab" {
			payload = aabPayload(data)
		}
		return c.call(cmd, "POST", "/apps/custom", payload)
	}}
	group.AddCommand(upload)
	var appID, customFile, packageName string
	install := &cobra.Command{Use: "install <profile-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if (appID == "") == (customFile == "") {
			return errors.New("choose exactly one of --app or --custom-file")
		}
		if customFile != "" {
			data, err := os.ReadFile(customFile)
			if err != nil {
				return err
			}
			var upload struct {
				App struct {
					ID string `json:"id"`
				} `json:"app"`
			}
			payload := any(data)
			if filepath.Ext(customFile) == ".aab" {
				payload = aabPayload(data)
			}
			if err = c.request(cmd.Context(), "POST", "/apps/custom", payload, true, &upload); err != nil {
				return err
			}
			appID = upload.App.ID
		}
		return c.appOperation(cmd, devicePath(args), "POST", "/install", map[string]string{"app_id": appID})
	}}
	install.Aliases = []string{"update"}
	install.Flags().StringVar(&appID, "app", "", "Catalog or custom app ID")
	install.Flags().StringVar(&customFile, "custom-file", "", "Upload and install a signed APK or AAB")
	uninstall := &cobra.Command{Use: "uninstall <profile-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		return c.appOperation(cmd, devicePath(args), "DELETE", "/"+url.PathEscape(packageName), nil)
	}}
	uninstall.Flags().StringVar(&packageName, "app", "", "Installed package name")
	_ = uninstall.MarkFlagRequired("app")
	group.AddCommand(install, uninstall, c.endpoint("delete <app-id>", "DELETE", func(args []string) string { return "/apps/custom/" + url.PathEscape(args[0]) }, cobra.ExactArgs(1)))
	return group
}
func (c *client) appOperation(cmd *cobra.Command, device, method, suffix string, body any) error {
	var queued struct {
		ID string `json:"command_id"`
	}
	if err := c.request(cmd.Context(), method, device+"/apps"+suffix, body, true, &queued); err != nil {
		return err
	}
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); {
		var status map[string]any
		if err := c.request(cmd.Context(), "GET", device+"/apps/commands/"+url.PathEscape(queued.ID), nil, true, &status); err != nil {
			return err
		}
		if status["state"] == "succeeded" {
			return c.emit(status)
		}
		if status["state"] == "failed" || status["state"] == "expired" {
			return fmt.Errorf("app command %s %v", queued.ID, status["state"])
		}
		select {
		case <-cmd.Context().Done():
			return cmd.Context().Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("app command %s is pending", queued.ID)
}
func (c *client) serviceCommands() *cobra.Command {
	group := &cobra.Command{Use: "sa"}
	group.AddCommand(c.endpoint("list", "GET", fixed("/auth/service-accounts"), cobra.NoArgs), c.endpoint("revoke <sa-id>", "DELETE", func(args []string) string { return "/auth/service-accounts/" + url.PathEscape(args[0]) }, cobra.ExactArgs(1)), c.endpoint("rotate <sa-id>", "POST", func(args []string) string { return "/auth/service-accounts/" + url.PathEscape(args[0]) + "/rotate" }, cobra.ExactArgs(1)))
	var name string
	var scopes []string
	create := &cobra.Command{Use: "create", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return c.call(cmd, "POST", "/auth/service-accounts", map[string]any{"name": name, "scopes": scopes})
	}}
	create.Flags().StringVar(&name, "name", "", "Service-account name")
	create.Flags().StringSliceVar(&scopes, "scope", nil, "Scopes")
	_ = create.MarkFlagRequired("name")
	_ = create.MarkFlagRequired("scope")
	group.AddCommand(create)
	return group
}

func (c *client) accountCommands() *cobra.Command {
	group := &cobra.Command{Use: "account"}
	path := func(args []string) string { return devicePath(args) + "/account" }
	group.AddCommand(c.endpoint("list", "GET", fixed("/accounts"), cobra.NoArgs), c.endpoint("status <profile-id>", "GET", path, cobra.ExactArgs(1)), c.endpoint("unbind <profile-id>", "DELETE", path, cobra.ExactArgs(1)))
	var account, label string
	var confirm bool
	bind := &cobra.Command{Use: "bind <profile-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		return c.call(cmd, "POST", path(args), map[string]any{"account_id": account, "account_label": label, "confirm_shared": confirm})
	}}
	bind.Flags().StringVar(&account, "account", "", "Customer-owned account ID")
	_ = bind.MarkFlagRequired("account")
	bind.Flags().StringVar(&label, "label", "", "Account label")
	bind.Flags().BoolVar(&confirm, "confirm-shared", false, "Confirm an existing account binding may be shared")
	group.AddCommand(bind)
	return group
}

func (c *client) snapshotCommands() *cobra.Command {
	group := &cobra.Command{Use: "snapshot"}
	path := func(args []string) string { return devicePath(args) + "/snapshots" }
	group.AddCommand(c.endpoint("list <profile-id>", "GET", path, cobra.ExactArgs(1)), c.endpoint("create <profile-id>", "POST", path, cobra.ExactArgs(1)))
	var snapshot string
	restore := &cobra.Command{Use: "restore <profile-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		return c.call(cmd, "POST", path(args)+"/"+url.PathEscape(snapshot)+"/restore", nil)
	}}
	restore.Flags().StringVar(&snapshot, "snapshot", "", "Checkpoint ID")
	_ = restore.MarkFlagRequired("snapshot")
	group.AddCommand(restore)
	group.AddCommand(c.endpoint("delete <profile-id> <snapshot-id>", "DELETE", func(args []string) string { return devicePath(args) + "/snapshots/" + url.PathEscape(args[1]) }, cobra.ExactArgs(2)))
	var output, exportID string
	export := &cobra.Command{Use: "export <profile-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		target := exportID
		if target == "" {
			var list struct {
				Backups []struct {
					ID    string `json:"id"`
					State string `json:"state"`
				} `json:"backups"`
			}
			if err := c.request(cmd.Context(), "GET", path(args), nil, true, &list); err != nil {
				return err
			}
			for _, item := range list.Backups {
				if item.State == "completed" {
					target = item.ID
					break
				}
			}
			if target == "" {
				return errors.New("no completed snapshot to export")
			}
		}
		return c.downloadSnapshot(cmd.Context(), devicePath(args)+"/snapshots/"+url.PathEscape(target)+"/export", output)
	}}
	export.Flags().StringVar(&output, "output", "", "Destination .zelo file")
	export.Flags().StringVar(&exportID, "snapshot", "", "Checkpoint ID (default: newest completed)")
	_ = export.MarkFlagRequired("output")
	group.AddCommand(export)
	return group
}

func (c *client) testCommands() *cobra.Command {
	group := &cobra.Command{Use: "test"}
	runPath := func(args []string) string { return "/tests/runs/" + url.PathEscape(args[0]) }
	group.AddCommand(c.endpoint("status <run-id>", "GET", runPath, cobra.ExactArgs(1)), c.endpoint("results <run-id>", "GET", func(args []string) string { return runPath(args) + "/results" }, cobra.ExactArgs(1)), c.endpoint("cancel <run-id>", "DELETE", runPath, cobra.ExactArgs(1)))
	var profiles []string
	var selector, mode, capture, report string
	var parallel int
	var warmPool int
	var rolling bool
	var rollingApp string
	var wait bool
	run := &cobra.Command{Use: "run <workflow.yaml>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		raw, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		var queued struct {
			RunID      string   `json:"run_id"`
			SessionIDs []string `json:"session_ids"`
			State      string   `json:"state"`
		}
		body := map[string]any{"workflow_yaml": string(raw), "profiles": profiles, "selector": selector, "parallel": parallel, "evidence_mode": mode, "capture": capture}
		path := "/tests/run"
		if rolling {
			path = "/fleets/run"
			body["rolling"] = true
			body["warm_pool"] = warmPool
			body["app_id"] = rollingApp
		}
		if err := c.request(cmd.Context(), "POST", path, body, true, &queued); err != nil {
			return err
		}
		if !wait && report == "" {
			return c.emit(queued)
		}
		if rolling {
			return c.awaitRun(cmd.Context(), queued.RunID, report, 2*time.Hour)
		}
		return c.awaitRun(cmd.Context(), queued.RunID, report)
	}}
	run.Flags().StringSliceVar(&profiles, "profile", nil, "Target profile IDs")
	run.Flags().StringSliceVar(&profiles, "profiles", nil, "Target profile IDs")
	run.Flags().StringVar(&selector, "selector", "", "Fleet selector")
	run.Flags().IntVar(&parallel, "parallel", 1, "Maximum selector matches")
	run.Flags().BoolVar(&rolling, "rolling", false, "Start stopped profiles in rolling batches and stop them after execution")
	run.Flags().IntVar(&warmPool, "warm-pool", 0, "Preboot pending profiles per Android and hardware combination")
	run.Flags().StringVar(&rollingApp, "app", "", "Optional approved app ID to install before each rolling session")
	run.Flags().StringVar(&mode, "evidence-mode", "logs-only", "Evidence mode")
	run.Flags().StringVar(&capture, "capture", "", "screenshots, video, or screenshots+video")
	run.Flags().BoolVar(&wait, "wait", true, "Wait for workflow completion")
	run.Flags().StringVar(&report, "report", "", "Write structured result JSON to a file")
	group.AddCommand(run)
	group.AddCommand(c.scriptCommands())
	return group
}

// scriptCommands implements Addendum 11.1: raw Python/JavaScript automation
// with the same lease, parallel, evidence and retention rules as test run.
func (c *client) scriptCommands() *cobra.Command {
	group := &cobra.Command{Use: "script"}
	var profiles []string
	var selector, mode, capture, report string
	var parallel int
	var warmPool int
	var rolling bool
	var rollingApp string
	var wait bool
	run := &cobra.Command{Use: "run <script.py|script.js>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		raw, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		language := ""
		switch filepath.Ext(args[0]) {
		case ".py":
			language = "python"
		case ".js":
			language = "javascript"
		default:
			return errors.New("script must be a .py or .js file")
		}
		var queued struct {
			RunID      string   `json:"run_id"`
			SessionIDs []string `json:"session_ids"`
			State      string   `json:"state"`
		}
		body := map[string]any{"script_name": filepath.Base(args[0]), "script_language": language, "script_source": string(raw), "profiles": profiles, "selector": selector, "parallel": parallel, "evidence_mode": mode, "capture": capture}
		path := "/tests/run"
		if rolling {
			path = "/fleets/run"
			body["rolling"] = true
			body["warm_pool"] = warmPool
			body["app_id"] = rollingApp
		}
		if err := c.request(cmd.Context(), "POST", path, body, true, &queued); err != nil {
			return err
		}
		if !wait && report == "" {
			return c.emit(queued)
		}
		if rolling {
			return c.awaitRun(cmd.Context(), queued.RunID, report, 2*time.Hour)
		}
		return c.awaitRun(cmd.Context(), queued.RunID, report)
	}}
	run.Flags().StringSliceVar(&profiles, "profile", nil, "Target profile IDs")
	run.Flags().StringSliceVar(&profiles, "profiles", nil, "Target profile IDs")
	run.Flags().StringVar(&selector, "selector", "", "Fleet selector")
	run.Flags().IntVar(&parallel, "parallel", 1, "Maximum selector matches")
	run.Flags().BoolVar(&rolling, "rolling", false, "Start and stop queued profiles automatically")
	run.Flags().IntVar(&warmPool, "warm-pool", 0, "Preboot pending profiles per Android and hardware combination")
	run.Flags().StringVar(&rollingApp, "app", "", "Optional approved app ID to install before each rolling session")
	run.Flags().StringVar(&mode, "evidence-mode", "logs-only", "Evidence mode")
	run.Flags().StringVar(&capture, "capture", "", "screenshots, video, or screenshots+video")
	run.Flags().BoolVar(&wait, "wait", true, "Wait for script completion")
	run.Flags().StringVar(&report, "report", "", "Write structured result JSON to a file")
	group.AddCommand(run)
	return group
}

func (c *client) awaitRun(ctx context.Context, runID, report string, timeout ...time.Duration) error {
	duration := 11 * time.Minute
	if len(timeout) > 0 {
		duration = timeout[0]
	}
	deadline := time.Now().Add(duration)
	for time.Now().Before(deadline) {
		var result map[string]any
		if err := c.request(ctx, "GET", "/tests/runs/"+url.PathEscape(runID)+"/results", nil, true, &result); err != nil {
			return err
		}
		state := result["state"]
		if state == "passed" || state == "failed" || state == "cancelled" {
			if report != "" {
				raw, err := json.MarshalIndent(result, "", "  ")
				if err != nil {
					return err
				}
				if err := os.WriteFile(report, raw, 0600); err != nil {
					return err
				}
			}
			if err := c.emit(result); err != nil {
				return err
			}
			if state != "passed" {
				return fmt.Errorf("workflow %s %v", runID, state)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("workflow %s still running", runID)
}

func (c *client) logCommand() *cobra.Command {
	var kind, exportDir string
	var follow, profile bool
	command := &cobra.Command{Use: "logs <profile-or-run-id>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if profile || follow {
			return c.profileLogs(cmd.Context(), args[0], follow, exportDir)
		}
		base := "/runs/" + url.PathEscape(args[0]) + "/artifacts"
		var list struct {
			Artifacts []struct {
				ID            string `json:"id"`
				Name          string `json:"name"`
				SessionID     string `json:"session_id"`
				ContentType   string `json:"content_type"`
				AttemptNumber int    `json:"attempt_number"`
			} `json:"artifacts"`
		}
		if err := c.request(cmd.Context(), "GET", base, nil, true, &list); err != nil {
			var status responseError
			if errors.As(err, &status) && status.Status == 404 {
				return c.profileLogs(cmd.Context(), args[0], false, exportDir)
			}
			return err
		}
		if exportDir != "" {
			if err := os.MkdirAll(exportDir, 0700); err != nil {
				return err
			}
		}
		for _, artifact := range list.Artifacts {
			if artifact.ContentType != "text/plain" || kind != "" && artifact.Name != kind+".log" {
				continue
			}
			data, err := c.download(cmd.Context(), base+"/"+url.PathEscape(artifact.ID))
			if err != nil {
				return err
			}
			if exportDir != "" {
				prefix := artifact.SessionID + "-"
				if artifact.AttemptNumber > 1 {
					prefix += fmt.Sprintf("attempt-%d-", artifact.AttemptNumber)
				}
				name := filepath.Base(prefix + artifact.Name)
				if err := os.WriteFile(filepath.Join(exportDir, name), data, 0600); err != nil {
					return err
				}
			} else if !c.quiet {
				fmt.Fprintln(os.Stdout, artifact.Name)
				_, _ = os.Stdout.Write(data)
			}
		}
		return nil
	}}
	command.Flags().StringVar(&kind, "type", "", "appium or logcat")
	command.Flags().StringVar(&exportDir, "export", "", "Directory for log files")
	command.Flags().BoolVar(&follow, "follow", false, "Follow a running profile's logcat")
	command.Flags().BoolVar(&profile, "profile", false, "Treat the ID as a profile")
	return command
}

func (c *client) profileLogs(ctx context.Context, id string, follow bool, exportDir string) error {
	if _, err := uuid.Parse(id); err != nil {
		return fmt.Errorf("invalid profile ID")
	}
	var writer io.Writer = os.Stdout
	if c.quiet {
		writer = io.Discard
	}
	if exportDir != "" {
		if err := os.MkdirAll(exportDir, 0700); err != nil {
			return err
		}
		file, err := os.OpenFile(filepath.Join(exportDir, id+"-logcat.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			return err
		}
		defer file.Close()
		writer = file
	}
	last := ""
	for {
		var result struct {
			Text string `json:"text"`
		}
		if err := c.request(ctx, "GET", "/devices/"+url.PathEscape(id)+"/logs", nil, true, &result); err != nil {
			return err
		}
		fresh := result.Text
		if last != "" {
			if position := strings.LastIndex(fresh, last); position >= 0 {
				fresh = fresh[position+len(last):]
			}
		}
		if _, err := io.WriteString(writer, fresh); err != nil {
			return err
		}
		if !follow {
			return nil
		}
		last = strings.TrimRight(result.Text, "\r\n")
		if offset := strings.LastIndex(last, "\n"); offset >= 0 {
			last = last[offset+1:]
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (c *client) download(ctx context.Context, path string) ([]byte, error) {
	token, err := c.token(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(c.base, "/")+"/v1"+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if cert := os.Getenv("FLEET_ACTIVATION"); cert != "" {
		req.Header.Set("X-ZeloDroid-Activation", cert)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, responseError{resp.StatusCode, "Artifact download failed"}
	}
	return io.ReadAll(io.LimitReader(resp.Body, 100<<20))
}

func (c *client) downloadSnapshot(ctx context.Context, path, output string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	token, err := c.token(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.base, "/")+"/v1"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if cert := os.Getenv("FLEET_ACTIVATION"); cert != "" {
		req.Header.Set("X-ZeloDroid-Activation", cert)
	}
	client := *c.http
	client.Timeout = 0
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return responseError{resp.StatusCode, "Snapshot download failed"}
	}
	digest := resp.Header.Get("X-ZeloDroid-Sha256")
	if len(digest) != 64 {
		return fmt.Errorf("snapshot response has no valid digest")
	}
	file, err := os.CreateTemp(filepath.Dir(output), ".snapshot-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), resp.Body)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest || resp.ContentLength >= 0 && size != resp.ContentLength {
		return fmt.Errorf("snapshot download failed digest verification")
	}
	return os.Rename(file.Name(), output)
}
