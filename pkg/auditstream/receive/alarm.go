// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"encoding/json"
	"fmt"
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
)

// Alarm is something a person has to hear of. Its text is this program's own
// words and numbers: nothing a line said is ever in it, because it is mailed.
type Alarm struct {
	At     time.Time        `json:"at"`
	Kind   string           `json:"kind"`
	Stream string           `json:"stream,omitempty"`
	Text   string           `json:"text"`
	Head   auditstream.Head `json:"head,omitzero"`
}

// Message is a mail.
type Message struct {
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

// alarms writes each alarm down, then mails it: the first of a kind and stream
// at once, the next ones in one mail when again has passed, and no more than
// aDay mails a day. What waits to be mailed survives a restart.
type alarms struct {
	data, state disk.FS
	name        string // this receiver, for the subject
	again       time.Duration
	aDay        int
	send        func(Message) error // nil: no mail is set up
	now         func() time.Time
	log         func(string)

	mu    sync.Mutex
	q     mailState
	fresh chan struct{}
}

type mailState struct {
	Queue []Message          `json:"queue"`
	Keys  map[string]*mailed `json:"keys"`
	Sent  []time.Time        `json:"sent"` // the mails of the last day
	Held  int                `json:"held"` // alarms the day's cap kept back
}

type mailed struct {
	At    time.Time `json:"at"`
	Count int       `json:"count"` // since then
	Last  Alarm     `json:"last"`
}

const (
	alarmsDir = "alarms"
	mailFile  = "mail.json"
	maxQueue  = 100
)

func newAlarms(a *alarms) *alarms {
	a.fresh = make(chan struct{}, 1)
	if b, err := disk.ReadFile(a.state, mailFile); err == nil {
		_ = json.Unmarshal(b, &a.q)
	}
	if a.q.Keys == nil {
		a.q.Keys = map[string]*mailed{}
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
	if _, err := f.Write(append(b, '\n')); err != nil || !sync {
		return err
	}
	return f.Sync()
}

// Raise is the one way an alarm is made.
func (a *alarms) Raise(al Alarm) {
	al.At = a.now().UTC()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log(fmt.Sprintf("ALARM %s %s: %s", al.Kind, al.Stream, al.Text))
	if err := a.note(al, true); err != nil {
		a.log("the alarm could not be written down: " + err.Error())
	}
	key := al.Kind + " " + al.Stream
	if m := a.q.Keys[key]; m != nil && al.At.Sub(m.At).Abs() < a.again && al.Kind != KindBack && al.Kind != KindTest {
		m.Count++
		m.Last = al
	} else {
		a.q.Keys[key] = &mailed{At: al.At}
		a.queue(al, 0)
	}
	a.save()
	select {
	case a.fresh <- struct{}{}:
	default:
	}
}

func (a *alarms) queue(al Alarm, more int) {
	now := a.now()
	a.q.Sent = slices.DeleteFunc(a.q.Sent, func(t time.Time) bool { return now.Sub(t).Abs() >= 24*time.Hour })
	if len(a.q.Sent) >= a.aDay || len(a.q.Queue) >= maxQueue {
		a.q.Held++
		return
	}
	a.q.Sent = append(a.q.Sent, now)
	m := a.message(al, more)
	if a.q.Held > 0 {
		m.Body += fmt.Sprintf("\n%d alarms before this one were not mailed: there were too many. They are in the files.\n", a.q.Held)
		a.q.Held = 0
	}
	if len(a.q.Sent) == a.aDay {
		m.Body += "\nThis is the last mail of these 24 hours. What comes now is only in the files.\n"
	}
	a.q.Queue = append(a.q.Queue, m)
}

func (a *alarms) message(al Alarm, more int) Message {
	what := al.Kind
	if al.Stream != "" {
		what = al.Stream + ": " + what
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", al.Text)
	fmt.Fprintf(&b, "receiver  %s\nstream    %s\nkind      %s\nat        %s (this receiver's clock)\n", a.name, al.Stream, al.Kind, al.At.Format(time.RFC3339))
	if al.Head.N > 0 {
		fmt.Fprintf(&b, "line      %d of life %s\nhash      %s\n", al.Head.N, al.Head.Life, al.Head.Hash)
	}
	if more > 0 {
		fmt.Fprintf(&b, "\nand %d more of this kind since the last mail; this is the newest.\n", more-1)
	}
	b.WriteString("\nThe files are on the receiver: alarms/ has every alarm, `audit-receiver verify` judges the lines.\n")
	return Message{Subject: "audit stream, " + a.name + ": " + what, Body: b.String()}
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

// deliver sends what waits, the oldest first, and stops at the first that does
// not go. It also makes the mail for alarms that came again.
func (a *alarms) deliver() error {
	a.mu.Lock()
	now := a.now()
	changed := false
	for key, m := range a.q.Keys {
		if now.Sub(m.At).Abs() < a.again {
			continue
		}
		if m.Count > 0 {
			a.queue(m.Last, m.Count)
			a.q.Keys[key] = &mailed{At: now}
		} else {
			delete(a.q.Keys, key)
		}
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
		if len(a.q.Queue) == 0 {
			a.mu.Unlock()
			return nil
		}
		m := a.q.Queue[0]
		a.mu.Unlock()
		if err := a.send(m); err != nil {
			return err
		}
		a.mu.Lock()
		a.q.Queue = a.q.Queue[1:]
		a.save()
		a.mu.Unlock()
		a.log("mailed: " + m.Subject)
	}
}
