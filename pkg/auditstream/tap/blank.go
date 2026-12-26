// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"unheaded/pkg/zhencapture"
)

// Two rules, for every source alike:
//
//   - A command line (Args, Line, Script; command.go) is hidden word by word
//     unless a word is of a kind known to be harmless. Nobody can list the ways to
//     put a secret on a command line, so what is not known is not shown.
//   - Any other text (Text) is shown but for what a name before it or its shape
//     gives away: it is what sshd, logind and the like say of themselves.

const blanked = "[REDACTED:argument]"

var hashKey atomic.Pointer[[]byte]

func init() {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	UseKey(k)
}

// UseKey sets the key of the hashes that stand for what was not understood. It
// stays with the sender: with a bare hash, whoever has the receiver could try
// every word of a dictionary against a password.
func UseKey(k []byte) { k = slices.Clone(k); hashKey.Store(&k) }

func hashOf(parts ...string) string {
	h := hmac.New(sha512.New384, *hashKey.Load())
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// hidden stands for a word that is not of a harmless kind: how long it is, and
// a hash by which two that are the same are known for it.
func hidden(s string) string { return fmt.Sprintf("[%d bytes: %s]", len(s), hashOf(s)) }

// unreadText stands for a text of its own: a script, a document.
func unreadText(what, s string) string {
	return fmt.Sprintf("[%s of %d bytes: %s]", what, len(s), hashOf(s))
}

// secretWords make a name one of a secret, wherever in it they stand.
var secretWords = []string{"pass", "pwd", "secret", "token", "key", "cred", "cookie", "bearer", "authorization", "otp", "dsn", "connectionstring", "private", "jwt", "x-auth", "signature"}

// innocent are names with such a word in them that say something else.
var innocent = regexp.MustCompile(`(?i)^(?:no|without)[-_]|(?:keyboard|keyword|keymap|keyring|keyserver|passive|compass|bypass|passthrough|monkey|turkey|hotkey|compat)|(?:file|tokens|path|dir|fd|type|name|size|len|length|count|algo|alg|format|usage|id|ids)$`)

var patRE = regexp.MustCompile(`(?:^|[_-])pat$`) // a personal access token

// secretName reports whether a value under name is a secret.
func secretName(name string) bool {
	l := strings.ToLower(strings.Trim(name, `-"' `))
	if l == "" || innocent.MatchString(l) || name == "PWD" || name == "OLDPWD" {
		return false
	}
	if patRE.MatchString(l) {
		return true
	}
	return slices.ContainsFunc(secretWords, func(w string) bool { return strings.Contains(l, w) })
}

var (
	// nameRE is the name in name=value or name: value, quoted or not, as in an
	// assignment, an URL's query, a header, JSON or a list of options.
	nameRE = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.-]*)\\?["']?\s*([=:])(\s*)`)
	// valueRE is what stands behind it.
	valueRE = regexp.MustCompile(`^(?:\\?"(?:[^"\\]|\\.)*"?|'[^']*'?|[^\s"',;&(){}\[\]<>|]+)`)
	lineRE  = regexp.MustCompile(`^[^"'\n\[]+`)
	// optRE is an option inside a text, up to the word after it.
	optRE = regexp.MustCompile(`(?:^|[\s"'(=;|&])--?([A-Za-z][A-Za-z0-9_-]*)["']?\s+`)
	// wordRE is that word.
	wordRE = regexp.MustCompile(`^(?:"[^"]*"?|'[^']*'?|[^\s"']+)`)
	// hereRE is where a program ran: no password, whatever a rule says of "pwd".
	hereRE = regexp.MustCompile(`\b(?:OLD)?PWD=/[^\s;]*`)
	// urlRE is a login in an URL.
	urlRE = regexp.MustCompile(`\b([A-Za-z][A-Za-z0-9+.-]*)://([^/\s@"'?#]+)@`)
	// farRE is a login before a host with no scheme: bob:word@host.
	farRE = regexp.MustCompile(`(^|[\s"'=])([a-z_][a-z0-9_-]*):([^\s@/:"']+)@`)
	// shapeRE are tokens known by how they begin, beside zhencapture's.
	shapeRE  = regexp.MustCompile(`\b(?:glpat-|gldt-|hf_|npm_|pypi-|dop_v1_|shpat_|AIza|ya29\.|hvs\.|SG\.|rk_live_|sk_live_|dckr_pat_|tskey-|xapp-)[A-Za-z0-9_.-]{8,}`)
	mixRE    = regexp.MustCompile(`(SHA256:)?[A-Za-z0-9+_-]{24,}`)
	goTestRE = regexp.MustCompile(`^Test[A-Z][A-Za-z_]*[0-9]{6,}$`) // where a Go test keeps its files
	upperRE  = regexp.MustCompile(`[A-Z]`)
	lowerRE  = regexp.MustCompile(`[a-z]`)
	digitRE  = regexp.MustCompile(`[0-9]`)
	loneRE   = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)
	refRE    = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*|\{[A-Za-z_][A-Za-z0-9_]*\}|[0-9@*#?])$`)
)

// maxRead is the longest text that is read: some rules take time by its square.
const maxRead = 16 << 10

// harmless reports whether a value under a secret's name shows nothing: a
// variable, a tag of ours, nothing at all.
func harmless(v string) bool {
	v = strings.Trim(v, `"'\`)
	return v == "" || v == "true" || v == "false" || refRE.MatchString(v) || strings.HasPrefix(v, "[REDACTED") || strings.HasPrefix(v, "$(")
}

// submatches replaces every match of re by what f makes of its groups.
func submatches(re *regexp.Regexp, s string, f func(m []string) string) string {
	var b strings.Builder
	at := 0
	for _, x := range re.FindAllStringSubmatchIndex(s, -1) {
		m := make([]string, len(x)/2)
		for i := range m {
			if x[2*i] >= 0 {
				m[i] = s[x[2*i]:x[2*i+1]]
			}
		}
		b.WriteString(s[at:x[0]])
		b.WriteString(f(m))
		at = x[1]
	}
	b.WriteString(s[at:])
	return b.String()
}

// Text is s with the secrets taken out that a name before them or their shape
// gives away. A secret of neither kind stays: nothing in a sentence says that a
// word is a password.
func Text(s string) string {
	if len(s) > maxRead {
		return unreadText("text", s)
	}
	// A NUL inside a secret would hide it.
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
	s = submatches(urlRE, s, func(m []string) string {
		user, _, both := strings.Cut(m[2], ":")
		switch {
		case both && (user == "" || loneRE.MatchString(user)):
			return m[1] + "://" + user + ":" + blanked + "@"
		case both || strings.HasPrefix(m[1], "http") || !loneRE.MatchString(user):
			return m[1] + "://" + blanked + "@"
		}
		return m[0]
	})
	s = farRE.ReplaceAllString(s, "${1}${2}:"+blanked+"@")
	s = pairs(s)
	s = options(s)
	s = shapeRE.ReplaceAllString(s, blanked)
	s = mixRE.ReplaceAllStringFunc(s, func(w string) string {
		if goTestRE.MatchString(w) || strings.HasPrefix(w, "SHA256:") { // the fingerprint of the key somebody came in with
			return w
		}
		if upperRE.MatchString(w) && lowerRE.MatchString(w) && digitRE.MatchString(w) {
			return blanked
		}
		return w
	})
	var b strings.Builder
	at := 0
	for _, x := range hereRE.FindAllStringIndex(s, -1) {
		part, _ := zhencapture.Redact(s[at:x[0]])
		b.WriteString(part + s[x[0]:x[1]])
		at = x[1]
	}
	part, _ := zhencapture.Redact(s[at:])
	b.WriteString(part)
	return b.String()
}

// pairs blanks the value behind each name in a text that says secret.
func pairs(s string) string {
	var b strings.Builder
	for {
		x := nameRE.FindStringSubmatchIndex(s)
		if x == nil {
			b.WriteString(s)
			return b.String()
		}
		if !secretName(s[x[2]:x[3]]) {
			// The value may be such a pair itself: -o username=a,password=b.
			b.WriteString(s[:x[5]])
			s = s[x[5]:]
			continue
		}
		b.WriteString(s[:x[1]])
		header := s[x[4]:x[5]] == ":" && x[7] > x[6]
		s = s[x[1]:]
		v := valueRE.FindString(s)
		if header && !strings.HasPrefix(v, `"`) && !strings.HasPrefix(v, "'") && !strings.HasPrefix(v, `\`) {
			v = lineRE.FindString(s) // a header's value has blanks in it
		}
		if v == "" || harmless(v) {
			b.WriteString(v)
		} else {
			b.WriteString(blanked)
		}
		s = s[len(v):]
	}
}

// options blanks the word after each option of a text whose name says secret.
func options(s string) string {
	var b strings.Builder
	for {
		x := optRE.FindStringSubmatchIndex(s)
		if x == nil {
			b.WriteString(s)
			return b.String()
		}
		if !secretName(s[x[2]:x[3]]) {
			b.WriteString(s[:x[3]])
			s = s[x[3]:]
			continue
		}
		b.WriteString(s[:x[1]])
		s = s[x[1]:]
		w := wordRE.FindString(s)
		if harmless(w) || w == "" {
			b.WriteString(w)
		} else {
			b.WriteString(blanked)
		}
		s = s[len(w):]
	}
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
			if (secretName(k) || zhencapture.NamesSecret(k)) && holds(sub) || underSecret(sub) {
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
