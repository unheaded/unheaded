// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package lichtools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The process limit is limits.pids of the policy: what it says goes to prlimit,
// and 1024 when it says nothing. 256 was too few for a cold Go build.
func TestPidsLimitIsASetting(t *testing.T) {
	root := filepath.Join("..", "..")
	repo := filepath.Join(root, "configs", "lich-mcp.yaml")
	policy, err := os.ReadFile(repo)
	if err != nil {
		t.Fatal(err)
	}
	const line = "  pids: 1024"
	if strings.Count(string(policy), line) != 1 {
		t.Fatalf("%s does not hold %q once", repo, line)
	}
	for _, c := range []struct{ name, line, want string }{
		{"the repo's own", line, "--nproc=1024"},
		{"no line", "", "--nproc=1024"},
		{"another value", "  pids: 300", "--nproc=300"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "lich.yaml")
			if err := os.WriteFile(f, []byte(strings.Replace(string(policy), line, c.line, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfig(f, root)
			if err != nil {
				t.Fatal(err)
			}
			s := &netnsSandbox{unshareBin: "unshare", prlimitBin: "prlimit", shBin: "sh"}
			if argv := strings.Join(s.confineArgv(cfg.Limits, []string{"true"}), " "); !strings.Contains(argv, c.want+" ") {
				t.Errorf("want %s in %s", c.want, argv)
			}
		})
	}
}
