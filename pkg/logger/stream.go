package logger

import (
	"context"
	"log/slog"
)

// Event is one warning or error delivered to a TUI Sink.
type Event struct {
	Message    string
	UserFacing bool // logged with UserKey: to be read as it stands
}

// Sink receives Events on the logging goroutine. Implementations must not block
// for long (forward to a buffered channel / tea.Program.Send).
type Sink func(Event)

// teaHandler hands warnings and errors to a Sink.
type teaHandler struct{ sink Sink }

func (h *teaHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn
}

func (h *teaHandler) Handle(_ context.Context, r slog.Record) error {
	e := Event{Message: r.Message}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == UserKey {
			e.UserFacing, _ = a.Value.Any().(bool)
		}
		return true
	})
	h.sink(e)
	return nil
}

// WithAttrs/WithGroup are no-ops: the pipeline logs with inline attrs, never
// logger.With, so there is nothing to carry.
func (h *teaHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *teaHandler) WithGroup(string) slog.Handler      { return h }
