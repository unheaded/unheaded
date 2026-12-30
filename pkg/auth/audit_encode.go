// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// An audit line is written for every authenticated request of every service,
// so it is encoded by hand into a buffer from a pool: no reflection and, once
// warm, no allocation. The line is byte for byte what encoding/json writes
// for an AuditEvent, a newline after it; audit_encode_test.go holds it to
// that, over every byte, invalid UTF-8 and a fuzz corpus. A field added to
// AuditEvent must be added to appendAuditEvent: the tests fail until it is.

// auditBuffers holds line buffers between events. A buffer is one event's
// for the length of one Log and is written out whole before Log returns:
// nothing of an event waits in it for another.
var auditBuffers = sync.Pool{New: func() any {
	b := make([]byte, 0, 512)
	return &b
}}

// auditBufferKeep is the largest buffer that goes back to the pool: Endpoint
// and Method are capped, the other fields are the service's own and short,
// and one odd long line should not be held for ever.
const auditBufferKeep = 8 << 10

// appendAuditEvent appends e as one JSON line: the fields in AuditEvent's
// order, the last ten left out when empty (its omitempty tags).
func appendAuditEvent(dst []byte, e *AuditEvent) []byte {
	dst = append(dst, `{"timestamp":`...)
	dst = appendAuditString(dst, e.Timestamp)
	dst = append(dst, `,"event_type":`...)
	dst = appendAuditString(dst, e.EventType)
	dst = append(dst, `,"result":`...)
	dst = appendAuditString(dst, e.Result)
	dst = appendAuditField(dst, `,"subject":`, e.Subject)
	dst = appendAuditField(dst, `,"service":`, e.Service)
	dst = appendAuditField(dst, `,"endpoint":`, e.Endpoint)
	dst = appendAuditField(dst, `,"method":`, e.Method)
	dst = appendAuditField(dst, `,"ip":`, e.IP)
	dst = appendAuditField(dst, `,"client":`, e.Client)
	dst = appendAuditField(dst, `,"via":`, e.Via)
	dst = appendAuditField(dst, `,"reason":`, e.Reason)
	if e.Status != 0 {
		dst = strconv.AppendInt(append(dst, `,"status":`...), int64(e.Status), 10)
	}
	dst = appendAuditField(dst, `,"status_class":`, e.StatusClass)
	return append(dst, '}', '\n')
}

func appendAuditField(dst []byte, key, value string) []byte {
	if value == "" {
		return dst
	}
	return appendAuditString(append(dst, key...), value)
}

const auditHex = "0123456789abcdef"

// appendAuditString appends s as a JSON string, escaped as encoding/json
// escapes: the quote and the backslash; control bytes (\b \f \n \r \t by
// name, the rest as \u00XX); <, > and & as \u00XX, so a line is inert in a
// page; U+2028 and U+2029; and U+FFFD, the character itself, in place of
// each byte that is not UTF-8 (this toolchain's encoding/json writes it so;
// its older encoder, for builds without jsonv2, writes the escape \ufffd,
// which parses to the same).
func appendAuditString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	done := 0 // s[:done] is in dst
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= ' ' && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
				i++
				continue
			}
			dst = append(dst, s[done:i]...)
			switch c {
			case '"', '\\':
				dst = append(dst, '\\', c)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', auditHex[c>>4], auditHex[c&0xf])
			}
			i++
			done = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			dst = append(append(dst, s[done:i]...), "\ufffd"...) // the character, not an escape
		case r == '\u2028':
			dst = append(append(dst, s[done:i]...), `\u2028`...)
		case r == '\u2029':
			dst = append(append(dst, s[done:i]...), `\u2029`...)
		default:
			i += size
			continue
		}
		i += size
		done = i
	}
	return append(append(dst, s[done:]...), '"')
}

// auditTimeNow is the clock, for the test.
var auditTimeNow = time.Now

// auditStamp is one second and how it is written.
type auditStamp struct {
	second int64
	text   string
}

var auditLastStamp atomic.Pointer[auditStamp]

// auditTimestamp is now in UTC, RFC 3339, to the second: formatted once for
// each second, not once for each line. Loggers that race at a second's turn
// each format it; either result is the same string.
func auditTimestamp() string {
	now := auditTimeNow()
	second := now.Unix()
	if last := auditLastStamp.Load(); last != nil && last.second == second {
		return last.text
	}
	stamp := &auditStamp{second: second, text: now.UTC().Format(time.RFC3339)}
	auditLastStamp.Store(stamp)
	return stamp.text
}
