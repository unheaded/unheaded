// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"unheaded/pkg/database"
	"unheaded/pkg/identity"
)

// The host commands for federated users (S-FEDERATE Step 90). They speak to
// the Well as identity_svc (IDENTITY_WELL_PASSWORD), the issuer's own role.

const fedUsage = "usage: unheaded-auth fed user add <provider> <subject> [--roles r,r] [--display name] [--email addr] | " +
	"list [<provider>] | disable|enable <name> | roles <name> <r,r|none> | enrol-code <name> [--state-dir dir]"

// openFedStore opens the identity store; a variable so tests use memory.
var openFedStore = func() (identity.Store, func(), error) {
	dcfg := database.IdentityConfig()
	if dcfg.Password == "" {
		return nil, nil, errors.New("IDENTITY_WELL_PASSWORD is unset: credentials are not stored in this repo")
	}
	if err := database.CheckVerifiedTLS(dcfg, false); err != nil {
		return nil, nil, err
	}
	db, err := sql.Open("postgres", dcfg.DSN())
	if err != nil {
		return nil, nil, err
	}
	db.SetMaxOpenConns(1)
	return identity.NewWellStore(db), func() { _ = db.Close() }, nil
}

func runFed(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 || args[0] != "user" {
		fmt.Fprintln(stderr, fedUsage)
		return 2
	}
	sub, rest := args[1], args[2:]
	fs := flag.NewFlagSet("unheaded-auth fed user "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	roles := fs.String("roles", "", "comma-separated roles: admin, operator, viewer, observer, guest")
	display := fs.String("display", "", "display name (display only)")
	email := fs.String("email", "", "e-mail (display only, never a key)")
	stateDir := fs.String("state-dir", defaultStateDir, "the issuer's state directory (AUTH_STATE_DIR): enrolment codes")
	pos, err := parseInterspersed(fs, rest)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	want := map[string]int{"add": 2, "list": -1, "disable": 1, "enable": 1, "roles": 2, "enrol-code": 1}
	n, ok := want[sub]
	if !ok || (n >= 0 && len(pos) != n) || (n < 0 && len(pos) > 1) {
		fmt.Fprintln(stderr, fedUsage)
		return 2
	}
	store, closeStore, err := openFedStore()
	if err != nil {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		return 1
	}
	defer closeStore()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	fail := func(err error) int {
		fmt.Fprintf(stderr, "unheaded-auth: %v\n", err)
		if errors.Is(err, identity.ErrInvalid) || errors.Is(err, identity.ErrExists) || errors.Is(err, identity.ErrNotFound) {
			return 2
		}
		return 1
	}
	byName := func(name string) (identity.User, bool) {
		if !isFederatedName(name) {
			fmt.Fprintf(stderr, "unheaded-auth: %q is not a federated name (<provider>:<subject>); local users are `unheaded-auth user`\n", name)
			return identity.User{}, false
		}
		u, err := store.ByName(ctx, name)
		if err != nil {
			fail(err)
			return identity.User{}, false
		}
		return u, true
	}
	event := func(u identity.User, kind, reason string) {
		if err := store.AppendEvent(ctx, identity.Event{Provider: u.Provider, Subject: u.Subject, Kind: kind, Reason: reason, Source: "host"}); err != nil {
			fmt.Fprintf(stderr, "unheaded-auth: the event was not recorded: %v\n", err)
		}
	}

	switch sub {
	case "add":
		if slices.Contains(reservedProviderIDs, pos[0]) {
			return fail(fmt.Errorf("%w: provider id %q is reserved", identity.ErrInvalid, pos[0]))
		}
		rs := splitList(*roles)
		u, err := store.Create(ctx, identity.NewUser{Provider: pos[0], Subject: pos[1], DisplayName: *display, Email: *email, Roles: rs}, "host command", "host")
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "added %s (%s)\n", u.Name, strings.Join(u.Roles, ","))
	case "list":
		p := ""
		if len(pos) == 1 {
			p = pos[0]
		}
		l, err := store.List(ctx, p)
		if err != nil {
			return fail(err)
		}
		tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tSTATUS\tROLES\tKEYS\tLAST LOGIN\tDISPLAY")
		for _, u := range l {
			last := "never"
			if !u.LastLoginAt.IsZero() {
				last = u.LastLoginAt.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", u.Name, u.Status, strings.Join(u.Roles, ","), len(u.Keys), last, u.DisplayName)
		}
		_ = tw.Flush()
	case "disable", "enable":
		u, ok := byName(pos[0])
		if !ok {
			return 2
		}
		var err error
		if sub == "disable" {
			err = store.Disable(ctx, u.ID, time.Now())
		} else {
			err = store.Enable(ctx, u.ID)
		}
		if err != nil {
			return fail(err)
		}
		event(u, map[string]string{"disable": identity.EventDisabled, "enable": identity.EventEnabled}[sub], "host command")
		fmt.Fprintf(stdout, "%sd %s; tokens already issued end within 15 minutes\n", sub, u.Name)
	case "roles":
		u, ok := byName(pos[0])
		if !ok {
			return 2
		}
		rs := splitList(pos[1])
		if pos[1] == "none" {
			rs = nil
		}
		if err := store.SetRoles(ctx, u.ID, rs); err != nil {
			return fail(err)
		}
		event(u, identity.EventRole, "host command: "+strings.Join(rs, ","))
		fmt.Fprintf(stdout, "%s now holds %s\n", u.Name, strings.Join(rs, ","))
	case "enrol-code":
		u, ok := byName(pos[0])
		if !ok {
			return 2
		}
		return writeEnrolCode(*stateDir, u.Name, stdout, stderr)
	}
	return 0
}
