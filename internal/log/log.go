package log

import (
	"io"
	"os"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/xeptore/tidalgram/internal/buildinfo"
	"github.com/xeptore/tidalgram/internal/config"
)

func FromConfig(conf config.Log) zerolog.Logger {
	return FromConfigWithWriter(os.Stderr, conf)
}

func FromConfigWithWriter(w io.Writer, conf config.Log) zerolog.Logger {
	level, err := zerolog.ParseLevel(conf.Level)
	if nil != err {
		panic("invalid logging level: " + conf.Level)
	}

	w = zerolog.SyncWriter(w)

	switch strings.ToLower(conf.Format) {
	case "json":
		return zerolog.
			New(w).
			Hook(&stackHook{}).
			With().
			Timestamp().
			Str("version", buildinfo.Version).
			Str("compile_time", buildinfo.CompileTime).
			Logger().
			Level(level)
	case "pretty":
		return zerolog.
			New(zerolog.ConsoleWriter{ //nolint:exhaustruct_v5
				Out:          w,
				TimeFormat:   time.RFC3339,
				TimeLocation: time.UTC,
			}).
			Hook(&stackHook{}).
			With().
			Timestamp().
			Str("version", buildinfo.Version).
			Str("compile_time", buildinfo.CompileTime).
			Logger().
			Level(level)
	default:
		panic("invalid logging format: " + conf.Format)
	}
}

func NewDefault() zerolog.Logger {
	return zerolog.
		New(zerolog.ConsoleWriter{ //nolint:exhaustruct_v5
			Out:          os.Stderr,
			TimeFormat:   time.RFC3339,
			TimeLocation: time.UTC,
		}).
		Hook(&stackHook{}).
		With().
		Timestamp().
		Str("version", buildinfo.Version).
		Str("compile_time", buildinfo.CompileTime).
		Logger().
		Level(zerolog.InfoLevel)
}
