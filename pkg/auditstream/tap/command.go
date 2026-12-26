// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"bytes"
	"crypto/sha512"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
)

// A word of a command line is shown if it is
//
//	a path; a file with a known ending; a short number; an address; a unit of systemd
//	the bare name of an option
//	a word the table has for the program: a subcommand, an option's fixed value
//	the value of an option that the table calls harmless
//
// and hidden otherwise: its length and a keyed hash stand for it. Of NAME=value
// the name is shown. The table is data (programs.json); a file of the same form
// adds to it.
//
// Where a password belongs nothing is shown, whatever it looks like and whatever
// the table says: the value of an option whose name says secret (secretName), the
// word behind such a word, and all that follows "login" or "passwd".

//go:embed programs.json
var defaultTable []byte

// Table says what may be shown.
type Table struct {
	Env        []string            `json:"env"`        // variables whose value is shown if it is of a harmless shape
	Extensions []string            `json:"extensions"` // of files that are shown without a directory
	Roots      []string            `json:"roots"`      // the first part of a path from /; one with another is judged like one without /
	Programs   map[string]*Program `json:"programs"`   // "*" is for every program, "*.test" for Go's test binaries

	env, extensions, roots map[string]bool
	sum                    string
}

// Program is what is known of one.
type Program struct {
	Words    []string `json:"words,omitempty"`    // shown wherever they stand
	Letters  string   `json:"letters,omitempty"`  // options of one letter that take no value: -rnE
	Switches []string `json:"switches,omitempty"` // options that take no value
	Values   []string `json:"values,omitempty"`   // options whose value is shown if it is of a harmless shape
	Shown    []string `json:"shown,omitempty"`    // options whose value is shown, but for what Text finds in it

	Secret  []string `json:"secret,omitempty"`  // options and words with a secret behind them: never shown
	Text    bool     `json:"text,omitempty"`    // what it says: no word is shown but a variable
	Files   bool     `json:"files,omitempty"`   // its words are files and patterns: a "token" among them has no secret behind it
	Numbers bool     `json:"numbers,omitempty"` // its words may be long numbers: a process, a line
	Hosts   bool     `json:"hosts,omitempty"`   // its words may be names of hosts

	Runs     *int   `json:"runs,omitempty"`     // it runs the command behind its options and that many words
	Carries  bool   `json:"carries,omitempty"`  // it runs a command that begins somewhere among its words
	Shell    bool   `json:"shell,omitempty"`    // -c takes a script
	Remote   bool   `json:"remote,omitempty"`   // a host, and then a script
	Script   string `json:"script,omitempty"`   // the options whose value is a script; "*": all of its words are one
	Names    string `json:"names,omitempty"`    // words that are names of variables are shown: "first" or "all"
	Hex      bool   `json:"hex,omitempty"`      // words that are 7 to 64 hex digits are shown: commits, containers
	Pairs    bool   `json:"pairs,omitempty"`    // name=value for the names in Words, with a value of a harmless shape
	SetFlag  string `json:"setflag,omitempty"`  // the option before name=value
	Settings string `json:"settings,omitempty"` // how the names begin whose value is shown there

	words, switches, values, shown, secret map[string]bool

	built built
}

// built is what the built-in table says of a program about a place of a
// password. What the author's table says does not count there.
type built struct {
	open     bool // its words are names, files or another command: "login" among them says nothing
	files    bool
	carries  bool
	switches map[string]bool // Letters too
}

func set(l []string) map[string]bool {
	m := make(map[string]bool, len(l))
	for _, s := range l {
		m[s] = true
	}
	return m
}

// readBuiltin reads the table that is built in.
func readBuiltin() (*Table, error) {
	t, err := readTable(defaultTable)
	if err != nil {
		return nil, err
	}
	for _, p := range t.Programs {
		p.built = built{open: p.Files || p.Names != "" || p.Runs != nil || p.Remote, files: p.Files, carries: p.Carries, switches: set(p.Switches)}
		for _, c := range p.Letters {
			p.built.switches["-"+string(c)] = true
		}
	}
	return t, nil
}

var current atomic.Pointer[Table]

func init() { UseBuiltin() }

func readTable(b []byte) (*Table, error) {
	t := &Table{}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(t); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("something after the table")
	}
	return t.index(), nil
}

func (t *Table) index() *Table {
	t.env, t.extensions, t.roots = set(t.Env), set(t.Extensions), set(t.Roots)
	if t.Programs == nil {
		t.Programs = map[string]*Program{}
	}
	for n, p := range t.Programs {
		if p == nil {
			p = &Program{}
			t.Programs[n] = p
		}
		p.words, p.switches, p.values, p.shown, p.secret = set(p.Words), set(p.Switches), set(p.Values), set(p.Shown), set(p.Secret)
	}
	return t
}

// UseTable adds the table in b, a file of the author's, to the one that is built
// in. It can show more, but nothing in a place of a password; less only by
// "secret".
func UseTable(b []byte) error {
	more, err := readTable(b)
	if err != nil {
		return err
	}
	t, err := readBuiltin()
	if err != nil {
		return err
	}
	t.Env = append(t.Env, more.Env...)
	t.Extensions = append(t.Extensions, more.Extensions...)
	t.Roots = append(t.Roots, more.Roots...)
	for n, m := range more.Programs {
		p := t.Programs[n]
		if p == nil && secretName(n) { // all its words are such a place
			continue
		}
		if p == nil {
			t.Programs[n] = m
			continue
		}
		p.Words = append(p.Words, m.Words...)
		p.Letters += m.Letters
		p.Switches = append(p.Switches, m.Switches...)
		p.Values = append(p.Values, m.Values...)
		p.Shown = append(p.Shown, m.Shown...)
		p.Settings += " " + m.Settings
		p.Secret = append(p.Secret, m.Secret...)
		p.Files = p.Files || m.Files
		p.Numbers = p.Numbers || m.Numbers
		p.Hosts = p.Hosts || m.Hosts
		if p.Runs == nil {
			p.Runs = m.Runs
		}
		p.Carries = p.Carries || m.Carries
		p.Pairs = p.Pairs || m.Pairs
		p.Hex = p.Hex || m.Hex
		if p.Names == "" {
			p.Names = m.Names
		}
	}
	t.sum = tableSum(b)
	current.Store(t.index())
	return nil
}

// UseBuiltin takes the author's table away.
func UseBuiltin() { current.Store(builtin()) }

// TableSum is the SHA-384 of the tables in force: the one that is built in, and
// the author's behind it.
func TableSum() string { return current.Load().sum }

func tableSum(more []byte) string {
	h := sha512.New384()
	_, _ = h.Write(defaultTable)
	_, _ = h.Write(more)
	return hex.EncodeToString(h.Sum(nil))
}

func builtin() *Table {
	t, err := readBuiltin()
	if err != nil {
		panic(err) // a test reads it too
	}
	t.sum = tableSum(nil)
	return t
}

var nobody = (&Table{Programs: map[string]*Program{"": {}}}).index().Programs[""]

// secretProgram is "login", "passwd", and one the table does not have, whose name
// says secret.
var secretProgram = (&Table{Programs: map[string]*Program{"": {Text: true}}}).index().Programs[""]

// restSecret are the words behind which everything may be the password.
var restSecret = set([]string{"login", "passwd"})

// program is what the table has of a program; nothing for one it does not have.
func (t *Table) program(name string) (*Program, bool) {
	if p := t.Programs[name]; p != nil && name != "*" {
		return p, true
	}
	if p := t.Programs["*.test"]; p != nil && strings.HasSuffix(name, ".test") {
		return p, true
	}
	return nobody, false
}

var (
	pathRE     = regexp.MustCompile(`^(?:~|\.{1,2}|[A-Za-z0-9_@.+-]+)?(?:/[A-Za-z0-9_@.+,-]*)+$`)
	volumeRE   = regexp.MustCompile(`^(/[^:]*):(/[^:]*)(?::(?:ro|rw|z|Z))?$`) // docker's -v
	fileRE     = regexp.MustCompile(`^[A-Za-z0-9_.@+-]+\.([A-Za-z0-9]+)$`)
	rangeRE    = regexp.MustCompile(`^(?:[0-9]*[-,:][0-9,:-]*|[0-9]+(?:,[0-9]+)?[pdq]|\+(?:%[A-Za-z:]|[-:_T.])+)$`) // cut -c 1-20, sed -n 5,9p, date +%s
	hexRE      = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	atRE       = regexp.MustCompile(`@v[0-9][A-Za-z0-9.+-]*`) // module@v1.2.3 is no address of a person
	datedRE    = regexp.MustCompile(`^(?:[0-9]{4}-[0-9]{2}-[0-9]{2}|[0-9]{1,2}:[0-9]{2}:[0-9]{2}|[0-9]{1,4},[0-9]{1,4}[pdq]?)$`)
	numberRE   = regexp.MustCompile(`^[+-]?[0-9]+(?:[.:][0-9]+)*(?:ns|us|ms|s|m|h|d|[kKMGT]i?[bB]?|%)?$`)
	unitRE     = regexp.MustCompile(`^[A-Za-z0-9@_.:-]+\.(?:service|timer|socket|target|slice|scope|mount|path|device)$`)
	hostRE     = regexp.MustCompile(`^(?:localhost|[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,})(?::[0-9]{1,5})?$`)
	webRE      = regexp.MustCompile(`^([a-z][a-z0-9+.-]{1,9}://)([^/@?#\s]+)(/.*)?$`)
	longRE     = regexp.MustCompile(`^--[a-z][a-z0-9-]*$`)
	shortRE    = regexp.MustCompile(`^-[A-Za-z]$`)
	nameRE2    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,40}$`)
	progRE     = regexp.MustCompile(`^(?:[A-Za-z0-9_./~+:@-]+|\(.*\)|\[\[?)$`)
	loneWordRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)
	loginRE    = regexp.MustCompile(`^(?:[a-z_][a-z0-9_-]*@)?[a-z0-9][a-z0-9.-]*$`)
	pieceRE    = regexp.MustCompile(`[A-Za-z0-9]+`)
	assignRE   = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*(?:\[[^\]]*\])?)(\+?=)`)
	// A variable shows nothing: ${X:-word} does.
	refRE2 = regexp.MustCompile(`\$(?:[A-Za-z_][A-Za-z0-9_]*|\{[#!]?[A-Za-z_][A-Za-z0-9_]*(?:\[[@*0-9]+\])?\}|[0-9@*#?$!-])`)
)

// madeUp reports whether a piece of a path or a name looks like no word anybody
// gives a file: capitals, small letters and digits in one run.
func madeUp(s string) bool {
	return slices.ContainsFunc(pieceRE.FindAllString(s, -1), func(p string) bool {
		return len(p) >= 8 && upperRE.MatchString(p) && lowerRE.MatchString(p) && digitRE.MatchString(p) && !goTestRE.MatchString(p)
	})
}

// whole judges a path that begins nowhere, as one word: k3/Lw9+x is what a
// machine makes for a password as well.
func (t *Table) whole(v string) bool {
	if strings.HasPrefix(v, "s/") || strings.HasPrefix(v, "y/") { // a program for sed
		return false
	}
	if strings.HasPrefix(v, "~") || strings.HasPrefix(v, "./") || strings.HasPrefix(v, "../") {
		return true
	}
	if first, _, _ := strings.Cut(strings.TrimPrefix(v, "/"), "/"); v[0] == '/' && (v == "/" || t.roots[first]) {
		return true
	}
	if strings.Contains(v, "+") {
		return false
	}
	if m := fileRE.FindStringSubmatch(path.Base(v)); m != nil && t.extensions[m[1]] {
		return true
	}
	return !upperRE.MatchString(v) || !lowerRE.MatchString(v) && !digitRE.MatchString(v)
}

// place is what the table says of where a word stands.
type place struct{ numbers, hosts bool }

var trusted = place{numbers: true, hosts: true}

// short reports whether a number is too short to be a password, or a date, a time
// or the lines from one to another.
func short(v string) bool {
	n := 0
	for i := range len(v) {
		if v[i] >= '0' && v[i] <= '9' {
			n++
		}
	}
	return n < 5 || datedRE.MatchString(v)
}

// clean reports whether Text would leave v as it is.
func clean(v string) bool { v = atRE.ReplaceAllString(v, ""); return Text(v) == v }

// nameOf reports whether s may be shown as the name of something.
func nameOf(s string) bool { return nameRE2.MatchString(s) && clean(s) && !madeUp(s) }

// shape gives a word back if it is of a harmless kind by itself.
func (t *Table) shape(a string, at place) (string, bool) {
	v := refRE2.ReplaceAllString(a, "x") // "$HOME/x.go" is a path
	switch {
	case a == "" || a == "-" || a == "--" || refRE2.FindString(a) == a:
		return a, true
	case len(v) > 4096 || !clean(v) || madeUp(v):
		return "", false
	case pathRE.MatchString(v):
		return a, a[0] == '$' || t.whole(v)
	case unitRE.MatchString(v):
		return a, true
	case hostRE.MatchString(v) && (at.hosts || strings.HasPrefix(v, "localhost")):
		return a, true
	}
	if m := volumeRE.FindStringSubmatch(v); m != nil && pathRE.MatchString(m[1]) && pathRE.MatchString(m[2]) && t.whole(m[1]) {
		return a, true
	}
	if m := fileRE.FindStringSubmatch(v); m != nil && t.extensions[m[1]] {
		return a, true
	}
	host := v
	if h, port, ok := strings.Cut(v, "]:"); ok && strings.HasPrefix(h, "[") && numberRE.MatchString(port) {
		host = h[1:]
	}
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return a, true
	}
	if _, err := netip.ParsePrefix(v); err == nil {
		return a, true
	}
	if _, err := netip.ParseAddrPort(v); err == nil {
		return a, true
	}
	if rangeRE.MatchString(v) || numberRE.MatchString(v) {
		return a, at.numbers || short(v)
	}
	if m := webRE.FindStringSubmatch(a); m != nil {
		// The way behind the host may be a secret itself: a webhook.
		if _, ok := t.shape(m[2], trusted); !ok {
			return "", false
		}
		if m[3] == "" || m[3] == "/" {
			return a, true
		}
		return m[1] + m[2] + "/" + hidden(m[3][1:]), true
	}
	return "", false
}

// budget bounds the work on one command line. A script inside a script is read
// again at each level, and somebody may nest them for that reason.
type budget struct {
	left int
	t    *Table
}

func newBudget(parts ...string) *budget {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	return &budget{1<<13 + 8*n, current.Load()}
}

// Args is a command line as a program was given it, each word shown or hidden.
func Args(args []string) []string { return newBudget(args...).commandLine(args, false) }

// Line is Args of a command line that is one text, its words with a space
// between them and no quotes: what sudo and cron write.
func Line(s string) string {
	if len(s) > 4*maxRead {
		return unreadText("command line", s)
	}
	w := strings.FieldsFunc(s, func(c rune) bool { return c == ' ' || c == '\t' }) // a script needs its ends of lines
	return strings.Join(newBudget(s).commandLine(w, true), " ")
}

// value is what stands behind the = of a pair or an option.
func (b *budget) value(v string, shown bool, at place) string {
	if s, ok := b.t.shape(v, at); ok {
		return s
	}
	if shown && len(v) <= 200 && !strings.ContainsAny(v, "= \n") && !strings.Contains(v, "://") && Text(v) == v && !madeUp(v) {
		return v
	}
	return hidden(v)
}

// assigned is NAME=value before a command.
func (b *budget) assigned(a string) string {
	m := assignRE.FindStringSubmatch(a)
	if !nameOf(strings.TrimRight(m[1], "]*@[0123456789")) {
		return hidden(a)
	}
	val := a[len(m[0]):]
	if refRE2.FindString(val) == val || b.t.env[m[1]] && !secretName(m[1]) && !strings.Contains(val, "=") {
		if s := b.value(val, true, trusted); s == val {
			return a
		}
	}
	return m[0] + hidden(val)
}

// commandLine shows or hides each word of a command. joined says that what was
// one word may be several here: behind a hidden one, the rest up to the next
// option is hidden too.
func (b *budget) commandLine(args []string, joined bool) []string {
	out := make([]string, 0, len(args))
	i := 0
	for i < len(args) && assignRE.MatchString(args[i]) {
		out = append(out, b.assigned(args[i]))
		i++
	}
	if i == len(args) {
		return out
	}
	name := args[i]
	if name == "" || refRE2.FindString(name) == name {
		out = append(out, name)
	} else if !progRE.MatchString(name) || !clean(name) || madeUp(path.Base(name)) {
		out = append(out, hidden(name))
	} else {
		out = append(out, name)
	}
	p, known := b.t.program(path.Base(name))
	if n := path.Base(name); restSecret[n] || !known && secretName(n) { // passwd 1234, setpassword bob 1234
		p = secretProgram
	}
	return append(out, b.words(p, args[i+1:], joined)...)
}

// words is what stands behind the name of a program.
func (b *budget) words(p *Program, args []string, joined bool) []string {
	out := make([]string, 0, len(args))
	every := b.t.Programs["*"]
	if every == nil {
		every = nobody
	}
	if p.Script == "*" {
		if len(args) == 0 {
			return out
		}
		return append(out, b.script(strings.Join(args, " ")))
	}
	const (
		none   = iota
		hide   // the value of an option nobody told us about
		shaped // shown if it is of a harmless shape
		shown
		script
		setting
	)
	behind := false            // the next word is a secret by the one before it
	rest := p == secretProgram // and so are all that follow
	kind := func(name string) (k int, takes bool) {
		if rest || secretName(name) || p.secret[name] {
			if p.built.switches[name] || every.built.switches[name] {
				return none, false
			}
			return hide, true
		}
		switch {
		case p.Script != "" && slices.Contains(strings.Fields(p.Script), name):
			return script, true
		case p.SetFlag != "" && p.SetFlag == name:
			return setting, true
		case p.shown[name]:
			return shown, true
		case p.values[name]:
			return shaped, true
		case p.switches[name], len(name) == 2 && strings.Contains(p.Letters, name[1:]):
			return none, false
		case every.switches[name]:
			return none, false
		case every.values[name]:
			return shaped, true
		}
		return hide, true
	}
	val := func(k int, v string) string {
		switch k {
		case shaped:
			return b.value(v, false, trusted)
		case shown:
			return b.value(v, true, trusted)
		case script:
			return b.script(v)
		case setting:
			n, x, ok := strings.Cut(v, "=")
			if ok && nameOf(n) && !secretName(n) && slices.ContainsFunc(strings.Fields(p.Settings), func(s string) bool { return strings.HasPrefix(n, s) }) {
				return n + "=" + b.value(x, true, trusted)
			}
			if ok && nameOf(n) {
				return n + "=" + hidden(x)
			}
		}
		return hidden(v)
	}
	next := none
	lost := false // in a joined line: the last word was hidden
	seen := 0     // words that are no options
	ended := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		flag := !ended && len(a) > 1 && a[0] == '-' && !numberRE.MatchString(a) || p.shown[a] || p.values[a] && a[0] == '+'
		if next != none && (!joined || !flag || next != hide) {
			if joined && next == script {
				return append(out, b.script(strings.Join(args[i:], " ")))
			}
			v := val(next, a)
			out = append(out, v)
			// An option nobody told us about may take no value: then this was the
			// next option, and its value comes now.
			behind = next == hide && flag
			lost, next = v != a, none
			continue
		}
		next = none
		if behind && !flag || rest && !flag || p.Text && !flag {
			if refRE2.FindString(a) != a {
				a = hidden(a)
				lost = true
			}
			out = append(out, a)
			behind = false
			continue
		}
		if !p.built.open && restSecret[a] {
			rest = true
		}
		if !flag && !p.built.open {
			behind = p.secret[a] || loneWordRE.MatchString(a) && secretName(a)
		}
		if p.words[a] && (!flag || !secretName(a) && !p.secret[a]) {
			out = append(out, a)
			lost = false
			continue
		}
		if a == "--" && !ended {
			ended, lost = true, false
			out = append(out, a)
			continue
		}
		if flag {
			lost = false
			w, k, ok := b.option(p, a, kind, val)
			out = append(out, w)
			if !ok {
				lost = true
			}
			next = k
			if k == none && ok && !p.built.files && (secretName(a) || p.secret[a]) && !strings.Contains(a, "=") {
				behind = true // a switch, somebody says: --password WORD
			}
			if p.Shell && ok && !rest && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") && !strings.HasPrefix(a, "+") {
				for i+2 < len(args) && args[i+1] == "-o" { // -c -o pipefail SCRIPT
					out = append(out, args[i+1], b.value(args[i+2], true, trusted))
					i += 2
				}
				if i+1 == len(args) {
					return out
				}
				if joined {
					return append(out, b.script(strings.Join(args[i+1:], " ")))
				}
				out = append(out, b.script(args[i+1]))
				i++
				next, ended = none, true
			}
			continue
		}
		if joined && lost {
			out = append(out, hidden(a))
			continue
		}
		seen++
		// "login" is no host and no command, unless the built-in table says so.
		inside := p.built.open || !rest && !behind
		if p.Remote && seen == 1 && inside {
			if loginRE.MatchString(a) && Text(a) == a {
				out = append(out, a)
			} else {
				out = append(out, hidden(a))
			}
			if i+1 < len(args) {
				out = append(out, b.script(strings.Join(args[i+1:], " ")))
			}
			return out
		}
		if p.Runs != nil && seen > *p.Runs && inside {
			return append(out, b.commandLine(args[i:], joined)...)
		}
		if p.Carries && seen > 0 && (p.built.carries || inside) {
			if q, ok := b.t.program(path.Base(a)); ok && i > 0 && (q.Shell || q.Runs != nil || len(args) > i+1 && !p.words[a]) && q != p {
				return append(out, b.commandLine(args[i:], joined)...)
			}
		}
		if n, v, ok := strings.Cut(a, "="); ok && nameOf(n) {
			switch {
			case v == "" && p.Names != "" || v != "" && refRE2.FindString(v) == v:
				out = append(out, a)
			case v == "" && !p.Pairs && !b.t.env[n]:
				out = append(out, hidden(a)) // a password may end so
				lost = true
			case p.Pairs && p.words[n] && !secretName(n) && !p.secret[n]:
				out = append(out, n+"="+b.value(v, false, trusted))
			case assignRE.MatchString(a) && b.t.env[n] && !p.secret[n]:
				out = append(out, b.assigned(a))
			default:
				out = append(out, n+"="+hidden(v))
				lost = true
			}
			continue
		}
		if (p.Names == "all" || p.Names == "first" && seen == 1) && nameOf(a) {
			out = append(out, a)
			continue
		}
		if p.Hex && hexRE.MatchString(a) && strings.ContainsAny(a, "abcdef") {
			out = append(out, a)
			continue
		}
		if s, ok := b.t.shape(a, place{p.Numbers, p.Hosts}); ok {
			out = append(out, s)
			lost = s != a
			continue
		}
		out = append(out, hidden(a))
		lost = true
	}
	return out
}

// option is one word that begins with - (or, for a shell, +): as it is shown, and
// what is to be done with the word after it. ok is false when it was hidden.
func (b *budget) option(p *Program, a string, kind func(string) (int, bool), val func(int, string) string) (string, int, bool) {
	const none = 0
	if name, v, both := strings.Cut(a, "="); both {
		if !longRE.MatchString(name) && !p.values[name] && !p.shown[name] && !p.switches[a] {
			return hidden(a), none, false
		}
		if p.switches[a] {
			return a, none, true
		}
		k, _ := kind(name)
		if k == none {
			k = 1
		}
		s := val(k, v)
		return name + "=" + s, none, s == v
	}
	if longRE.MatchString(a) || p.switches[a] || p.values[a] || p.shown[a] || shortRE.MatchString(a) || p.Script != "" && slices.Contains(strings.Fields(p.Script), a) || p.SetFlag == a {
		k, takes := kind(a)
		if !takes {
			return a, none, true
		}
		return a, k, true
	}
	// Several letters: options without a value, the last one perhaps with one, or
	// one with its value behind it.
	if len(a) < 2 || a[0] == '+' {
		return hidden(a), none, false
	}
	for i := 1; i < len(a); i++ {
		one := "-" + a[i:i+1]
		if !shortRE.MatchString(one) && !strings.Contains(p.Letters, a[i:i+1]) {
			return hidden(a), none, false
		}
		k, takes := kind(one)
		if !takes {
			continue
		}
		if i+1 == len(a) {
			if k == 1 && i > 1 && !p.values[one] {
				return hidden(a), none, false
			}
			return a, k, true
		}
		s := val(k, a[i+1:])
		if k == 1 {
			return a[:2] + hidden(a[2:]), none, false
		}
		return a[:i+1] + s, none, s == a[i+1:]
	}
	return a, none, true
}
