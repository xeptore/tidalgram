package log

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/buildinfo"
	"github.com/xeptore/tidalgram/internal/config"
)

func FromConfigWithWriter(w io.Writer, conf config.Log) (zerolog.Logger, error) {
	level, err := zerolog.ParseLevel(conf.Level)
	if err != nil {
		return zerolog.Nop(), fmt.Errorf("invalid logging level: %w", err)
	}

	w = zerolog.SyncWriter(w)
	switch strings.ToLower(conf.Format) {
	case "json":
	case "pretty":
		w = zerolog.ConsoleWriter{ //nolint:exhaustruct_v5
			Out:          w,
			TimeFormat:   time.RFC3339,
			TimeLocation: time.UTC,
		}
	default:
		return zerolog.Nop(), fmt.Errorf("invalid logging format: %q", conf.Format)
	}

	return newLogger(w, level), nil
}

func NewDefault() zerolog.Logger {
	return newLogger(zerolog.ConsoleWriter{ //nolint:exhaustruct_v5
		Out:          os.Stderr,
		TimeFormat:   time.RFC3339,
		TimeLocation: time.UTC,
	}, zerolog.InfoLevel)
}

func newLogger(w io.Writer, level zerolog.Level) zerolog.Logger {
	return zerolog.
		New(w).
		Hook(&stackHook{}).
		With().
		Timestamp().
		Str("version", buildinfo.Version).
		Str("compile_time", buildinfo.CompileTime).
		Logger().
		Level(level)
}
