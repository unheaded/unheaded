// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"io/fs"
	"net/http"
	"path"
)

// Files serves the files of fsys like http.FileServer, but lists no
// directory: one without an index.html is not found. A listing tells a
// stranger every file beside the ones the pages load.
func Files(fsys http.FileSystem) http.Handler { return http.FileServer(noListing{fsys}) }

type noListing struct{ http.FileSystem }

func (n noListing) Open(name string) (http.File, error) {
	f, err := n.FileSystem.Open(name)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !fi.IsDir() {
		return f, nil
	}
	index, err := n.FileSystem.Open(path.Join(name, "index.html"))
	if err != nil {
		_ = f.Close()
		return nil, fs.ErrNotExist
	}
	_ = index.Close()
	return f, nil
}
