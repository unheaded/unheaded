// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"unheaded/pkg/compliance/crosswalk"
	"unheaded/pkg/compliance/remediation"
)

type fakeIngester map[string]error

func (f fakeIngester) IngestJournal(_ context.Context, host string, _ []remediation.JournalEntry) (int, error) {
	return 0, f[host]
}

// A rewritten journal chains by itself, so the record passed while The Well
// refused the file. A Well that is down says nothing about the journal.
func TestIngestJournals_ARefusedJournalFailsItsHost(t *testing.T) {
	rec := func(kind, ref string) crosswalk.Record {
		return crosswalk.Record{Source: crosswalk.Source{Kind: kind, Ref: ref}, Verdict: crosswalk.VerdictPass}
	}
	recs := []crosswalk.Record{rec(crosswalk.KindHostJournal, "west:applied"), rec(crosswalk.KindHostJournal, "east:applied"), rec(crosswalk.KindHostProbe, "west:x")}
	ingestJournals(context.Background(), fakeIngester{
		"west": fmt.Errorf("%w: rewritten", remediation.ErrChainBroken),
		"east": errors.New("connection reset"),
	}, map[string][]remediation.JournalEntry{"west": {}, "east": {}}, recs)
	for i, want := range []crosswalk.Verdict{crosswalk.VerdictFail, crosswalk.VerdictPass, crosswalk.VerdictPass} {
		if recs[i].Verdict != want {
			t.Errorf("%s: %s, want %s", recs[i].Source.Key(), recs[i].Verdict, want)
		}
	}
}
