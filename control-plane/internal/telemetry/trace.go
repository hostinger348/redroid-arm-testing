package telemetry

import (
	"context"
	"encoding/json"
	"github.com/zelodroid/control-plane/internal/httpx"
	"os"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Configure installs W3C trace propagation and an optional OTLP HTTP exporter.
// Without a collector configured, trace context is still propagated locally.
func Configure(ctx context.Context, service string) (func(context.Context) error, error) {
	options := []sdktrace.TracerProviderOption{sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", service)))}
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "" {
		exporter, err := otlptracehttp.New(ctx)
		if err != nil {
			return nil, err
		}
		options = append(options, sdktrace.WithBatcher(exporter))
	}
	provider := sdktrace.NewTracerProvider(options...)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	return provider.Shutdown, nil
}

// Annotate adds only W3C trace context; user payload fields remain intact.
func Annotate(ctx context.Context, payload map[string]any) {
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	if carrier["traceparent"] != "" {
		payload["_traceparent"] = carrier["traceparent"]
	}
	if id := httpx.RequestIDFrom(ctx); id != "" {
		payload["_request_id"] = id
	}
}

func FromPayload(ctx context.Context, payload json.RawMessage) context.Context {
	var fields struct {
		Parent string `json:"_traceparent"`
		ID     string `json:"_request_id"`
	}
	if json.Unmarshal(payload, &fields) != nil {
		return ctx
	}
	ctx = httpx.WithRequestID(ctx, fields.ID)
	if fields.Parent == "" {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": fields.Parent})
}
