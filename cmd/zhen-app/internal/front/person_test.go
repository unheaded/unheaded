// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package front

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/pkg/bff"
)

// request is one off the socket, from the front or from somebody else, with
// name, value pairs as its headers.
func request(fromFront bool, header ...string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/stats", nil)
	for i := 0; i < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	return r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7", Front: fromFront}))
}

func fronted(user, roles, token string) []string {
	return []string{HeaderUser, user, HeaderRoles, roles, HeaderAct, token}
}

// TestTheHeadersAreTheFrontsNames pins the wire: the names are pkg/bff's,
// whatever it calls its constants.
func TestTheHeadersAreTheFrontsNames(t *testing.T) {
	ours := []string{HeaderUser, HeaderRoles, HeaderAct}
	if want := []string{"X-Unheaded-User", "X-Unheaded-Roles", "X-Unheaded-Act-Token"}; !slices.Equal(ours, want) {
		t.Errorf("headers %q, want %q", ours, want)
	}
	for _, h := range ours {
		if !slices.Contains(bff.ForwardedHeaders(), h) {
			t.Errorf("pkg/bff forwards no %s, only %q", h, bff.ForwardedHeaders())
		}
	}
}

func TestTheFrontsPersonReadsAsTheFrontWroteIt(t *testing.T) {
	who, ok := Person(request(true, fronted("d%C3%A9v%252F%2Cx@example.org", "admin,operator", "front.act.token")...))
	if !ok || who.Subject() != "dév%2F,x@example.org" || !slices.Equal(who.Roles(), []string{"admin", "operator"}) || !who.CanWrite() {
		t.Fatalf("%v, %v", who, ok)
	}
	// The roles are a copy: a handler cannot give the person another.
	who.Roles()[0] = "observer"
	if !slices.Equal(who.Roles(), []string{"admin", "operator"}) {
		t.Errorf("roles %q", who.Roles())
	}
	who, ok = Person(request(true, HeaderUser, "stevie", HeaderAct, "a.b.c"))
	if !ok || len(who.Roles()) != 0 || who.CanWrite() {
		t.Errorf("no roles header: %v, %v", who, ok)
	}
}

func TestThePersonIsHeldToTheirRoles(t *testing.T) {
	for roles, want := range map[string]bool{
		"operator": true, "admin": true, "viewer,operator": true,
		"": false, "viewer": false, "observer": false, "service": false, ",": false, "Operator": false, "operators": false, " operator": false,
	} {
		who, ok := Person(request(true, fronted("stevie", roles, "a.b.c")...))
		if !ok || who.CanWrite() != want {
			t.Errorf("roles %q: %v, can write %v, want %v", roles, ok, ok && who.CanWrite(), want)
		}
	}
}

func TestTheSameHeadersFromAnyoneButTheFrontNameNobody(t *testing.T) {
	headers := fronted("stevie", "admin", "front.act.token")
	if who, ok := Person(request(false, headers...)); ok || who != nil {
		t.Errorf("a peer that is not the front named %v", who)
	}
	// Nor does a request that came off no socket at all.
	r := request(true, headers...)
	if who, ok := Person(r.WithContext(context.Background())); ok || who != nil {
		t.Errorf("a request off no socket named %v", who)
	}
}

func TestHalfAPersonIsNobody(t *testing.T) {
	for name, header := range map[string][]string{
		"no headers":                    nil,
		"a name the front did not sign": {HeaderUser, "stevie", HeaderRoles, "operator"},
		"a token for nobody":            {HeaderAct, "a.b.c", HeaderRoles, "operator"},
		"roles alone":                   {HeaderRoles, "admin"},
		"an empty name":                 fronted("", "operator", "a.b.c"),
		"an empty token":                fronted("stevie", "operator", ""),
		"a blank token":                 fronted("stevie", "operator", "  "),
		"a space in the name":           fronted("ste vie", "operator", "a.b.c"),
		"an escaped space":              fronted("st%20evie", "operator", "a.b.c"),
		"an escaped newline":            fronted("st%0Aevie", "operator", "a.b.c"),
		"an escaped no-break space":     fronted("st%C2%A0evie", "operator", "a.b.c"),
		"an escaped NUL":                fronted("stevie%00", "operator", "a.b.c"),
		"not UTF-8":                     fronted("%ff", "operator", "a.b.c"),
		"not UTF-8, as it stands":       fronted("\xff", "operator", "a.b.c"),
		"not an escape":                 fronted("st%zz", "operator", "a.b.c"),
		"two tokens in one":             fronted("stevie", "operator", "two tokens"),
		"two names":                     append(fronted("stevie", "operator", "a.b.c"), HeaderUser, "root"),
		"two tokens":                    append(fronted("stevie", "operator", "a.b.c"), HeaderAct, "d.e.f"),
		"two lists of roles":            append(fronted("stevie", "viewer", "a.b.c"), HeaderRoles, "admin"),
	} {
		if who, ok := Person(request(true, header...)); ok || who != nil {
			t.Errorf("%s: %v", name, who)
		}
	}
}

// ── a call into zhen-agentd ─────────────────────────────────────────────

func call(t *testing.T, url string) *http.Request {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestACallCarriesThePersonsTokenAndNothingElse(t *testing.T) {
	who, _ := Person(request(true, fronted("stevie", "operator", "front.act.token")...))
	for _, url := range []string{"http://127.0.0.1:20111/x", "http://localhost:20111/x", "http://[::1]:20111/x", "https://agentd.test/x"} {
		out := call(t, url)
		out.Header.Set("Authorization", "Bearer somebody-elses")
		if err := who.Authorize(out); err != nil {
			t.Fatal(err)
		}
		if len(out.Header) != 1 || !slices.Equal(out.Header.Values("Authorization"), []string{"Bearer front.act.token"}) {
			t.Errorf("%s: headers %v", url, out.Header)
		}
	}
}

func TestATokenIsNeverSentInTheClearOffThisHost(t *testing.T) {
	who, _ := Person(request(true, fronted("stevie", "operator", "canary-5521")...))
	for _, url := range []string{"http://10.0.0.9:20111/x", "http://agentd.test/x", "http://localhost.evil.test/x", "ftp://127.0.0.1/x", "/x"} {
		out := call(t, url)
		err := who.Authorize(out)
		if err == nil || out.Header.Get("Authorization") != "" {
			t.Errorf("%s: %v, headers %v", url, err, out.Header)
		} else if strings.Contains(err.Error(), "canary") {
			t.Errorf("%s: the error holds the token: %v", url, err)
		}
	}
}

func TestTheTokenDoesNotOutliveTheRequest(t *testing.T) {
	r := request(true, fronted("stevie", "operator", "front.act.token")...)
	ctx, done := context.WithCancel(r.Context())
	who, _ := Person(r.WithContext(ctx))
	if err := who.Authorize(call(t, "http://127.0.0.1/x")); err != nil {
		t.Fatal(err)
	}
	done() // as net/http does when the handler returns
	out := call(t, "http://127.0.0.1/x")
	if err := who.Authorize(out); err == nil || out.Header.Get("Authorization") != "" {
		t.Errorf("after the request: %v, headers %v", err, out.Header)
	}
}

func TestAPersonPrintedShowsNoToken(t *testing.T) {
	who, _ := Person(request(true, fronted("stevie", "operator", "canary-5521")...))
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if got := fmt.Sprintf(verb, who); strings.Contains(got, "canary") || !strings.Contains(got, "stevie") {
			t.Errorf("%s: %s", verb, got)
		}
	}
}
