// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package scim is the small part of SCIM 2.0 (RFC 7643, RFC 7644) the
// issuer serves to an adopter's provider (ADR-158 section 3, S-FEDERATE
// Phase 6): the User and Group resources, a filter of one equality on
// userName or externalId, and PATCH of the attributes a provider changes
// when it provisions and removes people. Nothing here builds SQL: the
// filter becomes a struct, and the store runs one of two fixed queries.
package scim

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// Schema URNs.
const (
	SchemaUser       = "urn:ietf:params:scim:schemas:core:2.0:User"
	SchemaGroup      = "urn:ietf:params:scim:schemas:core:2.0:Group"
	SchemaList       = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	SchemaError      = "urn:ietf:params:scim:api:messages:2.0:Error"
	SchemaPatchOp    = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	SchemaSPConfig   = "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"
	SchemaSchema     = "urn:ietf:params:scim:schemas:core:2.0:Schema"
	SchemaEnterprise = "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
)

// The two attributes a filter may name.
const (
	AttrUserName   = "userName"
	AttrExternalID = "externalId"
)

const (
	maxValue      = 256
	maxField      = 255
	maxEmail      = 320
	maxOperations = 100
	maxMembers    = 1000
)

// scimType values (RFC 7644 section 3.12).
var (
	ErrInvalidFilter = errors.New("invalidFilter")
	ErrInvalidPath   = errors.New("invalidPath")
	ErrInvalidSyntax = errors.New("invalidSyntax")
	ErrInvalidValue  = errors.New("invalidValue")
	ErrMutability    = errors.New("mutability")
)

// ScimType is the scimType of an error from this package, or "".
func ScimType(err error) string {
	for _, e := range []error{ErrInvalidFilter, ErrInvalidPath, ErrInvalidSyntax, ErrInvalidValue, ErrMutability} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return ""
}

// Filter is the one comparison served: attribute eq value.
type Filter struct {
	Attr  string
	Value string
}

// ParseFilter reads `<userName|externalId> eq "<value>"`: attribute and
// operator case-insensitive, single spaces, a JSON-style string with \"
// and \\ as its only escapes, at most 256 bytes. Anything else is
// ErrInvalidFilter.
func ParseFilter(s string) (Filter, error) {
	bad := func(why string) (Filter, error) { return Filter{}, fmt.Errorf("%w: %s", ErrInvalidFilter, why) }
	attr, rest, ok := strings.Cut(s, " ")
	if !ok {
		return bad("want: attribute eq \"value\"")
	}
	var f Filter
	switch strings.ToLower(attr) {
	case "username":
		f.Attr = AttrUserName
	case "externalid":
		f.Attr = AttrExternalID
	default:
		return bad("only userName and externalId may be filtered")
	}
	op, rest, ok := strings.Cut(rest, " ")
	if !ok || !strings.EqualFold(op, "eq") {
		return bad("only eq is served")
	}
	if len(rest) < 2 || rest[0] != '"' {
		return bad("the value is a quoted string")
	}
	var b strings.Builder
	i := 1
	for ; i < len(rest); i++ {
		c := rest[i]
		switch {
		case c == '"':
			if i != len(rest)-1 {
				return bad("text after the value")
			}
			if b.Len() > maxValue {
				return bad("a value over 256 bytes")
			}
			if !utf8.ValidString(b.String()) {
				return bad("not UTF-8")
			}
			f.Value = b.String()
			return f, nil
		case c == '\\':
			if i+1 >= len(rest) || (rest[i+1] != '"' && rest[i+1] != '\\') {
				return bad("the only escapes are \\\" and \\\\")
			}
			i++
			b.WriteByte(rest[i])
		case c < 0x20 || c == 0x7f:
			return bad("a control character")
		default:
			b.WriteByte(c)
		}
		if b.Len() > maxValue {
			return bad("a value over 256 bytes")
		}
	}
	return bad("an unterminated string")
}

// Email is one entry of emails.
type Email struct {
	Value   string `json:"value"`
	Type    string `json:"type,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// Meta is a resource's meta.
type Meta struct {
	ResourceType string `json:"resourceType"`
	Created      string `json:"created,omitempty"`
	LastModified string `json:"lastModified,omitempty"`
	Location     string `json:"location,omitempty"`
}

// User is the User resource, as served and as read.
type User struct {
	Schemas     []string `json:"schemas"`
	ID          string   `json:"id,omitempty"`
	ExternalID  string   `json:"externalId,omitempty"`
	UserName    string   `json:"userName"`
	DisplayName string   `json:"displayName,omitempty"`
	Active      *bool    `json:"active,omitempty"`
	Emails      []Email  `json:"emails,omitempty"`
	Groups      []Member `json:"groups,omitempty"`
	Meta        *Meta    `json:"meta,omitempty"`
}

// PrimaryEmail is the primary address, or the first.
func (u User) PrimaryEmail() string {
	for _, e := range u.Emails {
		if e.Primary {
			return e.Value
		}
	}
	if len(u.Emails) > 0 {
		return u.Emails[0].Value
	}
	return ""
}

// Member is a group member (or a user's group).
type Member struct {
	Value   string `json:"value"`
	Display string `json:"display,omitempty"`
}

// Group is the Group resource: a group ID of the provider's roles table.
type Group struct {
	Schemas     []string `json:"schemas"`
	ID          string   `json:"id"`
	ExternalID  string   `json:"externalId,omitempty"`
	DisplayName string   `json:"displayName"`
	Members     []Member `json:"members,omitempty"`
	Meta        *Meta    `json:"meta,omitempty"`
}

// ListResponse is a query's answer.
type ListResponse struct {
	Schemas      []string `json:"schemas"`
	TotalResults int      `json:"totalResults"`
	StartIndex   int      `json:"startIndex"`
	ItemsPerPage int      `json:"itemsPerPage"`
	Resources    []any    `json:"Resources"`
}

// Error is an error answer.
type Error struct {
	Schemas  []string `json:"schemas"`
	Status   string   `json:"status"`
	ScimType string   `json:"scimType,omitempty"`
	Detail   string   `json:"detail,omitempty"`
}

// fold is one spelling for all that encoding/json takes for one name: beside
// the case, U+017F reads as s and U+212A as k.
func fold(k string) string {
	return strings.ToLower(strings.ToUpper(k))
}

// noDuplicateKeys refuses an object naming a member twice at its top level.
func noDuplicateKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	t, err := dec.Token()
	if err != nil || t != json.Delim('{') {
		return fmt.Errorf("%w: not a JSON object", ErrInvalidSyntax)
	}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidSyntax, err)
		}
		k, _ := t.(string)
		if seen[fold(k)] {
			return fmt.Errorf("%w: %q twice", ErrInvalidSyntax, k)
		}
		seen[fold(k)] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidSyntax, err)
		}
	}
	if _, err := dec.Token(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidSyntax, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: text after the object", ErrInvalidSyntax)
	}
	return nil
}

func hasSchema(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// ParseUser reads a User from a provider (POST or PUT). Attributes the
// issuer does not keep (name, title, the enterprise extension) are
// ignored; a password or roles are refused: nobody sets those over SCIM.
func ParseUser(raw []byte) (User, error) {
	if err := noDuplicateKeys(raw); err != nil {
		return User{}, err
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return User{}, fmt.Errorf("%w: %v", ErrInvalidSyntax, err)
	}
	for k := range probe {
		switch fold(k) {
		case "password", "roles", "entitlements", "x509certificates":
			return User{}, fmt.Errorf("%w: %s is not set over SCIM here", ErrMutability, k)
		}
	}
	var u User
	if err := json.Unmarshal(raw, &u); err != nil {
		return User{}, fmt.Errorf("%w: %v", ErrInvalidSyntax, err)
	}
	if !hasSchema(u.Schemas, SchemaUser) {
		return User{}, fmt.Errorf("%w: schemas must name %s", ErrInvalidValue, SchemaUser)
	}
	if u.ExternalID == "" || len(u.ExternalID) > maxField {
		return User{}, fmt.Errorf("%w: externalId (the provider's own id of the person) is required, at most 255 bytes", ErrInvalidValue)
	}
	if u.UserName == "" || len(u.UserName) > maxField || len(u.DisplayName) > maxField || len(u.PrimaryEmail()) > maxEmail || len(u.Emails) > 20 {
		return User{}, fmt.Errorf("%w: userName is required; userName and displayName at most 255 bytes", ErrInvalidValue)
	}
	return u, nil
}

// patchOp is one PATCH operation.
type patchOp struct {
	Op    string          `json:"op"`
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

type patchRequest struct {
	Schemas    []string  `json:"schemas"`
	Operations []patchOp `json:"Operations"`
}

func parsePatch(raw []byte, maxOps int) ([]patchOp, error) {
	if err := noDuplicateKeys(raw); err != nil {
		return nil, err
	}
	var p patchRequest
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidSyntax, err)
	}
	if !hasSchema(p.Schemas, SchemaPatchOp) {
		return nil, fmt.Errorf("%w: schemas must name %s", ErrInvalidValue, SchemaPatchOp)
	}
	if len(p.Operations) == 0 || len(p.Operations) > maxOps {
		return nil, fmt.Errorf("%w: 1 to %d operations", ErrInvalidValue, maxOps)
	}
	for i := range p.Operations {
		p.Operations[i].Op = strings.ToLower(p.Operations[i].Op)
		switch p.Operations[i].Op {
		case "add", "replace", "remove":
		default:
			return nil, fmt.Errorf("%w: op %q", ErrInvalidSyntax, p.Operations[i].Op)
		}
	}
	return p.Operations, nil
}

// UserPatch is what a PATCH on a User changes; nil leaves a field alone.
type UserPatch struct {
	Active      *bool
	DisplayName *string
	Email       *string
	UserName    *string
}

// boolValue reads true or false, or the strings "True" and "False" some
// providers send.
func boolValue(raw json.RawMessage) (bool, error) {
	var b *bool // null is no value: read as false it would disable somebody
	if err := json.Unmarshal(raw, &b); err == nil && b != nil {
		return *b, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(s) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, fmt.Errorf("%w: active is true or false", ErrInvalidValue)
}

func stringValue(raw json.RawMessage, max int) (*string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil || len(s) > max {
		return nil, fmt.Errorf("%w: a string of at most %d bytes", ErrInvalidValue, max)
	}
	return &s, nil
}

func emailsValue(raw json.RawMessage) (*string, error) {
	var es []Email
	if err := json.Unmarshal(raw, &es); err != nil || len(es) > 20 {
		return nil, fmt.Errorf("%w: emails is a list", ErrInvalidValue)
	}
	e := User{Emails: es}.PrimaryEmail()
	if len(e) > maxEmail {
		return nil, fmt.Errorf("%w: an e-mail of at most %d bytes", ErrInvalidValue, maxEmail)
	}
	return &e, nil
}

// workEmailPath is how Microsoft Entra names a person's e-mail in a PATCH: the
// one filter a path may carry.
const workEmailPath = `emails[type eq "work"].value`

// isWorkEmail compares the whole path, by ASCII case only: a letter that folds
// into one of these from outside ASCII is longer.
func isWorkEmail(path string) bool {
	return len(path) == len(workEmailPath) && strings.EqualFold(path, workEmailPath)
}

// applyUserAttr sets one attribute of p.
func applyUserAttr(p *UserPatch, path string, value json.RawMessage) error {
	var err error
	if isWorkEmail(path) {
		p.Email, err = stringValue(value, maxEmail)
		return err
	}
	switch strings.ToLower(path) {
	case "active":
		var b bool
		if b, err = boolValue(value); err == nil {
			p.Active = &b
		}
	case "displayname":
		p.DisplayName, err = stringValue(value, maxField)
	case "username":
		p.UserName, err = stringValue(value, maxField)
		if err == nil && *p.UserName == "" {
			err = fmt.Errorf("%w: userName cannot be empty", ErrInvalidValue)
		}
	case "emails":
		p.Email, err = emailsValue(value)
	case "id", "externalid", "meta", "schemas":
		return fmt.Errorf("%w: %s cannot change", ErrMutability, path)
	default:
		return fmt.Errorf("%w: %q is not changed over SCIM here", ErrInvalidPath, path)
	}
	return err
}

// ParseUserPatch reads a PATCH on a User: replace and add on active,
// displayName, userName and emails (or workEmailPath), by path or as a value
// object;
// anything else is refused.
func ParseUserPatch(raw []byte) (UserPatch, error) {
	ops, err := parsePatch(raw, maxOperations)
	if err != nil {
		return UserPatch{}, err
	}
	var p UserPatch
	for _, o := range ops {
		if o.Op == "remove" {
			return UserPatch{}, fmt.Errorf("%w: remove on a user", ErrMutability)
		}
		if o.Path == "" {
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(o.Value, &obj); err != nil {
				return UserPatch{}, fmt.Errorf("%w: a value object", ErrInvalidValue)
			}
			// Both of "active" and "Active" would hold, in no order.
			if err := noDuplicateKeys(o.Value); err != nil {
				return UserPatch{}, err
			}
			emails := 0
			for k, v := range obj {
				if isWorkEmail(k) || fold(k) == "emails" {
					if emails++; emails > 1 { // the same: two values for one field
						return UserPatch{}, fmt.Errorf("%w: the e-mail twice", ErrInvalidSyntax)
					}
				}
				if err := applyUserAttr(&p, k, v); err != nil {
					return UserPatch{}, err
				}
			}
			continue
		}
		if err := applyUserAttr(&p, o.Path, o.Value); err != nil {
			return UserPatch{}, err
		}
	}
	return p, nil
}

// GroupPatch is what a PATCH on a Group changes: user ids added to or
// removed from it, or the whole list replaced. Named holds each id and
// externalId it gives for the group itself.
type GroupPatch struct {
	Add     []string
	Remove  []string
	Replace *[]string
	Named   []string
}

// validID is a member's value: the issuer's user id, decimal digits.
func validID(s string) bool {
	if s == "" || len(s) > 19 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func membersValue(raw json.RawMessage) ([]string, error) {
	var ms []Member
	if err := json.Unmarshal(raw, &ms); err != nil || len(ms) > maxMembers {
		return nil, fmt.Errorf("%w: members is a list of at most %d", ErrInvalidValue, maxMembers)
	}
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		if !validID(m.Value) {
			return nil, fmt.Errorf("%w: member %q", ErrInvalidValue, m.Value)
		}
		out = append(out, m.Value)
	}
	return out, nil
}

// object reads an operation without a path, which carries the group's
// attributes as an object. What the group is called at the provider changes
// nothing here and is ignored; which group it is, the caller checks.
func (p *GroupPatch) object(op string, value json.RawMessage) error {
	if err := noDuplicateKeys(value); err != nil {
		return err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(value, &obj); err != nil {
		return fmt.Errorf("%w: a value object", ErrInvalidValue)
	}
	for k, v := range obj {
		switch strings.ToLower(k) {
		case "schemas", "meta", "displayname":
		case "id", "externalid":
			id, err := stringValue(v, maxField)
			if err != nil {
				return err
			}
			p.Named = append(p.Named, *id)
		case "members":
			ms, err := membersValue(v)
			if err != nil {
				return err
			}
			if op != "add" {
				return fmt.Errorf("%w: replace members by path", ErrMutability)
			}
			p.Add = append(p.Add, ms...)
		default:
			return fmt.Errorf("%w: a group's members only", ErrMutability)
		}
	}
	return nil
}

// GroupCreate is what a POST of a Group says: which group it is, by the
// provider's own ID, and who is in it. Its name and the rest are ignored.
type GroupCreate struct {
	ExternalID string
	Members    []string
}

// ParseGroupCreate reads a POST of a Group.
func ParseGroupCreate(raw []byte) (GroupCreate, error) {
	if err := noDuplicateKeys(raw); err != nil {
		return GroupCreate{}, err
	}
	var g struct {
		Schemas    []string        `json:"schemas"`
		ExternalID string          `json:"externalId"`
		Members    json.RawMessage `json:"members"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		return GroupCreate{}, fmt.Errorf("%w: %v", ErrInvalidSyntax, err)
	}
	if !hasSchema(g.Schemas, SchemaGroup) {
		return GroupCreate{}, fmt.Errorf("%w: schemas must name %s", ErrInvalidValue, SchemaGroup)
	}
	if len(g.ExternalID) > maxField {
		return GroupCreate{}, fmt.Errorf("%w: externalId has at most %d bytes", ErrInvalidValue, maxField)
	}
	c := GroupCreate{ExternalID: g.ExternalID}
	if len(g.Members) > 0 {
		var err error
		if c.Members, err = membersValue(g.Members); err != nil {
			return GroupCreate{}, err
		}
	}
	return c, nil
}

// ParseGroupPatch reads a PATCH on a Group: members only.
func ParseGroupPatch(raw []byte) (GroupPatch, error) {
	// Some providers send one operation a member.
	ops, err := parsePatch(raw, maxMembers)
	if err != nil {
		return GroupPatch{}, err
	}
	var p GroupPatch
	for _, o := range ops {
		path := strings.TrimSpace(o.Path)
		switch {
		case path == "" && o.Op != "remove":
			if err := p.object(o.Op, o.Value); err != nil {
				return GroupPatch{}, err
			}
		case strings.EqualFold(path, "displayName") && o.Op != "remove":
			// The provider's own name for it, as in an object.
		case (strings.EqualFold(path, "externalId") || strings.EqualFold(path, "id")) && o.Op != "remove":
			id, err := stringValue(o.Value, maxField)
			if err != nil {
				return GroupPatch{}, err
			}
			p.Named = append(p.Named, *id)
		case strings.EqualFold(path, "members"):
			ms, err := membersValue(o.Value)
			if err != nil && !(o.Op == "remove" && len(o.Value) == 0) {
				return GroupPatch{}, err
			}
			switch o.Op {
			case "add":
				p.Add = append(p.Add, ms...)
			case "remove":
				if len(o.Value) == 0 {
					return GroupPatch{}, fmt.Errorf("%w: remove every member: name them", ErrMutability)
				}
				p.Remove = append(p.Remove, ms...)
			case "replace":
				r := ms
				p.Replace = &r
			}
		case strings.HasPrefix(strings.ToLower(path), "members[") && strings.HasSuffix(path, "]") && o.Op == "remove":
			f, err := ParseFilter(strings.Replace(path[len("members["):len(path)-1], "value ", "userName ", 1))
			if err != nil || !strings.HasPrefix(strings.ToLower(path[len("members["):]), "value ") || !validID(f.Value) {
				return GroupPatch{}, fmt.Errorf("%w: members[value eq \"<id>\"]", ErrInvalidPath)
			}
			p.Remove = append(p.Remove, f.Value)
		default:
			return GroupPatch{}, fmt.Errorf("%w: a group's members only", ErrMutability)
		}
	}
	n := len(p.Add) + len(p.Remove)
	if p.Replace != nil {
		n += len(*p.Replace)
	}
	if n > maxMembers {
		return GroupPatch{}, fmt.Errorf("%w: at most %d members in one request", ErrInvalidValue, maxMembers)
	}
	return p, nil
}
