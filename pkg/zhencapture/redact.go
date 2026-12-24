// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhencapture

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// redactPatterns lives in a JSON file so a non-Go capture writer can read
// the same rules (the retired Python MCP server did; cmd/zhen-mcp now uses
// this package).
//
//go:embed redact_patterns.json
var redactPatterns []byte

type pattern struct {
	name string
	re   *regexp.Regexp
	repl string
}

var patterns = mustLoadPatterns(redactPatterns)

func mustLoadPatterns(raw []byte) []pattern {
	ps, err := loadPatterns(raw)
	if err != nil {
		panic(err)
	}
	return ps
}

func loadPatterns(raw []byte) ([]pattern, error) {
	var file struct {
		Version  int `json:"version"`
		Patterns []struct {
			Name  string `json:"name"`
			Regex string `json:"regex"`
		} `json:"patterns"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("zhencapture: redact patterns: %w", err)
	}
	if file.Version != 1 || len(file.Patterns) == 0 {
		return nil, fmt.Errorf("zhencapture: redact patterns: version %d with %d patterns", file.Version, len(file.Patterns))
	}
	out := make([]pattern, 0, len(file.Patterns))
	for _, p := range file.Patterns {
		re, err := regexp.Compile(p.Regex)
		if err != nil {
			return nil, fmt.Errorf("zhencapture: redact pattern %s: %w", p.Name, err)
		}
		// Group 1 is kept before the tag, group 2 after it. ${n} of a
		// group the pattern lacks expands to "".
		out = append(out, pattern{name: p.Name, re: re, repl: "${1}[REDACTED:" + p.Name + "]${2}"})
	}
	return out, nil
}

// Redact replaces secrets in s (API keys, tokens, private keys, URL
// passwords, password= style assignments) with [REDACTED:<kind>] and
// reports how many it replaced. It is a best-effort filter for known
// shapes, not a guarantee: captures still belong outside the repo, 0600.
func Redact(s string) (string, int) {
	n := 0
	for _, p := range patterns {
		hits := len(p.re.FindAllStringIndex(s, -1))
		if hits == 0 {
			continue
		}
		n += hits
		s = p.re.ReplaceAllString(s, p.repl)
	}
	return s, n
}

// RedactJSON redacts every string of a JSON document, keys included, and
// returns it compact. A key that names a secret ("password", "id_token") takes the strings
// and numbers under it with it, as Redact takes the value of password=...; two
// keys that become equal are numbered, so no value is lost. NULs are dropped:
// one inside a secret would hide it, and PostgreSQL's jsonb takes none.
// Anything that is not one JSON document becomes "[]" and never passes through
// as it came.
func RedactJSON(doc string) string {
	dec := json.NewDecoder(strings.NewReader(doc))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "[]"
	}
	if _, err := dec.Token(); err != io.EOF {
		return "[]"
	}
	out, err := json.Marshal(redactValue(v, false))
	if err != nil {
		return "[]"
	}
	return string(out)
}

// redactValue cleans v; secret says that a key above it names one.
func redactValue(v any, secret bool) any {
	switch x := v.(type) {
	case string:
		if x = redactText(x); secret && x != "" && !oneTag.MatchString(x) {
			return keyedTag
		}
		return x
	case json.Number:
		if secret {
			return keyedTag
		}
		return x
	case []any:
		for i, sub := range x {
			x[i] = redactValue(sub, secret)
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for _, k := range slices.Sorted(maps.Keys(x)) {
			clean := redactText(k)
			name := clean
			for n := 2; ; n++ {
				if _, taken := out[name]; !taken {
					break
				}
				name = fmt.Sprintf("%s (%d)", clean, n)
			}
			out[name] = redactValue(x[k], secret || namesSecret(k))
		}
		return out
	default:
		return v
	}
}

const keyedTag = "[REDACTED:assignment]"

var oneTag = regexp.MustCompile(`^\[REDACTED:[a-z_]+\]$`)

// secretWords are what a key that names a secret ends in, one word or two as
// one. Text is not searched for them, only keys: "token: 3" in prose is no
// secret, and "tokens", "token_count" and "key_id" are none in a key.
var secretWords = map[string]bool{
	"token": true, "authtoken": true, "accesstoken": true, "authorization": true, "cookie": true, "cookies": true,
	"secret": true, "secrets": true, "passwords": true, "passcode": true, "credential": true, "credentials": true,
	"secretkey": true, "accesskey": true, "signingkey": true, "encryptionkey": true,
	"jwt": true, "dsn": true, "connectionstring": true,
}

// camel finds where the words of accessToken and IDToken meet.
var camel = regexp.MustCompile(`([a-z0-9])([A-Z])|([A-Z])([A-Z][a-z])`)

// NamesSecret reports whether a value under key in structured data is a secret
// whatever it looks like: {"password": "hunter2222"}.
func NamesSecret(key string) bool { return namesSecret(key) }

// namesSecret reports whether key ends in one of secretWords, or the patterns
// would take what follows "key=".
func namesSecret(key string) bool {
	words := strings.FieldsFunc(strings.ToLower(camel.ReplaceAllString(key, "$1$3 $2$4")), func(c rune) bool {
		return !unicode.IsLetter(c) && !unicode.IsNumber(c)
	})
	if n := len(words); n > 0 && (secretWords[words[n-1]] || n > 1 && secretWords[words[n-2]+words[n-1]]) {
		return true
	}
	value := strings.Repeat("x", 40) // aws_secret wants 40 characters
	return !strings.Contains(redactText(key+"="+value), value)
}

func redactText(s string) string {
	out, _ := Redact(strings.ReplaceAll(s, "\x00", ""))
	return out
}
