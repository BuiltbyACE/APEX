// Package logsafe provides a slog handler that only emits an explicit allowlist
// of operational fields, ensuring answer values, sitting codes, device
// credentials, staff secrets, image bytes and remote error bodies never reach
// logs even if a caller accidentally attaches them to a log record.
package logsafe

import (
	"context"
	"fmt"
	"io"
	"log/slog"
)

var allowedKeys = map[string]bool{
	"addr":                        true,
	"component":                   true,
	"method":                      true,
	"path":                        true,
	"status":                      true,
	"items":                       true,
	"items_sent":                  true,
	"pending_outbox":              true,
	"oldest_unsynced_age_seconds": true,
	"count":                       true,
	"dev_mode":                    true,
	"tls":                         true,
	"port":                        true,
}

type handler struct {
	next  slog.Handler
	attrs []slog.Attr
}

// NewHandler wraps a JSON slog handler with a strict field allowlist. Values
// attached under any non-allowlisted key (such as "error", "body", "token",
// "credential", "value", "code" or "image") are dropped; error values are
// represented only by their Go type name under error_type.
func NewHandler(w io.Writer) slog.Handler {
	return &handler{next: slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo})}
}

func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func sanitizeAttrs(attrs []slog.Attr) []slog.Attr {
	out := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		if a.Key == "error" {
			v := a.Value.Any()
			name := "nil"
			if v != nil {
				name = fmt.Sprintf("%T", v)
			}
			out = append(out, slog.String("error_type", name))
			continue
		}
		if allowedKeys[a.Key] {
			out = append(out, a)
		}
	}
	return out
}

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	if len(h.attrs) > 0 {
		out.AddAttrs(sanitizeAttrs(h.attrs)...)
	}
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(sanitizeAttrs([]slog.Attr{a})...)
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	merged := make([]slog.Attr, 0, len(h.attrs)+len(attrs))
	merged = append(merged, h.attrs...)
	merged = append(merged, attrs...)
	return &handler{next: h.next, attrs: merged}
}

func (h *handler) WithGroup(name string) slog.Handler {
	return &handler{next: h.next.WithGroup(name), attrs: h.attrs}
}
