// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cmd

import (
	"strings"
	"testing"
)

// An argument with no "=" is as likely the value alone as a typo in the key.
func TestSecretSet_DoesNotRepeatTheArgument(t *testing.T) {
	_, ctx, _ := newKingdom(t)
	err := newSecretSetCommand().RunFunc(ctx, []string{"db/password", "user=x", "hunter2"})
	if err == nil {
		t.Fatal("an argument that is no key=value pair was accepted")
	}
	if strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "argument 3") {
		t.Errorf("error = %q, want it to name the argument's place and not its text", err)
	}
}

func TestSecretGenerate_LengthMustBePositive(t *testing.T) {
	for _, n := range []string{"-1", "0"} {
		_, ctx, _ := newKingdom(t)
		c := newSecretGenerateCommand()
		if err := c.Flags.Parse([]string{"--length", n}); err != nil {
			t.Fatal(err)
		}
		if err := c.RunFunc(ctx, []string{"db/password"}); err == nil || !strings.Contains(err.Error(), "length") {
			t.Errorf("--length %s: %v, want a refusal that names the length", n, err)
		}
	}
}
