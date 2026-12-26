// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// Script is a shell's program: each simple command in it is shown or hidden as
// Args does it, and what holds them together stays as it was written. One that
// cannot be read to its end goes as its length and hash.
func Script(s string) string { return newBudget(s).script(s) }

func (b *budget) script(s string) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
	if b.left -= len(s) + 1; b.left < 0 || len(s) > 4*maxRead {
		return unreadText("script", s)
	}
	out, err := (&lexer{s: s, b: b}).script(0)
	if err != nil {
		return unreadText("script", s)
	}
	return out
}

var (
	endRE     = regexp.MustCompile(`^[A-Za-z_]{1,20}$`)                    // of a here-document
	sumRE     = regexp.MustCompile(`^[A-Za-z0-9_ +*/%$<>=!&|()-]{0,200}$`) // $(( ))
	defaultRE = regexp.MustCompile(`^\$\{[#!]?[A-Za-z_][A-Za-z0-9_]*[^A-Za-z0-9_]`)
)

var errShell = errors.New("no script that can be read")

const maxNesting = 20

type lexer struct {
	s    string
	b    *budget
	i    int
	here []heredoc // whose text begins at the next line
}

type heredoc struct {
	end  string
	tabs bool // <<-
}

// word is one word of a command.
type word struct {
	raw   string // as it stands, what is inside $( ) read already
	val   string // without its quotes, and without what is in inner
	inner string // the $( ), ${ } and the like in it, read already
	lead  string // blanks and redirections before it
}

func (l *lexer) at(p string) bool { return strings.HasPrefix(l.s[l.i:], p) }

// script reads commands to the end of the text; inside $( ) to its closing one.
func (l *lexer) script(depth int) (string, error) {
	if depth > maxNesting {
		return "", errShell
	}
	var out, lead strings.Builder
	var cmd []word
	cases := 0       // how many case ... esac are open
	pattern := false // a pattern of one comes, up to its )
	array := 0       // the depth of the ( of NAME=( ), 0 outside one
	flush := func() {
		first := ""
		if len(cmd) > 0 {
			first = cmd[0].val
		}
		asWords := array > 0 || pattern && first != "esac"
		out.WriteString(l.b.simple(cmd, asWords))
		switch {
		case asWords:
		case first == "esac":
			cases, pattern = max(cases-1, 0), false
		case slices.ContainsFunc(cmd, func(w word) bool { return w.val == "case" }):
			cases, pattern = cases+1, true
		}
		out.WriteString(lead.String())
		lead.Reset()
		cmd = nil
	}
	parens := 0
	for l.i < len(l.s) {
		c := l.s[l.i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			lead.WriteByte(c)
			l.i++
		case l.at("\\\n"):
			lead.WriteString("\\\n")
			l.i += 2
		case c == '#':
			// A comment, to the end of its line.
			end := strings.IndexByte(l.s[l.i:], '\n')
			if end < 0 {
				end = len(l.s) - l.i
			}
			lead.WriteString("# " + hidden(l.s[l.i+1:l.i+end]))
			l.i += end
		case c == '\n':
			flush()
			out.WriteByte('\n')
			l.i++
			for _, h := range l.here {
				body, err := l.document(h)
				if err != nil {
					return "", err
				}
				out.WriteString(body)
			}
			l.here = nil
		case c == ')':
			inCase := pattern || len(cmd) > 0 && slices.ContainsFunc(cmd, func(w word) bool { return w.val == "case" })
			if inCase && parens == 0 {
				flush()
				pattern = false
				out.WriteByte(c)
				l.i++
				continue
			}
			if parens == 0 && depth > 0 {
				flush()
				if len(l.here) > 0 {
					return "", errShell
				}
				return out.String(), nil
			}
			flush()
			if parens == array {
				array = 0
			}
			parens = max(parens-1, 0)
			out.WriteByte(c)
			l.i++
		case c == '(':
			isArray := len(cmd) > 0 && lead.Len() == 0 && strings.HasSuffix(cmd[len(cmd)-1].val, "=")
			flush()
			parens++
			if isArray && array == 0 {
				array = parens
			}
			out.WriteByte(c)
			l.i++
		case l.at("&>") || c == '<' || c == '>':
			if err := l.redirect(&lead, depth); err != nil {
				return "", err
			}
		case c == '|' && !l.at("||"):
			flush()
			out.WriteByte(c)
			l.i++
		case c == ';' || c == '&' || c == '|':
			flush()
			if l.at(";;") || l.at(";&") {
				pattern = cases > 0
			}
			for l.i < len(l.s) && l.s[l.i] == c {
				out.WriteByte(c)
				l.i++
			}
		default:
			w, err := l.word(depth)
			if err != nil {
				return "", err
			}
			if l.i < len(l.s) && (l.s[l.i] == '<' || l.s[l.i] == '>') && w.raw != "" && strings.Trim(w.raw, "0123456789") == "" {
				lead.WriteString(w.raw) // 2> and the like
				continue
			}
			w.lead = lead.String()
			cmd = append(cmd, w)
			lead.Reset()
		}
	}
	if depth > 0 || len(l.here) > 0 {
		return "", errShell
	}
	flush()
	return out.String(), nil
}

// redirect reads < > and what they name.
func (l *lexer) redirect(lead *strings.Builder, depth int) error {
	start := l.i
	for l.i < len(l.s) && strings.IndexByte("<>&|-", l.s[l.i]) >= 0 {
		if l.s[l.i] == '-' && !strings.HasSuffix(l.s[start:l.i], "<<") {
			break
		}
		l.i++
		if l.at("(") { // <( ) and >( )
			lead.WriteString(l.s[start:l.i] + "(")
			l.i++
			in, err := l.script(depth + 1)
			if err != nil {
				return err
			}
			if !l.at(")") {
				return errShell
			}
			l.i++
			lead.WriteString(in + ")")
			return nil
		}
	}
	op := l.s[start:l.i]
	lead.WriteString(op)
	for l.i < len(l.s) && (l.s[l.i] == ' ' || l.s[l.i] == '\t') {
		lead.WriteByte(l.s[l.i])
		l.i++
	}
	if l.i == len(l.s) || l.s[l.i] == '\n' {
		return errShell
	}
	w, err := l.word(depth)
	if err != nil || w.raw == "" {
		return errShell
	}
	switch op {
	case "<<", "<<-":
		if !endRE.MatchString(w.val) || w.inner != "" {
			return errShell
		}
		l.here = append(l.here, heredoc{w.val, op == "<<-"})
		lead.WriteString(w.raw)
	case "<<<":
		lead.WriteString(hidden(w.val) + w.inner)
	default:
		if t := l.b.value(w.val, false, place{}); t != w.val {
			lead.WriteString(t + w.inner)
		} else {
			lead.WriteString(w.raw)
		}
	}
	return nil
}

// document reads the text of a <<.
func (l *lexer) document(h heredoc) (string, error) {
	start := l.i
	for l.i < len(l.s) {
		end := strings.IndexByte(l.s[l.i:], '\n')
		line := l.s[l.i:]
		next := len(l.s)
		if end >= 0 {
			line, next = l.s[l.i:l.i+end], l.i+end+1
		}
		was := l.i
		l.i = next
		if h.tabs {
			line = strings.TrimLeft(line, "\t")
		}
		if line == h.end {
			if end < 0 {
				l.i = len(l.s)
			}
			body := ""
			if was > start {
				body = unreadText("text", l.s[start:was]) + "\n"
			}
			return body + l.s[was:next], nil
		}
	}
	return "", errShell
}

// word reads one word with its quotes.
func (l *lexer) word(depth int) (word, error) {
	var r, v, n strings.Builder
	put := func(s string) { r.WriteString(s); n.WriteString(s) }
	// inner reads $( ) or the like, whose opening was read.
	inner := func(open, end string) error {
		l.i += len(open)
		in, err := l.script(depth + 1)
		if err != nil || !l.at(end) {
			return errShell
		}
		l.i += len(end)
		put(open + in + end)
		return nil
	}
	dollar := func() (bool, error) {
		switch {
		case l.at("$(("):
			end := strings.Index(l.s[l.i:], "))")
			if end < 0 {
				return true, errShell
			}
			if sum := l.s[l.i+3 : l.i+end]; sumRE.MatchString(sum) {
				put("$((" + sum + "))")
			} else {
				put("$((" + hidden(sum) + "))")
			}
			l.i += end + 2
		case l.at("$("):
			return true, inner("$(", ")")
		case l.at("${"):
			end := strings.IndexByte(l.s[l.i:], '}')
			if end < 0 {
				return true, errShell
			}
			ref := l.s[l.i : l.i+end+1]
			if refRE2.FindString(ref) == ref {
				r.WriteString(ref)
				v.WriteString(ref)
			} else if m := defaultRE.FindString(ref); m != "" { // ${X:-word}
				put(m + hidden(ref[len(m):end]) + "}")
			} else {
				put("${" + hidden(ref[2:end]) + "}")
			}
			l.i += end + 1
		case l.at("`"):
			end := strings.IndexByte(l.s[l.i+1:], '`')
			if end < 0 {
				return true, errShell
			}
			in := l.b.script(l.s[l.i+1 : l.i+1+end])
			put("`" + in + "`")
			l.i += end + 2
		default:
			return false, nil
		}
		return true, nil
	}
	for l.i < len(l.s) {
		c := l.s[l.i]
		if done, err := dollar(); err != nil {
			return word{}, err
		} else if done {
			continue
		}
		switch c {
		case ' ', '\t', '\r', '\n', ';', '&', '|', '<', '>', '(', ')':
			return word{raw: r.String(), val: v.String(), inner: n.String()}, nil
		case '\\':
			if l.i+1 == len(l.s) {
				return word{}, errShell
			}
			r.WriteString(l.s[l.i : l.i+2])
			if l.s[l.i+1] != '\n' {
				v.WriteByte(l.s[l.i+1])
			}
			l.i += 2
		case '\'':
			end := strings.IndexByte(l.s[l.i+1:], '\'')
			if end < 0 {
				return word{}, errShell
			}
			r.WriteString(l.s[l.i : l.i+end+2])
			v.WriteString(l.s[l.i+1 : l.i+1+end])
			l.i += end + 2
		case '"':
			r.WriteByte(c)
			l.i++
			for {
				if l.i == len(l.s) {
					return word{}, errShell
				}
				if l.s[l.i] == '"' {
					break
				}
				if l.s[l.i] == '\\' && l.i+1 < len(l.s) {
					r.WriteString(l.s[l.i : l.i+2])
					v.WriteByte(l.s[l.i+1])
					l.i += 2
					continue
				}
				if done, err := dollar(); err != nil {
					return word{}, err
				} else if done {
					continue
				}
				r.WriteByte(l.s[l.i])
				v.WriteByte(l.s[l.i])
				l.i++
			}
			r.WriteByte('"')
			l.i++
		default:
			r.WriteByte(c)
			v.WriteByte(c)
			l.i++
		}
	}
	return word{raw: r.String(), val: v.String(), inner: n.String()}, nil
}

// reserved are the shell's own words before a command.
var reserved = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "fi": true, "do": true, "done": true, "while": true, "until": true, "esac": true, "!": true, "{": true, "}": true, "time": true, "coproc": true}

// simple writes one simple command, each word as it stood unless it is hidden.
// asWords says that there is no program in it: the patterns of a case, the
// members of an array.
func (b *budget) simple(cmd []word, asWords bool) string {
	var out strings.Builder
	k := 0
	for k < len(cmd) && reserved[cmd[k].val] && !asWords {
		out.WriteString(cmd[k].lead + cmd[k].raw)
		k++
	}
	if k < len(cmd) && cmd[k].val == "function" && !asWords { // and its name
		for n := 0; n < 2 && k < len(cmd); n++ {
			out.WriteString(cmd[k].lead + cmd[k].raw)
			k++
		}
		return out.String() + b.simple(cmd[k:], false)
	}
	cmd = cmd[k:]
	if len(cmd) == 0 {
		return out.String()
	}
	vals := make([]string, len(cmd))
	for i, w := range cmd {
		vals[i] = w.val
	}
	var got []string
	if asWords {
		got = b.words(nobody, vals, false)
	} else {
		got = b.commandLine(vals, false)
	}
	for i, w := range cmd {
		if i >= len(got) {
			// Several words became one script; what stands between them may be a
			// redirection.
			if strings.ContainsAny(w.lead, "<>") {
				out.WriteString(w.lead)
			}
			continue
		}
		out.WriteString(w.lead)
		switch {
		case w.inner != "" && got[i] != w.val:
			// What a command inside puts there was read already; the rest of the
			// word is hidden.
			out.WriteString(got[i] + w.inner)
		case got[i] == w.val:
			out.WriteString(w.raw)
		default:
			out.WriteString(got[i])
		}
	}
	return out.String()
}
