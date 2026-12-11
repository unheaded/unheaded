// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp

import "testing"

// S-FEDERATE Step 151: no account endpoint answer panics the reader, and
// what it accepts is 1 to 20 decimal digits.
func FuzzUserReply(f *testing.F) {
	for _, s := range []string{`{"id":583231,"login":"octo"}`, `{"id":"80351110224678912"}`, `{"data":{"id":"2244994945"}}`,
		`{"id":1.5}`, `{"id":-1}`, `{"id":"1","id":"2"}`, `{"data":{"id":"1","id":"2"}}`, `[]`, `{"id":"1"} x`} {
		f.Add([]byte(s), false)
		f.Add([]byte(s), true)
	}
	f.Fuzz(func(t *testing.T, raw []byte, data bool) {
		path := "id"
		if data {
			path = "data.id"
		}
		id, _, err := accountID(raw, path)
		if err != nil {
			return
		}
		if len(id) == 0 || len(id) > 20 {
			t.Fatalf("%q -> id %q", raw, id)
		}
		for i := 0; i < len(id); i++ {
			if id[i] < '0' || id[i] > '9' {
				t.Fatalf("%q -> id %q", raw, id)
			}
		}
	})
}
