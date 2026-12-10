// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package champion

import (
	"errors"
	"fmt"
	"math"
)

// RevertTool is the tool a revert is queued as (migration 067). It is built
// by `zhen-claude confirm revert <action-id>`, signed by the person with both
// signatures, and run by the executor through ConfirmCall; no model emits
// it (Dispatch does not know it) and no pending token is made for it
// (PendingCallFor refuses it). Its call names the action and, normally, the
// hash the file must have, so what the person signed is the exact bytes
// that will be replaced (S-HOMECOMING Step 69).
const RevertTool = "revert_action"

// ErrRevertQueueOnly refuses any route to a revert but a signed queue row.
var ErrRevertQueueOnly = errors.New("a revert runs only from a signed queue approval (zhen-claude confirm revert)")

// RevertArgs reads a revert_action call strictly: action_id, a whole
// number from 1 to 2^53, and expect_sha256, 64 lowercase hex when present.
// Any other key is refused.
func RevertArgs(args map[string]any) (int64, string, error) {
	var id int64
	var expect string
	seen := false
	for k, v := range args {
		switch k {
		case "action_id":
			f, ok := v.(float64)
			if !ok || f != math.Trunc(f) || f < 1 || f > 1<<53 {
				return 0, "", fmt.Errorf("%s: action_id must be a whole number from 1 to 2^53", RevertTool)
			}
			id, seen = int64(f), true
		case "expect_sha256":
			s, ok := v.(string)
			if !ok || !isSHA256Hex(s) {
				return 0, "", fmt.Errorf("%s: expect_sha256 must be 64 lowercase hex", RevertTool)
			}
			expect = s
		default:
			return 0, "", fmt.Errorf("%s: unknown argument %q", RevertTool, k)
		}
	}
	if !seen {
		return 0, "", fmt.Errorf("%s: missing action_id", RevertTool)
	}
	return id, expect, nil
}
