// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
	"unheaded/services/wotan/internal/member"
	"unheaded/services/wotan/internal/room"
	"unheaded/services/wotan/internal/wotan"
)

// permissionsYAML is a topics section with permissions (FND-043):
// timeguru reads two topics and publishes one; captain reads everything;
// kev-poller is approved but unlisted.
const permissionsYAML = `topics:
  auto_approve: [timeguru, captain, kev-poller]
  permissions:
    unlisted: deny
    services:
      timeguru:
        subscribe: ["alerts.critical", "timeline.*"]
        publish: ["system.health.reports"]
      captain:
        subscribe: ["#"]
        publish: ["alerts.*"]
`

func loadYAML(t *testing.T, yml string) *TopicConfig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wotan.yaml")
	if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadTopicConfig(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg
}

func serviceIdentity(name string) *auth.Identity {
	return &auth.Identity{Subject: name, Roles: []string{auth.RoleService}, Extra: map[string]string{"auth_method": "eddsa"}}
}

func TestPermissions_ParseRefusesMistakes(t *testing.T) {
	for name, yml := range map[string]string{
		"unknown field":     "topics:\n  permissions:\n    unlisted: deny\n    service:\n      a: {subscribe: [x]}\n",
		"unknown entry key": "topics:\n  permissions:\n    services:\n      a: {subscribes: [x]}\n",
		"bad unlisted":      "topics:\n  permissions:\n    unlisted: maybe\n",
		"bad mode":          "topics:\n  permissions:\n    mode: log\n",
		"bad pattern":       "topics:\n  permissions:\n    services:\n      a: {subscribe: [\"tasks..x\"]}\n",
		"bad pattern chars": "topics:\n  permissions:\n    services:\n      a: {publish: [\"a b\"]}\n",
		"empty identity":    "topics:\n  permissions:\n    services:\n      \"  \": {subscribe: [x]}\n",
		"not a mapping":     "topics:\n  permissions: [a, b]\n",
		"entry not mapping": "topics:\n  permissions:\n    services:\n      a: [x]\n",
		"hash not last":     "topics:\n  permissions:\n    services:\n      a: {subscribe: [\"a.#.b\"]}\n",
		"written but empty": "topics:\n  permissions:\n",
		"written as null":   "topics:\n  permissions: ~\n",
		"duplicate by case": "topics:\n  permissions:\n    services:\n      a: {subscribe: [x]}\n      A: {subscribe: [y]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wotan.yaml")
			if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadTopicConfig(path); err == nil {
				t.Fatalf("loaded:\n%s", yml)
			}
		})
	}
}

func TestPermissions_Permit(t *testing.T) {
	cfg := loadYAML(t, permissionsYAML)
	timeguru, captain, kev := serviceIdentity("timeguru"), serviceIdentity("captain"), serviceIdentity("kev-poller")
	user := &auth.Identity{Subject: "captain", Roles: []string{auth.RoleAdmin}, Extra: map[string]string{"auth_method": "jwks"}}
	cases := []struct {
		name    string
		id      *auth.Identity
		action  string
		pattern string
		want    bool
	}{
		{"listed topic", timeguru, PermitSubscribe, "alerts.critical", true},
		{"covered by one-level", timeguru, PermitSubscribe, "timeline.updates", true},
		{"the pattern itself", timeguru, PermitSubscribe, "timeline.*", true},
		{"deeper than the allowance", timeguru, PermitSubscribe, "timeline.#", false},
		{"other topic", timeguru, PermitSubscribe, "tasks.created", false},
		{"everything", timeguru, PermitSubscribe, "#", false},
		{"may read what it publishes", timeguru, PermitSubscribe, "system.health.reports", true},
		{"publish listed", timeguru, PermitPublish, "system.health.reports", true},
		{"publish a read-only topic", timeguru, PermitPublish, "alerts.critical", false},
		{"publish a pattern", captain, PermitPublish, "alerts.*", false},
		{"publish under a pattern", captain, PermitPublish, "alerts.disk", true},
		{"wildcard reader", captain, PermitSubscribe, "#", true},
		{"wildcard reader, any topic", captain, PermitSubscribe, "audit.auth.login", true},
		{"unlisted identity", kev, PermitSubscribe, "alerts.critical", false},
		{"unlisted identity publish", kev, PermitPublish, "threats.cisa-kev.updates", false},
		{"a user named like a service", user, PermitSubscribe, "alerts.critical", false},
		{"case of the identity", serviceIdentity("TimeGuru"), PermitSubscribe, "alerts.critical", true},
		{"unknown action", timeguru, "delete", "alerts.critical", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, reason := cfg.Permit(c.id, c.action, c.pattern)
			if got != c.want {
				t.Fatalf("Permit(%s, %s, %q) = %v (%s), want %v", c.id.Subject, c.action, c.pattern, got, reason, c.want)
			}
			if got && reason != "" {
				t.Fatalf("an allowed call carries a reason: %q", reason)
			}
		})
	}

	// No identity (auth off), no section, nil config: everything goes, as before FND-043.
	if ok, _ := cfg.Permit(nil, PermitSubscribe, "#"); !ok {
		t.Error("auth off: refused")
	}
	plain := loadYAML(t, "topics:\n  auto_approve: [timeguru]\n")
	if ok, _ := plain.Permit(timeguru, PermitSubscribe, "#"); !ok {
		t.Error("no permissions section: refused")
	}
	var none *TopicConfig
	if ok, _ := none.Permit(timeguru, PermitSubscribe, "#"); !ok {
		t.Error("nil config: refused")
	}
	if plain.PermissionsConfigured() || !cfg.PermissionsConfigured() {
		t.Error("PermissionsConfigured is wrong")
	}
}

func TestPermissions_UnlistedAllowAndAudit(t *testing.T) {
	kev := serviceIdentity("kev-poller")
	open := loadYAML(t, "topics:\n  permissions:\n    unlisted: allow\n    services:\n      timeguru: {subscribe: [x]}\n")
	if ok, _ := open.Permit(kev, PermitSubscribe, "#"); !ok {
		t.Error("unlisted: allow refused an unlisted identity")
	}
	if ok, _ := open.Permit(serviceIdentity("timeguru"), PermitSubscribe, "#"); ok {
		t.Error("unlisted: allow widened a listed identity")
	}
	user := &auth.Identity{Subject: "alice", Roles: []string{auth.RoleAdmin}, Extra: map[string]string{"auth_method": "jwks"}}
	if ok, _ := open.Permit(user, PermitSubscribe, "#"); ok {
		t.Error("unlisted: allow let a user token in: it is for services")
	}
	audit := loadYAML(t, "topics:\n  permissions:\n    mode: audit\n    services:\n      timeguru: {subscribe: [x]}\n")
	if ok, reason := audit.Permit(serviceIdentity("timeguru"), PermitSubscribe, "#"); !ok || reason != "" {
		t.Errorf("audit mode: refused (%v, %q); it must let the call through", ok, reason)
	}
}

func TestPermissions_ReloadSwapsThem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wotan.yaml")
	if err := os.WriteFile(path, []byte(permissionsYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadTopicConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	timeguru := serviceIdentity("timeguru")
	if ok, _ := cfg.Permit(timeguru, PermitSubscribe, "tasks.created"); ok {
		t.Fatal("before reload: tasks.created allowed")
	}
	next := strings.Replace(permissionsYAML, `subscribe: ["alerts.critical", "timeline.*"]`, `subscribe: ["alerts.critical", "timeline.*", "tasks.*"]`, 1)
	if err := os.WriteFile(path, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := cfg.Reload(path)
	if err != nil {
		t.Fatal(err)
	}
	if !res.PermissionsChanged {
		t.Error("reload did not report the permissions change")
	}
	if ok, _ := cfg.Permit(timeguru, PermitSubscribe, "tasks.created"); !ok {
		t.Fatal("after reload: tasks.created still refused")
	}
	// A broken section is refused and the running one kept.
	if err := os.WriteFile(path, []byte("topics:\n  permissions:\n    mode: nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Reload(path); err == nil {
		t.Fatal("a bad mode reloaded")
	}
	if ok, _ := cfg.Permit(timeguru, PermitSubscribe, "tasks.created"); !ok {
		t.Fatal("a refused reload changed the running permissions")
	}
	// Removing the section is a change too, back to the old behaviour.
	if err := os.WriteFile(path, []byte("topics:\n  auto_approve: [timeguru]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := cfg.Reload(path); err != nil || !res.PermissionsChanged {
		t.Fatalf("remove section: %v, changed %v", err, res.PermissionsChanged)
	}
	if ok, _ := cfg.Permit(timeguru, PermitSubscribe, "#"); !ok {
		t.Fatal("section removed, still refused")
	}
}

// A permissions key left with nothing under it (its services commented out,
// say) is a mistake, not a removed section: a reload keeps the running lists.
func TestPermissions_ReloadKeepsThemWhenTheSectionIsEmptied(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wotan.yaml")
	if err := os.WriteFile(path, []byte(permissionsYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadTopicConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("topics:\n  auto_approve: [timeguru]\n  permissions:\n  #  services:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Reload(path); err == nil {
		t.Error("a permissions section with nothing in it was applied")
	}
	if ok, _ := cfg.Permit(serviceIdentity("timeguru"), PermitSubscribe, "#"); ok {
		t.Error("timeguru may read every topic after the reload")
	}
}

// permittedHTTPWotan is the REST API behind real auth with permissionsYAML.
type permittedHTTPWotan struct {
	f *authtest.Fixture
	h http.Handler
}

func newPermittedHTTPWotan(t *testing.T) *permittedHTTPWotan {
	t.Helper()
	s := NewServer(room.NewManager(100), member.NewManager(), wotan.NewWotan(), time.Minute)
	s.TopicConfig = loadYAML(t, permissionsYAML)
	s.RequireIdentity = true
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/topics/", s.TopicRouter)
	mux.HandleFunc("/api/v1/topics", s.TopicRouter)
	mux.HandleFunc("/api/v1/messages/send", s.SendMessage)
	mux.HandleFunc("/api/v1/messages/delete", s.DeleteMessage)
	mux.HandleFunc("/api/v1/messages", s.GetMessages)
	f := authtest.New(t, "wotan", "timeguru", "kev-poller", "captain")
	h, err := auth.NewServiceHandler(mux, f.Config("wotan", "timeguru", "kev-poller", "captain"), auth.ServiceRoutes{})
	if err != nil {
		t.Fatal(err)
	}
	return &permittedHTTPWotan{f: f, h: h}
}

func (w *permittedHTTPWotan) do(method, target, body, who string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", w.f.Bearer(who, "wotan"))
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, req)
	return rec
}

func TestPermissions_HTTPSubscribeReadPublish(t *testing.T) {
	w := newPermittedHTTPWotan(t)

	// timeguru: its topics yes, others 403 with the access-denied code.
	if rec := w.do(http.MethodPost, "/api/v1/topics/alerts.critical/subscribe", `{}`, "timeguru"); rec.Code != http.StatusCreated {
		t.Fatalf("timeguru subscribe alerts.critical: %d %s", rec.Code, rec.Body.String())
	}
	for _, topic := range []string{"tasks.created", "audit.auth.login", "system.health.consensus"} {
		rec := w.do(http.MethodPost, "/api/v1/topics/"+topic+"/subscribe", `{}`, "timeguru")
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "may not subscribe") {
			t.Fatalf("timeguru subscribe %s: %d %s, want 403", topic, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("X-Wotan-Error"); got == "" {
			t.Errorf("subscribe %s: no X-Wotan-Error code on the refusal", topic)
		}
	}

	// Reading a topic's messages is gated like a subscription, pattern or not.
	for _, target := range []string{"/api/v1/topics/tasks.created/messages", "/api/v1/topics/tasks.*/messages", "/api/v1/topics/%23/messages", "/api/v1/topics/timeline.%23/messages"} {
		if rec := w.do(http.MethodGet, target, "", "timeguru"); rec.Code != http.StatusForbidden {
			t.Fatalf("timeguru GET %s: %d %s, want 403", target, rec.Code, rec.Body.String())
		}
	}
	for _, target := range []string{"/api/v1/topics/alerts.critical/messages", "/api/v1/topics/timeline.*/messages", "/api/v1/topics/timeline.updates/messages?after_seq=0"} {
		if rec := w.do(http.MethodGet, target, "", "timeguru"); rec.Code != http.StatusOK {
			t.Fatalf("timeguru GET %s: %d %s, want 200", target, rec.Code, rec.Body.String())
		}
	}
	// captain reads everything.
	if rec := w.do(http.MethodGet, "/api/v1/topics/%23/messages", "", "captain"); rec.Code != http.StatusOK {
		t.Fatalf("captain GET #: %d %s", rec.Code, rec.Body.String())
	}

	// Publish: timeguru on system.health.reports yes, on alerts.critical no,
	// each through its own approved member.
	rec := w.do(http.MethodPost, "/api/v1/topics/system.health.reports/subscribe", `{}`, "timeguru")
	if rec.Code != http.StatusCreated {
		t.Fatalf("timeguru subscribe system.health.reports: %d %s", rec.Code, rec.Body.String())
	}
	id := subscriberIDFrom(t, rec)
	if rec := w.do(http.MethodPost, "/api/v1/topics/system.health.reports/publish", `{"subscriber_id":"`+id+`","payload":"ok"}`, "timeguru"); rec.Code != http.StatusCreated {
		t.Fatalf("timeguru publish system.health.reports: %d %s", rec.Code, rec.Body.String())
	}
	rec = w.do(http.MethodPost, "/api/v1/topics/alerts.critical/subscribe", `{}`, "timeguru")
	id = subscriberIDFrom(t, rec)
	if rec := w.do(http.MethodPost, "/api/v1/topics/alerts.critical/publish", `{"subscriber_id":"`+id+`","payload":"no"}`, "timeguru"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "may not publish") {
		t.Fatalf("timeguru publish alerts.critical: %d %s, want 403", rec.Code, rec.Body.String())
	}

	// kev-poller is approved but unlisted: nothing.
	if rec := w.do(http.MethodPost, "/api/v1/topics/threats.cisa-kev.updates/subscribe", `{}`, "kev-poller"); rec.Code != http.StatusForbidden {
		t.Fatalf("kev-poller subscribe: %d %s, want 403", rec.Code, rec.Body.String())
	}
	if rec := w.do(http.MethodGet, "/api/v1/topics/alerts.critical/messages", "", "kev-poller"); rec.Code != http.StatusForbidden {
		t.Fatalf("kev-poller read: %d %s, want 403", rec.Code, rec.Body.String())
	}
}

// TestPermissions_RoomRoutes: a topic's room is its name, so the room routes
// read and write topics. They answer to the same lists as the topic routes: a
// member approved on one topic is no way into the others.
func TestPermissions_RoomRoutes(t *testing.T) {
	w := newPermittedHTTPWotan(t)
	member := func(who, topic string) string {
		t.Helper()
		rec := w.do(http.MethodPost, "/api/v1/topics/"+topic+"/subscribe", `{}`, who)
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s subscribe %s: %d %s", who, topic, rec.Code, rec.Body.String())
		}
		return subscriberIDFrom(t, rec)
	}
	captain := member("captain", "alerts.disk")
	if rec := w.do(http.MethodPost, "/api/v1/topics/alerts.disk/publish", `{"subscriber_id":"`+captain+`","payload":"not for timeguru"}`, "captain"); rec.Code != http.StatusCreated {
		t.Fatalf("captain publish: %d %s", rec.Code, rec.Body.String())
	}
	reports := member("timeguru", "system.health.reports")
	alerts := member("timeguru", "alerts.critical")

	send := func(id, room string) *httptest.ResponseRecorder {
		return w.do(http.MethodPost, "/api/v1/messages/send", `{"member_id":"`+id+`","room_id":"`+room+`","content":"p"}`, "timeguru")
	}
	refused := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusForbidden || rec.Header().Get("X-Wotan-Error") == "" {
			t.Errorf("%s: %d (X-Wotan-Error %q) %s, want a coded 403", what, rec.Code, rec.Header().Get("X-Wotan-Error"), rec.Body.String())
		}
	}
	refused("timeguru reading alerts.disk", w.do(http.MethodGet, "/api/v1/messages?room_id=alerts.disk&member_id="+alerts, "", "timeguru"))
	refused("timeguru sending to alerts.disk", send(alerts, "alerts.disk"))
	// Reading alerts.critical is allowed, publishing there is not.
	refused("timeguru sending to alerts.critical", send(alerts, "alerts.critical"))
	refused("timeguru deleting in alerts.critical", w.do(http.MethodPost, "/api/v1/messages/delete",
		`{"message_id":"`+alerts+`","member_id":"`+alerts+`","room_id":"alerts.critical","content":"p"}`, "timeguru"))

	// Inside its lists the routes work as before.
	if rec := w.do(http.MethodGet, "/api/v1/messages?room_id=alerts.critical&member_id="+alerts, "", "timeguru"); rec.Code != http.StatusOK {
		t.Errorf("timeguru reading alerts.critical: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := send(reports, "system.health.reports"); rec.Code != http.StatusCreated {
		t.Errorf("timeguru sending to system.health.reports: %d %s, want 201", rec.Code, rec.Body.String())
	}
}

func subscriberIDFrom(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	body := rec.Body.String()
	i := strings.Index(body, `"subscriber_id":"`)
	if i < 0 {
		t.Fatalf("no subscriber_id in %s", body)
	}
	rest := body[i+len(`"subscriber_id":"`):]
	return rest[:strings.Index(rest, `"`)]
}

// TestRefusalCounterNamesCaller: a refusal is counted under the refused
// service's name when topics.permissions lists it, and under "other" for
// everything else. The label's alphabet is the config's identities plus
// "other": nothing the caller sends (its subject, the pattern) becomes a
// label value.
func TestRefusalCounterNamesCaller(t *testing.T) {
	cfg := loadYAML(t, permissionsYAML)
	count := func(action, outcome, caller string) float64 {
		return topicPermissionRefusals.WithLabelValues(action, outcome, caller).Value()
	}
	refuse := func(cfg *TopicConfig, id *auth.Identity, action, pattern string) {
		t.Helper()
		if ok, _ := cfg.Permit(id, action, pattern); ok {
			t.Fatalf("%s %s %q was permitted; the test needs a refusal", id.Subject, action, pattern)
		}
	}

	// A listed service, refused: its own name, as the config spells it.
	before := count(PermitSubscribe, "denied", "timeguru")
	refuse(cfg, serviceIdentity("timeguru"), PermitSubscribe, "secrets.leak-7f3a")
	refuse(cfg, serviceIdentity("  TimeGuru "), PermitSubscribe, "secrets.leak-7f3a")
	if got := count(PermitSubscribe, "denied", "timeguru") - before; got != 2 {
		t.Errorf("listed service: caller=timeguru rose by %v, want 2", got)
	}
	before = count(PermitPublish, "denied", "timeguru")
	refuse(cfg, serviceIdentity("timeguru"), PermitPublish, "alerts.critical")
	if got := count(PermitPublish, "denied", "timeguru") - before; got != 1 {
		t.Errorf("listed service, publish: caller=timeguru rose by %v, want 1", got)
	}

	// Everything the config does not name is "other": a service the
	// section does not list, a user token that borrows a listed name, an API key,
	// and a subject built to break a label.
	userToken := &auth.Identity{Subject: "timeguru", Roles: []string{"admin"}, Extra: map[string]string{"auth_method": "jwks"}}
	apiKey := &auth.Identity{Subject: "captain", Extra: map[string]string{"auth_method": "apikey"}}
	hostile := serviceIdentity("evil\"} 1\nunheaded_fake{caller=\"x")
	before = count(PermitSubscribe, "denied", "other")
	beforeListed := count(PermitSubscribe, "denied", "timeguru")
	for _, id := range []*auth.Identity{serviceIdentity("unlisted-9c1e"), userToken, apiKey, hostile} {
		refuse(cfg, id, PermitSubscribe, "secrets.leak-7f3a")
	}
	if got := count(PermitSubscribe, "denied", "other") - before; got != 4 {
		t.Errorf("unlisted callers: caller=other rose by %v, want 4", got)
	}
	if got := count(PermitSubscribe, "denied", "timeguru") - beforeListed; got != 0 {
		t.Errorf("a user token named timeguru counted as the service (%v)", got)
	}

	// Audit mode counts the same caller under outcome=audited.
	audit := loadYAML(t, "topics:\n  permissions:\n    mode: audit\n    services:\n      timeguru: {subscribe: [x]}\n")
	before = count(PermitSubscribe, "audited", "timeguru")
	if ok, _ := audit.Permit(serviceIdentity("timeguru"), PermitSubscribe, "secrets.leak-7f3a"); !ok {
		t.Fatal("audit mode refused")
	}
	if got := count(PermitSubscribe, "audited", "timeguru") - before; got != 1 {
		t.Errorf("audit: caller=timeguru rose by %v, want 1", got)
	}

	// What /metrics serves: the label is there, and neither the pattern nor
	// an unlisted subject is.
	var out strings.Builder
	if err := topicPermissionRefusals.Write(&out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, `caller="timeguru"`) || !strings.Contains(text, `caller="other"`) {
		t.Errorf("exposition lacks the caller label:\n%s", text)
	}
	for _, leak := range []string{"leak-7f3a", "unlisted-9c1e", "evil", "unheaded_fake", "TimeGuru"} {
		if strings.Contains(text, leak) {
			t.Errorf("exposition carries request text %q:\n%s", leak, text)
		}
	}
}

// TestRefusalCounterStartsAtZero: every caller the config names, and
// "other", has its series from the moment the config loads. A series that
// first appears at 1 gives increase() nothing to subtract from, so the first
// refusal of a caller would raise no alert (WotanTopicPermissionRefused).
func TestRefusalCounterStartsAtZero(t *testing.T) {
	loadYAML(t, "topics:\n  permissions:\n    services:\n      zero-enforced: {subscribe: [x]}\n")
	loadYAML(t, "topics:\n  permissions:\n    mode: audit\n    services:\n      zero-audited: {subscribe: [x]}\n")
	var out strings.Builder
	if err := topicPermissionRefusals.Write(&out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []struct{ outcome, caller string }{
		{"denied", "zero-enforced"}, {"denied", callerOther},
		{"audited", "zero-audited"}, {"audited", callerOther},
	} {
		for _, action := range []string{PermitSubscribe, PermitPublish} {
			found := false
			for _, line := range strings.Split(text, "\n") {
				if strings.Contains(line, `action="`+action+`"`) && strings.Contains(line, `outcome="`+want.outcome+`"`) && strings.Contains(line, `caller="`+want.caller+`"`) {
					found = true
				}
			}
			if !found {
				t.Errorf("no series for action=%s outcome=%s caller=%s after the config loaded", action, want.outcome, want.caller)
			}
		}
	}
	// The mode's outcome only: an enforcing config exports no "audited" series for its callers.
	if strings.Contains(text, `caller="zero-enforced",outcome="audited"`) || strings.Contains(text, `outcome="audited",caller="zero-enforced"`) {
		t.Errorf("an enforcing config created an audited series:\n%s", text)
	}
	if got := topicPermissionRefusals.WithLabelValues(PermitSubscribe, "denied", "zero-enforced").Value(); got != 0 {
		t.Errorf("loading the config counted a refusal (%v)", got)
	}
}
