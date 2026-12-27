// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package privacy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A short password is no secret to the scanner, which goes by shape and
// entropy; the name beside it is what gives it away, however it is written.
func TestRedact_ASecretNamedInJSONYAMLOrAnEnvironment(t *testing.T) {
	scanner := filepath.Join(t.TempDir(), "finds-nothing")
	if err := os.WriteFile(scanner, []byte("#!/bin/sh\ncat >/dev/null\necho '[]'\n"), 0o700); err != nil { // #nosec G306 -- a test's own program
		t.Fatal(err)
	}
	r, err := NewRedactor(RedactorConfig{Scanner: scanner})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ in, kept string }{
		{`password=hunter2`, `password=`},
		{`{"password":"hunter2","user":"ann"}`, `","user":"ann"}`},
		{`{"password": "hunter2 and, more hunter2"}`, `"}`},
		{`{"log":"{\"token\":\"hunter2\"}"}`, `{"log":"{\"token\":`},
		{`WELL_PASSWORD=hunter2`, `WELL_PASSWORD=`},
		{`{"db_password":"hunter2"}`, `{"db_password":"`},
		{`password: 'hunter2'`, `password: '`},
		{`password = "hunter2`, `password = "`},
	} {
		for _, tier := range []Tier{TierRepo, TierOps} {
			out, n, err := r.Redact(context.Background(), c.in, tier)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, "hunter2") || n["secret"] != 1 {
				t.Errorf("%s: %s leaves as %s (%s)", tier, c.in, out, n)
			}
			if !strings.Contains(out, c.kept) {
				t.Errorf("%s: %s lost what is no secret: %s", tier, c.in, out)
			}
		}
	}
	for _, plain := range []string{`{"max_tokens":600,"tokens":5}`, `password=""`, `the token is spent`, `{"password":""}`} {
		if out, _, err := r.Redact(context.Background(), plain, TierRepo); err != nil || out != plain {
			t.Errorf("%s became %s (%v)", plain, out, err)
		}
	}
}
