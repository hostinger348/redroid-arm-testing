package agent

import (
	"context"
	"encoding/json"
	"fmt"
)

// Command is a unit of work dispatched by the control plane.
type Command struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// Executor performs one command against the host runtime and returns a JSON
// result, or an error that is reported back as a failed command.
type Executor func(ctx context.Context, command Command) (map[string]any, error)

// ExecutorRegistry maps command types to their host-specific executors. The
// Redroid executors (device.start/stop, backup.create/restore, etc.) are
// registered by the host runtime and are hardware-pending; until then the
// default fails closed rather than pretending a command ran.
type ExecutorRegistry struct {
	handlers map[string]Executor
}

// NewExecutorRegistry returns an empty registry. Commands without a registered
// executor are reported as failed with a clear reason.
func NewExecutorRegistry() *ExecutorRegistry {
	return &ExecutorRegistry{handlers: map[string]Executor{}}
}

// Register installs an executor for a command type.
func (r *ExecutorRegistry) Register(commandType string, executor Executor) {
	r.handlers[commandType] = executor
}

// Execute runs the matching executor and never returns a nil error for an
// unknown command: an unprovisioned command is a hard failure, not a success.
func (r *ExecutorRegistry) Execute(ctx context.Context, command Command) (map[string]any, error) {
	if handler, ok := r.handlers[command.Type]; ok {
		return handler(ctx, command)
	}
	return nil, fmt.Errorf("worker runtime not provisioned: no executor for %q", command.Type)
}
