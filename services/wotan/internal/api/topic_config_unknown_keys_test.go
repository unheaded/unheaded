// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package api

import (
	"testing"

	"unheaded/pkg/auth"
)

// Today's behaviour, not a wish: a misspelt key under topics: is dropped
// without a word, and what it meant to close stays open. Whoever makes the
// loader refuse unknown keys turns this test around.
func TestParseTopicConfig_AMisspeltKeyIsIgnored(t *testing.T) {
	cfg, err := parseTopicConfig([]byte(`topics:
  auto_approve: [timeguru]
  permisions:
    services:
      timeguru:
        subscribe: ["timeline.*"]
  signed_prefix: ["mine."]
`))
	if err != nil {
		t.Fatalf("a misspelt key is refused now (%v): say so here and in the wiki", err)
	}
	id := &auth.Identity{Subject: "timeguru", Extra: map[string]string{"auth_method": "eddsa"}}
	if ok, why := cfg.Permit(id, "subscribe", "#"); !ok {
		t.Errorf("the misspelt permissions closed something: %s", why)
	}
	if cfg.RequiresSignature("mine.x") {
		t.Error("the misspelt signed prefix took effect")
	}
}
