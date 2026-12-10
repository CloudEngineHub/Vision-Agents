// Package logging builds the router's loggers: the one most lines go through, and named ones
// (the turn log), each of which a deployment can give a level of its own, so one can be turned
// up or off without touching the rest.
package logging

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strings"
)

// LevelOff is a level no line reaches: a logger set to "off" logs nothing.
const LevelOff = slog.Level(math.MaxInt32)

// Key is the attribute a named logger puts on each of its lines, its name, which is what a
// log pipeline routes the lines by.
const Key = "logger"

// Every is the name that stands for every logger not named on its own in a level object.
const Every = "*"

// Levels are the level of each logger.
type Levels struct {
	// Default is the level of every logger not in Named, the router's own included.
	Default slog.Level
	// Named is the level of each named logger that has its own.
	Named map[string]slog.Level
}

// Of is the level of the logger called name.
func (l Levels) Of(name string) slog.Level {
	if level, ok := l.Named[name]; ok {
		return level
	}
	return l.Default
}

// Options are the levels and streams of the router's loggers.
type Options struct {
	Levels Levels
	// Stdout is where the named loggers write JSON, one object per line; Stderr is where the
	// router's own writes text. Nil is io.Discard.
	Stdout, Stderr io.Writer
	// ReplaceAttr runs on every attribute of every logger.
	ReplaceAttr func(groups []string, a slog.Attr) slog.Attr
	// Wrap, when set, wraps every logger's handler.
	Wrap func(slog.Handler) slog.Handler
}

// Loggers are the router's loggers.
type Loggers struct {
	options Options
	root    *slog.Logger
}

// New builds the loggers.
func New(options Options) *Loggers {
	loggers := &Loggers{options: options}
	handler := slog.NewTextHandler(writer(options.Stderr), loggers.handlerOptions(options.Levels.Default))
	loggers.root = slog.New(loggers.wrap(handler))
	return loggers
}

// Default is the router's own logger, which writes text to stderr.
func (l *Loggers) Default() *slog.Logger { return l.root }

// Named is the logger called name, which writes JSON to stdout at its own level. Each line
// carries logger=name.
func (l *Loggers) Named(name string) *slog.Logger {
	handler := slog.NewJSONHandler(writer(l.options.Stdout), l.handlerOptions(l.options.Levels.Of(name)))
	return slog.New(l.wrap(handler)).With(Key, name)
}

func (l *Loggers) handlerOptions(level slog.Level) *slog.HandlerOptions {
	return &slog.HandlerOptions{Level: level, ReplaceAttr: l.options.ReplaceAttr}
}

func (l *Loggers) wrap(handler slog.Handler) slog.Handler {
	if l.options.Wrap != nil {
		return l.options.Wrap(handler)
	}
	return handler
}

func writer(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

// ParseLevel reads a level: debug, info, warn, error, an offset of one (warn+2), or off.
func ParseLevel(text string) (slog.Level, error) {
	if strings.EqualFold(text, "off") {
		return LevelOff, nil
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(text)); err != nil {
		return 0, fmt.Errorf("logging: %q is not a level: debug, info, warn, error or off", text)
	}
	return level, nil
}

// ParseLevels reads the loggers' levels: one level for all of them (warn), or a JSON object
// of a level per logger name, where "*" is every logger not named ({"*": "warn", "turn":
// "info"}). Empty, and an object without "*", leave the rest at info.
func ParseLevels(text string) (Levels, error) {
	levels := Levels{Default: slog.LevelInfo}
	text = strings.TrimSpace(text)
	if text == "" {
		return levels, nil
	}
	if !strings.HasPrefix(text, "{") {
		level, err := ParseLevel(text)
		levels.Default = level
		return levels, err
	}
	var named map[string]string
	if err := json.Unmarshal([]byte(text), &named); err != nil {
		return levels, fmt.Errorf(`logging: %q is not a level or a JSON object of levels by logger name ({"*": "warn", "turn": "info"})`, text)
	}
	levels.Named = make(map[string]slog.Level, len(named))
	for name, value := range named {
		level, err := ParseLevel(value)
		if err != nil {
			return levels, fmt.Errorf("logging: %s: %w", name, err)
		}
		if name == Every {
			levels.Default = level
			continue
		}
		levels.Named[name] = level
	}
	return levels, nil
}
