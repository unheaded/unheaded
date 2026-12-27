// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package cmd

import (
	"strings"
	"testing"
)

func TestServicePort_RefusesWhatItDoesNotKnow(t *testing.T) {
	if p, err := servicePort("timeguru"); err != nil || p != 19000 {
		t.Fatalf("timeguru: %d, %v", p, err)
	}
	p, err := servicePort("sword")
	if err == nil || p != 0 || !strings.Contains(err.Error(), "timeguru") {
		t.Fatalf("an unknown service: %d, %v", p, err)
	}
}
