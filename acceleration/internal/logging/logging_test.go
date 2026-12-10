package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestANamedLoggerWritesJSONToStdoutAtItsOwnLevel(t *testing.T) {
	var stdout, stderr bytes.Buffer
	loggers := New(Options{
		Levels: Levels{Default: slog.LevelWarn, Named: map[string]slog.Level{"turn": slog.LevelInfo, "quiet": LevelOff}},
		Stdout: &stdout, Stderr: &stderr,
	})

	loggers.Default().Info("below the router's level")
	loggers.Default().Warn("router line")
	loggers.Named("turn").Info("agent turn", "client_ip", "203.0.113.9")
	loggers.Named("other").Info("below the level it inherits")
	loggers.Named("other").Warn("other line")
	loggers.Named("quiet").Error("never written")

	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		var line map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &line), "a JSON object: %s", raw)
		lines = append(lines, line)
	}
	require.Len(t, lines, 2, stdout.String())
	require.Equal(t, "agent turn", lines[0]["msg"])
	require.Equal(t, "turn", lines[0][Key])
	require.Equal(t, "203.0.113.9", lines[0]["client_ip"])
	require.Equal(t, "other line", lines[1]["msg"])
	require.Equal(t, "other", lines[1][Key])

	router := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	require.Len(t, router, 1, stderr.String())
	require.Contains(t, router[0], `level=WARN msg="router line"`)
	require.NotContains(t, router[0], Key+"=")
}

func TestEveryLoggerIsWrappedAndReplaced(t *testing.T) {
	var stdout, stderr bytes.Buffer
	redact := func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == "secret" {
			a.Value = slog.StringValue("[redacted]")
		}
		return a
	}
	wrapped := 0
	loggers := New(Options{
		Stdout: &stdout, Stderr: &stderr, ReplaceAttr: redact,
		Wrap: func(h slog.Handler) slog.Handler { wrapped++; return h },
	})
	loggers.Default().Info("a", "secret", "s1")
	loggers.Named("turn").Info("b", "secret", "s2")

	require.Equal(t, 2, wrapped)
	require.NotContains(t, stderr.String()+stdout.String(), "s1")
	require.NotContains(t, stderr.String()+stdout.String(), "s2")
}

func TestTheLevelsAreOneOrOnePerLogger(t *testing.T) {
	for text, want := range map[string]Levels{
		"":      {Default: slog.LevelInfo},
		"warn":  {Default: slog.LevelWarn},
		" OFF ": {Default: LevelOff},
		`{"*": "warn", "turn": "info", "flow": "DEBUG", "quiet": "off"}`: {
			Default: slog.LevelWarn,
			Named:   map[string]slog.Level{"turn": slog.LevelInfo, "flow": slog.LevelDebug, "quiet": LevelOff},
		},
		`{"turn": "off"}`: {Default: slog.LevelInfo, Named: map[string]slog.Level{"turn": LevelOff}},
	} {
		levels, err := ParseLevels(text)
		require.NoError(t, err, text)
		require.Equal(t, want, levels, text)
	}
	levels, _ := ParseLevels(`{"*": "warn", "turn": "info"}`)
	require.Equal(t, slog.LevelInfo, levels.Of("turn"))
	require.Equal(t, slog.LevelWarn, levels.Of("flow"))

	for _, bad := range []string{"loud", "turn=info", `{"turn": "loud"}`, `{"turn": 1}`, `{"turn"`, `["warn"]`} {
		_, err := ParseLevels(bad)
		require.Error(t, err, bad)
	}
}
