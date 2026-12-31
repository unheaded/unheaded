// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"unheaded/pkg/httputil"
)

// mapPath answers the record behind the map page, one JSON file that
// cmd/chronicle writes on a timer. It lists open findings, so it takes the
// roles that may read the logs; the page itself holds no data.
const mapPath = "/api/v1/map"

const maxMapRecord = 8 << 20

func (s *Server) handleMap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b, err := readMapRecord(s.config.MapRecord)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.log.Error().Err(err).Msg("map record")
		}
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "no map record can be read (cmd/chronicle writes it)"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "", time.Time{}, b)
}

// readMapRecord reads the file whole and refuses one that is not JSON or is
// larger than a record ever is.
func readMapRecord(path string) (io.ReadSeeker, error) {
	if path == "" {
		return nil, fs.ErrNotExist
	}
	f, err := os.OpenInRoot(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxMapRecord+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxMapRecord || !json.Valid(b) {
		return nil, errors.New(path + ": not a record")
	}
	return bytes.NewReader(b), nil
}
