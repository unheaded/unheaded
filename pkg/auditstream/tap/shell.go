// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"errors"
	"strings"
)

// Script is a shell's program, blanked: each simple command in it goes through
// what is known of its own program, and the rest stays as it was written. One
// that cannot be read to its end goes as its length and hash.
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
	raw  string // as it stands, what is inside $( ) blanked already
	val  string // without its quotes
	lead string // blanks and redirections before it
}

func (l *lexer) at(p string) bool { return strings.HasPrefix(l.s[l.i:], p) }

// script reads commands to the end of the text; inside $( ) to its closing one.
func (l *lexer) script(depth int) (string, error) {
	if depth > maxNesting {
		return "", errShell
	}
	var out, lead strings.Builder
	var cmd []word
	filed := false // what it prints goes to a file
	flush := func(piped bool) {
		out.WriteString(l.b.simple(cmd, piped || filed))
		filed = false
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
			lead.WriteString(Text(l.s[l.i : l.i+end]))
			l.i += end
		case c == '\n':
			flush(false)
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
			if parens == 0 && depth > 0 {
				flush(false)
				if len(l.here) > 0 {
					return "", errShell
				}
				return out.String(), nil
			}
			parens = max(parens-1, 0) // "case x in a)" has none before it
			flush(false)
			out.WriteByte(c)
			l.i++
		case c == '(':
			parens++
			flush(false)
			out.WriteByte(c)
			l.i++
		case l.at("&>") || c == '<' || c == '>':
			from := l.i
			if err := l.redirect(&lead, depth); err != nil {
				return "", err
			}
			if to := l.s[from:l.i]; strings.Contains(to, ">") && !strings.Contains(to, "/dev/") && !strings.Contains(to, "&") {
				filed = true
			}
		case c == '|' && !l.at("||"):
			flush(true)
			out.WriteByte(c)
			l.i++
		case c == ';' || c == '&' || c == '|':
			flush(false)
			for l.i < len(l.s) && l.s[l.i] == c {
				out.WriteByte(c)
				l.i++
			}
		default:
			raw, val, err := l.word(depth)
			if err != nil {
				return "", err
			}
			if l.i < len(l.s) && (l.s[l.i] == '<' || l.s[l.i] == '>') && raw != "" && strings.Trim(raw, "0123456789") == "" {
				lead.WriteString(raw) // 2> and the like
				continue
			}
			cmd = append(cmd, word{raw, val, lead.String()})
			lead.Reset()
		}
	}
	if depth > 0 || len(l.here) > 0 {
		return "", errShell
	}
	flush(false)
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
	raw, val, err := l.word(depth)
	if err != nil || raw == "" {
		return errShell
	}
	switch op {
	case "<<", "<<-":
		l.here = append(l.here, heredoc{val, op == "<<-"})
		lead.WriteString(raw)
	case "<<<":
		lead.WriteString(unreadText("text", val))
	default:
		if t := Text(val); t != val {
			raw = t
		}
		lead.WriteString(raw)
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
func (l *lexer) word(depth int) (raw, val string, err error) {
	var r, v strings.Builder
	// inner reads $( ) or the like, whose opening was read.
	inner := func(open, end string) error {
		l.i += len(open)
		in, err := l.script(depth + 1)
		if err != nil || !l.at(end) {
			return errShell
		}
		l.i += len(end)
		r.WriteString(open + in + end)
		v.WriteString(open + in + end)
		return nil
	}
	dollar := func() (bool, error) {
		switch {
		case l.at("$(("):
			end := strings.Index(l.s[l.i:], "))")
			if end < 0 {
				return true, errShell
			}
			r.WriteString(l.s[l.i : l.i+end+2])
			v.WriteString(l.s[l.i : l.i+end+2])
			l.i += end + 2
		case l.at("$("):
			return true, inner("$(", ")")
		case l.at("${"):
			end := strings.IndexByte(l.s[l.i:], '}')
			if end < 0 {
				return true, errShell
			}
			ref := l.s[l.i : l.i+end+1]
			// ${X:-default}: the default is a value like another.
			if k := strings.IndexAny(ref, "-+=?"); k > 0 && secretName(ref[2:k]) {
				ref = ref[:k+1] + blanked + "}"
			}
			r.WriteString(ref)
			v.WriteString(ref)
			l.i += end + 1
		case l.at("`"):
			end := strings.IndexByte(l.s[l.i+1:], '`')
			if end < 0 {
				return true, errShell
			}
			in := l.b.script(l.s[l.i+1 : l.i+1+end])
			r.WriteString("`" + in + "`")
			v.WriteString("`" + in + "`")
			l.i += end + 2
		default:
			return false, nil
		}
		return true, nil
	}
	for l.i < len(l.s) {
		c := l.s[l.i]
		if done, err := dollar(); err != nil {
			return "", "", err
		} else if done {
			continue
		}
		switch c {
		case ' ', '\t', '\r', '\n', ';', '&', '|', '<', '>', '(', ')':
			return r.String(), v.String(), nil
		case '\\':
			if l.i+1 == len(l.s) {
				return "", "", errShell
			}
			r.WriteString(l.s[l.i : l.i+2])
			if l.s[l.i+1] != '\n' {
				v.WriteByte(l.s[l.i+1])
			}
			l.i += 2
		case '\'':
			end := strings.IndexByte(l.s[l.i+1:], '\'')
			if end < 0 {
				return "", "", errShell
			}
			r.WriteString(l.s[l.i : l.i+end+2])
			v.WriteString(l.s[l.i+1 : l.i+1+end])
			l.i += end + 2
		case '"':
			r.WriteByte(c)
			l.i++
			for {
				if l.i == len(l.s) {
					return "", "", errShell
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
					return "", "", err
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
	return r.String(), v.String(), nil
}

// reserved are the shell's own words before a command.
var reserved = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "fi": true, "do": true, "done": true, "while": true, "until": true, "esac": true, "!": true, "{": true, "}": true, "time": true, "coproc": true}

// setters give names to values.
var setters = map[string]bool{"export": true, "declare": true, "local": true, "readonly": true, "typeset": true, "set": true, "read": true, "unset": true}

// simple writes one simple command, each word as it stood unless it changed.
// unseen: what it prints goes into a file or another command.
func (b *budget) simple(cmd []word, unseen bool) string {
	var out strings.Builder
	k := 0
	for k < len(cmd) && reserved[cmd[k].val] {
		out.WriteString(cmd[k].lead + cmd[k].raw)
		k++
	}
	if k < len(cmd) && cmd[k].val == "function" { // and its name
		for n := 0; n < 2 && k < len(cmd); n++ {
			out.WriteString(cmd[k].lead + cmd[k].raw)
			k++
		}
		return out.String() + b.simple(cmd[k:], unseen)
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
	if setters[vals[0]] {
		got = kept(vals)
		for i, v := range vals {
			if m := assignRE.FindString(v); m != "" {
				got[i] = assigned(v, m)
			}
		}
	} else {
		got = b.commandLine(vals, false, unseen)
	}
	for i, w := range cmd {
		if i >= len(got) {
			// Fewer came back; what stands between the words may be a redirection.
			if strings.ContainsAny(w.lead, "<>") {
				out.WriteString(w.lead)
			}
			continue
		}
		out.WriteString(w.lead)
		if got[i] == w.val {
			out.WriteString(w.raw)
		} else {
			out.WriteString(got[i])
		}
	}
	return out.String()
}
