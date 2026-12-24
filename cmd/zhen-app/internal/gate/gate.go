// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package gate is the one way into the Zhen web app: the table of its
// routes, the Host allowlist, the check that a write comes from this
// origin's page, and the guard that lets a person past, in that order.
//
// A route is closed unless the table opens it, and a closed one answers 401
// before its handler is entered. A route added later is closed until it is
// listed as open; a handler for a route that is not in the table stops the
// program.
package gate

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"path"
	"slices"
	"strings"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/web"
	"unheaded/pkg/httputil"
)

// Person is who a request is from. What stands behind it is the front's word
// (internal/front); the handlers know no more than this.
type Person interface {
	// Subject is the login name.
	Subject() string
	Roles() []string
	// CanWrite is true for an operator or an admin.
	CanWrite() bool
	// Authorize makes req, a call into zhen-agentd, this person's.
	Authorize(req *http.Request) error
}

// Route is one method on one path.
type Route struct {
	Method string
	// Path is a net/http pattern without its method. "/" is the root alone.
	Path string
	// Open: answered before a login.
	Open bool
	// ReadPost: a POST that only reads, so a viewer may send it.
	ReadPost bool
	// Scripted: a write a request with no browser header may make, so a
	// script can ask a question. It still needs a login.
	Scripted bool
}

// String is the route as testdata/routes.golden and
// scripts/zhen-lan-proof.sh write it: a value in the path is <name>.
func (r Route) String() string {
	return r.Method + " " + strings.NewReplacer("{", "<", "}", ">").Replace(r.Path)
}

// Table is every route of the app. The login routes are not here: the front
// serves them.
func Table() []Route {
	const get, post = http.MethodGet, http.MethodPost
	return []Route{
		// The page, and with it the token its script sends back (csrf.go).
		{Method: get, Path: "/", Open: true},
		{Method: get, Path: "/health", Open: true},
		// The page shell loads these before anyone has logged in.
		{Method: get, Path: "/static/", Open: true},
		{Method: get, Path: "/api/v1/highlight.css", Open: true},

		{Method: get, Path: "/view/source"},
		{Method: get, Path: "/api/v1/source"},
		{Method: post, Path: "/api/v1/highlight", ReadPost: true},

		{Method: post, Path: "/api/v1/query", Scripted: true},
		{Method: post, Path: "/api/v1/search", ReadPost: true},
		{Method: post, Path: "/api/v1/context", ReadPost: true},

		{Method: get, Path: "/api/v1/audit/recent"},
		{Method: get, Path: "/api/v1/conversations"},
		{Method: get, Path: "/api/v1/conversations/search"},
		{Method: get, Path: "/api/v1/kanban/summary"},
		{Method: get, Path: "/api/v1/runbooks/recent"},
		{Method: post, Path: "/api/v1/remember"},
		{Method: post, Path: "/api/v1/forget"},

		{Method: get, Path: "/api/v1/stats"},
		{Method: get, Path: "/api/v1/system/state"},
		{Method: get, Path: "/api/v1/trust"},
		{Method: get, Path: "/api/v1/models"},
		{Method: post, Path: "/api/v1/models/switch"},
		{Method: get, Path: "/api/v1/runbooks"},
		{Method: get, Path: "/api/v1/runbooks/{name}"},
		{Method: post, Path: "/api/v1/runbooks/{name}/execute"},
		{Method: post, Path: "/api/v1/agent/confirm"},
		{Method: post, Path: "/api/v1/kanban/create"},
		{Method: post, Path: "/api/v1/generate-file"},
	}
}

// usualBody is the most a request may send when Config does not say.
const usualBody = 1 << 20

// Config is what the gate is built from.
type Config struct {
	// AllowedHosts are the names and addresses browsers use past loopback.
	AllowedHosts []string
	// Identify is who a request is from, and whether it is from anyone: only
	// true lets a person in, so a nil in the first is nobody whatever its
	// type. Without an Identify everyone is a stranger.
	Identify func(*http.Request) (Person, bool)
	// Handlers are the routes that are built, by Route.String. A route with
	// none answers 501.
	Handlers map[string]http.Handler
	// MaxBodyBytes is the most bytes a request's body may have, on every
	// route. A handler may take less. 0: 1 MiB.
	MaxBodyBytes int
	// Log has a line for each request (logs).
	Log zerolog.Logger
}

type gate struct {
	maxBody  int64
	logs     logs
	hosts    map[string]bool
	identify func(*http.Request) (Person, bool)
	// mux has one pattern a path and no method: it finds the endpoint, and
	// the endpoint judges the method after the person.
	mux *http.ServeMux
}

// endpoint is one path and what it does for each method.
type endpoint struct {
	gate    *gate
	path    string // as a route is written
	open    bool   // every route on it is
	routes  map[string]Route
	handler map[string]http.Handler
}

// New is the whole app behind the gate. Every response it gives carries the
// closed policy (web.Closed) unless a page sets its own. The few net/http
// gives by itself, before any handler, do not: 400, 417, 431 and 501 for a
// request it cannot read. They are its own fixed plain text, with nothing of
// the request in them.
func New(cfg Config) (http.Handler, error) {
	g := &gate{
		hosts:    map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true},
		identify: cfg.Identify,
		mux:      http.NewServeMux(),
		maxBody:  int64(cfg.MaxBodyBytes),
		logs:     newLogs(cfg.Log),
	}
	if g.maxBody < 1 {
		g.maxBody = usualBody
	}
	for _, h := range cfg.AllowedHosts {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			if addr, err := netip.ParseAddr(h); err == nil {
				h = addr.String()
			}
			g.hosts[h] = true
		}
	}
	endpoints, built := map[string]*endpoint{}, 0
	for _, r := range Table() {
		e := endpoints[r.Path]
		if e == nil {
			e = &endpoint{gate: g, path: Route{Path: r.Path}.String()[1:], open: true, routes: map[string]Route{}, handler: map[string]http.Handler{}}
			endpoints[r.Path] = e
			pattern := r.Path
			if pattern == "/" {
				pattern = "/{$}" // the root alone, not every path
			}
			g.mux.Handle(pattern, e)
		}
		h, ok := cfg.Handlers[r.String()]
		switch {
		case !ok:
			h = http.HandlerFunc(notBuilt)
		case h == nil:
			return nil, fmt.Errorf("gate: the handler for %s is nil", r)
		default:
			built++
		}
		if r.Path == "/" {
			h = givesToken(h)
		}
		e.open = e.open && r.Open
		e.routes[r.Method], e.handler[r.Method] = r, h
	}
	if built != len(cfg.Handlers) {
		for name := range cfg.Handlers {
			if !slices.ContainsFunc(Table(), func(r Route) bool { return r.String() == name }) {
				return nil, fmt.Errorf("gate: a handler for %s, which is not in the route table", name)
			}
		}
	}
	return web.Closed(g), nil
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// On net/http's own writer, which it tells to close the connection. A
	// request without a body keeps none.
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = http.MaxBytesReader(w, r.Body, g.maxBody)
	}
	g.logs.follow(w, r, g.judge)
}

func (g *gate) judge(w http.ResponseWriter, r *http.Request) {
	// A browser on a name that was made to resolve here is not this origin.
	if !g.hostAllowed(r.Host) {
		refuse(w, http.StatusForbidden, "Host not allowed: set ZHEN_ALLOWED_HOSTS to serve this name")
		return
	}
	if !g.known(r) {
		refuse(w, http.StatusNotFound, "not_found")
		return
	}
	g.mux.ServeHTTP(w, r)
}

// known reports whether the request's path is one of the table's exactly as
// it is written. ServeMux would answer another spelling of one ("//health",
// "/static") with a redirect.
func (g *gate) known(r *http.Request) bool {
	p := r.URL.Path
	if !strings.HasPrefix(p, "/") {
		return false
	}
	clean := path.Clean(p)
	if strings.HasSuffix(p, "/") && clean != "/" {
		clean += "/"
	}
	if p != clean {
		return false
	}
	_, pattern := g.mux.Handler(r)
	return pattern != "" && (!strings.HasSuffix(pattern, "/") || strings.HasPrefix(p, pattern))
}

func (e *endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	route, ok := e.routes[method]
	line := entryOf(r)
	line.open = e.open || ok && route.Open
	if line.route = e.path; ok {
		line.route = route.String()
	}
	if !readOnly(r.Method) && !fromThisPage(r) && !(route.Scripted && noBrowser(r)) {
		refuse(w, http.StatusForbidden, csrfRefusal)
		return
	}
	if !line.open {
		var who Person
		known := false
		if e.gate.identify != nil {
			who, known = e.gate.identify(r)
		}
		if !known || who == nil {
			httputil.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "login_required", "login": "/auth/login"})
			return
		}
		line.subject = who.Subject()
		if !readOnly(r.Method) && !route.ReadPost && !who.CanWrite() {
			httputil.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "detail": "this needs an operator or admin login"})
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), personKey{}, who))
	}
	if !ok {
		w.Header().Set("Allow", e.allow())
		refuse(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if r.ContentLength > e.gate.maxBody {
		refuse(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the request is over %d bytes (ZHEN_MAX_BODY_BYTES)", e.gate.maxBody))
		return
	}
	e.handler[method].ServeHTTP(w, r)
}

func (e *endpoint) allow() string {
	var out []string
	for m := range e.routes {
		out = append(out, m)
		if m == http.MethodGet {
			out = append(out, http.MethodHead)
		}
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

func readOnly(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

type personKey struct{}

// PersonFrom is who the guard let in on a closed route, or nil.
func PersonFrom(ctx context.Context) Person {
	who, _ := ctx.Value(personKey{}).(Person)
	return who
}

func refuse(w http.ResponseWriter, status int, word string) {
	httputil.WriteJSON(w, status, map[string]string{"error": word})
}

// notBuilt stands in for a route whose handler has not come yet.
func notBuilt(w http.ResponseWriter, _ *http.Request) {
	refuse(w, http.StatusNotImplemented, "not_built")
}

// hostAllowed reports whether a Host header names one of the allowed hosts,
// with any port. Anything that is not a name or an address in brackets, and
// then at most a port, is not.
func (g *gate) hostAllowed(host string) bool {
	name, port, _ := strings.Cut(host, ":")
	if rest, ok := strings.CutPrefix(host, "["); ok {
		var after string
		name, after, ok = strings.Cut(rest, "]")
		addr, err := netip.ParseAddr(name)
		if !ok || err != nil || !addr.Is6() || addr.Zone() != "" {
			return false
		}
		name = addr.String()
		if port, ok = strings.CutPrefix(after, ":"); !ok && after != "" {
			return false
		}
	}
	return strings.Trim(port, "0123456789") == "" && g.hosts[strings.ToLower(name)]
}

// HealthState is what /health may say.
type HealthState struct {
	RAGReady, WellConnected, StartupFailed bool
}

// Health is open before login, so it says four things and no reason: the
// text of a failure is on /api/v1/system/state, behind the login.
func Health(state func() HealthState) http.Handler {
	type body struct {
		Status        string  `json:"status"`
		RAGReady      bool    `json:"rag_ready"`
		WellConnected bool    `json:"well_connected"`
		Error         *string `json:"error"`
	}
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s := state()
		b := body{Status: "degraded", RAGReady: s.RAGReady, WellConnected: s.WellConnected}
		if s.RAGReady {
			b.Status = "ok"
		}
		if s.StartupFailed {
			word := "startup_failed"
			b.Error = &word
		}
		httputil.WriteJSON(w, http.StatusOK, b)
	})
}
