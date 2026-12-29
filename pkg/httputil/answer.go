// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"net/http"

	"github.com/rs/zerolog"
)

// The fields and the level of a log line that reports an answer are written
// here and nowhere else, so that no line can carry the class, or the level, of
// another code.

// StatusClass is the class of an HTTP status code, "1xx" to "5xx", and
// "none" for a number that is no such code.
func StatusClass(status int) string {
	switch status / 100 {
	case 1:
		return "1xx"
	case 2:
		return "2xx"
	case 3:
		return "3xx"
	case 4:
		return "4xx"
	case 5:
		return "5xx"
	}
	return "none"
}

// Answer is an HTTP status code as log fields: status and status_class.
// Give it to a zerolog event with EmbedObject.
type Answer int

// MarshalZerologObject writes status and status_class.
func (a Answer) MarshalZerologObject(e *zerolog.Event) {
	e.Int("status", int(a)).Str("status_class", StatusClass(int(a)))
}

// Level is the level a line about the answer logs at: 5xx error, 4xx warn,
// the rest info.
func (a Answer) Level() zerolog.Level {
	switch {
	case a >= http.StatusInternalServerError:
		return zerolog.ErrorLevel
	case a >= http.StatusBadRequest:
		return zerolog.WarnLevel
	}
	return zerolog.InfoLevel
}

// MarshalZerologObject writes client, the address the request came from as
// far as the host can tell, and via, how it came. The peer is not among them:
// the lines have their own names for it (remote_addr, source).
func (a Addr) MarshalZerologObject(e *zerolog.Event) {
	e.Str("client", a.Client).Str("via", string(a.Via))
}
