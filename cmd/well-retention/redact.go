// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"encoding/json"

	"unheaded/pkg/zhencapture"
)

// keyedTag is what zhencapture.RedactJSON writes for a value its key gives away.
const keyedTag = "[REDACTED:assignment]"

// redactRow returns a copy of row with every string, at any depth, passed
// through the shared redactor (pkg/zhencapture/redact_patterns.json:
// secrets, tokens, keys, URL passwords, email addresses), and the number
// of replacements. What stands under a key that names a secret goes too,
// numbers included: "password" says of hunter2222 what its shape does not.
// Keys, other numbers, booleans and nulls are kept. Nothing an archive class
// reads reaches retention_archive without this.
func redactRow(row map[string]any) (map[string]any, int) {
	n := 0
	out, _ := redactValue(row, false, &n).(map[string]any)
	return out, n
}

func redactValue(v any, secret bool, n *int) any {
	switch x := v.(type) {
	case string:
		s, k := zhencapture.Redact(x)
		if secret && k == 0 && s != "" {
			s, k = keyedTag, 1
		}
		*n += k
		return s
	case float64, json.Number:
		if secret {
			*n++
			return keyedTag
		}
		return v
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[k] = redactValue(e, secret || zhencapture.NamesSecret(k), n)
		}
		return m
	case []any:
		s := make([]any, len(x))
		for i, e := range x {
			s[i] = redactValue(e, secret, n)
		}
		return s
	default:
		return v
	}
}
