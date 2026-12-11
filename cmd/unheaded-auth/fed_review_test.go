// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/identity"
	"unheaded/pkg/oidcrp/fakeidp"
)

// The independent review of S-FEDERATE (federate-review.md): a test per
// finding fixed.

// F4: a federated admin needs the security key whatever AUTH_MFA_ROLES
// says: ADR-158, "admin never by a mapping alone".
func TestReviewF4FederatedAdminAlwaysNeedsTheKey(t *testing.T) {
	for _, roles := range [][]string{{"none"}, {"operator"}} {
		r := newFedRigWithConfig(t, map[string]string{"fake": tenantPolicy + "    roles:\n      g-admins: admin\n"},
			func(c *issuerConfig) { c.MFARoles = roles }, "fake")
		_, tok := r.signIn(t, fakeidp.Person{Sub: "a1", Tid: "tenant-1", Groups: []string{"g-admins"}})
		if tok == nil || strings.Contains(tok["roles"], "admin") || tok["mfa"] != "enrol" {
			t.Fatalf("AUTH_MFA_ROLES=%v, a mapped admin without a key: %v", roles, tok)
		}
		// With a key: the key step, then admin.
		u, _ := r.mem.Lookup(context.Background(), "fake", "a1")
		if err := r.mem.AddKey(context.Background(), u.ID, identity.Key{CredID: r.k1.CredID, COSEKey: r.k1.COSEKey(), Alg: r.k1.Alg, Name: "k1"}); err != nil {
			t.Fatal(err)
		}
		r.idps["fake"].As(fakeidp.Person{Sub: "a1", Tid: "tenant-1", Groups: []string{"g-admins"}})
		c, _, q := r.begin(t, "fake")
		if pg := r.callback(t, c, "fake", q); pg.status != 200 || !strings.Contains(pg.body, `id="keystep"`) {
			t.Fatalf("AUTH_MFA_ROLES=%v, a mapped admin with a key = %d, want the key step", roles, pg.status)
		}
	}
	// A local admin with AUTH_MFA_ROLES=none still logs in without a key:
	// the lockout recovery of wiki/Security-Keys.md is unchanged.
	r := newCodeRig(t, func(c *issuerConfig) { c.MFARoles = []string{"none"} })
	if st, out := r.first(t, "boss"); st != 200 || out["access_token"] == nil {
		t.Fatalf("a local admin with AUTH_MFA_ROLES=none = %d %v", st, out)
	}
}

// F3: the cache follows this process's own writes: a person disabled here
// is not served as active from the cache when the Well stops answering.
func TestReviewF3CacheFollowsDisable(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	c := r.do(t, "POST", "/Users", r.token, userBody("c1", "c1@acme.example"))
	id := c.body["id"].(string)
	r.idps["fake"].As(fakeidp.Person{Sub: "c1"})
	if _, tok := r.signIn(t, fakeidp.Person{Sub: "c1"}); tok == nil {
		t.Fatal("first login")
	}
	if d := r.do(t, "DELETE", "/Users/"+id, r.token, ""); d.status != 204 {
		t.Fatalf("delete = %d", d.status)
	}
	r.down.down = true
	if pg, tok := r.signIn(t, fakeidp.Person{Sub: "c1"}); tok != nil || pg.status == http.StatusSeeOther {
		t.Fatalf("a disabled person with the Well down got %v (%d)", tok, pg.status)
	}
}

// F2: strangers without a token cannot use up a provider's SCIM budget,
// and leave no event rows behind.
func TestReviewF2StrangersDoNotStarveSCIM(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	c := r.do(t, "POST", "/Users", r.token, userBody("s1", "s1@acme.example"))
	id := c.body["id"].(string)
	before := len(r.mem.Events())
	h := r.iss.Handler()
	for i := 0; i < 30; i++ {
		req := httptest.NewRequest("GET", "/scim/v2/fake/Users", nil)
		req.RemoteAddr = "198.51.100." + strconv.Itoa(i%3+1) + ":4444"
		req.Header.Set("Authorization", "Bearer nope")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	if n := len(r.mem.Events()) - before; n != 0 {
		t.Fatalf("%d event rows from strangers", n)
	}
	if d := r.doNow(t, "DELETE", "/Users/"+id, r.token, ""); d.status != http.StatusNoContent {
		t.Fatalf("the provider's own DELETE after a stranger's flood = %d", d.status)
	}
}

// F1: one source cannot evict everyone else's sign-in: the open requests
// are capped per source, and a full table refuses new ones instead of
// dropping old ones.
func TestReviewF1AuthorizeFloodSparesOthers(t *testing.T) {
	r := newCodeRig(t, nil)
	h := r.iss.Handler()
	// The victim opens a sign-in first.
	c := codeBrowser(t)
	p := newPKCE(t)
	req, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "victim", p))
	// The attacker, from another address, floods /authorize.
	q := authzQuery("dashboard-backend", dashCB, "s", newPKCE(t)).Encode()
	refused := 0
	for i := 0; i < 500; i++ {
		rq := httptest.NewRequest("GET", "/authorize?"+q, nil)
		rq.RemoteAddr = "203.0.113.9:5555"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, rq)
		if rec.Code != http.StatusOK {
			refused++
		}
	}
	if refused == 0 {
		t.Fatal("500 /authorize from one source: none refused")
	}
	codeFrom(t, r.password(t, c, req, csrf, "dev", mfaPassword), dashCB, "victim")
}

// F1, the provider button: starts are capped per authorization request.
func TestReviewF1FedStartsCappedPerRequest(t *testing.T) {
	r := newFedRig(t)
	c := codeBrowser(t)
	pg := get(t, c, r.ts.URL+"/authorize?"+authzQuery("dashboard-backend", dashCB, "s", newPKCE(t)).Encode())
	req, csrf := hidden(t, pg.body)
	ok := 0
	for i := 0; i < 20; i++ {
		st := postFormWith(t, c, r.ts.URL+"/federation/fake/start", "", url.Values{"req": {req}, "csrf": {csrf}})
		if st.status == http.StatusSeeOther {
			ok++
		}
	}
	if ok == 0 || ok > maxStartsPerRequest {
		t.Fatalf("%d starts went through for one request, want 1 to %d", ok, maxStartsPerRequest)
	}
}

// F5: a provider in public or OAuth-only mode bounds the roles at every
// login, and the token's assurance follows the provider's kind.
func TestReviewF5PublicBoundAtLogin(t *testing.T) {
	r, _ := newPublicRig(t, publicTop, oauthPolicy)
	r.idps["fake"].Set(fakeidp.Switches{OAuthOnly: true, UserShape: "github"})
	r.add(t, "fake", "777", "operator") // an older, non-public account under the id
	_, tok := r.signIn(t, fakeidp.Person{Sub: "777"})
	if tok == nil || tok["roles"] != "" || tok["assurance"] != "oauth" {
		t.Fatalf("an operator account through an OAuth-only provider: %v", tok)
	}
}

var _ = time.Second
