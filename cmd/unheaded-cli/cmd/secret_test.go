// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cmd

import (
	"strings"
	"testing"
	"time"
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

// Without --force nothing is deleted, and a script must be able to tell.
func TestSecretDelete_WithoutForceIsAnError(t *testing.T) {
	_, ctx, _ := newKingdom(t)
	if err := run(t, ctx, NewSecretCommand(), "delete", "db/password"); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Errorf("%v, want an error that names --force", err)
	}
}

func TestParseDuration(t *testing.T) {
	for s, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "90m": 90 * time.Minute, "1.5h": 90 * time.Minute} {
		if got, err := parseDuration(s); err != nil || got != want {
			t.Errorf("%q = %v, %v; want %v", s, got, err, want)
		}
	}
	for _, s := range []string{"", "d", "7xd", "1.5d", "1h2d", "7 d", "300000d"} {
		if got, err := parseDuration(s); err == nil {
			t.Errorf("%q was read as %v", s, got)
		}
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
