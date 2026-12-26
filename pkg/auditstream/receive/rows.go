// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"unheaded/pkg/audit/chain"
	"unheaded/pkg/auditstream"
)

// rows is the end of the Well's own chain of audit_events, whose rows travel
// inside lines of the stream.
type rows struct {
	Seq  int64  `json:"seq"`
	Hash string `json:"hash"`
}

// take checks the row in l, if there is one. again says that the line was
// numbered a second time, so that its row may be an old one.
func (r *rows) take(l *auditstream.Line, again bool, say func(string)) {
	if o := l.Own(); o != nil && o.Kind == auditstream.KindLost && o.Source == auditstream.SourceAuditEvents {
		*r = rows{} // the Well was put back from a copy; the sender said so
		say("the sender says the Well's audit_events is not the table it read before; its rows come anew")
		return
	}
	if l.Source != auditstream.SourceAuditEvents {
		return
	}
	var w auditstream.Withheld
	if json.Unmarshal(l.Data, &w) == nil && w.Withheld != "" {
		// One spelling: a key twice, or one of a row beside it, is read by one
		// reader so and by the next otherwise.
		if b, err := auditstream.Marshal(w); err != nil || !bytes.Equal(b, l.Data) {
			say(fmt.Sprintf("a line that stands for row %d of audit_events: %s", w.Seq, chain.Unreadable))
		}
		if r.Seq > 0 && !again && (w.Seq != r.Seq+1 || w.Previous != r.Hash) {
			say(fmt.Sprintf("row %d of audit_events does not follow row %d", w.Seq, r.Seq))
		}
		if w.Seq > r.Seq {
			*r = rows{w.Seq, w.Hash}
		}
		return
	}
	var row chain.Row
	if err := json.Unmarshal(l.Data, &row); err != nil || row.Seq == nil || row.ChainHash == nil {
		say("a line that says it is a row of audit_events and is none")
		return
	}
	// What was checked before it. A row that was numbered again is older than
	// that, and the first one follows rows from before the chain had places,
	// which are not sent: of those only what they hold can be judged.
	after := &chain.Anchor{Seq: r.Seq, Hash: r.Hash}
	alone := again && *row.Seq <= r.Seq || r.Seq == 0
	if alone {
		after = &chain.Anchor{Seq: *row.Seq - 1, Hash: row.PreviousHash}
	}
	// Verify reads the line itself, strictly: a key twice, a key no row has or
	// half a surrogate is a break, however json.Unmarshal took it above.
	rep, err := chain.Verify(context.Background(), chain.Events{Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(l.Data)), nil }}, chain.Options{After: after})
	if err != nil {
		say(fmt.Sprintf("row %d of audit_events cannot be judged", *row.Seq))
	} else {
		for _, f := range rep.Findings {
			if alone && *row.Seq == 1 && f.Kind != chain.Changed && f.Kind != chain.Unreadable && f.Kind != chain.Version {
				continue // it follows the last row without a place
			}
			// The kind and the place, not the finding's own words: they quote the row.
			say(fmt.Sprintf("row %d of audit_events, after row %d: %s", *row.Seq, after.Seq, f.Kind))
			break
		}
	}
	if *row.Seq > r.Seq || !again {
		*r = rows{*row.Seq, *row.ChainHash}
	}
}
