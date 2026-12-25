package config

import (
	"fmt"
	"io"
	"log/slog"
	"os"
)

// Logger builds the process logger. level, from the command line, wins over
// ONEMEM_LOG_LEVEL.
func Logger(w io.Writer, level string) (*slog.Logger, error) {
	if level == "" {
		level = env("ONEMEM_LOG_LEVEL", "info")
	}
	levels := map[string]slog.Level{
		"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError,
	}
	lv, ok := levels[level]
	if !ok {
		return nil, fmt.Errorf("log level %q is not one of debug, info, warn, error", level)
	}
	opts := &slog.HandlerOptions{Level: lv}
	switch format := env("ONEMEM_LOG_FORMAT", "json"); format {
	case "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	case "text":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	default:
		return nil, fmt.Errorf("ONEMEM_LOG_FORMAT %q is not json or text", format)
	}
}

// LoggingRequested reports whether the environment asks for a log setup.
func LoggingRequested() bool {
	return os.Getenv("ONEMEM_LOG_LEVEL") != "" || os.Getenv("ONEMEM_LOG_FORMAT") != ""
}
