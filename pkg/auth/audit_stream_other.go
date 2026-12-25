// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build !unix

package auth

import (
	"fmt"
	"os"
)

// openAuditStream: the stream names are Unix names; elsewhere they are
// refused, and auditStreamFD does not match a path of this platform's shape.
func openAuditStream(path string, _ int) (*os.File, error) {
	return nil, fmt.Errorf("audit log %s: a stream of the process is not supported on this platform", path)
}
