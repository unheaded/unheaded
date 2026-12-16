// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package verdict

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"strconv"
	"strings"

	"github.com/rs/zerolog"

	"unheaded/pkg/auth"
	"unheaded/pkg/httputil"
)

//go:embed web/index.html web/app.css web/app.js
var webFS embed.FS

// Config controls the HTTP surface.
type Config struct {
	// ReadOnly refuses every write (TYRIN_READ_ONLY).
	ReadOnly bool
	// Log receives one line per recorded verdict (info) and per refused
	// write (debug): ADR-113 R8.
	Log zerolog.Logger
}

// Server is the API and page. Authentication, RBAC, security headers and
// metrics wrap it in cmd/tyrin (pkg/auth, pkg/bff, pkg/httputil): every
// route but the page's static files needs a login or a service token, and
// a verdict needs a person (admin or operator), never a service.
type Server struct {
	cat   *Catalog
	store VerdictStore
	cfg   Config
}

// NewServer wires the catalog and store.
func NewServer(cat *Catalog, store VerdictStore, cfg Config) *Server {
	return &Server{cat: cat, store: store, cfg: cfg}
}

const maxBody = 16 << 10

// StaticPaths are the page's files: open to anyone, they hold no data.
var StaticPaths = []string{"/app.css", "/app.js"}

// Register mounts the page and the API on mux.
func (s *Server) Register(mux *http.ServeMux) {
	web, _ := fs.Sub(webFS, "web")
	static := http.FileServerFS(web)
	mux.Handle("GET /{$}", static)
	mux.Handle("GET /app.css", static)
	mux.Handle("GET /app.js", static)
	mux.HandleFunc("GET /api/v1/state", s.getState)
	mux.HandleFunc("GET /api/v1/export.md", s.getExport)
	mux.HandleFunc("POST /api/v1/verdicts/{id}", s.postVerdict)
}

// Ready reports whether the store answers (for /ready).
func (s *Server) Ready() bool {
	_, _ = s.store.Snapshot()
	return true
}

type stateResp struct {
	Snapshot string            `json:"snapshot"`
	Source   string            `json:"source"`
	Rubric   string            `json:"rubric"`
	Caveats  map[string]string `json:"caveats"`
	Items    json.RawMessage   `json:"items"`
	Recs     map[string]Rec    `json:"recs"`
	Verdicts map[string]State  `json:"verdicts"`
	Counts   Counts            `json:"counts"`
	Writable bool              `json:"writable"` // this caller may record verdicts
	Seq      uint64            `json:"seq"`
}

func (s *Server) getState(w http.ResponseWriter, r *http.Request) {
	snap, seq := s.store.Snapshot()
	writable := s.mayWrite(r) == nil
	// The ETag carries the caller's write right too, so a login changes it.
	etag := `"` + strconv.FormatUint(seq, 10) + "-" + strconv.FormatBool(writable) + `"`
	// The dashboard shows no history (ADR-163), and it only grows.
	if r.URL.Query().Get("history") == "none" {
		for id, st := range snap {
			st.History = nil
			snap[id] = st
		}
		etag = strings.TrimSuffix(etag, `"`) + `-short"`
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache, private")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, stateResp{
		Snapshot: s.cat.Snapshot, Source: s.cat.Source, Rubric: s.cat.Rubric,
		Caveats: s.cat.Caveats, Items: s.cat.ItemsJSON(), Recs: s.cat.Recs,
		Verdicts: snap, Counts: s.cat.Summarise(snap), Writable: writable, Seq: seq,
	})
}

func (s *Server) getExport(w http.ResponseWriter, _ *http.Request) {
	snap, _ := s.store.Snapshot()
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	_ = WriteMarkdown(w, s.cat, snap)
}

type postReq struct {
	V    Verdict `json:"v"`
	Note string  `json:"note"`
}

var (
	errReadOnly  = errors.New("read-only")
	errNoPerson  = errors.New("a verdict needs a logged-in person (admin or operator)")
	errByService = errors.New("a service cannot record a verdict")
)

// mayWrite is nil when the caller may record a verdict: a person (a user
// token, a session or an API key) with the admin or operator role. A
// service token is refused even though RBAC lets services write elsewhere:
// a verdict is Stevie's decision, not a program's.
func (s *Server) mayWrite(r *http.Request) error {
	if s.cfg.ReadOnly {
		return errReadOnly
	}
	id := auth.IdentityFromContext(r.Context())
	switch {
	case id == nil || id.Subject == "":
		return errNoPerson
	case id.ServiceSubject() != "":
		return errByService
	case !id.HasRole("admin") && !id.HasRole("operator"):
		return errNoPerson
	}
	return nil
}

func (s *Server) postVerdict(w http.ResponseWriter, r *http.Request) {
	if err := s.mayWrite(r); err != nil {
		s.cfg.Log.Debug().Str("id", r.PathValue("id")).Err(err).Msg("verdict refused")
		httputil.WriteJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}
	// CSRF, on top of pkg/bff's X-Requested-With rule for cookie writes: JSON
	// only, and a browser that says the request is cross-site is refused.
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		httputil.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "cross-site request"})
		return
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		httputil.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "content-type must be application/json"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var req postReq
	if err := dec.Decode(&req); err != nil {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	id := auth.IdentityFromContext(r.Context())
	e := Event{ID: r.PathValue("id"), V: req.V, Note: req.Note, By: id.Subject, At: now()}
	st, changed, err := s.store.Record(e)
	switch {
	case errors.Is(err, ErrUnknownID):
		httputil.WriteJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	case errors.Is(err, ErrBadInput):
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	case err != nil:
		s.cfg.Log.Error().Err(err).Str("id", e.ID).Msg("record verdict")
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save"})
		return
	}
	if changed {
		s.cfg.Log.Info().Str("event", "tyrin.verdict").Str("id", e.ID).Str("v", string(e.V)).
			Str("by", e.By).Int("note_chars", len([]rune(e.Note))).Msg("verdict recorded")
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"changed": changed, "state": st})
}
