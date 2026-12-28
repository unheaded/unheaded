// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package verdict

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/tyrin/internal/signed"
	"unheaded/pkg/auth"
	"unheaded/pkg/gungnir"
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
	// Signer signs the verdict set at /api/v1/export (TYRIN_EXPORT_KEY_FILE).
	// Nil: the route answers 503 and names the key; nothing else changes.
	Signer *gungnir.Signer
}

// Server is the API and page. Authentication, RBAC, security headers and
// metrics wrap it in cmd/tyrin (pkg/auth, pkg/bff, pkg/httputil): every
// route but the page's static files needs a login or a service token, and
// a verdict needs a person (admin or operator), never a service.
type Server struct {
	cat   *Catalog
	store VerdictStore
	cfg   Config

	exportMu  sync.Mutex // one signature per verdict set, however many ask
	exportSeq uint64
	exportEnv []byte
}

// NewServer wires the catalog and store.
func NewServer(cat *Catalog, store VerdictStore, cfg Config) *Server {
	return &Server{cat: cat, store: store, cfg: cfg}
}

const maxBody = 16 << 10

// Bounds of GET /api/v1/audit: the rows of one answer.
const (
	DefaultAuditPage = 100
	MaxAuditPage     = 1000
	auditTimeout     = 5 * time.Second
)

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
	mux.HandleFunc("GET /api/v1/export", s.getSignedExport)
	mux.HandleFunc("GET /api/v1/audit", s.getAudit)
	mux.HandleFunc("POST /api/v1/verdicts/{id}", s.postVerdict)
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
	// Stale says that the store does not answer and the verdicts are those it
	// gave at ReadAt, AgeSeconds before this answer. All three are left out
	// while the store answers.
	Stale      bool       `json:"stale,omitempty"`
	ReadAt     *time.Time `json:"verdicts_read_at,omitempty"`
	AgeSeconds int64      `json:"age_seconds,omitempty"`
}

// HeaderReadAt is on every answer made of verdicts that could not be read
// anew: when they were read (RFC 3339, UTC).
const HeaderReadAt = "Tyrin-Verdicts-Read-At"

// snapshot is the store's, and when it was read if that is not now. An
// answer that is not of now says so in a header and is not kept.
func (s *Server) snapshot(w http.ResponseWriter) (map[string]State, uint64, time.Time) {
	snap, seq, readAt := s.aged()
	if !readAt.IsZero() {
		w.Header().Set(HeaderReadAt, readAt.UTC().Format(time.RFC3339))
		w.Header().Set("Cache-Control", "no-store")
	}
	return snap, seq, readAt
}

func (s *Server) aged() (map[string]State, uint64, time.Time) {
	if a, ok := s.store.(AgedReader); ok {
		return a.SnapshotAged()
	}
	snap, seq := s.store.Snapshot()
	return snap, seq, time.Time{}
}

func (s *Server) getState(w http.ResponseWriter, r *http.Request) {
	snap, seq, readAt := s.snapshot(w)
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
	resp := stateResp{
		Snapshot: s.cat.Snapshot, Source: s.cat.Source, Rubric: s.cat.Rubric,
		Caveats: s.cat.Caveats, Items: s.cat.ItemsJSON(), Recs: s.cat.Recs,
		Verdicts: snap, Counts: s.cat.Summarise(snap), Writable: writable, Seq: seq,
	}
	if !readAt.IsZero() { // no ETag: the age is new with every answer
		readAt = readAt.UTC()
		resp.Stale, resp.ReadAt, resp.AgeSeconds = true, &readAt, max(0, int64(now().Sub(readAt)/time.Second))
		httputil.WriteJSON(w, http.StatusOK, resp)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache, private")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

func (s *Server) getExport(w http.ResponseWriter, _ *http.Request) {
	snap, _, readAt := s.snapshot(w)
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	if !readAt.IsZero() {
		_, _ = fmt.Fprintf(w, "> The verdicts could not be read anew. These were read at %s, %s ago.\n\n",
			readAt.UTC().Format(time.RFC3339), max(0, now().Sub(readAt)).Truncate(time.Second))
	}
	_ = WriteMarkdown(w, s.cat, snap)
}

// NoExportKey is what a signed route answers on a host with no export key.
const NoExportKey = "no export key on this host: make one (unheaded-keygen -algo mldsa87 -owner unheaded-tyrin tyrin-export) and name it in TYRIN_EXPORT_KEY_FILE"

// getSignedExport serves the verdict set in a signed envelope (ADR-113 R5,
// R6): what a gate reads where it cannot reach the service. Any caller who
// may read the state may read it. It is signed once per verdict set, so
// asking again costs no signature.
func (s *Server) getSignedExport(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Signer == nil {
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": NoExportKey})
		return
	}
	env, seq, err := s.signedExport(w)
	if err != nil {
		s.cfg.Log.Error().Err(err).Msg("sign the verdict export")
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not sign the export"})
		return
	}
	etag := `"export-` + strconv.FormatUint(seq, 10) + `"`
	w.Header().Set("ETag", etag)
	if w.Header().Get(HeaderReadAt) == "" {
		w.Header().Set("Cache-Control", "no-cache, private")
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="third-party-verdicts.json"`)
	_, _ = w.Write(env)
}

func (s *Server) signedExport(w http.ResponseWriter) ([]byte, uint64, error) {
	s.exportMu.Lock()
	defer s.exportMu.Unlock()
	snap, seq, at := s.snapshot(w)
	if at.IsZero() { // the document's time is when its verdicts were read
		at = now()
	}
	if s.exportEnv != nil && seq == s.exportSeq {
		return s.exportEnv, seq, nil
	}
	payload, err := BuildExport(s.cat, snap, seq, s.store.Source(), at).JSON()
	if err != nil {
		return nil, 0, err
	}
	env, err := signed.Sign(s.cfg.Signer, signed.PurposeVerdicts, payload)
	if err != nil {
		return nil, 0, err
	}
	s.exportSeq, s.exportEnv = seq, env
	s.cfg.Log.Info().Str("event", "tyrin.export").Uint64("seq", seq).Int("bytes", len(env)).Msg("verdict export signed")
	return env, seq, nil
}

var errAuditReaders = errors.New("the audit rows are for a logged-in person with admin or operator")

// getAudit serves the audit table, newest first: who changed which verdict
// and when (ADR-113 R8). It names people, so it is for the people who may
// change a verdict, not for every reader and never for a service.
func (s *Server) getAudit(w http.ResponseWriter, r *http.Request) {
	id := auth.IdentityFromContext(r.Context())
	if id == nil || id.Subject == "" || id.ServiceSubject() != "" || (!id.HasRole("admin") && !id.HasRole("operator")) {
		httputil.WriteJSON(w, http.StatusForbidden, map[string]string{"error": errAuditReaders.Error()})
		return
	}
	ar, ok := s.store.(AuditReader)
	if !ok {
		httputil.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "this store keeps no audit table (TYRIN_STORE=" + s.store.Source() + "): its log is the record"})
		return
	}
	q := r.URL.Query()
	limit, before := DefaultAuditPage, int64(0)
	if v, given, err := oneInt(q["limit"]); err != nil || (given && v < 1) {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "limit: a number from 1 to " + strconv.Itoa(MaxAuditPage)})
		return
	} else if given {
		limit = int(min(v, MaxAuditPage))
	}
	if v, given, err := oneInt(q["before"]); err != nil || (given && v < 1) {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "before: the id of an audit row"})
		return
	} else if given {
		before = v
	}
	ctx, cancel := context.WithTimeout(r.Context(), auditTimeout)
	defer cancel()
	rows, err := ar.Audit(ctx, limit, before)
	if err != nil {
		s.cfg.Log.Error().Err(err).Msg("read the audit table")
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the audit table does not answer"})
		return
	}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	var next int64
	if len(rows) == limit && limit > 0 {
		next = rows[len(rows)-1].ID
	}
	s.cfg.Log.Debug().Str("event", "tyrin.audit.read").Str("by", id.Subject).Int("rows", len(rows)).Msg("audit read")
	w.Header().Set("Cache-Control", "no-store")
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"rows": rows, "next_before": next})
}

// oneInt reads a query parameter given at most once as a decimal number.
func oneInt(vs []string) (v int64, given bool, err error) {
	switch len(vs) {
	case 0:
		return 0, false, nil
	case 1:
		v, err = strconv.ParseInt(vs[0], 10, 64)
		return v, true, err
	}
	return 0, true, errors.New("given twice")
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
	// How the caller logged in and with which roles goes into the verdict's
	// audit row, from the verified identity, never from the request.
	origin := Origin{Method: id.Extra["auth_method"], Roles: id.Roles}
	st, changed, err := s.store.RecordAs(e, origin)
	switch {
	case errors.Is(err, ErrUnknownID):
		httputil.WriteJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	case errors.Is(err, ErrBadInput):
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	case errors.Is(err, ErrUnsure):
		s.cfg.Log.Error().Err(err).Str("id", e.ID).Msg("record verdict: not known whether it was kept")
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": ErrUnsure.Error(), "unsure": true})
		return
	case err != nil:
		s.cfg.Log.Error().Err(err).Str("id", e.ID).Msg("record verdict")
		httputil.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save"})
		return
	}
	if changed {
		method, _ := origin.Clean()
		s.cfg.Log.Info().Str("event", "tyrin.verdict").Str("id", e.ID).Str("v", string(e.V)).
			Str("by", e.By).Str("auth_method", method).Int("note_chars", len([]rune(e.Note))).Msg("verdict recorded")
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"changed": changed, "state": st})
}
