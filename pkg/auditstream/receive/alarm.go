// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
)

// Kinds of alarm.
const (
	KindSilent    = "silent"
	KindBack      = "back"
	KindGap       = "gap"
	KindFork      = "fork"
	KindRewritten = "rewritten"
	KindBegins    = "new life"
	KindBadLine   = "bad line"
	KindRows      = "audit_events"
	KindSecond    = "second sender"
	KindClock     = "clock"
	KindDisk      = "disk"
	KindFlood     = "flood"
	KindCut       = "cut"
	KindStayedUp  = "stayed up"
	KindReceiver  = "receiver"
	KindTest      = "test"
	KindWaiting   = "waiting"
	KindTable     = "programs"
)

// Alarm is something a person has to hear of. Its text is this program's own
// words and numbers: nothing a line said is ever in it, because it is mailed.
type Alarm struct {
	At     time.Time        `json:"at"`
	Kind   string           `json:"kind"`
	Stream string           `json:"stream,omitempty"`
	Text   string           `json:"text"`
	Head   auditstream.Head `json:"head,omitzero"`
	More   int              `json:"more,omitempty"` // of this kind and stream since the last one written down
}

// Message is a mail.
type Message struct {
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

// Classes of alarm that have a road of their own: what is one of them lasts
// until something ends it, is mailed at once whatever was mailed before it, and
// again once a day while it lasts. The rest shares the day's cap.
const (
	classSilent = "silent" // ended by the next line
	classGap    = "gap"    // ended by a person: audit-receiver looked
	classBroken = "broken" // the same
)

func classOf(kind string) string {
	switch kind {
	case KindSilent:
		return classSilent
	case KindGap:
		return classGap
	case KindFork, KindRewritten, KindBegins, KindBadLine, KindRows, KindSecond, KindCut, KindStayedUp, KindReceiver:
		return classBroken
	}
	return ""
}

// alarms writes each alarm down and mails it. What waits to be mailed, and what
// lasts, survives a restart.
type alarms struct {
	data, state disk.FS
	name        string        // this receiver, for the subject
	again       time.Duration // of a kind and stream under the cap: one mail in this time
	remind      time.Duration // what lasts is said again after this
	aDay        int
	allWell     string              // when the weekly mail goes
	status      func() string       // what is in it
	send        func(Message) error // nil: no mail is set up
	now         func() time.Time
	log         func(string)

	mu     sync.Mutex
	q      mailState
	recent map[string]*recently
	fresh  chan struct{}
	// refused are the mails that the relay did not take. They wait, and hold up no
	// other.
	refused map[Message]refusal
}

type mailState struct {
	Queue   []Message           `json:"queue"`
	Keys    map[string]*mailed  `json:"keys"`
	Sent    []time.Time         `json:"sent"` // the mails under the cap, the last day's
	Held    int                 `json:"held"` // alarms the cap kept back
	Urgent  []urgent            `json:"urgent"`
	Lasting map[string]*lasting `json:"lasting"` // by class and stream
	Looked  time.Time           `json:"looked"`
	Well    time.Time           `json:"well"` // the last weekly mail
}

type mailed struct {
	At    time.Time `json:"at"`
	Count int       `json:"count"` // since then
	Last  Alarm     `json:"last"`
}

// urgent is a mail past the cap. A newer one of the same key takes the place of
// one that has not gone yet, so they cannot pile up while the relay is away.
type urgent struct {
	Key string `json:"key"`
	Message
}

type lasting struct {
	Class  string             `json:"class"`
	Stream string             `json:"stream"`
	Since  time.Time          `json:"since"`
	Mailed time.Time          `json:"mailed"`
	Kinds  map[string]*mailed `json:"kinds"` // Count is all of them, At the first
}

// recently bounds what one kind and stream writes to the disk: the first in a
// minute, and how many more there were.
type recently struct {
	at   time.Time
	more int
	last Alarm
}

const (
	alarmsDir  = "alarms"
	mailFile   = "mail.json"
	lookedFile = "looked.json"
	maxQueue   = 100
	quietFor   = time.Minute
	refusedFor = time.Hour       // a mail refused for good
	delayedFor = 9 * time.Minute // one the relay may take later: with a slow look at the queue, within ten
)

func newAlarms(a *alarms) *alarms {
	a.fresh = make(chan struct{}, 1)
	a.recent = map[string]*recently{}
	a.refused = map[Message]refusal{}
	b, lost := disk.ReadFile(a.state, mailFile)
	if lost == nil {
		lost = json.Unmarshal(b, &a.q)
	}
	if lost != nil {
		a.q = mailState{}
	}
	if a.q.Keys == nil {
		a.q.Keys = map[string]*mailed{}
	}
	if a.q.Lasting == nil {
		a.q.Lasting = map[string]*lasting{}
	}
	if a.remind == 0 {
		a.remind = 24 * time.Hour
	}
	if a.allWell == "" {
		a.allWell = "never"
	}
	if lost != nil && !errors.Is(lost, fs.ErrNotExist) {
		a.Raise(Alarm{Kind: KindReceiver, Text: "the mails that waited, and what lasted, cannot be read and are forgotten: alarms/ has every alarm"})
	}
	return a
}

// note writes v at the end of the day's file of alarms and marks.
func (a *alarms) note(v any, sync bool) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := a.data.MkdirAll(alarmsDir); err != nil {
		return err
	}
	f, err := a.data.Append(path.Join(alarmsDir, a.now().UTC().Format(time.DateOnly)+".jsonl"))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	size, err := f.Size()
	if err != nil {
		return err
	}
	if size > 0 {
		var end [1]byte
		if _, err := f.ReadAt(end[:], size-1); err != nil {
			return err
		}
		if end[0] != '\n' { // the last one stopped inside a line: this one is not to be a part of it
			b = append([]byte{'\n'}, b...)
		}
	}
	if _, err := f.Write(append(b, '\n')); err != nil || !sync {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return a.data.SyncDir(alarmsDir) // the day's first
}

func (a *alarms) down(al Alarm) {
	a.log(fmt.Sprintf("ALARM %s %s: %s", al.Kind, al.Stream, al.Text))
	if err := a.note(al, true); err != nil {
		a.log("the alarm could not be written down: " + err.Error())
	}
}

// Raise is the one way an alarm is made.
func (a *alarms) Raise(al Alarm) {
	al.At = a.now().UTC()
	a.mu.Lock()
	defer a.mu.Unlock()
	key := al.Kind + " " + al.Stream
	class := classOf(al.Kind)
	l := a.q.Lasting[class+" "+al.Stream]
	first := class != "" && (l == nil || l.Kinds[al.Kind] == nil) || al.Kind == KindBack || al.Kind == KindTest
	r := a.recent[key]
	quiet := !first && r != nil && time.Since(r.at) < quietFor
	if quiet {
		r.more++
		r.last = al
	} else {
		if r != nil {
			al.More = r.more
		}
		a.recent[key] = &recently{at: time.Now()}
		a.down(al)
	}
	switch m := a.q.Keys[key]; {
	case class != "" && first:
		if l == nil {
			l = &lasting{Class: class, Stream: al.Stream, Since: al.At, Kinds: map[string]*mailed{}}
			a.q.Lasting[class+" "+al.Stream] = l
		}
		l.Kinds[al.Kind] = &mailed{At: al.At, Count: 1, Last: al}
		l.Mailed = al.At
		msg := a.message(al, 0)
		msg.Body += "\n" + a.lasts(class)
		a.urgent(key, msg)
	case class != "":
		l.Kinds[al.Kind].Count++
		l.Kinds[al.Kind].Last = al
	case m != nil && al.At.Sub(m.At).Abs() < a.again && !first:
		m.Count++
		m.Last = al
	default:
		a.q.Keys[key] = &mailed{At: al.At}
		a.queue(a.message(al, 0))
	}
	if quiet {
		return // its count is in memory until deliver
	}
	a.save()
	select {
	case a.fresh <- struct{}{}:
	default:
	}
}

func (a *alarms) lasts(class string) string {
	if class == classSilent {
		return fmt.Sprintf("This is said again every %s until lines come.\n", a.remind)
	}
	return fmt.Sprintf("This is said again every %s until somebody has looked:\n    runuser -u audit-receiver -- audit-receiver looked\n", a.remind)
}

// Lasts reports whether a state of that class lasts.
func (a *alarms) Lasts(class, stream string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.q.Lasting[class+" "+stream] != nil
}

// End says that a stream is silent no more. It reports whether it was.
func (a *alarms) End(stream string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.q.Lasting[classSilent+" "+stream] == nil {
		return false
	}
	delete(a.q.Lasting, classSilent+" "+stream)
	return true
}

func (a *alarms) urgent(key string, m Message) {
	for i := range a.q.Urgent {
		if a.q.Urgent[i].Key == key {
			a.q.Urgent[i].Message = m
			return
		}
	}
	a.q.Urgent = append(a.q.Urgent, urgent{key, m})
}

// free reports whether the day's cap has room.
func (a *alarms) free() bool {
	now := a.now()
	a.q.Sent = slices.DeleteFunc(a.q.Sent, func(t time.Time) bool { return now.Sub(t).Abs() >= 24*time.Hour })
	return len(a.q.Sent) < a.aDay && len(a.q.Queue) < maxQueue
}

func (a *alarms) queue(m Message) {
	if !a.free() {
		a.q.Held++
		return
	}
	a.q.Sent = append(a.q.Sent, a.now())
	if a.q.Held > 0 {
		m.Body += fmt.Sprintf("\n%d alarms before this one were not mailed: there were too many. They are in the files.\n", a.q.Held)
		a.q.Held = 0
	}
	if len(a.q.Sent) == a.aDay {
		m.Body += "\nThis is the last mail of its kind for up to 24 hours. A silence, a gap and a break are mailed all the same.\n"
	}
	a.q.Queue = append(a.q.Queue, m)
}

func (a *alarms) subject(stream, what string) string {
	if stream != "" {
		what = stream + ": " + what
	}
	return "audit stream, " + a.name + ": " + what
}

func (a *alarms) message(al Alarm, more int) Message {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", al.Text)
	fmt.Fprintf(&b, "receiver  %s\nstream    %s\nkind      %s\nat        %s (this receiver's clock)\n", a.name, al.Stream, al.Kind, al.At.Format(time.RFC3339))
	if al.Head.N > 0 {
		fmt.Fprintf(&b, "line      %d of life %s\nhash      %s\n", al.Head.N, al.Head.Life, al.Head.Hash)
	}
	if more > 0 {
		fmt.Fprintf(&b, "\nand %d more of this kind since the last mail; this is the newest.\n", more-1)
	}
	b.WriteString("\nThe files are on the receiver: alarms/ has the alarms, `audit-receiver verify` judges the lines.\n")
	return Message{Subject: a.subject(al.Stream, al.Kind), Body: b.String()}
}

func (a *alarms) reminder(l *lasting) Message {
	var b strings.Builder
	fmt.Fprintf(&b, "Since %s, and it lasts:\n\n", l.Since.Format(time.RFC3339))
	for _, kind := range slices.Sorted(maps.Keys(l.Kinds)) {
		k := l.Kinds[kind]
		fmt.Fprintf(&b, "%s, %d times, the newest at %s:\n    %s\n", kind, k.Count, k.Last.At.Format(time.RFC3339), k.Last.Text)
	}
	b.WriteString("\n" + a.lasts(l.Class))
	what := l.Class
	if l.Class == classSilent {
		what = "still silent"
	}
	return Message{Subject: a.subject(l.Stream, what), Body: b.String()}
}

func (a *alarms) save() {
	b, err := json.Marshal(a.q)
	if err == nil {
		err = disk.Replace(a.state, mailFile, b)
	}
	if err != nil {
		a.log("the mails that wait could not be kept: " + err.Error())
	}
}

// Looked says that a person has looked into what lasts and is no silence. The
// running receiver reads it within a minute.
func Looked(state disk.FS, now time.Time) error {
	b, err := json.Marshal(now.UTC())
	if err != nil {
		return err
	}
	return disk.Replace(state, lookedFile, b)
}

func (a *alarms) looked() (changed bool) {
	b, err := disk.ReadFile(a.state, lookedFile)
	var at time.Time
	if err != nil || json.Unmarshal(b, &at) != nil || at.Equal(a.q.Looked) {
		return false
	}
	a.q.Looked = at
	now := a.now()
	for key, l := range a.q.Lasting {
		if l.Class == classSilent {
			continue
		}
		for kind, k := range l.Kinds {
			// One from a time to come was written down while the clock was ahead.
			if !k.Last.At.After(at) || k.Last.At.After(now) {
				delete(l.Kinds, kind)
				delete(a.recent, kind+" "+l.Stream)
			}
		}
		if len(l.Kinds) == 0 {
			delete(a.q.Lasting, key)
		}
	}
	return true
}

var weekdays = map[string]time.Weekday{"Sun": 0, "Mon": 1, "Tue": 2, "Wed": 3, "Thu": 4, "Fri": 5, "Sat": 6}

// weekly reads "Mon 09:00"; ok is false for "never".
func weekly(s string) (slot func(now time.Time) time.Time, ok bool, err error) {
	if s == "never" {
		return nil, false, nil
	}
	d, hm, _ := strings.Cut(s, " ")
	day, known := weekdays[d]
	t, terr := time.Parse("15:04", hm)
	if !known || terr != nil {
		return nil, false, fmt.Errorf("all_well %q: want a day and a time like \"Mon 09:00\", or \"never\"", s)
	}
	return func(now time.Time) time.Time { // the newest such moment that is not after now
		at := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
		at = at.AddDate(0, 0, -int((now.Weekday()-day+7)%7))
		if at.After(now) {
			at = at.AddDate(0, 0, -7)
		}
		return at
	}, true, nil
}

// well makes the weekly mail when it is time: the one whose absence says that
// this receiver, or its road to the relay, is gone.
func (a *alarms) well(status string) bool {
	slot, ok, err := weekly(a.allWell)
	if err != nil || !ok {
		return false
	}
	now := a.now()
	if a.q.Well.IsZero() || a.q.Well.After(now) {
		a.q.Well = now
		return true
	}
	if !slot(now).After(a.q.Well) {
		return false
	}
	a.q.Well = now
	what, text := "all is well", "The weekly word of this receiver. When it does not come, look at the receiver and at its way to the mail relay.\n\n"
	if n := len(a.q.Lasting); n > 0 {
		what = fmt.Sprintf("the weekly word: %d things are not well", n)
		for _, key := range slices.Sorted(maps.Keys(a.q.Lasting)) {
			text += "not well: " + key + "\n"
		}
		text += "\n"
	}
	waits := map[Message]bool{}
	for _, u := range a.q.Urgent {
		waits[u.Message] = true
	}
	for _, m := range a.q.Queue {
		waits[m] = true
	}
	maps.DeleteFunc(a.refused, func(m Message, _ refusal) bool { return !waits[m] })
	if n := len(a.refused); n > 0 {
		if len(a.q.Lasting) == 0 {
			what = "the weekly word: mails are refused"
		}
		text += fmt.Sprintf("%d mails wait because the relay refuses them; this receiver's log says what it answers.\n\n", n)
	}
	a.urgent("well", Message{Subject: a.subject("", what), Body: text + status})
	return true
}

// deliver makes the mails whose time has come and sends what waits, what is
// urgent first. It stops when there is no way to the relay.
func (a *alarms) deliver() error {
	status := ""
	if a.status != nil {
		status = a.status() // before the lock: it asks the streams, which raise alarms
	}
	a.mu.Lock()
	now := a.now()
	changed := a.looked()
	for key, r := range a.recent {
		if time.Since(r.at) < quietFor {
			continue
		}
		if r.more > 0 {
			al := r.last
			al.More = r.more - 1
			a.down(al)
			changed = true
		}
		delete(a.recent, key)
	}
	for _, l := range a.q.Lasting {
		if now.Sub(l.Mailed).Abs() >= a.remind {
			l.Mailed = now
			a.urgent("still "+l.Class+" "+l.Stream, a.reminder(l))
			changed = true
		}
	}
	for key, m := range a.q.Keys {
		if now.Sub(m.At).Abs() < a.again {
			continue
		}
		if m.Count > 0 {
			a.queue(a.message(m.Last, m.Count))
			a.q.Keys[key] = &mailed{At: now}
		} else {
			delete(a.q.Keys, key)
		}
		changed = true
	}
	if a.q.Held > 0 && a.free() {
		n := a.q.Held
		a.q.Held = 0
		a.queue(Message{Subject: a.subject("", "held back"), Body: fmt.Sprintf("%d alarms were not mailed: there were too many in a day. They are in alarms/ on the receiver.\n", n)})
		changed = true
	}
	if a.well(status) {
		changed = true
	}
	if changed {
		a.save()
	}
	a.mu.Unlock()
	if a.send == nil {
		return nil
	}
	for {
		a.mu.Lock()
		m, ok := a.next()
		a.mu.Unlock()
		if !ok {
			return nil
		}
		err := a.send(m)
		if r := (*RefusedMail)(nil); errors.As(err, &r) {
			a.mu.Lock()
			a.refused[m] = refusal{a.now(), r.again()}
			a.mu.Unlock()
			a.log(fmt.Sprintf("%v; again in %s: %s", err, r.again(), m.Subject))
			continue
		}
		if err != nil {
			return err
		}
		a.mu.Lock()
		a.sent(m)
		a.save()
		a.mu.Unlock()
		a.log("mailed: " + m.Subject)
	}
}

// refusal is when the relay refused a mail, and how long that mail waits.
type refusal struct {
	at   time.Time
	wait time.Duration
}

// next is the mail to send now: what is urgent first, and none that the relay
// refused a short while ago.
func (a *alarms) next() (Message, bool) {
	now := a.now()
	free := func(m Message) bool {
		r, was := a.refused[m]
		return !was || now.Sub(r.at).Abs() >= r.wait
	}
	for _, u := range a.q.Urgent {
		if free(u.Message) {
			return u.Message, true
		}
	}
	for _, m := range a.q.Queue {
		if free(m) {
			return m, true
		}
	}
	return Message{}, false
}

// sent takes m out of what waits. A newer one may have taken its place.
func (a *alarms) sent(m Message) {
	delete(a.refused, m)
	if i := slices.IndexFunc(a.q.Urgent, func(u urgent) bool { return u.Message == m }); i >= 0 {
		a.q.Urgent = slices.Delete(a.q.Urgent, i, i+1)
	} else if i := slices.Index(a.q.Queue, m); i >= 0 {
		a.q.Queue = slices.Delete(a.q.Queue, i, i+1)
	}
}
