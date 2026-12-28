// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package migration

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func TestGenerateToken(t *testing.T) {
	flowLabel := uint32(0x12345678)
	seq := uint16(42)

	token := GenerateToken(flowLabel, seq)

	if len(token) != 6 {
		t.Errorf("Expected token length 6, got %d", len(token))
	}

	// Verify flow label
	decodedLabel := binary.BigEndian.Uint32(token[0:4])
	if decodedLabel != flowLabel {
		t.Errorf("Expected flow label %d, got %d", flowLabel, decodedLabel)
	}

	// Verify sequence
	decodedSeq := binary.BigEndian.Uint16(token[4:6])
	if decodedSeq != seq {
		t.Errorf("Expected sequence %d, got %d", seq, decodedSeq)
	}
}

// Nothing in a migration token is authenticated: any six bytes pass, under
// any secret. This holds the gap in sight until the token carries a MAC.
func TestValidateToken_ChecksOnlyTheLength(t *testing.T) {
	token := GenerateToken(0x12345678, 42)
	if !ValidateToken(token, []byte("one")) || !ValidateToken(token, []byte("two")) || !ValidateToken(make([]byte, 6), nil) {
		t.Error("ValidateToken checks more than the length now: test that instead")
	}
}

func TestValidateTokenShort(t *testing.T) {
	token := []byte{0x01, 0x02, 0x03}
	secret := []byte("my-secret-key")

	valid := ValidateToken(token, secret)
	if valid {
		t.Errorf("Expected short token to be invalid")
	}
}

func TestGenerateRetryToken(t *testing.T) {
	src := []byte{192, 0, 2, 100}
	a, b := GenerateRetryToken([]byte("one"), src), GenerateRetryToken([]byte("one"), src)
	if len(a) != 16 || len(b) != 16 {
		t.Fatalf("%d and %d bytes, want 16", len(a), len(b))
	}
	if bytes.Equal(a, b) {
		t.Error("two tokens for one address are the same")
	}
}

// The time is in the MAC and not in the token, so ValidateRetryToken cannot
// recompute it: it refuses every token, its own fresh ones too.
func TestValidateRetryToken_RefusesEverything(t *testing.T) {
	src := []byte{192, 0, 2, 100}
	if ValidateRetryToken(GenerateRetryToken([]byte("one"), src), []byte("one"), src, time.Hour) {
		t.Error("ValidateRetryToken accepted a token: test its age and address now")
	}
}

func TestValidateRetryTokenEmptySecret(t *testing.T) {
	token := GenerateRetryToken([]byte("secret"), []byte{192, 168, 1, 1})
	srcIP := []byte{192, 168, 1, 1}

	valid := ValidateRetryToken(token, []byte{}, srcIP, 1*time.Second)
	if valid {
		t.Errorf("Expected validation to fail with empty secret")
	}
}

func TestValidateRetryTokenEmptyIP(t *testing.T) {
	token := GenerateRetryToken([]byte("secret"), []byte{192, 168, 1, 1})
	shieldSecret := []byte("secret")

	valid := ValidateRetryToken(token, shieldSecret, []byte{}, 1*time.Second)
	if valid {
		t.Errorf("Expected validation to fail with empty IP")
	}
}

func TestValidateRetryTokenWrongLength(t *testing.T) {
	shieldSecret := []byte("shield-secret")
	srcIP := []byte{192, 168, 1, 100}

	valid := ValidateRetryToken([]byte("short"), shieldSecret, srcIP, 1*time.Second)
	if valid {
		t.Errorf("Expected validation to fail with wrong token length")
	}
}

func TestAddressValidatorChallenge(t *testing.T) {
	shieldSecret := []byte("my-secret")
	validator := NewAddressValidator(shieldSecret, 10*time.Second)

	srcIPStr := "192.168.1.100"
	srcIP := []byte{192, 168, 1, 100}

	token := validator.ChallengeAddress(srcIPStr, srcIP)

	if len(token) != 16 {
		t.Errorf("Expected token length 16, got %d", len(token))
	}
}

func TestAddressValidatorValidate(t *testing.T) {
	shieldSecret := []byte("my-secret")
	validator := NewAddressValidator(shieldSecret, 10*time.Second)

	srcIPStr := "192.168.1.100"
	srcIP := []byte{192, 168, 1, 100}

	// Challenge address
	token := validator.ChallengeAddress(srcIPStr, srcIP)

	// Validate with correct token
	if !validator.ValidateAddress(srcIPStr, srcIP, token) {
		t.Errorf("Expected validation to succeed with correct token")
	}

	// Now the address should be validated
	if !validator.IsValidated(srcIPStr) {
		t.Errorf("Expected address to be marked as validated")
	}
}

func TestAddressValidatorWrongToken(t *testing.T) {
	shieldSecret := []byte("my-secret")
	validator := NewAddressValidator(shieldSecret, 10*time.Second)

	srcIPStr := "192.168.1.100"
	srcIP := []byte{192, 168, 1, 100}

	// Challenge address
	validator.ChallengeAddress(srcIPStr, srcIP)

	// Try to validate with wrong token
	wrongToken := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10}
	if validator.ValidateAddress(srcIPStr, srcIP, wrongToken) {
		t.Errorf("Expected validation to fail with wrong token")
	}
}

func TestAddressValidatorExpiry(t *testing.T) {
	shieldSecret := []byte("my-secret")
	validator := NewAddressValidator(shieldSecret, time.Hour)

	srcIPStr := "192.168.1.100"
	srcIP := []byte{192, 168, 1, 100}

	// Challenge and validate
	token := validator.ChallengeAddress(srcIPStr, srcIP)
	validator.ValidateAddress(srcIPStr, srcIP, token)

	// Should be validated immediately
	if !validator.IsValidated(srcIPStr) {
		t.Errorf("Expected address to be validated immediately")
	}

	validator.validatedIPs[srcIPStr] = time.Now().Add(-2 * time.Hour).UnixNano()

	// Should no longer be validated
	if validator.IsValidated(srcIPStr) {
		t.Errorf("Expected validation to expire")
	}
}

func TestAddressValidatorReChallenge(t *testing.T) {
	shieldSecret := []byte("my-secret")
	validator := NewAddressValidator(shieldSecret, time.Hour)

	srcIPStr := "192.168.1.100"
	srcIP := []byte{192, 168, 1, 100}

	// First challenge and validation
	token1 := validator.ChallengeAddress(srcIPStr, srcIP)
	validator.ValidateAddress(srcIPStr, srcIP, token1)

	if !validator.IsValidated(srcIPStr) {
		t.Errorf("Expected address to be validated")
	}

	validator.validatedIPs[srcIPStr] = time.Now().Add(-2 * time.Hour).UnixNano()

	if validator.ValidateAddress(srcIPStr, srcIP, token1) {
		t.Errorf("a used token validated the address again")
	}

	// Challenge again
	token2 := validator.ChallengeAddress(srcIPStr, srcIP)
	validator.ValidateAddress(srcIPStr, srcIP, token2)

	if !validator.IsValidated(srcIPStr) {
		t.Errorf("Expected address to be re-validated after re-challenge")
	}
}

func TestAddressValidatorMultipleIPs(t *testing.T) {
	shieldSecret := []byte("my-secret")
	validator := NewAddressValidator(shieldSecret, 10*time.Second)

	ips := map[string][]byte{
		"192.168.1.100": {192, 168, 1, 100},
		"192.168.1.101": {192, 168, 1, 101},
		"192.168.1.102": {192, 168, 1, 102},
	}

	// Validate different IPs
	for ipStr, ipBytes := range ips {
		token := validator.ChallengeAddress(ipStr, ipBytes)
		if !validator.ValidateAddress(ipStr, ipBytes, token) {
			t.Errorf("Expected validation to succeed for %s", ipStr)
		}
	}

	// All should be validated
	for ipStr := range ips {
		if !validator.IsValidated(ipStr) {
			t.Errorf("Expected %s to be validated", ipStr)
		}
	}
}
