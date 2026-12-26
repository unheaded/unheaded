// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package tap reads the sources of the audit stream (ADR-167): each one from a
// place it has kept, so that no event is missed while nobody reads.
package tap

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/zhencapture"
)

// Tap is one source.
type Tap interface {
	Name() string
	// Run reads on from place ("": from now, or from the beginning where the
	// source is small) until ctx ends or the source fails. put takes what was
	// read and the place after it, and returns once it is safe or ctx has ended;
	// it may wait for hours when there is no room. Run is called again with the
	// last place put took.
	Run(ctx context.Context, place string, put Put) error
}

// Put takes records and the place behind them. There may be a place and no
// records, where nothing of what was read is for the stream.
type Put func(ctx context.Context, recs []auditstream.Record, place string) error

// lost is the record of what a source no longer had.
func lost(source, from, to string, count int64, why string) auditstream.Own {
	return auditstream.Own{Kind: auditstream.KindLost, Source: source, From: from, To: to, Count: count, Why: why}
}

const blanked = "[REDACTED:argument]"

var (
	// flagRE is an option that names a secret, and the word after it, inside a
	// text: `sh -c "x --token abc"`.
	flagRE = regexp.MustCompile(`(?i)(\s--?[a-z0-9_-]*(?:password|passwd|passphrase|secret|token|api-?key|credential|private-?key)["']?\s+["']?)([^\s"'\[-][^\s"']*)`)
	// headerRE is an HTTP header that carries one.
	headerRE = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization:\s*[a-z]+\s+|cookie:\s*|x-api-key:\s*)[^\s"'\[][^"']*`)
	// shortRE is an assignment whose value is too short for zhencapture's rule.
	shortRE = regexp.MustCompile(`(?i)\b([a-z0-9_]*(?:password|passwd|passphrase|secret|token|api_?key))=("[^"]*"|'[^']*'|[^\s"'\[][^\s"']*)`)
	assign  = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.-]*)=(.+)$`)
)

// Text is s with the secrets it is known by their shape taken out. A secret of
// no known shape stays.
func Text(s string) string {
	// A NUL inside a secret would hide it.
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", " "), "\uFFFD")
	s = flagRE.ReplaceAllString(s, "${1}"+blanked)
	s = headerRE.ReplaceAllString(s, "${1}"+blanked)
	s = shortRE.ReplaceAllString(s, "${1}="+blanked)
	s, _ = zhencapture.Redact(s)
	return s
}

// secretAfter are options that name no secret and take one, by program.
var secretAfter = map[string][]string{
	"sshpass":    {"-p"},
	"curl":       {"-u", "--user", "-U", "--proxy-user", "-b", "--cookie"},
	"wget":       {"--http-user", "--header"},
	"redis-cli":  {"-a", "--pass"},
	"ldapsearch": {"-w"}, "ldapmodify": {"-w"}, "ldapadd": {"-w"},
	"smbclient": {"-U"}, "htpasswd": {"-b"},
	"openssl": {"-pass", "-passin", "-passout", "-k", "-K"},
	"docker":  {"-p"}, "podman": {"-p"},
}

// secretJoined are options with the secret right behind them, by program.
var secretJoined = map[string][]string{
	"mysql": {"-p"}, "mysqldump": {"-p"}, "mariadb": {"-p"}, "mysqladmin": {"-p"},
	"sshpass": {"-p"}, "curl": {"-u", "-U", "-b"}, "7z": {"-p"},
}

// Args is a command line with the secrets taken out: the word after an option
// that names one, the value of a name that says it is one, and what Text finds
// in each word.
func Args(args []string) []string {
	out := make([]string, len(args))
	prog := ""
	next := false
	for i, a := range args {
		if i == 0 || prog == "" || prog == "sudo" || prog == "env" {
			// The program itself, also behind sudo, env and their options.
			if !strings.HasPrefix(a, "-") && !assign.MatchString(a) {
				prog = path.Base(a)
			}
		}
		if next {
			out[i], next = blanked, false
			continue
		}
		if m := assign.FindStringSubmatch(strings.TrimLeft(a, "-")); m != nil && zhencapture.NamesSecret(m[1]) {
			out[i] = a[:strings.IndexByte(a, '=')+1] + blanked
			continue
		}
		if slices.Contains(secretAfter[prog], a) {
			// docker run -p is a port; docker login -p is not.
			next = prog != "docker" && prog != "podman" || slices.Contains(args, "login")
		} else if strings.HasPrefix(a, "-") && !strings.ContainsAny(a, "= \n") && zhencapture.NamesSecret(strings.TrimLeft(a, "-")) {
			next = true
		}
		joined := false
		for _, o := range secretJoined[prog] {
			if strings.HasPrefix(a, o) && !strings.HasPrefix(a, "--") && len(a) > len(o) {
				out[i], joined = o+blanked, true
			}
		}
		if !joined {
			// The space lets a word that is a whole command line of its own begin
			// with an option.
			out[i] = Text(" " + a)[1:]
		}
	}
	return out
}

// cut keeps the first most bytes of s, whole runes, and says how long it was.
// Only of what is blanked already: half a secret is not found.
func cut(s string, most int) string {
	if len(s) <= most {
		return s
	}
	return strings.ToValidUTF8(s[:most], "") + fmt.Sprintf("[cut: %d bytes]", len(s))
}

// underSecret reports whether v has a text or a number under a key that names a
// secret and was not blanked.
func underSecret(v any) bool {
	switch x := v.(type) {
	case []any:
		return slices.ContainsFunc(x, underSecret)
	case map[string]any:
		for k, sub := range x {
			if zhencapture.NamesSecret(k) && holds(sub) || underSecret(sub) {
				return true
			}
		}
	}
	return false
}

func holds(v any) bool {
	switch x := v.(type) {
	case string:
		return x != "" && !strings.HasPrefix(x, "[REDACTED:")
	case float64:
		return true
	case []any:
		return slices.ContainsFunc(x, holds)
	case map[string]any:
		for _, sub := range x {
			if holds(sub) {
				return true
			}
		}
	}
	return false
}
