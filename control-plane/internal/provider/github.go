// Package provider contains the external provider transport. Device lifecycle
// stays in the shared profile and worker services.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type Connection struct {
	Repository string `json:"repository"`
	Workflow   string `json:"workflow"`
	Ref        string `json:"ref"`
	Enabled    bool   `json:"enabled"`
}

var repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
var workflowPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+\.ya?ml$`)
var refPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]{0,199}$`)

func (c Connection) Valid() bool {
	return repositoryPattern.MatchString(c.Repository) && workflowPattern.MatchString(c.Workflow) && refPattern.MatchString(c.Ref) && !strings.Contains(c.Ref, "..") && !strings.Contains(c.Repository, "..")
}

type Run struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Title      string `json:"display_title"`
	Event      string `json:"event"`
	Attempt    int    `json:"run_attempt"`
}

type Adapter interface {
	Dispatch(context.Context, Connection, uuid.UUID) (int64, error)
	Find(context.Context, Connection, uuid.UUID) (int64, error)
	Status(context.Context, Connection, int64) (Run, error)
	Cancel(context.Context, Connection, int64) error
}

type GitHub struct {
	baseURL, token string
	client         *http.Client
}

func NewGitHub(token string) *GitHub {
	return &GitHub{baseURL: "https://api.github.com", token: token, client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

var ErrDispatchUnknown = errors.New("workflow dispatch outcome unknown")

func (g *GitHub) request(ctx context.Context, method, path string, body any, out any) (int, error) {
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return 0, err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, g.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "Bearer "+g.token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	request.Header.Set("Content-Type", "application/json")
	response, err := g.client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return response.StatusCode, fmt.Errorf("GitHub Actions returned HTTP %d", response.StatusCode)
	}
	if out != nil && response.StatusCode != 204 {
		if err = json.NewDecoder(io.LimitReader(response.Body, 2<<20)).Decode(out); err != nil {
			return response.StatusCode, err
		}
	}
	return response.StatusCode, nil
}

func workflowPath(c Connection) string {
	return "/repos/" + c.Repository + "/actions/workflows/" + url.PathEscape(c.Workflow)
}
func runPath(c Connection, id int64) string {
	return "/repos/" + c.Repository + "/actions/runs/" + strconv.FormatInt(id, 10)
}

func (g *GitHub) Dispatch(ctx context.Context, c Connection, id uuid.UUID) (int64, error) {
	if !c.Valid() {
		return 0, errors.New("invalid provider connection")
	}
	var result struct {
		RunID int64 `json:"workflow_run_id"`
	}
	code, err := g.request(ctx, http.MethodPost, workflowPath(c)+"/dispatches", map[string]any{"ref": c.Ref, "inputs": map[string]string{"session_id": id.String()}}, &result)
	if code == 0 || code >= 500 || (code >= 200 && code < 300 && (err != nil || result.RunID <= 0)) {
		return 0, ErrDispatchUnknown
	}
	if err != nil {
		return 0, err
	}
	return result.RunID, nil
}

func (g *GitHub) Find(ctx context.Context, c Connection, id uuid.UUID) (int64, error) {
	if !c.Valid() {
		return 0, errors.New("invalid provider connection")
	}
	var result struct {
		Runs []Run `json:"workflow_runs"`
	}
	_, err := g.request(ctx, http.MethodGet, workflowPath(c)+"/runs?event=workflow_dispatch&per_page=100", nil, &result)
	if err != nil {
		return 0, err
	}
	var found int64
	for _, run := range result.Runs {
		if run.Title == "ZeloDroid session "+id.String() && run.Event == "workflow_dispatch" {
			if found != 0 && found != run.ID {
				return 0, errors.New("multiple provider runs matched session")
			}
			found = run.ID
		}
	}
	return found, nil
}

func (g *GitHub) Status(ctx context.Context, c Connection, id int64) (Run, error) {
	if !c.Valid() || id <= 0 {
		return Run{}, errors.New("invalid provider run")
	}
	var run Run
	_, err := g.request(ctx, http.MethodGet, runPath(c, id), nil, &run)
	if err != nil {
		return Run{}, err
	}
	if run.ID != id {
		return Run{}, errors.New("provider run identity mismatch")
	}
	return run, nil
}

func (g *GitHub) Cancel(ctx context.Context, c Connection, id int64) error {
	if !c.Valid() || id <= 0 {
		return errors.New("invalid provider run")
	}
	_, err := g.request(ctx, http.MethodPost, runPath(c, id)+"/cancel", nil, nil)
	return err
}
