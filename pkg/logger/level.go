// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package logger

import (
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"

	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"
)

// EnvLevel is the one setting of how much a program logs: debug, info, warn or
// error. Unset is info; anything else stops the start.
const EnvLevel = "LOG_LEVEL"

// Older is a setting that named the level before EnvLevel did: an environment
// variable or a flag. Value is "" where it is not set.
type Older struct{ Name, Value string }

// LevelFromEnv is the level EnvLevel names. An older setting counts where
// EnvLevel is not set, and is held to the same four values.
func LevelFromEnv(older ...Older) (Level, error) {
	l, _, err := levelFromEnv(older)
	return l, err
}

// levelFromEnv also returns the names of the older settings in use.
func levelFromEnv(older []Older) (l Level, used []string, err error) {
	l = InfoLevel
	for _, o := range append(older[:len(older):len(older)], Older{EnvLevel, os.Getenv(EnvLevel)}) {
		if o.Value == "" {
			continue
		}
		if l, err = stated(o.Value); err != nil {
			return InfoLevel, nil, fmt.Errorf("%s=%q: %w", o.Name, o.Value, err)
		}
		if o.Name != EnvLevel {
			used = append(used, o.Name)
		}
	}
	return l, used, nil
}

// stated reads one of the four levels a setting may name. ParseLevel knows
// more: a level a host cannot ask for (fatal, disabled) would hide errors.
func stated(s string) (Level, error) {
	switch s {
	case "debug", "info", "warn", "error":
		return ParseLevel(s)
	}
	return InfoLevel, fmt.Errorf("want debug, info, warn or error")
}

// Zerolog is l for github.com/rs/zerolog.
func (l Level) Zerolog() zerolog.Level { return zerolog.Level(l) }

// Slog is l for log/slog.
func (l Level) Slog() slog.Level { return slog.Level(4 * (int(l) - int(InfoLevel))) }

// SlogOptions makes a log/slog handler write from l on, with the level spelled
// as every other line spells it.
func SlogOptions(l Level) *slog.HandlerOptions {
	return &slog.HandlerOptions{Level: l.Slog(), ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && a.Key == slog.LevelKey {
			if v, ok := a.Value.Any().(slog.Level); ok {
				a.Value = slog.StringValue(slogName(v))
			}
		}
		return a
	}}
}

// slogName is the one of the four levels v belongs to.
func slogName(v slog.Level) string {
	switch {
	case v < slog.LevelInfo:
		return "debug"
	case v < slog.LevelWarn:
		return "info"
	case v < slog.LevelError:
		return "warn"
	}
	return "error"
}

// inUse is the level Start set. It has info from its declaration on: this
// package's global logger is made before any init runs.
var inUse = func() *atomic.Value {
	v := new(atomic.Value)
	v.Store(InfoLevel)
	return v
}()

// InUse is the level Start read, and info before it. A logger made without a
// level of its own (New, DefaultConfig) has it.
func InUse() Level { return inUse.Load().(Level) }

// four is set by Start: a line is spelled with one of the four levels.
var four atomic.Bool

// spelled is the level's name in a line. A line written before the program
// stops is an error like any other.
func (l Level) spelled() string {
	if four.Load() {
		l = l.nearest()
	}
	return l.String()
}

func (l Level) nearest() Level {
	switch {
	case l < DebugLevel:
		return DebugLevel
	case l > ErrorLevel && l < Disabled:
		return ErrorLevel
	}
	return l
}

// Start is the first thing a program that logs does. It reads the level
// (LevelFromEnv) and sets it for zerolog and its global logger, for this package's global logger and
// for the standard library's log, whose lines, ours or a library's, become
// JSON lines at info. A logger the program builds itself takes the level
// returned. service names the program in those lines.
//
// An older setting in use is said once. On an error the program must not go
// on: a level it did not understand may hide what the operator asked to see.
func Start(service string, older ...Older) (Level, error) {
	return start(os.Stderr, service, older)
}

func start(w io.Writer, service string, older []Older) (Level, error) {
	l, used, err := levelFromEnv(older)
	if err != nil {
		return l, err
	}
	four.Store(true)
	zerolog.SetGlobalLevel(l.Zerolog())
	zerolog.LevelFieldMarshalFunc = func(z zerolog.Level) string {
		if z == zerolog.NoLevel {
			return ""
		}
		return Level(z).spelled()
	}
	inUse.Store(l)
	SetLevel(l)
	z := zerolog.New(w).With().Timestamp().Str("service", service).Logger()
	zlog.Logger = z
	log.SetFlags(0)
	log.SetPrefix("")
	log.SetOutput(plain{z})
	for _, name := range used {
		z.Info().Str("setting", name).Msg("the log level comes from an older name of " + EnvLevel)
	}
	return l, nil
}

// MustStart is Start for a program with nothing to put away yet: it says what
// is wrong with the setting and exits with status 1.
func MustStart(service string, older ...Older) Level {
	l, err := Start(service, older...)
	if err != nil {
		z := zerolog.New(os.Stderr).With().Timestamp().Str("service", service).Logger()
		z.Error().Err(err).Msg("refusing to start")
		os.Exit(1)
	}
	return l
}

// plain gives the lines of the standard library's log a level: the one a line
// names itself in front ("[WARN] ..."), as the client libraries under pkg/ do,
// error for what net/http says of a server's own fault, else info.
type plain struct{ z zerolog.Logger }

func (p plain) Write(b []byte) (int, error) {
	msg, l := strings.TrimRight(string(b), "\n"), zerolog.InfoLevel
	for mark, named := range map[string]zerolog.Level{"[DEBUG] ": zerolog.DebugLevel, "[INFO] ": zerolog.InfoLevel, "[WARN] ": zerolog.WarnLevel, "[ERROR] ": zerolog.ErrorLevel} {
		if rest, ok := strings.CutPrefix(msg, mark); ok {
			msg, l = rest, named
			break
		}
	}
	for _, fault := range []string{"http: panic serving ", "http2: panic serving ", "http: Accept error: "} {
		if strings.HasPrefix(msg, fault) {
			l = zerolog.ErrorLevel
		}
	}
	p.z.WithLevel(l).Msg(msg)
	return len(b), nil
}
