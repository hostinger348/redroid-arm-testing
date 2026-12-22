// Package logredact redacts credentials at collection time, before any log
// record is persisted or exported. It wraps slog handlers and exposes the
// same rules as a plain string function for non-slog emitters.
package logredact

import (
	"context"
	"log/slog"
	"regexp"
)

const redacted = "[REDACTED]"

var patterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._\-]+`),
	regexp.MustCompile(`fleet_sa_[A-Za-z0-9]+`),
	regexp.MustCompile(`(?i)"(password|passwd|secret|token|api_key|activation_key|proxy_password|private_key)"\s*:\s*"[^"]*"`),
	regexp.MustCompile(`(?i)(password|passwd|secret|token|api_key|proxy_password)\s*[=:]\s*[^ \t\r\n,;]+`),
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`(?s)<Keybox[\s\S]*?</Keybox>`),
}

var replacement = []string{
	"Bearer " + redacted,
	redacted,
	`"$1":"` + redacted + `"`,
	"$1=" + redacted,
	redacted,
	redacted,
}

// String returns s with every recognized credential replaced.
func String(s string) string {
	for i, pattern := range patterns {
		s = pattern.ReplaceAllString(s, replacement[i])
	}
	return s
}

type handler struct{ inner slog.Handler }

// Handler wraps h so messages and string attributes are redacted before the
// inner handler formats or writes them.
func Handler(h slog.Handler) slog.Handler { return handler{inner: h} }

func (h handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h handler) Handle(ctx context.Context, record slog.Record) error {
	record.Message = String(record.Message)
	redactedAttrs := make([]slog.Attr, 0, record.NumAttrs())
	record.Attrs(func(attr slog.Attr) bool {
		redactedAttrs = append(redactedAttrs, redactAttr(attr))
		return true
	})
	record = slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	record.AddAttrs(redactedAttrs...)
	return h.inner.Handle(ctx, record)
}

func (h handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	redacted := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		redacted[i] = redactAttr(attr)
	}
	return handler{inner: h.inner.WithAttrs(redacted)}
}

func (h handler) WithGroup(name string) slog.Handler {
	return handler{inner: h.inner.WithGroup(name)}
}

var sensitiveKey = regexp.MustCompile(`(?i)^(password|passwd|secret|token|api_key|activation_key|proxy_password|private_key|credential|authorization|admin_key|license_key)$`)

func redactAttr(attr slog.Attr) slog.Attr {
	value := attr.Value.Resolve()
	switch value.Kind() {
	case slog.KindString:
		if sensitiveKey.MatchString(attr.Key) {
			return slog.String(attr.Key, redacted)
		}
		return slog.String(attr.Key, String(value.String()))
	case slog.KindGroup:
		attrs := value.Group()
		redacted := make([]slog.Attr, len(attrs))
		for i, item := range attrs {
			redacted[i] = redactAttr(item)
		}
		return slog.Attr{Key: attr.Key, Value: slog.GroupValue(redacted...)}
	default:
		return attr
	}
}