// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"unheaded/pkg/compliance/crosswalk"
	"unheaded/pkg/compliance/crosswalk/collect"
	"unheaded/pkg/compliance/remediation"
	"unheaded/pkg/compliance/well"
	"unheaded/pkg/database"
)

// collectJournals gathers host-journal evidence (ADR-099 phase 5): what
// each host's profile wants comes from The Well when it answers, else the
// repo YAML (said on stderr). When WELL_OPS_USER/WELL_OPS_PASSWORD name a
// writer, each journal read is also ingested into The Well, which refuses
// a rewritten or truncated one; that refusal is printed and fails the
// host's record (ingestJournals).
func collectJournals(ctx context.Context, repoDir string, sources []crosswalk.Source) ([]crosswalk.Record, error) {
	found := false
	for _, s := range sources {
		found = found || s.Kind == crosswalk.KindHostJournal
	}
	if !found {
		return nil, nil
	}
	store, why, err := well.Open(ctx, repoDir, jobLimit(well.ConfigFromEnv()))
	if err != nil {
		return nil, err
	}
	if why != "" {
		fmt.Fprintln(os.Stderr, "host-journal: profiles from the repo YAML, not The Well:", why)
	}
	ps, err := store.Profiles(ctx)
	if err != nil {
		return nil, err
	}
	bs, err := store.Bindings(ctx)
	if err != nil {
		return nil, err
	}
	h := &collect.HostJournal{Wanted: map[string][]string{}, SHA256: map[string]string{}}
	for _, b := range bs {
		h.Wanted[b.Host] = ps.Resolve(b.Profile)
	}
	for _, f := range store.Model().Fixes {
		if h.SHA256[f.ID], err = f.SHA256(); err != nil {
			return nil, err
		}
	}
	recs, err := h.Collect(ctx, sources)
	if err != nil {
		return nil, err
	}
	if os.Getenv("WELL_OPS_PASSWORD") != "" && len(h.Journals) > 0 {
		db, err := database.Connect(ctx, jobLimit(well.OpsConfigFromEnv()))
		if err != nil {
			fmt.Fprintln(os.Stderr, "host-journal: not ingested into The Well:", err)
			return recs, nil
		}
		defer db.Close()
		ingestJournals(ctx, well.NewOpsStore(db), h.Journals, recs)
	}
	return recs, nil
}

type journalIngester interface {
	IngestJournal(ctx context.Context, host string, entries []remediation.JournalEntry) (int, error)
}

// ingestJournals carries each host's journal to The Well. A journal The Well
// refuses as rewritten or cut short verifies by itself, since whoever can
// write it can chain it anew: that host's record becomes a fail.
func ingestJournals(ctx context.Context, ops journalIngester, journals map[string][]remediation.JournalEntry, recs []crosswalk.Record) {
	for host, entries := range journals {
		n, err := ops.IngestJournal(ctx, host, entries)
		if err != nil {
			fmt.Fprintf(os.Stderr, "host-journal: %s NOT ingested: %v\n", host, err)
			if errors.Is(err, remediation.ErrChainBroken) {
				for i := range recs {
					if h, _, _ := strings.Cut(recs[i].Source.Ref, ":"); recs[i].Source.Kind == crosswalk.KindHostJournal && h == host {
						recs[i].Verdict, recs[i].Detail = crosswalk.VerdictFail, "The Well refuses the journal: "+err.Error()
					}
				}
			}
			continue
		}
		fmt.Fprintf(os.Stderr, "host-journal: %s: %d new entries ingested into The Well\n", host, n)
	}
}
