// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package content is what a person writes by hand: the milestones, the map, the
// words. Every dated entry names a source, and the build checks that it exists.
// The file belongs to one deployment and is not in the repository: it says what
// its owner has left to do.
package content

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// Tags: may leave the house, may not, is
// replaced by that field's text on the public page. A field with no tag stops
// the build (package record). Vis must be "public" or "private" on every item.

type Content struct {
	Ages     []Age      `json:"ages"`
	Tracks   []Track    `json:"tracks"`
	Series   []Series   `json:"series"`
	Places   []Place    `json:"places"`
	Ahead    []Ahead    `json:"ahead"`
	Queue    []Queue    `json:"queue"`
	UPC      []Step     `json:"upc"`
	LetGo    []LetGo    `json:"let_go"`
	Plans    []Plan     `json:"plans,omitempty"`
	Sittings []Sitting  `json:"sittings,omitempty"`
	SatLog   []Sat      `json:"sat_log,omitempty"`
	Asks     []Ask      `json:"asks,omitempty"`
	Order    []Order    `json:"order,omitempty"`
	Gaps     []Gap      `json:"gaps,omitempty"`
	Seats    []Seat     `json:"seats,omitempty"`
	Dates    []DateItem `json:"dates,omitempty"`
	Built    []BuiltADR `json:"built,omitempty"`
	Labels   []Label    `json:"labels,omitempty"`
	Notes    []Note     `json:"notes,omitempty"`
}

type Age struct {
	From  string `json:"from"`
	To    string `json:"to"` // "" while it runs
	Short string `json:"short"`
	Name  string `json:"name"`
}
type Track struct {
	Name  string `json:"name"`
	Items []Mile `json:"items"`
}
type Mile struct {
	Date   string `json:"date"`
	Label  string `json:"label"`
	State  string `json:"state"` // done, open, outage
	Detail string `json:"detail,omitempty"`
	Src    string `json:"src"`
}
type Series struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Label  string `json:"label"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	Src    string `json:"src"`
}
type Place struct {
	X     int    `json:"x"`
	Y     int    `json:"y"`
	Name  string `json:"name"`
	Sub   string `json:"sub"`
	Date  string `json:"date"`
	State string `json:"state"`
	Icon  string `json:"icon"`
	Road  bool   `json:"road"` // on the red road, in list order
	Say   string `json:"say"`
	Src   string `json:"src"`
}
type Ahead struct {
	X    int `json:"x"`
	Y    int `json:"y"`
	Plan int `json:"plan"`
}
type Queue struct {
	Name   string `json:"name"`
	Does   string `json:"does"`
	Closed bool   `json:"closed"`
	Note   string `json:"note,omitempty"`
}
type Step struct {
	Step string `json:"step"`
	Done bool   `json:"done"`
	Note string `json:"note"`
	When string `json:"when,omitempty"`
}
type LetGo struct {
	When string `json:"when"`
	What string `json:"what"`
	Why  string `json:"why"`
	Src  string `json:"src"`
}
type Plan struct {
	Name string `json:"name"`
	Open string `json:"open"`
}
type Sitting struct {
	Phase  int    `json:"phase"` // S-ROLL-CALL phase number
	Name   string `json:"name"`
	Length string `json:"length"`
}
type Sat struct {
	Date  string  `json:"date"`
	Hours float64 `json:"hours"`
}
type Ask struct {
	ID        string `json:"id"`
	Question  string `json:"question"`
	Recommend string `json:"recommend"`
}
type Order struct {
	Do  string `json:"do"`
	Why string `json:"why"`
	By  string `json:"by,omitempty"`
}
type Gap struct {
	Gap    string `json:"gap"`
	Do     string `json:"do"`
	Effort string `json:"effort"`
}
type Seat struct {
	Seat string `json:"seat"`
	Word string `json:"word"`
}
type DateItem struct {
	Date string `json:"date"`
	What string `json:"what"`
}
type BuiltADR struct {
	Num  string `json:"num"`
	What string `json:"what"`
}
type Label struct {
	Key  string `json:"key"`
	Host string `json:"host"`
	Text string `json:"text"`
}
type Note struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Load reads b. Unknown fields are refused, so that a misspelt one does not
// pass as a missing one.
func Load(b []byte) (*Content, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	c := &Content{}
	if err := d.Decode(c); err != nil {
		return nil, fmt.Errorf("content: %w", err)
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("content: text after the end")
	}
	return c, nil
}
