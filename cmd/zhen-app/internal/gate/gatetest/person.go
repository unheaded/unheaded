// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package gatetest is a logged-in person for tests. No program imports it.
package gatetest

import (
	"net/http"
	"slices"
)

// Person is a gate.Person with nothing behind it.
type Person struct {
	Name     string
	RoleList []string
	// Bearer is what Authorize presents; the daemon a test runs decides what
	// it means.
	Bearer string
}

// Operator may write; Viewer may not.
func Operator() Person {
	return Person{Name: "olga", RoleList: []string{"operator"}, Bearer: "test-olga"}
}

// Viewer reads only.
func Viewer() Person { return Person{Name: "vic", RoleList: []string{"observer"}, Bearer: "test-vic"} }

// Subject is the login name.
func (p Person) Subject() string { return p.Name }

// Roles are the person's roles.
func (p Person) Roles() []string { return slices.Clone(p.RoleList) }

// CanWrite is true for an operator or an admin.
func (p Person) CanWrite() bool {
	return slices.Contains(p.RoleList, "operator") || slices.Contains(p.RoleList, "admin")
}

// Authorize puts the person's token on a request.
func (p Person) Authorize(req *http.Request) error {
	req.Header.Set("Authorization", "Bearer "+p.Bearer)
	return nil
}
