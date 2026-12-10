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
// (PendingCallFor and IssuePendingConfirmation refuse it). Its call is a
// RevertSpec: the snapshot row, the path, the hash of what goes back, and
// what the file is now, so what the person signed is the exact bytes that
// are replaced and the exact bytes that replace them (S-HOMECOMING Step 69;
// review 3, F1).
const RevertTool = "revert_action"

// ErrRevertQueueOnly refuses any route to a revert but a signed queue row.
var ErrRevertQueueOnly = errors.New("a revert runs only from a signed queue approval (zhen-claude confirm revert)")

// RevertArgs reads a revert_action call strictly into the spec it signs:
// action_id and snapshot_id, whole numbers from 1 to 2^53; path; before_sha256
// and expect_sha256, 64 lowercase hex; existed and absent, booleans; exactly
// one of expect_sha256 and absent: true. Every one is required (absent only
// when there is no expect_sha256), and any other key is refused.
func RevertArgs(args map[string]any) (RevertSpec, error) {
	var s RevertSpec
	seen := map[string]bool{}
	id := func(k string, v any) (int64, error) {
		f, ok := v.(float64)
		if !ok || f != math.Trunc(f) || f < 1 || f > 1<<53 {
			return 0, fmt.Errorf("%s: %s must be a whole number from 1 to 2^53", RevertTool, k)
		}
		return int64(f), nil
	}
	hexArg := func(k string, v any) (string, error) {
		h, ok := v.(string)
		if !ok || !isSHA256Hex(h) {
			return "", fmt.Errorf("%s: %s must be 64 lowercase hex", RevertTool, k)
		}
		return h, nil
	}
	var err error
	for k, v := range args {
		seen[k] = true
		switch k {
		case "action_id":
			s.ActionID, err = id(k, v)
		case "snapshot_id":
			s.SnapshotID, err = id(k, v)
		case "path":
			p, ok := v.(string)
			if !ok {
				err = fmt.Errorf("%s: path must be a string", RevertTool)
			}
			s.Path = p
		case "before_sha256":
			s.BeforeSHA, err = hexArg(k, v)
		case "expect_sha256":
			s.ExpectSHA, err = hexArg(k, v)
		case "existed":
			b, ok := v.(bool)
			if !ok {
				err = fmt.Errorf("%s: existed must be true or false", RevertTool)
			}
			s.Existed = b
		case "absent":
			b, ok := v.(bool)
			if !ok || !b {
				err = fmt.Errorf("%s: absent, when given, must be true", RevertTool)
			}
			s.Absent = b
		default:
			err = fmt.Errorf("%s: unknown argument %q", RevertTool, k)
		}
		if err != nil {
			return RevertSpec{}, err
		}
	}
	for _, k := range []string{"action_id", "snapshot_id", "path", "before_sha256", "existed"} {
		if !seen[k] {
			return RevertSpec{}, fmt.Errorf("%s: missing %s", RevertTool, k)
		}
	}
	if err := s.check(); err != nil {
		return RevertSpec{}, err
	}
	return s, nil
}

// Args is the call a spec is signed as: RevertArgs' inverse.
func (s RevertSpec) Args() map[string]any {
	a := map[string]any{"action_id": float64(s.ActionID), "snapshot_id": float64(s.SnapshotID), "path": s.Path,
		"before_sha256": s.BeforeSHA, "existed": s.Existed}
	if s.Absent {
		a["absent"] = true
	} else {
		a["expect_sha256"] = s.ExpectSHA
	}
	return a
}
