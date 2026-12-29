// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/testport"
	utls "unheaded/pkg/tls"
	"unheaded/pkg/tls/pqtest"
)

// site is a listener of the test's host, with a count of what reached it.
type site struct {
	*httptest.Server
	hits atomic.Int64
	// status and body are what it answers; handler replaces both.
	status  atomic.Int64
	body    atomic.Value
	handler http.HandlerFunc
	seen    atomic.Value // the last request's headers
}

func newSite(t *testing.T, cert *tls.Certificate) *site {
	t.Helper()
	if cert == nil {
		return newSiteWith(t, nil)
	}
	return newSiteWith(t, func(s *httptest.Server) {
		s.TLS = utls.ApplyBrowser(&tls.Config{Certificates: []tls.Certificate{*cert}})
	})
}

// newSiteWith serves TLS as setTLS says, or plain HTTP with none.
func newSiteWith(t *testing.T, setTLS func(*httptest.Server)) *site {
	t.Helper()
	s := &site{}
	s.status.Store(200)
	s.body.Store("")
	s.Server = testport.Server(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		s.seen.Store(r.Header.Clone())
		if s.handler != nil {
			s.handler(rw, r)
			return
		}
		rw.WriteHeader(int(s.status.Load()))
		_, _ = rw.Write([]byte(s.body.Load().(string)))
	}))
	if setTLS != nil {
		setTLS(s.Server)
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	return s
}

func (s *site) answer(status int, body string) {
	s.status.Store(int64(status))
	s.body.Store(body)
}

// closedPort is an address of this host where nothing listens.
func closedPort(t *testing.T) string {
	t.Helper()
	return "http://" + testport.Unheard(t)
}

func readyRow(name, url, rest string) string {
	return row("ready", name, "match: cmd/"+name+"\nurl: "+url+"/ready\n"+rest)
}

func pageRow(name, url, rest string) string {
	return row("page", name, "match: cmd/"+name+"\nurl: "+url+"/\n"+rest)
}

var reducedOnly = regexp.MustCompile(`^[a-z0-9 _.:-]*$`)

// Step 92, 1: 200 is present; three answers in a row that are not 200 are
// missing, with at most 64 characters of the body, cut to [a-z0-9 _.:-].
func TestReadyThreeInARow(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	h.start(readyRow("dash", s.URL, "") + readyRow("dead", closedPort(t), ""))
	h.want(h.cycle(), "west/ready/dash", statePresent)

	s.answer(503, `{"status":"not ready","error":"wotan down"}`)
	h.want(h.cycle(), "west/ready/dash", stateUnknown, "1 of 3", "answers 503", "wotan down")
	h.want(h.cycle(), "west/ready/dash", stateUnknown, "2 of 3")
	rows := h.cycle()
	h.want(rows, "west/ready/dash", stateMissing, "not ready: answers 503", "wotan down")
	h.want(rows, "west/ready/dead", stateMissing, "nothing listens there") // no answer counts like a refusal

	// One good answer starts the count again.
	h.start(readyRow("dash", s.URL, ""))
	h.cycle()
	h.cycle()
	s.answer(200, "")
	h.want(h.cycle(), "west/ready/dash", statePresent)
	s.answer(500, "")
	h.want(h.cycle(), "west/ready/dash", stateUnknown, "1 of 3")

	// What a service says is cut before it is repeated.
	h.start(readyRow("dash", s.URL, ""))
	s.answer(503, "Wotan DOWN\x1b[31m\n\"},{\"x\":\"<script>alert(1)</script>\" "+strings.Repeat("A very long reason. ", 400))
	h.cycle()
	h.cycle()
	o := h.cycle()["west/ready/dash"]
	said := strings.TrimPrefix(o.Reason, "not ready: answers 503: ")
	if o.State != stateMissing || said == o.Reason || len(said) > maxBody || !reducedOnly.MatchString(o.Reason) || !strings.HasPrefix(said, "wotan down 31m") {
		t.Errorf("state %s, reason %q (the body's part: %d characters)", o.State, o.Reason, len(said))
	}
}

// Step 92, 2: a redirect is not followed.
func TestRedirectIsNotFollowed(t *testing.T) {
	h := newHost(t)
	target := newSite(t, nil)
	s := newSite(t, nil)
	s.handler = func(rw http.ResponseWriter, r *http.Request) {
		http.Redirect(rw, r, target.URL+r.URL.Path, http.StatusFound)
	}
	h.start(readyRow("moved", s.URL, "")+pageRow("login", s.URL, ""), "--not-ready-after", "1")
	rows := h.cycle()
	h.want(rows, "west/ready/moved", stateMissing, "answers 302") // a /ready that sends elsewhere is not ready
	h.want(rows, "west/page/login", statePresent)                 // a page that sends to the login is a page
	if n := target.hits.Load(); n != 0 {
		t.Errorf("the redirect was followed %d times", n)
	}
}

// A listener of ours asks a program for a certificate (ADR-168 D8): the warden
// shows its own, for a /ready and a /metrics, and without one it says that the
// connection failed.
func TestTheWardenShowsItsCertificate(t *testing.T) {
	ca, err := utls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	pair := func(name string) tls.Certificate {
		sc, err := ca.IssueCert(utls.CertRequest{ServiceName: name, TTL: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		c, err := tls.X509KeyPair(sc.CertPEM, sc.KeyPEM)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, shows := range []bool{true, false} {
		h := newHost(t)
		caFile := h.path("ca.pem")
		if err := os.WriteFile(caFile, ca.CertPEM(), 0o600); err != nil {
			t.Fatal(err)
		}
		cert, key := pqtest.WritePEM(t, h.dir, pair("warden"))
		s := newSiteWith(t, func(srv *httptest.Server) {
			srv.TLS = utls.ApplyBrowser(&tls.Config{Certificates: []tls.Certificate{pair("svc")}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.CertPool()})
		})
		args := []string{"--ca", caFile, "--not-ready-after", "1"}
		if shows {
			args = append(args, "--cert", cert, "--key", key)
		}
		h.start(readyRow("strict", s.URL, "tls_name: svc"), args...)
		if rows := h.cycle(); shows {
			h.want(rows, "west/ready/strict", statePresent)
		} else {
			h.want(rows, "west/ready/strict", stateMissing)
		}
	}
}

// Step 92, 2: a certificate the deployment CA did not sign is a failure, a
// name that is not the certificate's is one, and the timeout is the limit.
func TestCertificateAndTimeout(t *testing.T) {
	h := newHost(t)
	ours, theirs := pqtest.SelfSigned(t), pqtest.SelfSigned(t)
	ca, _ := pqtest.WritePEM(t, h.dir, ours)
	good, bad := newSite(t, &ours), newSite(t, &theirs)
	slow := newSite(t, nil)
	release := make(chan struct{})
	slow.handler = func(http.ResponseWriter, *http.Request) { <-release }
	t.Cleanup(func() { close(release) })
	h.start(readyRow("good", good.URL, "")+readyRow("bad", bad.URL, "")+readyRow("slow", slow.URL, "")+
		readyRow("named", good.URL, "tls_name: localhost")+readyRow("misnamed", good.URL, "tls_name: other.example"),
		"--ca", ca, "--not-ready-after", "1", "--http-timeout", "2s")
	start := time.Now()
	rows := h.cycle()
	h.want(rows, "west/ready/good", statePresent)
	h.want(rows, "west/ready/named", statePresent)
	h.want(rows, "west/ready/bad", stateMissing, "certificate is not one the deployment ca signed")
	h.want(rows, "west/ready/misnamed", stateMissing, "certificate")
	h.want(rows, "west/ready/slow", stateMissing, "no answer within 2s")
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("a listener that never answers held the cycle for %s", d)
	}
	if bad.hits.Load() != 0 {
		t.Error("a request was sent over a connection whose certificate was refused")
	}
	// With no CA set, an https row cannot be judged: refused at the start,
	// and the system's roots are never an answer.
	if err := h.try(readyRow("good", good.URL, "")); err == nil || !strings.Contains(err.Error(), "no deployment CA is set") {
		t.Errorf("https with no CA: %v", err)
	}
	f, err := newFetcher(h.config())
	if err != nil {
		t.Fatal(err)
	}
	if a := f.get(context.Background(), fetch{url: good.URL + "/ready"}, nil); !strings.Contains(a.err, "certificate") {
		t.Errorf("with no CA at all the answer was %+v", a)
	}
	if _, err := newFetcher(h.config("--ca", h.path("registry.yaml"))); err == nil {
		t.Error("a CA file with no certificate in it was taken")
	}
}

// Step 92, 3: a row whose address is not loopback and not in
// WARDEN_LOCAL_ADDRS is refused at load: the warden asks its own host only.
// The dialer holds the same line once more, where the connection is made.
func TestAddressNotLocalIsRefused(t *testing.T) {
	h := newHost(t)
	err := h.try(readyRow("far", "http://192.0.2.7:8080", "") + pageRow("farpage", "http://192.0.2.8:8080", ""))
	if err == nil || !strings.Contains(err.Error(), "west/ready/far") || !strings.Contains(err.Error(), "west/page/farpage") || !strings.Contains(err.Error(), "not on this host") {
		t.Errorf("addresses of another host: %v", err)
	}
	if err := h.try(readyRow("far", "http://192.0.2.7:8080", ""), "--local-addrs", "192.0.2.7, 2001:db8::7"); err != nil {
		t.Errorf("an address listed as this host's own: %v", err)
	}
	if err := h.try(readyRow("six", "http://[2001:db8::7]:8080", ""), "--local-addrs", "192.0.2.7,2001:db8::7"); err != nil {
		t.Errorf("an IPv6 address listed as this host's own: %v", err)
	}
	if err := h.try(pageRow("mapped", "http://[::ffff:192.0.2.9]:80", "")); err == nil {
		t.Error("an IPv4-mapped address of another host was taken")
	}
	// The relay's address is a setting, and held to the same line.
	if err := h.try(unitRow("app", "enabled"), "--relay-metrics", "http://192.0.2.7:9599/metrics"); err == nil || !strings.Contains(err.Error(), "pihole/log-source/dns") {
		t.Errorf("a relay on another host: %v", err)
	}
	for _, bad := range []string{"0.0.0.0", "224.0.0.1", "example.org", "fe80::1%eth0", "192.0.2"} {
		var errout strings.Builder
		if _, code, exit := parseRun(h.args("--local-addrs", bad), nil, &errout); !exit || code != 2 {
			t.Errorf("--local-addrs %q was taken", bad)
		}
	}

	f, err := newFetcher(h.config())
	if err != nil {
		t.Fatal(err)
	}
	if a := f.get(context.Background(), fetch{url: "http://192.0.2.7:8080/ready"}, nil); a.err != "refused: the address is not this host's" {
		t.Errorf("the dialer let a request to another host begin: %+v", a)
	}
}

// Step 93, case (c): 502, 503, 504 or no answer is missing: the front
// answers and nothing is behind it. 200, a redirect or 401 is present. No
// credential is sent and the body is not read.
func TestPage(t *testing.T) {
	h := newHost(t)
	sites := map[int]*site{}
	rows := ""
	for _, code := range []int{200, 302, 401, 404, 500, 502, 503, 504} {
		sites[code] = newSite(t, nil)
		sites[code].answer(code, "a body nobody reads")
		rows += pageRow(fmt.Sprintf("p%d", code), sites[code].URL, "")
	}
	rows += pageRow("allowed", sites[404].URL, "expect_status: [404]") + pageRow("silent", closedPort(t), "")
	h.start(rows)
	got := h.cycle()
	for code, want := range map[int]string{200: statePresent, 302: statePresent, 401: statePresent, 404: stateMissing, 500: stateMissing, 502: stateMissing, 503: stateMissing, 504: stateMissing} {
		h.want(got, fmt.Sprintf("west/page/p%d", code), want)
	}
	h.want(got, "west/page/p502", stateMissing, "answers 502: the front answers and nothing is behind it")
	h.want(got, "west/page/p404", stateMissing, "answers 404")
	h.want(got, "west/page/allowed", statePresent)
	h.want(got, "west/page/silent", stateMissing, "the front does not answer")
	for code, s := range sites {
		hdr, _ := s.seen.Load().(http.Header)
		if hdr == nil || hdr.Get("Authorization") != "" || hdr.Get("Cookie") != "" || hdr.Get("User-Agent") != "unheaded-warden" {
			t.Errorf("the request to the page answering %d carried %v", code, hdr)
		}
	}
	f, _ := newFetcher(h.config())
	if a := f.get(context.Background(), fetch{url: sites[200].URL + "/", read: readNothing}, nil); a.status != 200 || len(a.why) != 0 || len(a.samples) != 0 {
		t.Errorf("a page's body was read: %+v", a)
	}
}

// A page behind a unit that is started by hand has three states, and none of
// them is silence.
func TestPageBehindAUnitStartedByHand(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	rows := unitRow("chat", "manual") + pageRow("chat", s.URL, "behind: west/unit/chat")
	h.start(rows)
	for name, c := range map[string]struct {
		status int
		unit   fakeUnit
		slow   bool
		want   string
	}{
		"a page, the unit stopped":         {200, stopped, false, statePresent},
		"502, the unit cleanly inactive":   {502, stopped, false, stateManual},
		"503, the unit active":             {503, running, false, stateMissing},
		"504, the unit failed":             {504, crashed, false, stateMissing},
		"500 is not the front's own word":  {500, stopped, false, stateMissing},
		"503, the unit not known":          {503, stopped, true, stateUnknown},
		"503, the unit not even installed": {503, notFound, false, stateMissing},
	} {
		h.start(rows)
		s.answer(c.status, "")
		h.units["chat.service"], h.slow = c.unit, c.slow
		if o := h.cycle()["west/page/chat"]; o.State != c.want {
			t.Errorf("%s: %s (%s), want %s", name, o.State, o.Reason, c.want)
		}
	}
	h.slow = false
	s.Close()
	h.start(rows)
	h.units["chat.service"] = stopped
	h.want(h.cycle(), "west/page/chat", stateMissing, "the front does not answer") // a page waits only while its front answers
}

// A ready row that hangs on a unit started by hand waits while that unit is
// cleanly inactive, and is not even asked; a unit that failed was started.
func TestReadyDependsOnAUnitStartedByHand(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	s.answer(503, "the chat does not answer")
	rows := unitRow("chat", "manual") + readyRow("front", s.URL, "depends_on: west/unit/chat")
	h.start(rows, "--not-ready-after", "1")
	h.units["chat.service"] = stopped
	h.want(h.cycle(), "west/ready/front", stateManual, "started by hand")
	if s.hits.Load() != 0 {
		t.Error("a /ready whose unit nobody started was asked all the same")
	}
	h.units["chat.service"] = crashed
	h.want(h.cycle(), "west/ready/front", stateMissing, "not ready")
	h.start(rows, "--not-ready-after", "1")
	h.units["chat.service"] = running
	h.want(h.cycle(), "west/ready/front", stateMissing, "not ready")
	h.start(rows, "--not-ready-after", "1")
	h.slow = true
	h.want(h.cycle(), "west/ready/front", stateUnknown, "whether its unit is started is not known")
}

func scrapeRow(name, url string) string {
	return row("scrape", name, "match: "+name+"\nurl: "+url+"/metrics")
}

// Step 94, case (d): a /metrics whose handler never returns is missing after
// the timeout. At most the cap is read.
func TestScrape(t *testing.T) {
	h := newHost(t)
	release := make(chan struct{})
	hung, stalled, closed, refusing, broken, huge, fine := newSite(t, nil), newSite(t, nil), closedPort(t), newSite(t, nil), newSite(t, nil), newSite(t, nil), newSite(t, nil)
	t.Cleanup(func() { close(release) }) // after the sites, so it runs before they close and wait for their handlers
	hung.handler = func(http.ResponseWriter, *http.Request) { <-release }
	stalled.handler = func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte("up 1\n"))
		rw.(http.Flusher).Flush()
		<-release
	}
	refusing.answer(401, "")
	broken.answer(500, "")
	var sent atomic.Int64
	huge.handler = func(rw http.ResponseWriter, _ *http.Request) {
		chunk := []byte(strings.Repeat("# padding\n", 1024))
		for range 4096 { // 40 MB
			n, err := rw.Write(chunk)
			sent.Add(int64(n))
			if err != nil {
				return
			}
		}
	}
	fine.answer(200, "up 1\n")
	h.start(scrapeRow("hung", hung.URL)+scrapeRow("stalled", stalled.URL)+scrapeRow("closed", closed)+scrapeRow("refusing", refusing.URL)+
		scrapeRow("broken", broken.URL)+scrapeRow("huge", huge.URL)+scrapeRow("fine", fine.URL),
		"--http-timeout", "2s", "--max-metrics-bytes", "4096")
	start := time.Now()
	rows := h.cycle()
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("a /metrics that never answers held the cycle for %s", d)
	}
	h.want(rows, "west/scrape/hung", stateMissing, "no answer within 2s")
	h.want(rows, "west/scrape/stalled", stateMissing, "did not end within 2s")
	h.want(rows, "west/scrape/closed", stateMissing, "nothing listens there")
	h.want(rows, "west/scrape/refusing", stateMissing, "answers 401") // a scrape could not use it
	h.want(rows, "west/scrape/broken", stateMissing, "answers 500")
	h.want(rows, "west/scrape/huge", stateMissing, "longer than the cap of 4096 bytes")
	h.want(rows, "west/scrape/fine", statePresent)
	// No more is read than the cap and a byte, and nothing of a body is kept
	// but the series a row asked for.
	f, _ := newFetcher(h.w.cfg)
	sent.Store(0)
	a := f.get(context.Background(), fetch{url: huge.URL + "/metrics", read: readMetrics}, nil)
	if n := sent.Load(); !a.over || len(a.samples) != 0 || n > 20<<20 { // the sockets' buffers take some
		t.Errorf("a body past the cap: over %v, %d samples kept, %d bytes taken", a.over, len(a.samples), n)
	}
	fine.answer(200, "up 1\nother 2\nup{a=\"b\"} 3\n")
	if a := f.get(context.Background(), fetch{url: fine.URL + "/metrics", read: readMetrics}, map[string]bool{"up": true}); len(a.samples) != 2 || a.rejected != 0 || a.over {
		t.Errorf("of a /metrics only the series asked for are kept: %+v", a)
	}
}

// The relay's last-seen gauge is taken from its /metrics by name, for the
// sources that ship through it. The hours counted are the host's own.
func TestRelaySource(t *testing.T) {
	h := newHost(t)
	relay := newSite(t, nil)
	seen := func(at int64) {
		relay.answer(200, fmt.Sprintf("# TYPE syslog_relay_source_last_seen_timestamp_seconds gauge\nsyslog_relay_source_last_seen_timestamp_seconds{source=\"pihole/dns\"} %s\nsyslog_relay_source_last_seen_timestamp_seconds{source=\"pihole/other\"} %d\n", strconv.FormatFloat(float64(at), 'e', -1, 64), h.now.Unix()))
	}
	const sig = "pihole/log-source/dns" // max_silence 1h, counted in the hours west was up
	seen(t0 - 30*60)
	h.start(unitRow("app", "enabled"), "--relay-metrics", relay.URL+"/metrics")
	h.want(h.cycle(), sig, statePresent)
	h.tick(31 * time.Minute)
	h.want(h.cycle(), sig, stateMissing, "no line for 61m of host up")
	seen(h.now.Unix())
	h.tick(time.Minute)
	h.cycle()
	h.tick(time.Minute)
	h.want(h.cycle(), sig, statePresent)

	// A source the relay has never seen has no series. That is not silence
	// for ever: the hours are counted from the first look.
	h.start(unitRow("app", "enabled"), "--relay-metrics", relay.URL+"/metrics")
	relay.answer(200, "syslog_relay_received_total 5\n")
	h.want(h.cycle(), sig, stateUnknown, "never seen by the relay") // not present: nobody has seen a line of it
	h.tick(60 * time.Minute)
	h.want(h.cycle(), sig, stateUnknown, "never seen by the relay")
	h.tick(time.Minute)
	h.want(h.cycle(), sig, stateMissing, "no line for")

	// A relay that cannot be read says nothing about its sources.
	for words, f := range map[string]func(){
		"answers 500":               func() { relay.answer(500, "") },
		"lines that are no samples": func() { relay.answer(200, "syslog_relay_source_last_seen_timestamp_seconds{source=\"pihole/dns\" 5\n") },
		"longer than the cap":       func() { relay.answer(200, strings.Repeat("# padding\n", 1000)) },
	} {
		h.start(unitRow("app", "enabled"), "--relay-metrics", relay.URL+"/metrics", "--max-metrics-bytes", "4096")
		f()
		h.want(h.cycle(), sig, stateUnknown, "the relay", words)
	}
	// The known gap beside it is counted, not judged.
	h.want(h.cycle(), "pihole/log-source/web", stateGap)
	h.want(h.cycle(), "west/log-source/app", stateElsewhere, "prometheus")
}

// Every job a running scheduler has: one that is refused is missing at
// once, and so is one with no success inside the window. No job at all is
// no finding.
func TestSchedulerJobs(t *testing.T) {
	h := newHost(t)
	s := newSite(t, nil)
	rows := row("job", "any", "match: \"*\"\nseries: sched_last_success_seconds\nrefused: sched_job_refused\nurl: "+s.URL+"/metrics\nmax_silence: 14d")
	const sig = "west/job/any"
	h.start(rows)
	s.answer(200, "sched_heartbeat 5\n")
	h.want(h.cycle(), sig, statePresent)
	fresh := fmt.Sprintf("sched_last_success_seconds{schedule=\"a\"} %d\nsched_job_refused{schedule=\"a\"} 0\n", t0-3600)
	s.answer(200, fresh)
	h.want(h.cycle(), sig, statePresent)
	for name, c := range map[string]struct{ text, words string }{
		"refused":    {fresh + "sched_job_refused{schedule=\"b\"} 1\n", "1 jobs refused"},
		"old":        {fresh + fmt.Sprintf("sched_last_success_seconds{schedule=\"b\"} %d\n", t0-14*86400-1), "1 jobs with no success for 14d"},
		"not a time": {fresh + "sched_last_success_seconds{schedule=\"b\"} NaN\n", "1 jobs with no success"},
		"both":       {fmt.Sprintf("sched_last_success_seconds{schedule=\"b\"} %d\nsched_job_refused{schedule=\"b\"} 1\n", t0-15*86400), "1 jobs refused"},
	} {
		h.start(rows)
		s.answer(200, c.text)
		if o := h.cycle()[sig]; o.State != stateMissing || !strings.Contains(o.Reason, c.words) {
			t.Errorf("%s: %s (%s), want missing, %q", name, o.State, o.Reason, c.words)
		}
	}
	h.start(rows)
	s.answer(503, "")
	h.want(h.cycle(), sig, stateUnknown, "the scheduler")
}
