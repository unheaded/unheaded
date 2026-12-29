// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/rs/zerolog"
)

func TestAnswer_ClassAndLevelFollowTheCode(t *testing.T) {
	for _, tc := range []struct {
		status int
		class  string
		level  zerolog.Level
	}{
		{0, "none", zerolog.InfoLevel}, {99, "none", zerolog.InfoLevel},
		{101, "1xx", zerolog.InfoLevel},
		{200, "2xx", zerolog.InfoLevel}, {299, "2xx", zerolog.InfoLevel},
		{303, "3xx", zerolog.InfoLevel}, {399, "3xx", zerolog.InfoLevel},
		{400, "4xx", zerolog.WarnLevel}, {429, "4xx", zerolog.WarnLevel}, {499, "4xx", zerolog.WarnLevel},
		{500, "5xx", zerolog.ErrorLevel}, {503, "5xx", zerolog.ErrorLevel},
		{600, "none", zerolog.ErrorLevel},
	} {
		if got := StatusClass(tc.status); got != tc.class {
			t.Errorf("StatusClass(%d) = %q, want %q", tc.status, got, tc.class)
		}
		if got := Answer(tc.status).Level(); got != tc.level {
			t.Errorf("Answer(%d).Level() = %v, want %v", tc.status, got, tc.level)
		}
	}
}

func TestAnswerAndAddr_AsFields(t *testing.T) {
	var buf bytes.Buffer
	l := zerolog.New(&buf)
	l.Log().EmbedObject(Addr{Peer: "172.28.1.200", Client: "203.0.113.9", Via: ViaTrusted}).EmbedObject(Answer(429)).Send()
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"client": "203.0.113.9", "via": "trusted", "status": 429.0, "status_class": "4xx"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("fields %v, want only %v", got, want)
	}
}
