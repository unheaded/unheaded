// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package pqc_policy

import (
	"encoding/hex"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// PolicyFile is the top-level YAML structure for policy files.
type PolicyFile struct {
	Version  string      `yaml:"version"`
	Policies []AppPolicy `yaml:"policies"`
}

// ParsePolicyFile reads and parses a YAML policy file from disk.
func ParsePolicyFile(path string) (*PolicyFile, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- operator-supplied configuration file path
	if err != nil {
		return nil, fmt.Errorf("pqc_policy: read file: %w", err)
	}
	return ParsePolicyBytes(data)
}

// ParsePolicyBytes parses a YAML policy from a byte slice.
func ParsePolicyBytes(data []byte) (*PolicyFile, error) {
	var pf PolicyFile
	if err := yaml.Unmarshal(data, &pf); err != nil {
		return nil, fmt.Errorf("pqc_policy: parse yaml: %w", err)
	}
	for i := range pf.Policies {
		p := &pf.Policies[i]
		for _, h := range p.PinnedKeysHex {
			b, err := hex.DecodeString(h)
			if err != nil || len(b) != 4 {
				return nil, fmt.Errorf("pqc_policy: service %d: pinned key %q is not 4 bytes in hex", p.ServiceID, h)
			}
			p.PinnedKeys = append(p.PinnedKeys, [4]byte(b))
		}
	}
	if pf.Version == "" {
		pf.Version = "1.0"
	}
	return &pf, nil
}
