// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package logger

import (
	"bytes"
	"encoding/json"
	"log"
	"log/slog"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"
)

func TestLevelFromEnv(t *testing.T) {
	for _, c := range []struct {
		env   string
		older []Older
		want  Level
		bad   string // the key an error names
	}{
		{"", nil, InfoLevel, ""},
		{"debug", nil, DebugLevel, ""},
		{"info", nil, InfoLevel, ""},
		{"warn", nil, WarnLevel, ""},
		{"error", nil, ErrorLevel, ""},
		{"WARN", nil, 0, EnvLevel},
		{"warning", nil, 0, EnvLevel},
		{"trace", nil, 0, EnvLevel},
		{"fatal", nil, 0, EnvLevel},
		{"disabled", nil, 0, EnvLevel},
		{" info", nil, 0, EnvLevel},
		{"0", nil, 0, EnvLevel},
		{"", []Older{{"OLD", "debug"}}, DebugLevel, ""},
		{"", []Older{{"OLD", ""}}, InfoLevel, ""},
		{"error", []Older{{"OLD", "debug"}}, ErrorLevel, ""},
		{"", []Older{{"OLD", "trace"}}, 0, "OLD"},
		{"info", []Older{{"OLD", "trace"}}, 0, "OLD"},
	} {
		t.Setenv(EnvLevel, c.env)
		got, err := LevelFromEnv(c.older...)
		switch {
		case c.bad != "":
			if err == nil || !strings.HasPrefix(err.Error(), c.bad+"=") {
				t.Errorf("%q %v: error %v, want one that names %s", c.env, c.older, err, c.bad)
			}
		case err != nil || got != c.want:
			t.Errorf("%q %v: %v, %v; want %v", c.env, c.older, got, err, c.want)
		}
	}
}

// started runs Start for a test and puts back what it changes for the process.
func started(t *testing.T, level string, older ...Older) (Level, *bytes.Buffer) {
	t.Helper()
	marshal, global, own, w, flags := zerolog.LevelFieldMarshalFunc, zerolog.GlobalLevel(), GetGlobalLogger().Level(), log.Writer(), log.Flags()
	z := zlog.Logger
	t.Cleanup(func() {
		zerolog.LevelFieldMarshalFunc = marshal
		zerolog.SetGlobalLevel(global)
		SetLevel(own)
		log.SetOutput(w)
		log.SetFlags(flags)
		four.Store(false)
		inUse.Store(InfoLevel)
		zlog.Logger = z
	})
	t.Setenv(EnvLevel, level)
	var buf bytes.Buffer
	l, err := start(&buf, "svc", older)
	if err != nil {
		t.Fatal(err)
	}
	return l, &buf
}

func levels(t *testing.T, buf *bytes.Buffer) (out []string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var v struct{ Level string }
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("%v in %q", err, line)
		}
		out = append(out, v.Level)
	}
	return out
}

// One setting and one spelling, whichever library writes the line.
func TestStart_EveryLibrary(t *testing.T) {
	for _, set := range []struct {
		level string
		want  string
	}{
		{"debug", "debug info warn error"},
		{"", "info warn error"},
		{"warn", "warn error"},
		{"error", "error"},
	} {
		l, plainOut := started(t, set.level)
		write := map[string]func(*bytes.Buffer){
			"zerolog": func(b *bytes.Buffer) {
				z := zerolog.New(b)
				z.Debug().Msg("m")
				z.Info().Msg("m")
				z.Warn().Msg("m")
				z.Error().Msg("m")
			},
			"pkg/logger": func(b *bytes.Buffer) {
				k := New(b) // the level Start read
				k.Debug().Msg("m")
				k.Info().Msg("m")
				k.Warn().Msg("m")
				k.Error().Msg("m")
			},
			"log/slog": func(b *bytes.Buffer) {
				s := slog.New(slog.NewJSONHandler(b, SlogOptions(l)))
				s.Debug("m")
				s.Info("m")
				s.Warn("m")
				s.Error("m")
			},
			"log": func(b *bytes.Buffer) {
				log.Print("[DEBUG] m")
				log.Print("m")
				log.Print("[WARN] m")
				log.Print("[ERROR] m")
				b.Write(plainOut.Bytes())
			},
		}
		for name, f := range write {
			var b bytes.Buffer
			f(&b)
			if got := strings.Join(levels(t, &b), " "); got != set.want {
				t.Errorf("%s=%q, %s writes %q, want %q", EnvLevel, set.level, name, got, set.want)
			}
		}
	}
}

// The line a program writes before it stops is an error, in the same word, and
// no setting hides it.
func TestStart_AnExitIsAnError(t *testing.T) {
	started(t, "error")
	var b bytes.Buffer
	z := zerolog.New(&b)
	z.WithLevel(zerolog.FatalLevel).Msg("m")
	z.WithLevel(zerolog.PanicLevel).Msg("m")
	if got := strings.Join(levels(t, &b), " "); got != "error error" {
		t.Errorf("levels %q: %s", got, b.String())
	}
	// This package's own Fatal ends the program, so its word alone is asked.
	if FatalLevel.spelled() != "error" || PanicLevel.spelled() != "error" || TraceLevel.spelled() != "debug" {
		t.Errorf("fatal %s, panic %s, trace %s", FatalLevel.spelled(), PanicLevel.spelled(), TraceLevel.spelled())
	}
}

func TestStart_PlainLines(t *testing.T) {
	_, b := started(t, "")
	log.Print("[WARN] a client: \"x\"\nsecond line")
	var v map[string]any
	if err := json.Unmarshal(b.Bytes(), &v); err != nil {
		t.Fatalf("%v in %q", err, b.String())
	}
	if v["level"] != "warn" || v["service"] != "svc" || v["message"] != "a client: \"x\"\nsecond line" {
		t.Errorf("%v", v)
	}
}

// What net/http says of a server's own fault has no mark, and is no less an
// error for it: at error the panic and its stack are still there.
func TestStart_AServersFaultIsAnError(t *testing.T) {
	_, b := started(t, "error")
	log.Print("http: panic serving 192.0.2.1:1: x\ngoroutine 1 [running]:")
	log.Print("http2: panic serving 192.0.2.1:1: x\ngoroutine 1 [running]:")
	log.Print("http: Accept error: too many open files; retrying in 5ms")
	log.Print("http: TLS handshake error from 192.0.2.1:1: EOF")
	if got := strings.Join(levels(t, b), " "); got != "error error error" {
		t.Errorf("levels %q: %s", got, b.String())
	}
	if !strings.Contains(b.String(), "goroutine 1") {
		t.Errorf("no stack: %s", b.String())
	}
}

func TestStart_SaysAnOlderNameOnce(t *testing.T) {
	_, b := started(t, "", Older{"OLD", "info"}, Older{"UNUSED", ""})
	if n := strings.Count(b.String(), "OLD"); n != 1 || strings.Contains(b.String(), "UNUSED") {
		t.Errorf("%s", b.String())
	}
}

func TestStart_BadValue(t *testing.T) {
	t.Setenv(EnvLevel, "loud")
	if _, err := Start("svc"); err == nil || !strings.Contains(err.Error(), EnvLevel) || !strings.Contains(err.Error(), "loud") {
		t.Errorf("error %v", err)
	}
}

// A console line of values a client chose reads back as the fields it has.
func TestConsole_AValueIsNoField(t *testing.T) {
	var b bytes.Buffer
	l := NewWithConfig(Config{Level: InfoLevel, Output: &b, ConsoleMode: true, TimestampField: "time", LevelField: "level", MessageField: "message", TimeFormat: "15:04"})
	l.Info().Str("path", `/x status=200 "`).Str("plain", "/api/v1").Msg("request")
	if out := b.String(); !strings.Contains(out, `path="/x status=200 \""`) || !strings.Contains(out, "plain=/api/v1") {
		t.Errorf("%s", out)
	}
	b.Reset()
	cw := &ConsoleWriter{Out: &b, NoColor: true, TimeFormat: "15:04"}
	if _, err := cw.Write([]byte(`{"level":"info","message":"request","path":"/x status=200"}`)); err != nil || !strings.Contains(b.String(), `path="/x status=200"`) {
		t.Errorf("%v %s", err, b.String())
	}
}

// Read when the package's variables are made, before any init or Start.
var bornWith = GetGlobalLogger().Level()

func TestGlobalLogger_InfoBeforeStart(t *testing.T) {
	if bornWith != InfoLevel {
		t.Errorf("the global logger starts at %v, want info", bornWith)
	}
}
