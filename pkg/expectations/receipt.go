// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
)

// The delivery receipts: one line of JSON for each day's digest the relay
// accepted, the newest last (ADR-116 R4). The mailer writes the file
// (receipts.jsonl beside its state); the warden of its host reads the newest
// day of it, so that a digest that was sent is known on the other host though
// the mailer stopped before it was asked again.
const (
	// ReceiptsKept is how many of the newest receipts the file holds.
	ReceiptsKept = 90
	// MaxReceiptsBytes bounds what is read of the file.
	MaxReceiptsBytes = 64 << 10
)

// Receipt is one accepted digest. It holds no address and no text of a mail.
type Receipt struct {
	Day string `json:"day"` // the digest's day, YYYY-MM-DD as the mailer counts days
	At  int64  `json:"at"`  // when the relay accepted it, Unix seconds
	// CanaryFired and CanarySeen are the delivery canary's: when its rule
	// fired and when it reached the mailer by the route tickets take. 0 when no
	// canary came since the receipt before.
	CanaryFired int64  `json:"canary_fired,omitempty"`
	CanarySeen  int64  `json:"canary_seen,omitempty"`
	MessageID   string `json:"message_id"` // the mail's Message-ID, without its domain
}

var messageIDRe = regexp.MustCompile(`^[0-9a-f]{16,64}$`)

// Validate checks a receipt's own fields.
func (r Receipt) Validate() error {
	var errs []error
	if r.Day == "" || validDigestDay(r.Day) != nil {
		errs = append(errs, errors.New("receipt: day is not a day"))
	}
	if r.At <= 0 || r.At > maxUnix || min(r.CanaryFired, r.CanarySeen) < 0 || max(r.CanaryFired, r.CanarySeen) > maxUnix {
		errs = append(errs, errors.New("receipt: a time is not a time"))
	}
	if !messageIDRe.MatchString(r.MessageID) {
		errs = append(errs, errors.New("receipt: message_id is not a message's id"))
	}
	return errors.Join(errs...)
}

// ParseReceipts returns the receipts of a file, in its order. A line that is
// no receipt (a torn write, another program's) is skipped and counted.
func ParseReceipts(raw []byte) (out []Receipt, skipped int) {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 4096), MaxReceiptsBytes+1)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var r Receipt
		if json.Unmarshal(line, &r) != nil || r.Validate() != nil {
			skipped++
			continue
		}
		out = append(out, r)
	}
	if sc.Err() != nil {
		skipped++
	}
	return out, skipped
}

// EncodeReceipts writes the newest ReceiptsKept receipts, a line each.
func EncodeReceipts(rs []Receipt) ([]byte, error) {
	if n := len(rs); n > ReceiptsKept {
		rs = rs[n-ReceiptsKept:]
	}
	var b bytes.Buffer
	for _, r := range rs {
		if err := r.Validate(); err != nil {
			return nil, err
		}
		raw, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return b.Bytes(), nil
}
