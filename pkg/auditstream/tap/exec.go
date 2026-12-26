// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"bufio"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/auditstream"
)

// Exec reads auditd's log: which commands ran, by whom (deploy/audit/), and
// what else auditd writes down. The several records of one event become one.
type Exec struct {
	Dir  string        // /var/log/audit
	File string        // audit.log; older ones are File.1, File.2 and so on
	Max  int           // bytes of a command line kept; DefaultMaxArgs when 0
	Poll time.Duration // DefaultPoll when 0
}

// Defaults of Exec.
const (
	DefaultMaxArgs = 4096
	DefaultPoll    = 500 * time.Millisecond
	SourceExec     = "exec"

	execBatch = 500
	// settle is how long the records of one event may be apart.
	settle = 2 * time.Second
	// maxRecord is the longest record auditd writes (MAX_AUDIT_MESSAGE_LENGTH is
	// 8970 bytes; its enriched form is longer).
	maxRecord = 256 << 10
)

// Name implements Tap.
func (e *Exec) Name() string { return SourceExec }

// eventID is auditd's name of an event: when, to the millisecond, and a number.
type eventID struct {
	ms     int64
	serial int64
}

func (id eventID) String() string {
	return fmt.Sprintf("%d.%03d:%d", id.ms/1000, id.ms%1000, id.serial)
}

func (id eventID) compare(o eventID) int {
	return cmp.Or(cmp.Compare(id.ms, o.ms), cmp.Compare(id.serial, o.serial))
}

var (
	idRE   = regexp.MustCompile(`^(\d{1,12})\.(\d{3}):(\d{1,18})$`)
	headRE = regexp.MustCompile(`^(?:node=\S+ )?type=(\S+) msg=audit\(([0-9.:]+)\):\s?`)
)

func parseID(s string) (eventID, bool) {
	m := idRE.FindStringSubmatch(s)
	if m == nil {
		return eventID{}, false
	}
	sec, _ := strconv.ParseInt(m[1], 10, 64)
	ms, _ := strconv.ParseInt(m[2], 10, 64)
	serial, _ := strconv.ParseInt(m[3], 10, 64)
	return eventID{sec*1000 + ms, serial}, true
}

type auditRecord struct {
	kind string
	id   eventID
	body string
}

func parseRecord(line string) (auditRecord, bool) {
	m := headRE.FindStringSubmatch(line)
	if m == nil {
		return auditRecord{}, false
	}
	id, ok := parseID(m[2])
	return auditRecord{m[1], id, line[len(m[0]):]}, ok
}

// field is one key=value of a record. bare is a value that stood without
// quotes: auditd writes a text so when it is hex.
type field struct {
	key, val string
	bare     bool
}

// fields splits a record. What auditd's enriched format adds (names for the
// numbers) stands behind a 0x1d and has keys in capitals.
func fields(body string) []field {
	body = strings.ReplaceAll(body, "\x1d", " ")
	var out []field
	for i := 0; i < len(body); {
		if body[i] == ' ' || body[i] == '\n' {
			i++
			continue
		}
		start := i
		for i < len(body) && body[i] != '=' && body[i] != ' ' {
			i++
		}
		if i == len(body) || body[i] == ' ' {
			continue // a word that is no field
		}
		f := field{key: body[start:i]}
		i++
		if i < len(body) && (body[i] == '"' || body[i] == '\'') {
			end := strings.IndexByte(body[i+1:], body[i])
			if end < 0 {
				end = len(body) - i - 1
			}
			f.val = body[i+1 : i+1+end]
			i = min(i+end+2, len(body))
		} else {
			f.bare = true
			start = i
			for i < len(body) && body[i] != ' ' {
				i++
			}
			f.val = body[start:i]
		}
		out = append(out, f)
	}
	return out
}

// text is the field's value as it was before auditd wrote it as hex.
func (f field) text() string {
	if f.bare {
		if f.val == "(null)" {
			return ""
		}
		if b, err := hex.DecodeString(f.val); err == nil {
			return string(b)
		}
	}
	return f.val
}

// auditEvent is the records of one event as they come.
type auditEvent struct {
	id   eventID
	recs []auditRecord
	done bool
}

// whole kinds are records that are an event by themselves. The rest of an event
// about a system call ends with its PROCTITLE.
func whole(kind string) bool {
	for _, p := range []string{"USER_", "CRED_", "SERVICE_", "DAEMON_", "SYSTEM_", "ADD_", "DEL_", "GRP_", "ROLE_", "CHUSER_"} {
		if strings.HasPrefix(kind, p) {
			return true
		}
	}
	return false
}

// joiner puts the records of events together and gives them in the order they
// began.
type joiner struct {
	queue []*auditEvent
	skip  eventID // the event the place names, sent before
	fresh bool    // no event has begun since the start: a record may be the rest of one
}

func (j *joiner) add(r auditRecord) {
	if r.id == j.skip {
		return
	}
	i := slices.IndexFunc(j.queue, func(e *auditEvent) bool { return e.id == r.id && !e.done })
	if i < 0 {
		if j.fresh && r.kind != "SYSCALL" && !whole(r.kind) && r.kind != "BPF" && r.kind != "LOGIN" && r.kind != "CONFIG_CHANGE" {
			return // the rest of an event that was sent before the start
		}
		j.fresh = false
		j.queue = append(j.queue, &auditEvent{id: r.id})
		i = len(j.queue) - 1
	}
	e := j.queue[i]
	e.recs = append(e.recs, r)
	e.done = r.kind == "PROCTITLE" || whole(r.kind)
	for _, old := range j.queue {
		if r.id.ms-old.id.ms > settle.Milliseconds() {
			old.done = true
		}
	}
}

// take gives the events that are whole; all of them when nothing more came for
// a while.
func (j *joiner) take(all bool) []*auditEvent {
	n := 0
	for n < len(j.queue) && (all || j.queue[n].done) {
		n++
	}
	out := j.queue[:n:n]
	j.queue = j.queue[n:]
	return out
}

// command is what a line of the stream says of an event.
type command struct {
	ID   string `json:"id"`
	Type string `json:"type,omitempty"` // of an event that is no command
	Key  string `json:"key,omitempty"`
	OK   *bool  `json:"ok,omitempty"`
	AUID string `json:"auid,omitempty"` // the account that logged in
	User string `json:"user,omitempty"` // and its name
	UID  string `json:"uid,omitempty"`
	EUID string `json:"euid,omitempty"`
	Ses  string `json:"ses,omitempty"`
	TTY  string `json:"tty,omitempty"`
	PID  string `json:"pid,omitempty"`
	PPID string `json:"ppid,omitempty"`
	Exe  string `json:"exe,omitempty"`
	Comm string `json:"comm,omitempty"`
	CWD  string `json:"cwd,omitempty"`

	Args []string `json:"args,omitempty"`
	Cut  int      `json:"cut,omitempty"` // bytes of the command line left out
	Text string   `json:"text,omitempty"`
}

var argRE = regexp.MustCompile(`^a(\d+)(?:\[(\d+)\])?$`)

func (e *Exec) record(ev *auditEvent) (auditstream.Record, error) {
	c := command{ID: ev.id.String()}
	var args []string
	var other []string
	for _, r := range ev.recs {
		switch r.kind {
		case "SYSCALL":
			for _, f := range fields(r.body) {
				switch f.key {
				case "success":
					ok := f.val == "yes"
					c.OK = &ok
				case "auid":
					c.AUID = f.val
				case "AUID":
					c.User = f.val
				case "uid":
					c.UID = f.val
				case "euid":
					c.EUID = f.val
				case "ses":
					c.Ses = f.val
				case "tty":
					c.TTY = f.val
				case "pid":
					c.PID = f.val
				case "ppid":
					c.PPID = f.val
				case "exe":
					c.Exe = cut(Text(f.text()), 1024)
				case "comm":
					c.Comm = cut(Text(f.text()), 64)
				case "key":
					c.Key = cut(Text(f.text()), 256)
				}
			}
		case "EXECVE":
			for _, f := range fields(r.body) {
				m := argRE.FindStringSubmatch(f.key)
				if m == nil {
					continue
				}
				n, _ := strconv.Atoi(m[1])
				if n > 1<<20 { // more than a command line can have
					continue
				}
				for len(args) <= n {
					args = append(args, "")
				}
				args[n] += f.text() // the parts of a long one come in order
			}
		case "CWD":
			for _, f := range fields(r.body) {
				if f.key == "cwd" {
					c.CWD = cut(Text(f.text()), 1024)
				}
			}
		case "PATH", "PROCTITLE":
			// PROCTITLE is the command line again, cut at 128 bytes.
		default:
			if c.Type == "" {
				c.Type = cut(Text(r.kind), 64)
			}
			other = append(other, readable(r))
		}
	}
	if len(args) > 0 {
		c.Args, c.Cut = e.keep(Args(args))
	} else if c.Type == "" {
		c.Type = "SYSCALL"
	}
	c.Text = cut(strings.Join(other, "; "), e.max())
	data, err := auditstream.Marshal(c)
	at := time.UnixMilli(ev.id.ms).UTC().Format("2006-01-02T15:04:05.000Z")
	return auditstream.Record{Source: SourceExec, At: at, Place: ev.id.String(), Data: data}, err
}

func (e *Exec) max() int { return cmp.Or(e.Max, DefaultMaxArgs) }

// keep is the beginning of a blanked command line, up to the size.
func (e *Exec) keep(args []string) (kept []string, left int) {
	room := e.max()
	for i, a := range args {
		if room <= 0 {
			for _, b := range args[i:] {
				left += len(b) + 1
			}
			return append(kept, fmt.Sprintf("[cut: %d more]", len(args)-i)), left
		}
		if len(a) > room {
			left += len(a) - room
		}
		kept = append(kept, cut(a, room))
		room -= len(a) + 1
	}
	return kept, left
}

// hexKeys are the fields that hold a text which may be hex.
var hexKeys = map[string]bool{"cmd": true, "comm": true, "exe": true, "cwd": true, "name": true, "acct": true, "proctitle": true, "terminal": true}

// readable is a record that is no command, blanked. What was typed at a
// terminal (pam_tty_audit) is never in it: it holds passwords.
func readable(r auditRecord) string {
	if r.kind == "TTY" || r.kind == "USER_TTY" {
		return "[REDACTED:keystrokes]"
	}
	var b strings.Builder
	for _, f := range fields(r.body) {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		val := f.val
		if hexKeys[f.key] {
			if val = Text(f.text()); f.key == "cmd" {
				val = Line(f.text())
			}
		} else if f.key == "msg" {
			// The program's own words, with fields of their own inside.
			val = "(" + readable(auditRecord{body: f.val}) + ")"
		} else {
			val = Text(val)
		}
		b.WriteString(f.key + "=" + val)
	}
	return b.String()
}

// logFile is one of auditd's files.
type logFile struct {
	name  string
	age   int // 0 is the one auditd writes
	st    os.FileInfo
	first eventID
}

// logs is auditd's files, the oldest first; none in the middle of a rotation.
func (e *Exec) logs(root *os.Root) ([]logFile, error) {
	for range 20 {
		out, err := e.list(root)
		if err != nil {
			return nil, err
		}
		// A list read while the files got new names may leave one out, which would
		// then look lost.
		still := func(l logFile) bool {
			st, err := root.Stat(l.name)
			return err == nil && os.SameFile(st, l.st)
		}
		if n := len(out); n > 0 && out[n-1].age == 0 && !slices.ContainsFunc(out, func(l logFile) bool { return !still(l) }) {
			return out, nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return nil, nil
}

func (e *Exec) list(root *os.Root) ([]logFile, error) {
	d, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	names, err := d.Readdirnames(-1)
	_ = d.Close()
	if err != nil {
		return nil, err
	}
	var out []logFile
	for _, n := range names {
		age := 0
		if n != e.File {
			s, ok := strings.CutPrefix(n, e.File+".")
			if !ok {
				continue
			}
			if age, err = strconv.Atoi(s); err != nil || age < 1 {
				continue
			}
		}
		f, err := root.Open(n)
		if errors.Is(err, os.ErrNotExist) {
			continue // rotated away while we looked
		}
		if err != nil {
			return nil, err
		}
		l := logFile{name: n, age: age}
		l.st, err = f.Stat()
		r := bufio.NewReaderSize(f, maxRecord)
		for range 100 { // the first record that can be read
			line, err := r.ReadSlice('\n')
			if err != nil {
				break
			}
			if rec, ok := parseRecord(string(line)); ok {
				l.first = rec.id
				break
			}
		}
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b logFile) int { return cmp.Compare(b.age, a.age) })
	return out, nil
}

// follow is the reading of one file after another.
type follow struct {
	root *os.Root
	f    *os.File
	st   os.FileInfo
	r    *bufio.Reader
	part []byte // the beginning of a line whose end is not written yet
}

func (fw *follow) open(name string) error {
	f, err := fw.root.Open(name)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	fw.close()
	fw.f, fw.st, fw.r, fw.part = f, st, bufio.NewReaderSize(f, 64<<10), nil
	return nil
}

func (fw *follow) close() {
	if fw.f != nil {
		_ = fw.f.Close()
		fw.f = nil
	}
}

// line is the next whole line; io.EOF when there is none yet. One that is too
// long comes back cut.
func (fw *follow) line() (string, error) {
	for {
		b, err := fw.r.ReadSlice('\n')
		if room := maxRecord - len(fw.part); room > 0 {
			fw.part = append(fw.part, b[:min(len(b), room)]...)
		}
		switch {
		case err == nil:
			s := strings.TrimSuffix(string(fw.part), "\n")
			fw.part = fw.part[:0]
			return s, nil
		case !errors.Is(err, bufio.ErrBufferFull):
			return "", err
		}
	}
}

// Run implements Tap.
func (e *Exec) Run(ctx context.Context, place string, put Put) error {
	root, err := os.OpenRoot(e.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	fw := &follow{root: root}
	defer fw.close()
	j := &joiner{fresh: true}
	gone, err := e.start(fw, j, place)
	if err != nil {
		return err
	}
	last := place
	quiet := time.Now()
	tick := time.NewTicker(cmp.Or(e.Poll, DefaultPoll))
	defer tick.Stop()
	for ctx.Err() == nil {
		end := false
		for n := 0; n < 20*execBatch && !end; n++ {
			line, err := fw.line()
			if errors.Is(err, io.EOF) {
				end = true
				break
			}
			if err != nil {
				return err
			}
			if r, ok := parseRecord(line); ok {
				j.add(r)
				quiet = time.Now()
			}
		}
		moved := false
		if end {
			var lostSome bool
			if moved, lostSome, err = e.rotated(fw); err != nil {
				return err
			}
			gone = gone || lostSome
		}
		evs := j.take(end && !moved && time.Since(quiet) > settle)
		var recs []auditstream.Record
		for _, ev := range evs {
			if gone {
				recs = append(recs, goneRecord(last, ev.id))
				gone = false
			}
			r, err := e.record(ev)
			if err != nil {
				return err
			}
			recs = append(recs, r)
			last = ev.id.String()
		}
		for batch := range slices.Chunk(recs, execBatch) {
			if err := put(ctx, batch, batch[len(batch)-1].Place); err != nil {
				return err
			}
		}
		if end && !moved {
			select {
			case <-ctx.Done():
			case <-tick.C:
			}
		}
	}
	return ctx.Err()
}

func goneRecord(last string, next eventID) auditstream.Record {
	count := int64(-1)
	if was, ok := parseID(last); ok && next.serial > was.serial {
		count = next.serial - was.serial - 1
	}
	return lost(SourceExec, last, next.String(), count, "auditd's older files are gone; the count is the most it can be").Record(time.Now())
}

// start opens the file that holds place and stands behind it. gone says that no
// file goes back that far.
func (e *Exec) start(fw *follow, j *joiner, place string) (gone bool, err error) {
	logs, err := e.logs(fw.root)
	if err != nil {
		return false, err
	}
	if len(logs) == 0 {
		return false, fmt.Errorf("no %s in %s", e.File, e.Dir)
	}
	at, ok := parseID(place)
	if !ok {
		return false, fw.open(logs[len(logs)-1].name) // the first start: the file of today
	}
	i := len(logs) - 1
	for i > 0 && (logs[i].first == eventID{} || logs[i].first.ms > at.ms) {
		i--
	}
	if logs[i].first.ms > at.ms {
		return true, fw.open(logs[i].name)
	}
	// Events may stand a little out of the order of their times, so the place is
	// looked for by its name first.
	for k := i; k < len(logs) && k <= i+1; k++ {
		if err := fw.open(logs[k].name); err != nil {
			return false, err
		}
		for {
			line, err := fw.line()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return false, err
			}
			if r, ok := parseRecord(line); ok && r.id == at {
				j.skip = at
				return false, nil
			}
		}
	}
	// Not there: the first event after it, by the time.
	if err := fw.open(logs[i].name); err != nil {
		return false, err
	}
	var off int64
	for {
		line, err := fw.line()
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if r, ok := parseRecord(line); ok && r.id.compare(at) > 0 {
			break
		}
		off += int64(len(line)) + 1
	}
	if _, err := fw.f.Seek(off, io.SeekStart); err != nil {
		return false, err
	}
	fw.r.Reset(fw.f)
	fw.part = nil
	return true, nil
}

// rotated goes on to the next file when auditd has begun one. gone says that
// files went away unread.
func (e *Exec) rotated(fw *follow) (moved, gone bool, err error) {
	now, err := fw.root.Stat(e.File)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil // between two steps of a rotation
	}
	if err != nil {
		return false, false, err
	}
	if os.SameFile(now, fw.st) {
		if at, err := fw.f.Seek(0, io.SeekCurrent); err == nil && now.Size() < at {
			return true, true, fw.open(e.File) // emptied in its place
		}
		return false, false, nil
	}
	// What was written between our last read and the rotation.
	if _, err := fw.r.Peek(1); err == nil {
		return true, false, nil
	}
	logs, err := e.logs(fw.root)
	if err != nil {
		return false, false, err
	}
	for i, l := range logs {
		if os.SameFile(l.st, fw.st) {
			if i+1 == len(logs) {
				return false, false, nil
			}
			return true, false, fw.open(logs[i+1].name)
		}
	}
	if len(logs) == 0 {
		return false, false, nil
	}
	return true, true, fw.open(logs[0].name)
}
