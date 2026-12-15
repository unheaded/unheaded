// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package gungnir_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/champion"
	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/gungnir"
	"unheaded/pkg/metrics"
	"unheaded/pkg/sealedcask"
	"unheaded/pkg/zhenapproval"
)

// The purposes the metrics name live in other packages, which import this
// one: what they sign is counted under their own name, not as "evidence".
func TestPurposesAreCountedByName(t *testing.T) {
	key := gungnir.GenerateDevKey()
	s, err := gungnir.NewSignerWithID(key)
	if err != nil {
		t.Fatal(err)
	}
	value := func(purpose, op string) string {
		var b bytes.Buffer
		if err := metrics.DefaultRegistry.Gather(&b); err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(b.String(), "\n") {
			if strings.HasPrefix(l, "unheaded_sig_operations_total{") && strings.Contains(l, `purpose="`+purpose+`"`) && strings.Contains(l, `op="`+op+`"`) && strings.Contains(l, `alg="ml-dsa-87"`) && strings.Contains(l, `result="ok"`) {
				return l[strings.LastIndexByte(l, ' ')+1:]
			}
		}
		return ""
	}
	verified := value("cartridge", "verify")
	for purpose, sign := range map[string]func() error{
		"cask":     func() error { _, err := s.SignEvidence([]byte("m"), sealedcask.Purpose); return err },
		"approval": func() error { _, err := s.SignEvidenceDetached([]byte("m"), zhenapproval.Purpose); return err },
		"runbook":  func() error { _, err := champion.SealRunbookManifest([]byte("m"), key); return err },
		"evidence": func() error { _, err := s.SignEvidence([]byte("m"), "manifest"); return err },
		"cartridge": func() error {
			seal, err := s.For(mlsig.PurposeCartridge).SignFor([]byte("m"), time.Hour)
			if err != nil {
				return err
			}
			return gungnir.Verify([]byte("m"), seal, key.Public(), mlsig.PurposeCartridge)
		},
		"seal": func() error { _, err := s.Sign([]byte("m")); return err },
	} {
		before := value(purpose, "sign")
		if err := sign(); err != nil {
			t.Fatal(err)
		}
		if value(purpose, "sign") == before {
			t.Errorf("%s: its signature is not counted under its name", purpose)
		}
	}
	if value("cartridge", "verify") == verified {
		t.Error("a cartridge's verification is not counted under its name")
	}
}
