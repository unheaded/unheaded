// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chain

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

// Anchor is what one check saw of a whole chain: hashes and counts, never a
// row. Kept where no login of the database can write, it shows what the chain
// cannot: a tail cut off, or the chain written again from some row on. On the
// same host it settles nothing against root, who can write the table, the
// anchor and this program; only a copy that has left the host does.
type Anchor struct {
	At           time.Time `json:"at"`
	Seq          int64     `json:"seq"`  // the newest row's place; 0 before version 2
	Rows         int64     `json:"rows"` // version 2 rows
	Hash         string    `json:"hash"` // the newest row's hash; "" before version 2
	LegacyRows   int64     `json:"legacy_rows"`
	LegacyDigest string    `json:"legacy_digest"`
}

func (a Anchor) when() string { return a.At.UTC().Format(time.RFC3339) }

var hashRE = regexp.MustCompile(`^[0-9a-f]{96}$`)

func (a Anchor) check() error {
	switch {
	case a.At.IsZero():
		return errors.New("no time")
	case a.Seq < 0 || a.Rows < 0 || a.LegacyRows < 0:
		return errors.New("a negative count")
	case a.Seq > 0 && !hashRE.MatchString(a.Hash), a.Seq == 0 && a.Hash != "":
		return errors.New("the hash does not fit")
	case !hashRE.MatchString(a.LegacyDigest):
		return errors.New("no digest of the version 1 rows")
	}
	return nil
}

// maxLine is past any line of either file.
const maxLine = 4096

// ReadAnchor reads the one anchor of a file. Anything else in it is an error:
// a file that cannot be read is not a chain that agrees with it.
func ReadAnchor(r io.Reader) (*Anchor, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxLine))
	if err != nil {
		return nil, err
	}
	var a Anchor
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&a); err == nil {
		err = a.check()
	}
	if _, more := dec.Token(); err == nil && !errors.Is(more, io.EOF) {
		err = errors.New("more than one")
	}
	if err != nil {
		return nil, fmt.Errorf("not an anchor: %w", err)
	}
	return &a, nil
}

// WriteAnchor puts a in the place of the file's last one, whole or not at all.
func WriteAnchor(dir *os.Root, file string, a Anchor) error {
	if err := a.check(); err != nil {
		return err
	}
	line, err := json.Marshal(a)
	if err != nil {
		return err
	}
	tmp := file + ".new"
	f, err := dir.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return dir.Rename(tmp, file)
}

var markRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ReadAccepted reads the breaks a person has looked into and accepted: a mark
// and the reason on each line, # for a remark. A mark names one break of one
// row; the same row changed again has another.
func ReadAccepted(r io.Reader) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, maxLine)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		mark, reason, _ := strings.Cut(line, " ")
		if reason = strings.TrimSpace(reason); !markRE.MatchString(mark) || reason == "" {
			return nil, fmt.Errorf("line %d: want a mark of 32 hex digits and the reason it is accepted", n)
		}
		out[mark] = reason
	}
	return out, sc.Err()
}
