// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package campaigns

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// D4Secrets tests secrets management.
type D4Secrets struct{}

func (d *D4Secrets) Name() string        { return "d4" }
func (d *D4Secrets) Description() string { return "Secrets Management" }

func (d *D4Secrets) Run(ctx context.Context, cfg Config) CampaignResult {
	result := CampaignResult{
		Campaign:    "d4",
		Description: "Secrets Management",
		StartTime:   time.Now(),
	}

	tests := []check{
		{"hardcoded_secrets_code", d.testHardcodedSecretsInCode},
		{"secrets_in_env", d.testSecretsInEnv},
		{"secret_file_permissions", d.testSecretFilePermissions},
		{"secrets_in_logs", d.testSecretsInLogs},
		{"secrets_in_debug", d.testSecretsInDebug},
		{"git_history_secrets", d.testGitHistorySecrets},
	}

	runTests(ctx, cfg, &result, tests)
	return result
}

func (d *D4Secrets) testHardcodedSecretsInCode(_ context.Context, _ Config) *Finding {
	repoRoot := findRepoRoot()
	if repoRoot == "" {
		return notTested
	}
	files, match, err := findLiteralSecret(repoRoot)
	if err != nil || files == 0 {
		return notTested
	}
	if match != "" {
		return &Finding{
			Severity:    "high",
			Title:       "Possible hardcoded secret in source",
			Description: "A name that says secret is given a literal value: " + match,
			Remediation: "Use environment variables or secret store for all credentials",
		}
	}
	return nil
}

// literalSecret is a name that says secret with a literal behind it. The
// names of variables, headers and files have no digit or start with a slash.
var literalSecret = regexp.MustCompile(`(?i)(?:password|secret|api_?key|private_?key)\w*\s*(?::?=|:)\s*"([^"/\s][^"\s]{7,})"`)

// findLiteralSecret reads the Go sources under root, tests left out, and
// returns how many it read and the place of the first literal, never its value.
func findLiteralSecret(root string) (files int, match string, err error) {
	tree := os.DirFS(root)
	err = fs.WalkDir(tree, ".", func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if n := e.Name(); path != "." && (n[0] == '.' || n == "testdata" || n == "vendor" || n == "node_modules") {
				return fs.SkipDir
			}
			return nil
		}
		if !e.Type().IsRegular() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := fs.ReadFile(tree, path)
		if err != nil {
			return err
		}
		files++
		for i, line := range strings.Split(string(src), "\n") {
			if m := literalSecret.FindStringSubmatch(line); m != nil && strings.ContainsAny(m[1], "0123456789") {
				match = fmt.Sprintf("%s:%d", path, i+1)
				return fs.SkipAll
			}
		}
		return nil
	})
	return files, match, err
}

func (d *D4Secrets) testSecretsInEnv(_ context.Context, _ Config) *Finding {
	// Check if sensitive env vars are set with actual values (not just names).
	sensitive := []string{"DATABASE_PASSWORD", "JWT_PRIVATE_KEY", "VAULT_TOKEN"}
	for _, key := range sensitive {
		val := os.Getenv(key)
		if val != "" && len(val) > 3 {
			return &Finding{
				Severity:    "medium",
				Title:       "Sensitive data in environment variable",
				Description: fmt.Sprintf("Environment variable %s contains a value", key),
				Remediation: "Use secret mount files instead of environment variables",
			}
		}
	}
	return nil
}

func (d *D4Secrets) testSecretFilePermissions(_ context.Context, _ Config) *Finding {
	secretPaths := []string{
		"/etc/unheaded/pki/root-ca.key",
		"/etc/unheaded/jwt-private.key",
		"/etc/unheaded/api-keys.json",
	}
	for _, path := range secretPaths {
		info, err := os.Stat(path)
		if err != nil {
			continue // File doesn't exist — not a finding.
		}
		perm := info.Mode().Perm()
		if perm&0077 != 0 { // Group or world readable.
			return &Finding{
				Severity:    "high",
				Title:       "Secret file has excessive permissions",
				Description: fmt.Sprintf("%s has permissions %o (should be 0600)", path, perm),
				Remediation: "Set file permissions to 0600 for secret files",
			}
		}
	}
	return nil
}

func (d *D4Secrets) testSecretsInLogs(_ context.Context, _ Config) *Finding {
	logPaths := []string{
		"/var/log/unheaded/auth-audit.log",
		"/var/log/unheaded/service.log",
	}
	for _, logPath := range logPaths {
		data, err := os.ReadFile(logPath) // #nosec G304 -- the fixed log paths listed above
		if err != nil {
			continue
		}
		if pattern := secretPattern(string(data)); pattern != "" {
			return &Finding{
				Severity:    "critical",
				Title:       "Secret found in log file",
				Description: fmt.Sprintf("Pattern '%s' found in %s", pattern, logPath),
				Remediation: "Sanitize all log output to remove sensitive values",
			}
		}
	}
	return nil
}

// secretPattern returns the first mark of a secret in content, in any case.
func secretPattern(content string) string {
	content = strings.ToLower(content)
	for _, p := range []string{"password=", "api_key=", "secret=", "token=eyj"} {
		if strings.Contains(content, p) {
			return p
		}
	}
	return ""
}

func (d *D4Secrets) testSecretsInDebug(ctx context.Context, cfg Config) *Finding {
	// Check debug endpoints for exposed secrets.
	debugEndpoints := []string{"/debug/vars", "/debug/pprof/", "/debug/env"}
	answered := false
	for _, ep := range debugEndpoints {
		resp, err := doHTTPRequest(ctx, cfg.GatewayAddr+ep, "GET", nil, nil)
		if err != nil {
			continue
		}
		answered = true
		status := resp.StatusCode
		_ = resp.Body.Close()
		if status == 200 {
			return &Finding{
				Severity:    "medium",
				Title:       "Debug endpoint publicly accessible",
				Description: fmt.Sprintf("%s returned 200 (may expose internal state)", ep),
				Endpoint:    ep,
				Remediation: "Restrict debug endpoints to admin role or internal network only",
			}
		}
	}
	if !answered {
		return notTested
	}
	return nil
}

func (d *D4Secrets) testGitHistorySecrets(_ context.Context, _ Config) *Finding {
	repoRoot := findRepoRoot()
	if repoRoot == "" {
		return notTested
	}
	// Quick check: search recent git log for obvious secret patterns.
	cmd := exec.Command("git", "-C", repoRoot, "log", "--oneline", "-100", "--diff-filter=A", "--name-only") // #nosec G204 -- Lich audit campaign; fixed git/grep binary, argv separate
	out, err := cmd.Output()
	if err != nil {
		return notTested
	}
	suspicious := []string{".env", "credentials", "private.key", ".pem", "apikey"}
	for _, line := range strings.Split(string(out), "\n") {
		for _, pattern := range suspicious {
			if strings.Contains(strings.ToLower(line), pattern) &&
				!strings.Contains(line, ".gitignore") &&
				!strings.Contains(line, "test") {
				return &Finding{
					Severity:    "medium",
					Title:       "Potentially sensitive file in git history",
					Description: fmt.Sprintf("File matching '%s' found in git history: %s", pattern, truncate(line, 100)),
					Remediation: "Remove sensitive files from git history using git filter-branch or BFG",
				}
			}
		}
	}
	return nil
}

func findRepoRoot() string {
	// Walk up from cwd looking for .git directory.
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
