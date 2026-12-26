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
	var after *chain.Anchor
	switch {
	case again && *row.Seq <= r.Seq, r.Seq == 0 && *row.Seq == 1:
		after = nil // only its own hash can be judged
	case r.Seq == 0:
		after = &chain.Anchor{Seq: *row.Seq - 1, Hash: row.PreviousHash}
	default:
		after = &chain.Anchor{Seq: r.Seq, Hash: r.Hash}
	}
	if after == nil {
		if h, err := row.ComputeV2(); err != nil || h != *row.ChainHash {
			say(fmt.Sprintf("row %d of audit_events: changed", *row.Seq))
		}
	} else {
		rep, err := chain.Verify(context.Background(), chain.Events{Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(l.Data)), nil }}, chain.Options{After: after})
		switch {
		case err != nil:
			say(fmt.Sprintf("row %d of audit_events cannot be judged", *row.Seq))
		case !rep.Whole():
			// The kind and the place, not the finding's own words: they quote the row.
			say(fmt.Sprintf("row %d of audit_events, after row %d: %s", *row.Seq, after.Seq, rep.Findings[0].Kind))
		}
	}
	if *row.Seq > r.Seq || !again {
		*r = rows{*row.Seq, *row.ChainHash}
	}
}
