// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// MaxClientData caps the client data JSON a browser sends.
const MaxClientData = 1024

// Errors of the client data checks.
var (
	ErrClientData  = errors.New("webauthn: client data is malformed or over its cap")
	ErrType        = errors.New("webauthn: client data has the wrong type")
	ErrChallenge   = errors.New("webauthn: client data has another challenge")
	ErrOrigin      = errors.New("webauthn: client data has an origin that is not accepted")
	ErrCrossOrigin = errors.New("webauthn: a cross-origin ceremony")
)

type clientData struct {
	Type        *string `json:"type"`
	Challenge   *string `json:"challenge"`
	Origin      *string `json:"origin"`
	CrossOrigin *bool   `json:"crossOrigin"`
}

// clientDataFields are clientData's names, as they are written.
var clientDataFields = []string{"type", "challenge", "origin", "crossOrigin"}

// checkClientData holds the client data JSON to typ, the challenge and the
// relying party's origins. Fields a browser adds are tolerated; a key twice
// at any level is refused.
func checkClientData(rp RelyingParty, typ string, challenge, raw []byte) error {
	if len(raw) == 0 || len(raw) > MaxClientData {
		return fmt.Errorf("%w: %d bytes", ErrClientData, len(raw))
	}
	if err := noDuplicateKeys(raw); err != nil {
		return fmt.Errorf("%w: %v", ErrClientData, err)
	}
	var cd clientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return fmt.Errorf("%w: %v", ErrClientData, err)
	}
	if cd.Type == nil || cd.Challenge == nil || cd.Origin == nil {
		return fmt.Errorf("%w: type, challenge or origin missing", ErrClientData)
	}
	if *cd.Type != typ {
		return ErrType
	}
	got, err := base64.RawURLEncoding.Strict().DecodeString(*cd.Challenge)
	if err != nil || len(challenge) == 0 || subtle.ConstantTimeCompare(got, challenge) != 1 {
		return ErrChallenge
	}
	if !slices.Contains(rp.Origins, *cd.Origin) {
		return ErrOrigin
	}
	if cd.CrossOrigin != nil && *cd.CrossOrigin {
		return ErrCrossOrigin
	}
	return nil
}

// noDuplicateKeys walks a JSON document and refuses an object with a key
// twice (encoding/json keeps the last one silently), or with one of client
// data's fields in other letters ("ORIGIN"), which encoding/json takes for the
// field.
func noDuplicateKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var walk func(depth int) error
	walk = func(depth int) error {
		if depth > 8 {
			return errors.New("nested too deep")
		}
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		d, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch d {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return err
				}
				ks, _ := k.(string)
				if seen[ks] {
					return fmt.Errorf("key %q twice", ks)
				}
				if depth == 0 && slices.ContainsFunc(clientDataFields, func(f string) bool { return ks != f && strings.EqualFold(ks, f) }) {
					return fmt.Errorf("key %q is a field's name in other letters", ks)
				}
				seen[ks] = true
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
		case '[':
			for dec.More() {
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
		}
		_, err = dec.Token() // the closing delimiter
		return err
	}
	if err := walk(0); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("data after the object")
	}
	return nil
}
