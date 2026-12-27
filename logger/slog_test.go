package logger

import (
	"log/slog"
	"testing"
)

// Slog must return a usable logger. It exists so third-party subsystems that
// take a *slog.Logger (disgo's voice manager, gateway and DAVE session) write
// into the bot's log instead of slog.Default(), which goes to stderr and made a
// failing voice connect leave no trace in logs/ at all.
func TestSlogIsWired(t *testing.T) {
	l, err := New(t.TempDir(), "", "debug", false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer l.Close()

	s := l.Slog()
	if s == nil {
		t.Fatal("Slog() returned nil; voice logs would fall back to stderr")
	}
	if s.Handler() == nil {
		t.Fatal("Slog() returned a logger with no handler")
	}
	// A debug-capable logger is what disgo needs to report handshake stages.
	if !s.Enabled(t.Context(), slog.LevelDebug) {
		t.Error("the debug level is off, so voice handshake stages would be dropped")
	}
}
