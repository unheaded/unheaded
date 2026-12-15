// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/identity"
	"unheaded/pkg/metrics"
)

// S-FEDERATE Steps 122, 130 and 131: SCIM 2.0 per provider.

const scimTestPolicy = `    roles:
      g-ops: operator
      g-admins: admin
    scim:
      enabled: true
      max_disables_per_hour: 2
`

type revokeCall struct{ subject, by string }

type fakeRevoker struct {
	mu    sync.Mutex
	calls []revokeCall
}

func (f *fakeRevoker) RevokeSubject(_ context.Context, subject, by string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, revokeCall{subject, by})
	return 1, nil
}

type scimRig struct {
	*fedRig
	token string
	rev   *fakeRevoker
}

func newSCIMRig(t *testing.T, policy string) *scimRig {
	t.Helper()
	rev := &fakeRevoker{}
	r := newFedRigWithConfig(t, map[string]string{"fake": policy}, func(c *issuerConfig) { c.Revoker = rev }, "fake")
	tok := "scim-token-for-tests-0123456789abcdef0123456789"
	sum := sha256.Sum256([]byte(tok))
	if err := r.mem.SetSCIMToken(context.Background(), "fake", sum[:], time.Now()); err != nil {
		t.Fatal(err)
	}
	return &scimRig{fedRig: r, token: tok, rev: rev}
}

type scimReply struct {
	status int
	header http.Header
	body   map[string]any
	raw    string
}

func (r *scimRig) do(t *testing.T, method, path, token, body string) scimReply {
	t.Helper()
	r.clock.Add(200 * time.Millisecond) // five a second: under the limit
	return r.doNow(t, method, path, token, body)
}

func (r *scimRig) doNow(t *testing.T, method, path, token, body string) scimReply {
	t.Helper()
	req, _ := http.NewRequest(method, r.ts.URL+"/scim/v2/fake"+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/scim+json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return scimReply{resp.StatusCode, resp.Header, out, string(raw)}
}

func userBody(ext, userName string) string {
	return `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"` + ext + `","userName":"` + userName +
		`","displayName":"Person ` + ext + `","active":true,"emails":[{"value":"` + userName + `","primary":true}]}`
}

func TestSCIMDiscovery(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	sp := r.do(t, "GET", "/ServiceProviderConfig", r.token, "")
	if sp.status != 200 {
		t.Fatalf("ServiceProviderConfig = %d", sp.status)
	}
	for k, want := range map[string]bool{"patch": true, "bulk": false, "filter": true, "changePassword": false, "sort": false, "etag": false} {
		m, _ := sp.body[k].(map[string]any)
		if m["supported"] != want {
			t.Errorf("%s supported = %v, want %v", k, m["supported"], want)
		}
	}
	if sc := r.do(t, "GET", "/Schemas", r.token, ""); sc.status != 200 || !strings.Contains(sc.raw, "urn:ietf:params:scim:schemas:core:2.0:User") {
		t.Fatalf("Schemas = %d", sc.status)
	}
}

func TestSCIMUsers(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	ctx := context.Background()
	c := r.do(t, "POST", "/Users", r.token, userBody("00u1", "jo@acme.example"))
	if c.status != http.StatusCreated {
		t.Fatalf("create = %d %s", c.status, c.raw)
	}
	id, _ := c.body["id"].(string)
	if id == "" || c.body["externalId"] != "00u1" || c.body["userName"] != "jo@acme.example" || c.body["active"] != true {
		t.Fatalf("created %v", c.body)
	}
	u, err := r.mem.Lookup(ctx, "fake", "00u1")
	if err != nil || u.UserName != "jo@acme.example" || u.Email != "jo@acme.example" {
		t.Fatalf("stored %+v %v", u, err)
	}
	if again := r.do(t, "POST", "/Users", r.token, userBody("00u1", "other@acme.example")); again.status != http.StatusConflict || again.body["scimType"] != "uniqueness" {
		t.Fatalf("the same person twice = %d %v", again.status, again.body)
	}
	if g := r.do(t, "GET", "/Users/"+id, r.token, ""); g.status != 200 || g.body["id"] != id {
		t.Fatalf("get = %d", g.status)
	}
	l := r.do(t, "GET", `/Users?filter=userName+eq+%22jo%40acme.example%22`, r.token, "")
	if l.status != 200 || l.body["totalResults"] != float64(1) {
		t.Fatalf("filter userName = %d %v", l.status, l.body)
	}
	if l := r.do(t, "GET", `/Users?filter=externalId+eq+%2200u1%22`, r.token, ""); l.body["totalResults"] != float64(1) {
		t.Fatalf("filter externalId: %v", l.body)
	}
	if l := r.do(t, "GET", `/Users?filter=userName+eq+%22x%27+OR+%271%27%3D%271%22`, r.token, ""); l.status != 200 || l.body["totalResults"] != float64(0) {
		t.Fatalf("SQL in a filter value found someone: %v", l.body)
	}
	if l := r.do(t, "GET", `/Users?filter=userName+ne+%22x%22`, r.token, ""); l.status != 400 || l.body["scimType"] != "invalidFilter" {
		t.Fatalf("another operator = %d %v", l.status, l.body)
	}
	for i := 2; i <= 4; i++ {
		r.do(t, "POST", "/Users", r.token, userBody("00u"+strconv.Itoa(i), "p"+strconv.Itoa(i)+"@acme.example"))
	}
	if l := r.do(t, "GET", "/Users?startIndex=2&count=2", r.token, ""); l.body["totalResults"] != float64(4) || l.body["itemsPerPage"] != float64(2) || l.body["startIndex"] != float64(2) {
		t.Fatalf("paging: %v", l.body)
	}
	if l := r.do(t, "GET", "/Users?count=1000", r.token, ""); l.status != 200 {
		t.Fatalf("count capped, not refused: %d", l.status)
	}

	// PUT replaces the mutable fields; externalId never changes.
	put := r.do(t, "PUT", "/Users/"+id, r.token, strings.Replace(userBody("00u1", "jo.d@acme.example"), "Person 00u1", "Jo D.", 1))
	if put.status != 200 || put.body["displayName"] != "Jo D." || put.body["userName"] != "jo.d@acme.example" {
		t.Fatalf("put = %d %v", put.status, put.body)
	}
	if put := r.do(t, "PUT", "/Users/"+id, r.token, userBody("other", "jo.d@acme.example")); put.status != 400 || put.body["scimType"] != "mutability" {
		t.Fatalf("a new externalId = %d %v", put.status, put.body)
	}

	// active:false disables, revokes, keeps the events; active:true enables.
	p := r.do(t, "PATCH", "/Users/"+id, r.token, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"active":false}}]}`)
	if p.status != 200 || p.body["active"] != false {
		t.Fatalf("patch active false = %d %v", p.status, p.body)
	}
	if u, _ := r.mem.Lookup(ctx, "fake", "00u1"); u.Status != identity.StatusDisabled {
		t.Fatal("not disabled")
	}
	if len(r.rev.calls) != 1 || r.rev.calls[0] != (revokeCall{"fake:00u1", "scim:fake"}) {
		t.Fatalf("revoke calls %v", r.rev.calls)
	}
	if p := r.do(t, "PATCH", "/Users/"+id, r.token, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":true}]}`); p.status != 200 || p.body["active"] != true {
		t.Fatalf("patch active true = %d", p.status)
	}
	// DELETE disables, never erases.
	if d := r.do(t, "DELETE", "/Users/"+id, r.token, ""); d.status != http.StatusNoContent {
		t.Fatalf("delete = %d", d.status)
	}
	if u, err := r.mem.Lookup(ctx, "fake", "00u1"); err != nil || u.Status != identity.StatusDisabled {
		t.Fatalf("after delete: %+v %v", u, err)
	}
	if len(r.rev.calls) != 2 {
		t.Fatalf("revoke calls %v", r.rev.calls)
	}
}

// authentikUser is the body Authentik 2026.11 sends for a person (its
// default SCIM mapping, read from the provider during S-FEDERATE Phase 11
// on 2026-12-14): null photos and locale, a name object, one e-mail.
func authentikUser(ext, userName string, active bool) string {
	return `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"` + ext + `","userName":"` + userName +
		`","name":{"formatted":"Fay Test","givenName":"Fay","familyName":"Test"},"displayName":"Fay Test","photos":null,"locale":null,"active":` +
		strconv.FormatBool(active) + `,"emails":[{"value":"` + userName + `@authentik-test.invalid","type":"other","primary":true}]}`
}

// Found live against Authentik (S-FEDERATE Step 201): a person made at
// first login has no externalId, so the provider's PUT, which names them by
// the subject its tokens carry, was refused as a changed externalId and
// active:false never disabled them. Such a person is adopted, once, and
// only under their own subject.
func TestSCIMAdoptsAFirstLoginPerson(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	ctx := context.Background()
	fay := r.add(t, "fake", "sub-fay", "operator")
	id := strconv.FormatInt(fay.ID, 10)

	// Another value than their subject is still a changed externalId.
	if put := r.do(t, "PUT", "/Users/"+id, r.token, authentikUser("someone-else", "fay", true)); put.status != 400 || put.body["scimType"] != "mutability" {
		t.Fatalf("a first-login person under another externalId = %d %v", put.status, put.body)
	}
	if u, _ := r.mem.ByID(ctx, fay.ID); u.ExternalID != "" {
		t.Fatalf("externalId set by a refused PUT: %q", u.ExternalID)
	}

	// The removal Authentik sent: PUT with their subject and active:false.
	put := r.do(t, "PUT", "/Users/"+id, r.token, authentikUser("sub-fay", "fay", false))
	if put.status != 200 || put.body["active"] != false || put.body["externalId"] != "sub-fay" || put.body["userName"] != "fay" {
		t.Fatalf("removal of a first-login person = %d %s", put.status, put.raw)
	}
	u, _ := r.mem.ByID(ctx, fay.ID)
	if u.Status != identity.StatusDisabled || u.ExternalID != "sub-fay" || strings.Join(u.Roles, ",") != "operator" {
		t.Fatalf("after the removal: %+v", u)
	}
	if len(r.rev.calls) != 1 || r.rev.calls[0] != (revokeCall{"fake:sub-fay", "scim:fake"}) {
		t.Fatalf("revoke calls %v", r.rev.calls)
	}
	// Once adopted, externalId never changes.
	if put := r.do(t, "PUT", "/Users/"+id, r.token, authentikUser("another", "fay", true)); put.status != 400 {
		t.Fatalf("a second externalId = %d", put.status)
	}

	// A provider that creates before it looks: POST for a first-login
	// person answers with that person, spends no cap and enables no one.
	gus := r.add(t, "fake", "sub-gus")
	if err := r.mem.Disable(ctx, gus.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	before, _ := r.mem.CountUsers(ctx, "fake")
	c := r.do(t, "POST", "/Users", r.token, authentikUser("sub-gus", "gus", true))
	if c.status != http.StatusCreated || c.body["id"] != strconv.FormatInt(gus.ID, 10) || c.body["externalId"] != "sub-gus" || c.body["active"] != false {
		t.Fatalf("POST for a first-login person = %d %s", c.status, c.raw)
	}
	if !strings.HasSuffix(c.header.Get("Location"), "/Users/"+strconv.FormatInt(gus.ID, 10)) {
		t.Fatalf("Location %q", c.header.Get("Location"))
	}
	if after, _ := r.mem.CountUsers(ctx, "fake"); after != before {
		t.Fatalf("users %d -> %d: adoption made someone", before, after)
	}
	if u, _ := r.mem.ByID(ctx, gus.ID); u.Status != identity.StatusDisabled || u.UserName != "gus" {
		t.Fatalf("after adoption by POST: %+v", u)
	}
	// The same POST again is the same person twice.
	if again := r.do(t, "POST", "/Users", r.token, authentikUser("sub-gus", "gus", true)); again.status != http.StatusConflict {
		t.Fatalf("POST for an adopted person = %d", again.status)
	}
	// POST with active:false for a first-login person removes them.
	hal := r.add(t, "fake", "sub-hal")
	if c := r.do(t, "POST", "/Users", r.token, authentikUser("sub-hal", "hal", false)); c.status != http.StatusCreated || c.body["active"] != false {
		t.Fatalf("POST active:false for a first-login person = %d %s", c.status, c.raw)
	}
	if u, _ := r.mem.ByID(ctx, hal.ID); u.Status != identity.StatusDisabled {
		t.Fatal("not disabled by the adopting POST")
	}
	// Another provider's first-login person is nobody here: a new person.
	other := r.add(t, "elsewhere", "sub-ivy")
	c = r.do(t, "POST", "/Users", r.token, authentikUser("sub-ivy", "ivy", true))
	if c.status != http.StatusCreated || c.body["id"] == strconv.FormatInt(other.ID, 10) {
		t.Fatalf("POST naming another provider's subject = %d %v", c.status, c.body["id"])
	}
	if u, _ := r.mem.ByID(ctx, other.ID); u.ExternalID != "" {
		t.Fatal("another provider's person was adopted")
	}
}

func TestSCIMScope(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	ctx := context.Background()
	other := r.add(t, "elsewhere", "x1", "operator")
	if g := r.do(t, "GET", "/Users/"+strconv.FormatInt(other.ID, 10), r.token, ""); g.status != 404 {
		t.Fatalf("another provider's user = %d", g.status)
	}
	if d := r.do(t, "DELETE", "/Users/"+strconv.FormatInt(other.ID, 10), r.token, ""); d.status != 404 {
		t.Fatalf("delete another provider's user = %d", d.status)
	}
	if u, _ := r.mem.Lookup(ctx, "elsewhere", "x1"); u.Status != identity.StatusActive {
		t.Fatal("another provider's user was disabled")
	}
	if l := r.do(t, "GET", "/Users", r.token, ""); l.body["totalResults"] != float64(0) {
		t.Fatalf("list shows other providers' users: %v", l.body)
	}
	// Local users are not there at all.
	if l := r.do(t, "GET", `/Users?filter=userName+eq+%22dev%22`, r.token, ""); l.body["totalResults"] != float64(0) {
		t.Fatalf("a local user: %v", l.body)
	}
	for _, bad := range []string{"/Users/abc", "/Users/-1", "/Users/99999999999999999999"} {
		if g := r.do(t, "GET", bad, r.token, ""); g.status != 404 {
			t.Fatalf("%s = %d", bad, g.status)
		}
	}
}

func TestSCIMAuthentication(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	for name, tok := range map[string]string{"none": "", "wrong": "nope", "almost": r.token + "x", "prefix": r.token[:10]} {
		if g := r.do(t, "GET", "/Users", tok, ""); g.status != 401 {
			t.Fatalf("token %s = %d", name, g.status)
		}
	}
	// Another provider's token reaches only that provider.
	sum := sha256.Sum256([]byte("token-of-fake2"))
	_ = r.mem.SetSCIMToken(context.Background(), "fake2", sum[:], time.Now())
	if g := r.do(t, "GET", "/Users", "token-of-fake2", ""); g.status != 401 {
		t.Fatalf("fake2's token at fake = %d", g.status)
	}
	// A provider without SCIM, or unknown: 404.
	r2 := newSCIMRig(t, "    scim:\n      enabled: false\n")
	if g := r2.do(t, "GET", "/Users", r2.token, ""); g.status != 404 {
		t.Fatalf("scim disabled = %d", g.status)
	}
	req, _ := http.NewRequest("GET", r.ts.URL+"/scim/v2/nobody/Users", nil)
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("unknown provider = %d", resp.StatusCode)
	}
	// allow_from: another source is refused.
	r3 := newSCIMRig(t, "    scim:\n      enabled: true\n      allow_from: [192.0.2.0/24]\n")
	if g := r3.do(t, "GET", "/Users", r3.token, ""); g.status != 403 {
		t.Fatalf("a source outside allow_from = %d", g.status)
	}
}

func TestSCIMLimits(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	big := `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"x","userName":"y","displayName":"` + strings.Repeat("a", 1<<20) + `"}`
	if p := r.do(t, "POST", "/Users", r.token, big); p.status != http.StatusRequestEntityTooLarge {
		t.Fatalf("a body over 1 MiB = %d", p.status)
	}
	got429 := false
	for i := 0; i < 15; i++ {
		if g := r.doNow(t, "GET", "/Users", r.token, ""); g.status == http.StatusTooManyRequests {
			got429 = g.header.Get("Retry-After") != ""
			break
		}
	}
	if !got429 {
		t.Fatal("15 requests in the same second: no 429 with Retry-After")
	}
}

func TestSCIMPause(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	ids := []string{}
	for i := 1; i <= 3; i++ {
		c := r.do(t, "POST", "/Users", r.token, userBody("p"+strconv.Itoa(i), "p"+strconv.Itoa(i)+"@acme.example"))
		ids = append(ids, c.body["id"].(string))
	}
	for _, id := range ids[:2] {
		if d := r.do(t, "DELETE", "/Users/"+id, r.token, ""); d.status != 204 {
			t.Fatalf("delete %s = %d", id, d.status)
		}
	}
	if d := r.do(t, "DELETE", "/Users/"+ids[2], r.token, ""); d.status != http.StatusServiceUnavailable {
		t.Fatalf("the third disable in an hour = %d", d.status)
	}
	if u, _ := r.mem.Lookup(context.Background(), "fake", "p3"); u.Status != identity.StatusActive {
		t.Fatal("the refused disable happened")
	}
	if p := r.do(t, "POST", "/Users", r.token, userBody("p4", "p4@acme.example")); p.status != http.StatusServiceUnavailable {
		t.Fatalf("a write while paused = %d", p.status)
	}
	if g := r.do(t, "GET", "/Users", r.token, ""); g.status != 200 {
		t.Fatalf("a read while paused = %d", g.status)
	}
	// An hour later, still paused: only a person lifts it.
	r.clock.Add(2 * time.Hour)
	if d := r.do(t, "DELETE", "/Users/"+ids[2], r.token, ""); d.status != http.StatusServiceUnavailable {
		t.Fatalf("after an hour, still paused = %d", d.status)
	}
	if code, _, errs := runSCIMCmd(t, r, "resume", "fake"); code != 0 {
		t.Fatalf("resume: %d %s", code, errs)
	}
	if d := r.do(t, "DELETE", "/Users/"+ids[2], r.token, ""); d.status != 204 {
		t.Fatalf("after resume = %d", d.status)
	}
}

func TestSCIMGroups(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	ctx := context.Background()
	c := r.do(t, "POST", "/Users", r.token, userBody("g1", "g1@acme.example"))
	id := c.body["id"].(string)
	l := r.do(t, "GET", "/Groups", r.token, "")
	if l.status != 200 || l.body["totalResults"] != float64(2) {
		t.Fatalf("groups = %d %v", l.status, l.body)
	}
	add := `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"members","value":[{"value":"` + id + `"}]}]}`
	if p := r.do(t, "PATCH", "/Groups/g-ops", r.token, add); p.status != 200 && p.status != 204 {
		t.Fatalf("add to g-ops = %d %s", p.status, p.raw)
	}
	if u, _ := r.mem.Lookup(ctx, "fake", "g1"); strings.Join(u.Roles, ",") != "operator" {
		t.Fatalf("roles after g-ops: %v", u.Roles)
	}
	if p := r.do(t, "PATCH", "/Groups/g-admins", r.token, add); p.status != 200 && p.status != 204 {
		t.Fatalf("add to g-admins = %d", p.status)
	}
	if u, _ := r.mem.Lookup(ctx, "fake", "g1"); strings.Join(u.Roles, ",") != "admin,operator" {
		t.Fatalf("roles after g-admins: %v", u.Roles)
	}
	rm := `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","path":"members[value eq \"` + id + `\"]"}]}`
	if p := r.do(t, "PATCH", "/Groups/g-ops", r.token, rm); p.status != 200 && p.status != 204 {
		t.Fatalf("remove from g-ops = %d", p.status)
	}
	if u, _ := r.mem.Lookup(ctx, "fake", "g1"); strings.Join(u.Roles, ",") != "admin" {
		t.Fatalf("roles after leaving g-ops: %v", u.Roles)
	}
	if p := r.do(t, "PATCH", "/Groups/not-mapped", r.token, add); p.status != 404 {
		t.Fatalf("an unmapped group = %d", p.status)
	}
	other := r.add(t, "elsewhere", "o1")
	addOther := strings.Replace(add, id, strconv.FormatInt(other.ID, 10), 1)
	if p := r.do(t, "PATCH", "/Groups/g-admins", r.token, addOther); p.status != 404 {
		t.Fatalf("another provider's user into a group = %d", p.status)
	}
	if u, _ := r.mem.Lookup(ctx, "elsewhere", "o1"); len(u.Roles) != 0 {
		t.Fatalf("another provider's user gained %v", u.Roles)
	}
	if p := r.do(t, "POST", "/Groups", r.token, `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"new"}`); p.status != 403 {
		t.Fatalf("create a group = %d", p.status)
	}
}

func groupBody(ext, name, members string) string {
	return `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"externalId":"` + ext + `","displayName":"` + name + `","members":[` + members + `]}`
}

// Providers create a group before they send its members (seen on Authentik:
// S-FEDERATE Step 201). A POST naming a group of the roles table by its ID
// answers with that group; no group is ever made (Stevie 2026-12-15, A1).
func TestSCIMAdoptsAKnownGroup(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	ctx := context.Background()
	u := r.do(t, "POST", "/Users", r.token, userBody("g1", "g1@acme.example"))
	id := u.body["id"].(string)
	roles := func() string { u, _ := r.mem.Lookup(ctx, "fake", "g1"); return strings.Join(u.Roles, ",") }
	start := roles()

	for range 2 { // a provider that lost its own note asks again
		c := r.do(t, "POST", "/Groups", r.token, groupBody("g-ops", "Operations", ""))
		if c.status != http.StatusCreated || c.body["id"] != "g-ops" || c.body["externalId"] != "g-ops" {
			t.Fatalf("POST for a known group = %d %s", c.status, c.raw)
		}
		if !strings.HasSuffix(c.header.Get("Location"), "/Groups/g-ops") {
			t.Fatalf("Location %q", c.header.Get("Location"))
		}
	}
	if roles() != start {
		t.Fatalf("a group without members changed roles: %q -> %q", start, roles())
	}
	// Then what the provider was after: the members.
	add := `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"members","value":[{"value":"` + id + `"}]}]}`
	if p := r.do(t, "PATCH", "/Groups/g-ops", r.token, add); p.status != http.StatusNoContent || roles() != "operator" {
		t.Fatalf("PATCH after the POST = %d, roles %q", p.status, roles())
	}
	// Members in the POST itself count as in a PATCH, and only this
	// provider's people are there.
	if c := r.do(t, "POST", "/Groups", r.token, groupBody("g-admins", "Admins", `{"value":"`+id+`"}`)); c.status != http.StatusCreated || roles() != "admin,operator" {
		t.Fatalf("POST with a member = %d, roles %q", c.status, roles())
	}
	other := r.add(t, "elsewhere", "o1")
	if c := r.do(t, "POST", "/Groups", r.token, groupBody("g-admins", "Admins", `{"value":"`+strconv.FormatInt(other.ID, 10)+`"}`)); c.status != http.StatusNotFound {
		t.Fatalf("another provider's user as a member = %d", c.status)
	}
	if u, _ := r.mem.Lookup(ctx, "elsewhere", "o1"); len(u.Roles) != 0 {
		t.Fatalf("another provider's user gained %v", u.Roles)
	}

	for name, body := range map[string]string{
		"an unknown externalId":        groupBody("g-none", "g-ops", ""),
		"a known group's name only":    `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"g-ops"}`,
		"another case":                 groupBody("G-OPS", "Operations", ""),
		"an unknown one with a member": groupBody("g-none", "x", `{"value":"`+id+`"}`),
	} {
		if c := r.do(t, "POST", "/Groups", r.token, body); c.status != http.StatusForbidden {
			t.Errorf("%s = %d %s", name, c.status, c.raw)
		}
	}
	for name, body := range map[string]string{
		"not JSON":         `{`,
		"another schema":   strings.Replace(userBody("g-ops", "x"), "externalId", "externalId", 1),
		"externalId twice": `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"externalId":"g-none","externalId":"g-ops","displayName":"x"}`,
	} {
		if c := r.do(t, "POST", "/Groups", r.token, body); c.status != http.StatusBadRequest {
			t.Errorf("%s = %d %s", name, c.status, c.raw)
		}
	}
	if c := r.do(t, "DELETE", "/Groups", r.token, ""); c.status != http.StatusForbidden {
		t.Errorf("DELETE /Groups = %d", c.status)
	}
	if l := r.do(t, "GET", "/Groups", r.token, ""); l.body["totalResults"] != float64(2) {
		t.Errorf("groups after all that: %v", l.body["totalResults"])
	}
}

const patchGroupHead = `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[`

// What Authentik 2026.11 sends for a group after its POST (read from its
// source in review Q-02): the group's attributes in a replace without a path
// at each full sync, and one operation a member.
func TestSCIMGroupAsAuthentikSyncsIt(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	ctx := context.Background()
	ids := []string{}
	for i := range 3 {
		u := r.add(t, "fake", "m"+strconv.Itoa(i))
		ids = append(ids, strconv.FormatInt(u.ID, 10))
	}
	roles := func(n string) string { u, _ := r.mem.Lookup(ctx, "fake", n); return strings.Join(u.Roles, ",") }
	sync := func(ext string) string {
		return patchGroupHead + `{"op":"replace","value":{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"externalId":"` + ext + `","displayName":"Operations"}}]}`
	}
	if p := r.do(t, "PATCH", "/Groups/g-ops", r.token, sync("g-ops")); p.status != http.StatusNoContent {
		t.Fatalf("the group's own attributes again = %d %s", p.status, p.raw)
	}
	if g := r.do(t, "GET", "/Groups/g-ops/", r.token, ""); g.status != http.StatusOK {
		t.Errorf("a slash at the end = %d", g.status)
	}
	byPath := func(id string) string {
		return patchGroupHead + `{"op":"replace","path":"externalId","value":"` + id + `"}]}`
	}
	if p := r.do(t, "PATCH", "/Groups/g-ops", r.token, byPath("g-ops")); p.status != http.StatusNoContent {
		t.Errorf("its own externalId by path = %d %s", p.status, p.raw)
	}
	if p := r.do(t, "PATCH", "/Groups/g-ops", r.token, byPath("g-admins")); p.status != http.StatusBadRequest {
		t.Errorf("another externalId by path = %d", p.status)
	}
	if p := r.do(t, "PATCH", "/Groups/g-ops", r.token, sync("g-admins")); p.status != http.StatusBadRequest || p.body["scimType"] != "mutability" {
		t.Fatalf("another externalId = %d %s", p.status, p.raw)
	}
	var ops []string
	for i := range 150 {
		ops = append(ops, `{"op":"add","path":"members","value":[{"value":"`+ids[i%3]+`"}]}`)
	}
	if p := r.do(t, "PATCH", "/Groups/g-ops", r.token, patchGroupHead+strings.Join(ops, ",")+"]}"); p.status != http.StatusNoContent {
		t.Fatalf("150 operations = %d %s", p.status, p.raw)
	}
	for _, n := range []string{"m0", "m1", "m2"} {
		if roles(n) != "operator" {
			t.Errorf("%s has %q", n, roles(n))
		}
	}
	// In both lists of one call: the removal comes after.
	if p := r.do(t, "PATCH", "/Groups/g-admins", r.token, patchGroupHead+`{"op":"add","path":"members","value":[{"value":"`+ids[0]+`"}]},{"op":"remove","path":"members","value":[{"value":"`+ids[0]+`"}]}]}`); p.status != http.StatusNoContent || roles("m0") != "operator" {
		t.Errorf("added and removed = %d, %q", p.status, roles("m0"))
	}
}

// One member who is not there, and nobody's roles change (review Q-03).
func TestSCIMGroupMembersAllOrNone(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	ctx := context.Background()
	a, b := r.add(t, "fake", "a"), r.add(t, "fake", "b")
	list := `{"value":"` + strconv.FormatInt(a.ID, 10) + `"},{"value":"999999"},{"value":"` + strconv.FormatInt(b.ID, 10) + `"}`
	if c := r.do(t, "POST", "/Groups", r.token, groupBody("g-admins", "Admins", list)); c.status != http.StatusNotFound {
		t.Errorf("POST = %d", c.status)
	}
	if p := r.do(t, "PATCH", "/Groups/g-admins", r.token, patchGroupHead+`{"op":"add","path":"members","value":[`+list+`]}]}`); p.status != http.StatusNotFound {
		t.Errorf("PATCH = %d", p.status)
	}
	for _, n := range []string{"a", "b"} {
		if u, _ := r.mem.Lookup(ctx, "fake", n); len(u.Roles) != 0 {
			t.Errorf("%s gained %v", n, u.Roles)
		}
	}
}

// A group ID with a slash is reached by every call or by none (review Q-04).
func TestSCIMGroupIDWithASlash(t *testing.T) {
	r := newSCIMRig(t, strings.Replace(scimTestPolicy, "g-ops:", `"/teams/ops one":`, 1))
	ctx := context.Background()
	u := r.add(t, "fake", "s1")
	id := strconv.FormatInt(u.ID, 10)
	c := r.do(t, "POST", "/Groups", r.token, groupBody("/teams/ops one", "Ops", `{"value":"`+id+`"}`))
	if c.status != http.StatusCreated {
		t.Fatalf("POST = %d %s", c.status, c.raw)
	}
	loc := c.header.Get("Location")
	path := loc[strings.Index(loc, "/Groups/"):]
	if path != "/Groups/%2Fteams%2Fops%20one" {
		t.Fatalf("Location %q", loc)
	}
	if g := r.do(t, "GET", path, r.token, ""); g.status != http.StatusOK || g.body["id"] != "/teams/ops one" {
		t.Fatalf("GET its Location = %d %s", g.status, g.raw)
	}
	if p := r.do(t, "PATCH", path, r.token, patchGroupHead+`{"op":"remove","path":"members","value":[{"value":"`+id+`"}]}]}`); p.status != http.StatusNoContent {
		t.Fatalf("PATCH its Location = %d %s", p.status, p.raw)
	}
	if u, _ := r.mem.Lookup(ctx, "fake", "s1"); len(u.Roles) != 0 {
		t.Errorf("the role could not be taken back: %v", u.Roles)
	}
}

// What a stranger puts in the method and the path never becomes a label:
// each would be a series of its own, kept for ever (review V-01).
func TestSCIMOperationsAreAFixedSet(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	ops := map[string]bool{}
	for i := range 50 {
		n := strconv.Itoa(i)
		r.doNow(t, "GET", "/made-up-"+n, "no-token", "")
		r.doNow(t, "VERB"+n, "/Users", "no-token", "")
		r.doNow(t, "GET", "/made-up-"+n, r.token, "")
		r.doNow(t, "CONNECT", "/made-up-"+n, "no-token", "")
		ops[scimOp("VERB"+n, "made-up-"+n)] = true
	}
	if len(ops) != 1 || !ops["OTHER other"] {
		t.Errorf("operations %v", ops)
	}
	var b bytes.Buffer
	if err := metrics.DefaultRegistry.Gather(&b); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "made-up-") || strings.Contains(b.String(), "VERB") {
		t.Error("a stranger's words are in /metrics")
	}
	if !strings.Contains(b.String(), `op="GET other"`) {
		t.Error("the calls were not counted at all: this test shows nothing")
	}
}

// Whom a group call's own event is about: its one member, or nobody.
func TestSCIMGroupEventSubject(t *testing.T) {
	a, b := identity.User{Subject: "a"}, identity.User{Subject: "b"}
	c := &scimCall{sub: "left over"}
	for want, users := range map[string][]identity.User{"a": {a, a}, "b": {b}, "": {a, b}} {
		if c.about(users); c.sub != want {
			t.Errorf("%d users: %q", len(users), c.sub)
		}
	}
	if c.about(nil); c.sub != "" {
		t.Errorf("no user: %q", c.sub)
	}
}

// Step 130: the token is never logged, and every call leaves one event.
func TestSCIMNeverLogsTokenAndAuditsEveryCall(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })
	r := newSCIMRig(t, scimTestPolicy)
	before := len(r.mem.Events())
	c := r.do(t, "POST", "/Users", r.token, userBody("a1", "a1@acme.example"))
	r.do(t, "GET", "/Users/"+c.body["id"].(string), r.token, "")
	r.do(t, "GET", "/Users", "a-wrong-token", "")
	r.do(t, "DELETE", "/Users/"+c.body["id"].(string), r.token, "")
	scim := 0
	for _, e := range r.mem.Events()[before:] {
		if e.Kind == identity.EventSCIM {
			scim++
			if e.Source == "" || e.Reason == "" {
				t.Fatalf("event without source or reason: %+v", e)
			}
		}
	}
	// The wrong token's call is a stranger's: counted, never written to
	// the Well (review F2).
	if scim != 3 {
		t.Fatalf("%d scim events for 3 authenticated calls", scim)
	}
	if strings.Contains(buf.String(), r.token) || strings.Contains(buf.String(), "a-wrong-token") {
		t.Fatal("a SCIM token is in the log")
	}
}

// Step 131: what Entra and Okta do at provisioning, in order.
func TestSCIMConformance(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	steps := []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/ServiceProviderConfig", "", 200},
		{"GET", `/Users?filter=userName+eq+%22new%40acme.example%22`, "", 200},
		{"POST", "/Users", userBody("e1", "new@acme.example"), 201},
	}
	for _, s := range steps {
		if g := r.do(t, s.method, s.path, r.token, s.body); g.status != s.want {
			t.Fatalf("%s %s = %d %s", s.method, s.path, g.status, g.raw)
		}
	}
	l := r.do(t, "GET", `/Users?filter=userName+eq+%22new%40acme.example%22`, r.token, "")
	res, _ := l.body["Resources"].([]any)
	if len(res) != 1 {
		t.Fatalf("query after create: %v", l.body)
	}
	id := res[0].(map[string]any)["id"].(string)
	for _, s := range []struct{ method, path, body string }{
		{"PATCH", "/Users/" + id, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"Replace","path":"active","value":"False"}]}`},
		{"PATCH", "/Users/" + id, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"Replace","path":"active","value":"True"}]}`},
		{"PATCH", "/Groups/g-ops", `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"Add","path":"members","value":[{"value":"` + id + `"}]}]}`},
		{"DELETE", "/Users/" + id, ""},
	} {
		if g := r.do(t, s.method, s.path, r.token, s.body); g.status >= 300 {
			t.Fatalf("%s %s = %d %s", s.method, s.path, g.status, g.raw)
		}
	}
}

// runSCIMCmd runs `unheaded-auth scim ...` against the rig's store.
func runSCIMCmd(t *testing.T, r *scimRig, args ...string) (int, string, string) {
	t.Helper()
	prev := openFedStore
	openFedStore = func() (identity.Store, func(), error) { return r.mem, func() {}, nil }
	defer func() { openFedStore = prev }()
	var out, errb bytes.Buffer
	code := run(append([]string{"scim"}, args...), strings.NewReader(""), &out, &errb)
	return code, out.String(), errb.String()
}

func TestSCIMHostCommands(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy)
	code, out, errs := runSCIMCmd(t, r, "token", "rotate", "fake")
	if code != 0 {
		t.Fatalf("rotate: %d %s", code, errs)
	}
	var tok string
	for _, line := range strings.Split(out, "\n") {
		if s := strings.TrimSpace(line); len(s) == 43 {
			tok = s
		}
	}
	if tok == "" {
		t.Fatalf("no token shown: %q", out)
	}
	if g := r.do(t, "GET", "/Users", tok, ""); g.status != 200 {
		t.Fatalf("the new token = %d", g.status)
	}
	if g := r.do(t, "GET", "/Users", r.token, ""); g.status != 401 {
		t.Fatalf("the old token after rotate = %d", g.status)
	}
	if code, out, _ := runSCIMCmd(t, r, "status", "fake"); code != 0 || !strings.Contains(out, "fake") || strings.Contains(out, tok) {
		t.Fatalf("status: %d %q", code, out)
	}
}

// The token's hash is compared in constant time: no answer can show that,
// so the source is held to it (S-FEDERATE Step 128).
func TestSCIMTokenComparedInConstantTime(t *testing.T) {
	src, err := os.ReadFile("scim.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "subtle.ConstantTimeCompare(sum[:], st.TokenSHA256) != 1") {
		t.Fatal("scim.go no longer compares the SCIM token's hash with subtle.ConstantTimeCompare")
	}
}
