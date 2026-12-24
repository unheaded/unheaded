// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package source

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/outbound"
	"unheaded/pkg/httputil"
	"unheaded/pkg/vorclient"
)

const (
	// linesLogged is how many lines a minute the viewer writes about vor.
	linesLogged = 10
	// maxLogged is how much of a sheet's name or path is in one, in characters.
	maxLogged = 200
)

// Config is what the viewer is built from.
type Config struct {
	VorURL string
	// Timeout bounds each call to vor. A lookup by path makes two.
	Timeout time.Duration
	// HTTP asks vor; nil is vorclient's own client.
	HTTP *http.Client
	// Highlight colours the code of trusted sheets, or nil.
	Highlight Highlighter
	Log       zerolog.Logger
}

// Viewer answers GET /api/v1/source?id=<topic> and ?path=<source path>. It
// has no login of its own: internal/gate stands before it.
type Viewer struct {
	vor    *vorclient.Client
	render func(ctx context.Context, src string, highlight bool) Result
	log    zerolog.Logger // at most linesLogged a minute
}

// New returns a Viewer for the vor at cfg.VorURL.
func New(cfg Config) (*Viewer, error) {
	vor, err := vorclient.New(cfg.VorURL, cfg.HTTP)
	if err != nil {
		return nil, err
	}
	return &Viewer{vor: vor.WithTimeout(cfg.Timeout), render: NewRenderer(cfg.Highlight).Render, log: cfg.Log.Sample(&zerolog.BurstSampler{Burst: linesLogged, Period: time.Minute})}, nil
}

// trusted are the labels static/source-view.js calls trusted. Code in any
// other sheet, one without a label too, is not given to the highlighter.
var trusted = map[string]bool{vorclient.TrustCanonical: true, "local": true, "direct-user": true}

// errNoSource: no sheet of vor's has the path asked for.
var errNoSource = errors.New("no hit with that source path")

// errNotText: vor answered with a sheet whose content is not text.
var errNotText = errors.New("content is not text")

// body is the reply. The page reads every field but total_matches.
type body struct {
	ID           string    `json:"id"`
	Source       string    `json:"source"`
	Type         string    `json:"type"`
	Trust        string    `json:"trust"`
	Label        string    `json:"label"`
	Title        string    `json:"title"`
	Category     string    `json:"category"`
	Content      string    `json:"content"`
	HTML         *string   `json:"html"` // null: show content
	Outline      []Heading `json:"outline"`
	Notes        []string  `json:"notes"`
	TotalMatches int       `json:"total_matches"`
}

func (v *Viewer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id, path := strings.TrimSpace(q.Get("id")), strings.TrimSpace(q.Get("path"))
	var t *vorclient.Topic
	var err error
	switch {
	case id != "":
		t, err = v.byName(r.Context(), id)
	case path != "":
		t, err = v.byPath(r.Context(), path)
	default:
		refuse(w, http.StatusBadRequest, "id or path required")
		return
	}
	switch {
	case errors.Is(err, errNotText):
		// Nothing of vor's reply is shown, its labels neither.
		empty := ""
		httputil.WriteJSON(w, http.StatusOK, body{ID: id, Source: path, HTML: &empty, Outline: []Heading{}, Notes: []string{noteNotText}, TotalMatches: 1})
	case errors.Is(err, errNoSource):
		refuse(w, http.StatusNotFound, "no such source")
	case errors.Is(err, vorclient.ErrNotFound):
		refuse(w, http.StatusNotFound, "no such topic")
	case errors.Is(err, vorclient.ErrTooLarge):
		v.log.Warn().Str("id", clip(id)).Str("path", clip(path)).Msg("source viewer: vor's answer is too large and is not shown")
		refuse(w, http.StatusBadGateway, "the retrieval service's answer is too large to show")
	case err != nil:
		if r.Context().Err() == nil { // else the browser left
			v.log.Warn().Str("reason", reason(err)).Msg("source viewer: vor did not answer")
		}
		refuse(w, http.StatusServiceUnavailable, "the retrieval service did not answer")
	default:
		res := v.tryRender(r.Context(), t)
		if r.Context().Err() != nil {
			return // the browser left, and res may be empty
		}
		httputil.WriteJSON(w, http.StatusOK, body{
			ID: t.Name, Source: t.SourcePath, Type: t.SourceKind, Trust: t.SourceTrust, Label: t.SourceLabel, Title: t.Title,
			Category: t.Category, Content: t.Content, HTML: res.HTML, Outline: res.Outline, Notes: res.Notes, TotalMatches: 1,
		})
	}
}

// clip is the first maxLogged characters of s, for the log.
func clip(s string) string {
	if r := []rune(s); len(r) > maxLogged {
		return string(r[:maxLogged]) + "…"
	}
	return s
}

// reason is why vor did not answer, without the name or the path that was asked
// for: they are what a browser sent. vorclient writes "vor <endpoint>: <why>",
// and the endpoint, being escaped, holds no space.
func reason(err error) string {
	why := outbound.Reason(err).Error()
	if strings.HasPrefix(why, "vor /") {
		_, why, _ = strings.Cut(why, ": ")
	}
	return why
}

func refuse(w http.ResponseWriter, status int, word string) {
	httputil.WriteJSON(w, status, map[string]string{"error": word})
}

// byName is the sheet of exactly that name: vor may answer an unknown name
// with its nearest sheet, and vorclient refuses that.
func (v *Viewer) byName(ctx context.Context, name string) (*vorclient.Topic, error) {
	t, err := v.vor.Topic(ctx, name)
	return t, shape(err)
}

// byPath is the first sheet a search for the path finds that has it.
func (v *Viewer) byPath(ctx context.Context, path string) (*vorclient.Topic, error) {
	hits, err := v.vor.Search(ctx, path, vorclient.SearchOptions{})
	if err != nil {
		return nil, err
	}
	for _, h := range hits {
		if h.SourcePath != path || h.Topic == "" {
			continue
		}
		t, err := v.vor.TopicFor(ctx, h.Category, h.Topic)
		if err != nil {
			return nil, shape(err)
		}
		if t.Name != h.Topic || t.SourcePath != path {
			return nil, vorclient.ErrNotFound
		}
		return t, nil
	}
	return nil, errNoSource
}

// shape sorts out a reply that is JSON but not a topic. One whose content is
// not text is a sheet with nothing to show; any other is not the sheet.
func shape(err error) error {
	var wrong *json.UnmarshalTypeError
	switch {
	case !errors.As(err, &wrong):
		return err
	case wrong.Field == "content":
		return errNotText
	}
	return vorclient.ErrNotFound
}

// tryRender: a fault in the renderer must not make a sheet unreadable.
func (v *Viewer) tryRender(ctx context.Context, t *vorclient.Topic) (res Result) {
	defer func() {
		if p := recover(); p != nil {
			// A panic's value can hold a part of the sheet; the runtime's own
			// do not.
			e := v.log.Error().Str("id", t.Name)
			if err, ok := p.(runtime.Error); ok {
				e = e.Err(err)
			}
			e.Msg("source viewer: render failed")
			res = unrendered(noteFailed)
		}
	}()
	return v.render(ctx, t.Content, trusted[t.SourceTrust])
}
