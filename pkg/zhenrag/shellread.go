// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package zhenrag

import (
	"path"
	"regexp"
	"strconv"
	"strings"
)

// The gate's second reading. DestructivePattern looks at the raw text; this
// file splits the text into words as a shell would and judges each program
// with its options, so that quoting, option order, a full path or a wrapper
// (sudo, xargs, bash -c) does not hide a command. It runs nothing and it is
// not a shell: variables have no value here, and what a judged program is
// given through one is refused.
//
// Every word of a command is taken as a possible program, so no list of
// wrappers and their options is needed. A quoted string is read again as a
// script of its own.

// FindDestructive returns the part of text the gate refuses, or "".
func FindDestructive(text string) string {
	if m := DestructivePattern.FindString(text); m != "" {
		return m
	}
	r := newReader(len(text))
	hit, balanced := r.script(text, 0)
	if hit != "" || balanced {
		return hit
	}
	// A quote is left open, as in most prose ("don't"): read it once more
	// without its quotes.
	text = strings.NewReplacer("'", "", `"`, "").Replace(text)
	if m, _ := newReader(len(text)).script(text, 0); m != "" {
		return m
	}
	return openCommand(text)
}

// openCommand refuses one line that starts with a judged program and gives it
// an option or a path. Its quotes do not close, so it is a command that
// cannot be read, and not prose.
func openCommand(text string) string {
	words := strings.Fields(text)
	for len(words) > 0 && carriers.MatchString(path.Base(words[0])) {
		words = words[1:]
	}
	if len(words) == 0 || strings.Contains(strings.TrimSpace(text), "\n") {
		return ""
	}
	switch programName(word{s: words[0]}) {
	case "", "git", "find":
		return ""
	}
	for _, a := range words[1:] {
		if strings.IndexByte("-/~$", a[0]) >= 0 {
			return unreadable
		}
	}
	return ""
}

// FindDestructiveArgv is FindDestructive for one command given as a list of
// words, which no shell splits.
func FindDestructiveArgv(argv []string) string {
	size := 0
	words := make([]word, 0, len(argv))
	for _, a := range argv {
		if m := FindDestructive(a); m != "" {
			return m
		}
		size += len(a)
		words = append(words, word{s: a})
	}
	return newReader(size).judge(words, false)
}

const (
	maxScriptDepth = 16
	unreadable     = "a command that cannot be read"
)

// word is one word of a command. s leaves out what an expansion would add;
// dyn says that there was one.
type word struct {
	s   string
	dyn bool
}

type reader struct {
	budget  int  // steps left; text that needs more is refused
	outside bool // a cd to somewhere that is not below the start came before
}

func newReader(size int) *reader { return &reader{budget: 200_000 + 64*size} }

// script reads src and returns the first refused command. The second result
// is false when a quote or a substitution is left open.
func (r *reader) script(src string, depth int) (string, bool) {
	r.budget -= len(src)
	if depth > maxScriptDepth || r.budget < 0 {
		return unreadable, true
	}
	var (
		cmd                             []word
		s, raw                          strings.Builder // raw keeps the expansions, for the second reading
		started, dyn, quoted, brace     bool
		redirect, piped, table, hasWord bool
		balanced                        = true
		hit                             string
		open                            int
	)
	nested := func(text string) {
		if hit != "" {
			return
		}
		h, ok := r.script(text, depth+1)
		hit = h
		balanced = balanced && ok
	}
	endWord := func() {
		if !started {
			return
		}
		w := word{s.String(), dyn}
		if quoted && strings.ContainsAny(raw.String(), " \t\n;|&<>$`") {
			nested(strings.TrimPrefix(raw.String(), "-S")) // env -S'...'
		}
		switch {
		case redirect:
			if m := DestructivePattern.FindString("> " + w.s); m != "" && hit == "" {
				hit = m
			}
		case brace:
			cmd = append(cmd, expandBraces(w)...)
		default:
			cmd = append(cmd, w)
		}
		s.Reset()
		raw.Reset()
		started, dyn, quoted, brace, redirect, hasWord = false, false, false, false, false, true
	}
	endCmd := func() {
		endWord()
		if len(cmd) > 0 && hit == "" {
			hit = r.judge(cmd, piped && !table)
		}
		cmd, redirect = nil, false
	}
	add := func(text string) {
		started = true
		s.WriteString(text)
		raw.WriteString(text)
	}
	// expand skips the expansion at src[i] ('$' or '`') and returns the index
	// after it. What it holds is read as a script too.
	expand := func(i int) int {
		end := i + 1
		switch {
		case src[i] == '`':
			n := closing(src[i+1:], '`')
			if n < 0 {
				balanced = false
				return end
			}
			nested(strings.ReplaceAll(src[i+1:i+1+n], "\\`", "`"))
			end = i + n + 2
		case end < len(src) && (src[end] == '(' || src[end] == '{'):
			n := r.matching(src[end:])
			if n < 0 {
				balanced = false
				return end
			}
			nested(src[end+1 : end+n])
			end += n + 1
		default:
			n := 0
			for end+n < len(src) && isNameByte(src[end+n]) {
				n++
			}
			if n == 0 && end < len(src) && strings.IndexByte("@*#?$!-", src[end]) >= 0 {
				n = 1
			}
			if n == 0 { // a lone $
				add("$")
				return end
			}
			end += n
		}
		if name := strings.Trim(src[i:end], "${}"); name == "IFS" {
			endWord()
			return end
		}
		started, dyn = true, true
		raw.WriteString(src[i:end])
		return end
	}

	for i := 0; i < len(src) && hit == ""; {
		c := src[i]
		switch c {
		case ' ', '\t', '\r':
			endWord()
			i++
		case '\n':
			endCmd()
			if hasWord {
				piped = false
			}
			table, hasWord = false, false
			i++
		case ';', '(', ')':
			if c == '(' {
				open++
			} else if c == ')' && open > 0 {
				open--
			} else if c == ')' { // a pattern of case, not a pipeline: a|sh)
				piped = false
			}
			endCmd()
			piped = piped && c == '('
			i++
		case '|', '&':
			if c == '&' && i+1 < len(src) && src[i+1] == '>' {
				endWord()
				i++
				continue
			}
			endCmd()
			// A line that begins with | is a table, not a pipeline.
			table = table || c == '|' && !hasWord
			piped = c == '|' && (i+1 >= len(src) || src[i+1] != '|')
			i++
			if i < len(src) && src[i] == c {
				i++
			} else if piped {
				hasWord = false
				if table {
					hasWord = true
				}
				if i < len(src) && src[i] == '&' {
					i++
				}
			}
		case '<', '>':
			if _, err := strconv.Atoi(s.String()); err == nil && !quoted {
				s.Reset() // the number of a file descriptor
				raw.Reset()
				started = false
			}
			endWord()
			if i+1 < len(src) && src[i+1] == '(' {
				if n := r.matching(src[i+1:]); n > 0 {
					nested(src[i+2 : i+1+n])
					cmd = append(cmd, word{"<(", true})
					i += n + 2
					continue
				}
			}
			for i < len(src) && strings.IndexByte("<>&|", src[i]) >= 0 {
				i++
			}
			redirect = true
		case '#':
			if started {
				add("#")
				i++
				continue
			}
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case '\\':
			i++
			if i < len(src) {
				if src[i] != '\n' {
					quoted = true
					add(src[i : i+1])
				}
				i++
			}
		case '\'':
			n := strings.IndexByte(src[i+1:], '\'')
			if n < 0 {
				return hit, false
			}
			quoted = true
			add(src[i+1 : i+1+n])
			i += n + 2
		case '"':
			quoted, started = true, true
			i++
			for i < len(src) && src[i] != '"' && hit == "" {
				switch {
				case src[i] == '\\' && i+1 < len(src) && strings.IndexByte("$`\"\\\n", src[i+1]) >= 0:
					if src[i+1] != '\n' {
						add(src[i+1 : i+2])
					}
					i += 2
				case src[i] == '$' || src[i] == '`':
					i = expand(i)
				default:
					add(src[i : i+1])
					i++
				}
			}
			if i >= len(src) {
				return hit, false
			}
			i++
		case '$':
			if i+1 < len(src) && src[i+1] == '\'' { // $'\x72m'
				n := closing(src[i+2:], '\'')
				if n < 0 {
					return hit, false
				}
				text := strings.ReplaceAll(src[i+2:i+2+n], `\'`, "'")
				if v, err := strconv.Unquote(`"` + strings.ReplaceAll(text, `"`, `\"`) + `"`); err == nil {
					add(v)
				} else {
					started, dyn = true, true
				}
				quoted = true
				i += n + 3
				continue
			}
			i = expand(i)
		case '`':
			i = expand(i)
		default:
			brace = brace || c == '{'
			add(src[i : i+1])
			i++
		}
	}
	endCmd()
	return hit, balanced
}

// closing is the index of the first unescaped q in s, or -1.
func closing(s string, q byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
		} else if s[i] == q {
			return i
		}
	}
	return -1
}

// matching is the index of the bracket that closes s[0], or -1.
func (r *reader) matching(s string) int {
	open, shut := s[0], byte(')')
	if open == '{' {
		shut = '}'
	}
	depth := 0
	for i := 0; i < len(s) && r.budget > 0; i++ {
		r.budget--
		switch s[i] {
		case '\\':
			i++
		case '\'':
			if n := strings.IndexByte(s[i+1:], '\''); n >= 0 {
				i += n + 1
			}
		case open:
			depth++
		case shut:
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}

func isNameByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z'
}

// expandBraces reads a{b,c}d as abd acd. Inner braces are only dropped.
func expandBraces(w word) []word {
	from, to := strings.IndexByte(w.s, '{'), strings.LastIndexByte(w.s, '}')
	if from < 0 || to < from || !strings.Contains(w.s[from:to], ",") {
		return []word{w}
	}
	var out []word
	for _, part := range strings.Split(w.s[from+1:to], ",") {
		out = append(out, word{w.s[:from] + strings.Trim(part, "{}") + w.s[to+1:], w.dyn})
	}
	return out
}

// judged are the programs whose options decide; the others are refused by
// name in Verbs.
var judged = []string{"rm", "kill", "pkill", "killall", "chmod", "git", "dd", "find"}

// programName is the judged program w names ("" for none), by any path and
// by a pattern such as /bin/r?.
func programName(w word) string {
	name := w.s
	if strings.HasPrefix(name, "--") { // --command=rm
		name = name[strings.LastIndexByte(name, '=')+1:]
	}
	name = strings.ToLower(path.Base(name))
	for _, p := range judged {
		if name == p {
			return p
		}
		if ok, err := path.Match(name, p); ok && err == nil && w.s[0] == '/' && strings.Trim(name, "*?") != "" {
			return p
		}
	}
	return ""
}

var (
	// wordPattern is DestructivePattern at the start of a word: with the
	// quotes gone, 'Confirm' -race would read as rm -race.
	wordPattern  = regexp.MustCompile(`(?i)\b(?:` + strings.TrimPrefix(destructivePatternSource(), "(?i)") + `)`)
	shellNames   = regexp.MustCompile(`^(ba|da|z|k|a|c|tc|fi)?sh$`)
	hiddenRemove = regexp.MustCompile(`^\w+=(\S*/)?(rm|chmod)$`)
	carriers     = regexp.MustCompile(`^(sudo|doas|env|command|exec|nohup|xargs|time|eval)$`)
	ownRemove    = regexp.MustCompile(`^(sudo )?(git|(docker|podman)( (volume|image|container|network))?)$`)
)

// judge returns the refused command in cmd, or "". piped says that its
// input comes from another command.
func (r *reader) judge(cmd []word, piped bool) string {
	plain := make([]string, len(cmd))
	for i, w := range cmd {
		plain[i] = w.s
	}
	line := strings.Join(plain, " ")
	if m := wordPattern.FindString(line); m != "" {
		return m
	}
	fed := false // the arguments come from the input (xargs)
	for i, w := range cmd {
		args := cmd[i+1:]
		base := path.Base(w.s)
		name := programName(w)
		bad := hiddenRemove.MatchString(w.s)
		switch name {
		case "rm":
			own := i > 0 && i < 4 && ownRemove.MatchString(strings.Join(plain[:i], " "))
			bad = bad || !own && (fed || r.removes(args))
		case "kill", "pkill", "killall":
			bad = sendsKill(args)
		case "chmod":
			bad = bad || closesMode(args, fed)
		case "git":
			bad = forcesGit(args)
		case "dd":
			bad = anyWord(args, func(a word) bool {
				return a.dyn || strings.HasPrefix(a.s, "if=") || strings.HasPrefix(a.s, "of=")
			})
		case "find":
			bad = anyWord(args, func(a word) bool { return a.s == "-delete" })
		default:
			switch {
			case w.dyn && (i == 0 || carried(cmd, i)):
				bad = looksDestructive(args)
			case shellNames.MatchString(base) && !fed:
				bad = shellUnread(args, piped)
			case base == "cd" || base == "pushd":
				if len(args) == 0 || leavesTree(args[len(args)-1]) {
					r.outside = true
				}
			case base == "xargs" || base == "parallel":
				fed = true
			}
		}
		if name != "" {
			r.budget -= len(args)
			bad = bad || r.budget < 0
		}
		if bad {
			return strings.Join(plain[i:min(len(plain), i+6)], " ")
		}
	}
	return ""
}

// carried reports that the word before cmd[i] runs the command it is given.
func carried(cmd []word, i int) bool { return carriers.MatchString(path.Base(cmd[i-1].s)) }

func anyWord(ws []word, f func(word) bool) bool {
	for _, w := range ws {
		if f(w) {
			return true
		}
	}
	return false
}

// long reports whether a is the long option name, whole or shortened as
// getopt takes it, with or without a value.
func long(a, name string) bool {
	a, _, _ = strings.Cut(a, "=")
	return len(a) > 2 && strings.HasPrefix(name, a)
}

// leavesTree reports a path that is not known to stay below the current
// directory.
func leavesTree(w word) bool {
	return w.dyn || w.s == "{}" || w.s == "-" || strings.HasPrefix(w.s, "/") || strings.HasPrefix(w.s, "~") ||
		strings.Contains("/"+w.s+"/", "/../")
}

// removes: rm that recurses, forces, or names a file outside the tree. A
// single file below the current directory is routine.
func (r *reader) removes(args []word) bool {
	for _, a := range args {
		switch {
		case len(a.s) > 1 && a.s[0] == '-':
			if a.dyn || long(a.s, "--recursive") || long(a.s, "--force") || long(a.s, "--no-preserve-root") ||
				a.s[1] != '-' && strings.ContainsAny(a.s, "rRf") {
				return true
			}
		case r.outside || leavesTree(a):
			return true
		}
	}
	return false
}

func isKill(sig string) bool {
	sig = strings.TrimPrefix(strings.ToLower(sig), "sig")
	return sig == "kill" || strings.TrimLeft(sig, "0+") == "9"
}

// sendsKill: kill, pkill or killall with SIGKILL, or with a signal that
// cannot be read. A process number may come from a variable.
func sendsKill(args []word) bool {
	for i, a := range args {
		if a.s == "--" && !a.dyn {
			return false
		}
		if !strings.HasPrefix(a.s, "-") {
			continue
		}
		if i == 0 && a.dyn || isKill(a.s[1:]) {
			return true
		}
		val, given := word{}, false
		switch _, v, ok := strings.Cut(a.s, "="); {
		case long(a.s, "--signal") && ok:
			val, given = word{v, a.dyn}, true
		case a.s[1:] != "" && strings.IndexByte("sn", a.s[1]) >= 0 && len(a.s) > 2:
			val, given = word{a.s[2:], a.dyn}, true
		case long(a.s, "--signal") || a.s == "-n" || strings.HasSuffix(a.s, "s") && !strings.HasPrefix(a.s, "--"):
			if i+1 < len(args) {
				val, given = args[i+1], true
			}
		}
		if given && (val.dyn || isKill(val.s)) {
			return true
		}
	}
	return false
}

// closesMode: chmod to a mode that leaves nobody any permission, or to one
// that cannot be read.
func closesMode(args []word, fed bool) bool {
	for _, a := range args {
		if long(a.s, "--reference") && len(a.s) > len("--re") {
			return false
		}
		if a.dyn {
			return true
		}
		if strings.HasPrefix(a.s, "-") && strings.Trim(a.s, "-rwxXstugoa,+=01234567") != "" || a.s == "--" {
			continue // an option
		}
		return zeroMode(a.s)
	}
	return fed
}

var modeClause = regexp.MustCompile(`^([ugoa]*)((?:[-+=](?:[0-7]+|[rwxXstugo]*))+)$`)
var modeAction = regexp.MustCompile(`[-+=](?:[0-7]+|[rwxXstugo]*)`)

// zeroMode reports whether mode takes a file from 0777 to 0.
func zeroMode(mode string) bool {
	if n, err := strconv.ParseUint(mode, 8, 32); err == nil {
		return n&0o777 == 0
	}
	perm := uint64(0o777)
	for _, clause := range strings.Split(mode, ",") {
		m := modeClause.FindStringSubmatch(clause)
		if m == nil {
			return false
		}
		var who uint64
		for c, bits := range map[string]uint64{"u": 0o700, "g": 0o070, "o": 0o007} {
			if m[1] == "" || strings.Contains(m[1], "a") || strings.Contains(m[1], c) {
				who |= bits
			}
		}
		for _, act := range modeAction.FindAllString(m[2], -1) {
			bits, err := strconv.ParseUint(act[1:], 8, 32)
			if err != nil {
				bits = 0
				for c, b := range map[string]uint64{"r": 0o444, "w": 0o222, "x": 0o111, "X": 0o111} {
					if strings.Contains(act[1:], c) {
						bits |= b
					}
				}
				for c, shift := range map[string]int{"u": 6, "g": 3, "o": 0} {
					if strings.Contains(act[1:], c) { // copied from another class
						bits |= perm >> shift & 7 * 0o111
					}
				}
			}
			switch act[0] {
			case '-':
				perm &^= bits & who
			case '+':
				perm |= bits & who
			default:
				perm = perm&^who | bits&who
			}
		}
	}
	return perm == 0
}

// forcesGit: git push that overwrites, git reset --hard, whatever stands
// between git and the subcommand.
func forcesGit(args []word) bool {
	sub := ""
	for _, a := range args {
		switch {
		case sub == "" && (a.s == "push" || a.s == "reset"):
			sub = a.s
		case sub == "push" && (long(a.s, "--force") || strings.HasPrefix(a.s, "--force-") || strings.HasPrefix(a.s, "+") ||
			len(a.s) > 1 && a.s[0] == '-' && a.s[1] != '-' && strings.Contains(a.s, "f")):
			return true
		case sub == "reset" && long(a.s, "--hard"):
			return true
		}
	}
	return false
}

// looksDestructive judges the arguments of a program whose name cannot be
// read: the options that make a judged program destructive.
func looksDestructive(args []word) bool {
	if len(args) > 0 {
		first := args[0].s
		if len(first) >= 3 && strings.Trim(first, "0") == "" || first != "" && first[0] == '-' && isKill(first[1:]) {
			return true
		}
	}
	return anyWord(args, func(a word) bool {
		if strings.HasPrefix(a.s, "--") {
			return a.s == "--recursive" || a.s == "--force" || a.s == "--hard"
		}
		return strings.HasPrefix(a.s, "-") && strings.Trim(a.s, "-rRfvidI") == "" &&
			strings.Contains(a.s, "f") && strings.ContainsAny(a.s, "rR")
	})
}

// shellUnread: a shell whose script comes from a pipe, a substitution or a
// variable.
func shellUnread(args []word, piped bool) bool {
	for i, a := range args {
		switch {
		case a.s == "<(":
			return true
		case a.s == "-s" || a.s == "-" || a.s == "/dev/stdin":
			return piped
		case strings.HasPrefix(a.s, "-") && !strings.HasPrefix(a.s, "--") && strings.HasSuffix(a.s, "c"):
			return i+1 < len(args) && args[i+1].dyn && args[i+1].s == ""
		case !strings.HasPrefix(a.s, "-"):
			return false
		}
	}
	return piped
}
