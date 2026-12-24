// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package highlight

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"unheaded/pkg/httputil"
)

//go:embed highlight.css
var stylesheet []byte

// Stylesheet serves the rules for the classes, for code in Zhen's answers and
// in the source viewer.
func Stylesheet() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write(stylesheet) // a failed write means the client left
	})
}

// Handler answers {"blocks": [{"lang": "go", "code": "..."}, ...]} with
// {"html": [...]}: one entry a block, null where it stays plain. maxBody is
// the most bytes it reads. Nothing is stored and nothing is run.
func Handler(maxBody int64) http.Handler {
	refuse := func(w http.ResponseWriter, status int, word string) {
		httputil.WriteJSON(w, status, map[string]string{"error": word})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			refuse(w, http.StatusRequestEntityTooLarge, "body_too_large")
			return
		}
		ctype, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		blocks, n, ok := decodeBlocks(body)
		if err != nil || ctype != "application/json" || !ok {
			refuse(w, http.StatusBadRequest, "blocks must be a list")
			return
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"html": highlightBlocks(blocks, n)})
	})
}

// decodeBlocks is the first MaxBlocks entries of the body's list and how many
// it has: the rest of a list of a million is counted, not kept.
func decodeBlocks(body []byte) ([]block, int, bool) {
	// Maps, not structs: a struct would take "Blocks" and "LANG" too.
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return nil, 0, false
	}
	list := json.NewDecoder(bytes.NewReader(top["blocks"]))
	if t, err := list.Token(); err != nil || t != json.Delim('[') {
		return nil, 0, false
	}
	var blocks []block
	n := 0
	for ; list.More(); n++ {
		var raw json.RawMessage
		if list.Decode(&raw) != nil {
			return nil, 0, false
		}
		if n < MaxBlocks {
			blocks = append(blocks, decodeBlock(raw))
		}
	}
	return blocks, n, true
}

func decodeBlock(raw []byte) block {
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return block{}
	}
	info, isInfo := fields["lang"].(string)
	code, isCode := fields["code"].(string)
	return block{info: info, code: code, ok: isInfo && isCode}
}
