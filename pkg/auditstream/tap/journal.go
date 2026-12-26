// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/zhencapture"
)

// Journal reads the journal: logins, sudo and su, changes of accounts (the
// facilities auth and authpriv), and the decisions the services write about who
// may come in.
type Journal struct {
	// Match are journalctl's matches; "+" between two groups. DefaultMatch when
	// empty.
	Match []string
	// Units are services whose login decisions are read (pkg/auth's lines);
	// nothing else of them is.
	Units []string
	Max   int // bytes of a message kept; DefaultMaxArgs when 0
	// Program is the path of another journalctl.
	Program string
}

// claudeCode is the name a hook of Claude Code writes under.
const claudeCode = "claude-code"

// SourceJournal is the source of what Journal reads.
const SourceJournal = "journal"

// DefaultMatch is auth and authpriv, and what a hook of Claude Code writes under
// its own name.
var DefaultMatch = []string{"SYSLOG_FACILITY=4", "SYSLOG_FACILITY=10", "+", "SYSLOG_IDENTIFIER=" + claudeCode}

const (
	journalBatch = 200
	maxEntry     = 1 << 20
	fieldsWanted = "MESSAGE,SYSLOG_IDENTIFIER,SYSLOG_FACILITY,_EXE,_COMM,_PID,_UID,_AUDIT_LOGINUID,_AUDIT_SESSION,_SYSTEMD_UNIT,_HOSTNAME,_TRANSPORT"
)

var cursorRE = regexp.MustCompile(`^[a-z]=[0-9a-f]+(;[a-z]=[0-9a-f]+)*$`)

// Name implements Tap.
func (t *Journal) Name() string { return SourceJournal }

func (t *Journal) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "journalctl", "--no-pager", "--quiet", "--output=json", "--all", "--output-fields="+fieldsWanted)
	if t.Program != "" {
		cmd.Path, cmd.Err = t.Program, nil
	}
	// No shell reads them; the place is checked in resume, the matches are the
	// settings' own.
	cmd.Args = append(cmd.Args, args...)
	return cmd
}

// entry is one line of journalctl's JSON. A value is a string, null, the bytes
// of a text that is none, or several of them.
type entry map[string]any

func (e entry) str(key string) string {
	switch v := e[key].(type) {
	case string:
		return v
	case []any:
		if len(v) == 0 {
			return ""
		}
		if s, ok := v[0].(string); ok {
			return s
		}
		b := make([]byte, 0, len(v))
		for _, x := range v {
			n, ok := x.(float64)
			if !ok {
				return ""
			}
			b = append(b, byte(n))
		}
		return string(b)
	}
	return ""
}

// logged is what a line of the stream says of an entry. exe, uid and auid are
// the kernel's word; id and msg are the program's own.
type logged struct {
	Host string          `json:"host,omitempty"`
	Unit string          `json:"unit,omitempty"`
	ID   string          `json:"id,omitempty"`
	Exe  string          `json:"exe,omitempty"`
	Comm string          `json:"comm,omitempty"`
	PID  string          `json:"pid,omitempty"`
	UID  string          `json:"uid,omitempty"`
	AUID string          `json:"auid,omitempty"`
	Ses  string          `json:"ses,omitempty"`
	Msg  string          `json:"msg,omitempty"`
	Auth json.RawMessage `json:"auth,omitempty"` // a service's decision
}

// record is e for the stream; false when it is not for it.
func (t *Journal) record(e entry) (auditstream.Record, bool, error) {
	most := cmp.Or(t.Max, DefaultMaxArgs)
	short := func(key string) string { return cut(Text(e.str(key)), 256) }
	l := logged{Host: short("_HOSTNAME"), Unit: short("_SYSTEMD_UNIT"), ID: short("SYSLOG_IDENTIFIER"), Exe: short("_EXE"), Comm: short("_COMM"),
		PID: short("_PID"), UID: short("_UID"), AUID: short("_AUDIT_LOGINUID"), Ses: short("_AUDIT_SESSION")}
	msg := e.str("MESSAGE")
	if d, ok := decision(msg); ok {
		if len(d) <= most {
			l.Auth = d
		} else {
			l.Msg = cut(string(d), most)
		}
	} else if t.onlyDecisions(e) {
		return auditstream.Record{}, false, nil
	} else {
		if e.str("SYSLOG_IDENTIFIER") == claudeCode && !commandRE.MatchString(msg) {
			l.Msg = hidden(msg) // what a tool was told may be anything; a hook writes COMMAND=
		} else {
			l.Msg = cut(Message(msg), most)
		}
	}
	data, err := auditstream.Marshal(l)
	us, _ := strconv.ParseInt(e.str("__REALTIME_TIMESTAMP"), 10, 64)
	return auditstream.Record{Source: SourceJournal, At: time.UnixMicro(us).UTC().Format("2006-01-02T15:04:05.000000Z"), Place: e.str("__CURSOR"), Data: data}, true, err
}

// onlyDecisions reports whether e is there because of its unit alone.
func (t *Journal) onlyDecisions(e entry) bool {
	f := e.str("SYSLOG_FACILITY")
	if f == "4" || f == "10" || e.str("SYSLOG_IDENTIFIER") == claudeCode {
		return false
	}
	unit := e.str("_SYSTEMD_UNIT")
	for _, u := range t.Units {
		if u == unit {
			return true
		}
	}
	return false
}

var (
	commandRE = regexp.MustCompile(`(?s)^(.*?\bCOMMAND=)(.*)$`)
	cronRE    = regexp.MustCompile(`(?s)^(\([^)]*\) CMD(?:END)? \()(.*)\)$`)
	restRE    = regexp.MustCompile(`(?s)^(.*?\(command continued\)\s*)(.*)$`)
)

// Message is a program's own words, blanked. The command line in what sudo and
// cron write is read as one, like those of auditd.
func Message(msg string) string {
	if m := restRE.FindStringSubmatch(msg); m != nil {
		// sudo cuts a long line in pieces; this one begins anywhere.
		return Text(m[1]) + unreadText("command", m[2])
	}
	if m := commandRE.FindStringSubmatch(msg); m != nil {
		end := ""
		if strings.Contains(m[1], "[COMMAND=") {
			m[2], end = strings.TrimSuffix(m[2], "]"), "]" // pkexec
		}
		return Text(m[1]) + Line(m[2]) + end
	}
	if m := cronRE.FindStringSubmatch(msg); m != nil {
		return Text(m[1]) + Script(m[2]) + ")"
	}
	return Text(msg)
}

// decision is a line of pkg/auth's audit trail, blanked, if msg is one.
func decision(msg string) (json.RawMessage, bool) {
	if !strings.HasPrefix(msg, "{") {
		return nil, false
	}
	var d struct {
		EventType *string `json:"event_type"`
		Result    *string `json:"result"`
	}
	if json.Unmarshal([]byte(msg), &d) != nil || d.EventType == nil || d.Result == nil {
		return nil, false
	}
	clean := zhencapture.RedactJSON(msg)
	return json.RawMessage(clean), strings.HasPrefix(clean, "{")
}

// first is the first entry journalctl gives; nil for none.
func (t *Journal) first(ctx context.Context, args ...string) (entry, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := t.command(ctx, args...)
	var errs bytes.Buffer
	cmd.Stderr = &errs
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	b, rerr := bufio.NewReaderSize(out, maxEntry).ReadSlice('\n')
	cancel()
	_ = cmd.Wait()
	if rerr != nil {
		if errs.Len() > 0 {
			return nil, errors.New("journalctl: " + cut(strings.TrimSpace(errs.String()), 200))
		}
		return nil, nil
	}
	var e entry
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, fmt.Errorf("journalctl: %w", err)
	}
	return e, nil
}

// numberOf is the sequence number in a cursor, and what it counts in.
func numberOf(cursor string) (id string, n int64) {
	for p := range strings.SplitSeq(cursor, ";") {
		if v, ok := strings.CutPrefix(p, "s="); ok {
			id = v
		}
		if v, ok := strings.CutPrefix(p, "i="); ok {
			n, _ = strconv.ParseInt(v, 16, 64)
		}
	}
	return id, n
}

// resume checks that the journal still has the entry at place, and says what is
// lost when it has not.
func (t *Journal) resume(ctx context.Context, place string, put Put) (string, error) {
	if place == "" {
		// The first start: from now on.
		e, err := t.first(ctx, "--lines=1")
		if err != nil || e == nil {
			return "", cmp.Or(err, errors.New("the journal is empty, or not to be read by this account"))
		}
		place = e.str("__CURSOR")
		return place, put(ctx, nil, place)
	}
	if !cursorRE.MatchString(place) {
		return "", errors.New("the place is no cursor of a journal")
	}
	e, err := t.first(ctx, "--cursor="+place)
	if err != nil {
		return "", err
	}
	if e != nil && e.str("__CURSOR") == place {
		return place, nil
	}
	to, count := "", int64(-1)
	later := e != nil
	var recs []auditstream.Record
	if e == nil {
		// Nothing from there on: go on from the end of what there is.
		if e, err = t.first(ctx, "--lines=1"); err != nil || e == nil {
			return "", cmp.Or(err, errors.New("the journal is empty, or not to be read by this account"))
		}
		to = e.str("__CURSOR")
	} else {
		to = e.str("__CURSOR")
		was, n := numberOf(place)
		if is, m := numberOf(to); is == was && m > n {
			count = m - n - 1
		}
	}
	recs = append(recs, lost(SourceJournal, place, to, count, "the journal no longer has the entry the tap had come to; the count is of every entry, not only of those for the stream").Record(time.Now()))
	if later {
		// The first entry that is there has not been read: it is taken here, for
		// --after-cursor leaves it out.
		if r, ok, err := t.record(e); err != nil {
			return "", err
		} else if ok && t.matches(e) {
			recs = append(recs, r)
		}
	}
	return to, put(ctx, recs, to)
}

// matches reports whether e, which was read without the matches, would have
// come with them. It knows FIELD=value and "+".
func (t *Journal) matches(e entry) bool {
	for _, u := range t.Units {
		if e.str("_SYSTEMD_UNIT") == u {
			return true
		}
	}
	group := map[string]bool{}
	all := func() bool {
		for _, ok := range group {
			if !ok {
				return false
			}
		}
		return len(group) > 0
	}
	for _, m := range t.match() {
		if m == "+" {
			if all() {
				return true
			}
			clear(group)
			continue
		}
		k, v, _ := strings.Cut(m, "=")
		group[k] = group[k] || e.str(k) == v
	}
	return all()
}

func (t *Journal) match() []string {
	if len(t.Match) > 0 {
		return t.Match
	}
	return DefaultMatch
}

// Run implements Tap.
func (t *Journal) Run(ctx context.Context, place string, put Put) error {
	place, err := t.resume(ctx, place, put)
	if err != nil {
		return err
	}
	args := append([]string{"--follow", "--no-tail", "--after-cursor=" + place}, t.match()...)
	for _, u := range t.Units {
		args = append(args, "+", "_SYSTEMD_UNIT="+u)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := t.command(ctx, args...)
	var errs limited
	cmd.Stderr = &errs
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	rerr := t.read(ctx, bufio.NewReaderSize(out, maxEntry), put)
	cancel()
	_ = cmd.Wait()
	if errors.Is(rerr, io.EOF) {
		return errors.New("journalctl ended: " + cut(strings.TrimSpace(errs.String()), 200))
	}
	return rerr
}

func (t *Journal) read(ctx context.Context, r *bufio.Reader, put Put) error {
	for {
		var recs []auditstream.Record
		place := ""
		for n := 0; n < journalBatch; n++ {
			if n > 0 {
				here, _ := r.Peek(r.Buffered())
				if bytes.IndexByte(here, '\n') < 0 {
					break
				}
			}
			b, err := r.ReadSlice('\n')
			long := false
			for errors.Is(err, bufio.ErrBufferFull) { // no entry of a login is this long
				long = true
				_, err = r.ReadSlice('\n')
			}
			if err != nil {
				return err
			}
			if long {
				recs = append(recs, lost(SourceJournal, "", "", 1, "an entry over 1 MiB").Record(time.Now()))
				continue
			}
			var e entry
			if err := json.Unmarshal(b, &e); err != nil {
				return fmt.Errorf("journalctl: %w", err)
			}
			place = e.str("__CURSOR")
			rec, ok, err := t.record(e)
			if err != nil {
				return err
			}
			if ok {
				recs = append(recs, rec)
			}
		}
		if place == "" && len(recs) == 0 {
			continue
		}
		if err := put(ctx, recs, place); err != nil {
			return err
		}
	}
}

// limited keeps the first bytes of what a program complains of.
type limited struct{ bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if room := 1024 - l.Len(); room > 0 {
		l.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// UnitOfDecision is the service whose login decision data, a line's of this
// source, is; "" for anything else.
func UnitOfDecision(data json.RawMessage) string {
	var l logged
	if json.Unmarshal(data, &l) != nil || len(l.Auth) == 0 {
		return ""
	}
	return l.Unit
}
