// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package tyrin reads the third-party register from Tyrin (cmd/tyrin,
// ADR-113) for the dashboard's /verdicts page (ADR-163): every component with
// the recommendation, the verdict, and the advisories that name it, as one
// row. Tyrin is the only writer and the only source: when it does not answer,
// nothing is shown in its place.
package tyrin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/ports"
	pqtls "unheaded/pkg/tls"
)

const (
	// EnvURL is Tyrin's address (https://host:port). Empty: the page says
	// that Tyrin is not configured.
	EnvURL = "TYRIN_URL"
	// EnvPageURL is where a browser finds Tyrin's page, when that is not this
	// dashboard's own host on Tyrin's port.
	EnvPageURL = "TYRIN_PAGE_URL"
	// EnvTimeout ends a question that takes too long, of both calls together.
	EnvTimeout = "TYRIN_TIMEOUT"

	defaultTimeout = 5 * time.Second
	// maxAnswer is the most of an answer that is read; the register is some
	// 200 KB today.
	maxAnswer = 4 << 20
	// maxRows and maxFindings are the most of a register and of a report that
	// is read: 235 and some dozens today, and the table's way out is at 5,000
	// rows (ADR-163). The size alone bounds nothing: four megabytes of {} are
	// more than a million rows.
	maxRows     = 5000
	maxFindings = 20000
	// audience is Tyrin's name as a service.
	audience = "tyrin"
)

var (
	ErrNotConfigured = errors.New("Tyrin is not configured")                                                 //nolint:staticcheck // a name, and shown to a person as it is
	ErrDown          = errors.New("Tyrin is not answering")                                                  //nolint:staticcheck // likewise
	ErrRefused       = errors.New("Tyrin refuses the dashboard: AUTH_ALLOW_CALLERS, or the trust directory") //nolint:staticcheck // likewise
	ErrTooLarge      = errors.New("Tyrin's answer is too large")
)

// Row is one component.
type Row struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	Version        string     `json:"version"`
	Section        string     `json:"section"`
	Where          string     `json:"where"`
	Recommendation string     `json:"recommendation"`
	Tier           string     `json:"tier"`
	Reason         string     `json:"reason"`
	Verdict        string     `json:"verdict"` // as Tyrin has it; "undecided" when there is none
	Note           string     `json:"note"`
	By             string     `json:"by"`
	At             *time.Time `json:"at"`
	Advisories     []string   `json:"advisories"`
	Exploited      bool       `json:"exploited"` // one of them is on CISA's list (KEV)
	About          string     `json:"about"`     // the inventory's and the audit's remarks
	Added          string     `json:"added"`     // date of the oldest commit that names it
}

// Table is the whole register.
type Table struct {
	GeneratedAt time.Time `json:"generated_at"`
	Inventory   string    `json:"inventory"` // the date of the inventory Tyrin holds
	// AdvisoriesAt is when the components were last checked against OSV;
	// null when Tyrin has no such report, and no advisory can be shown then.
	AdvisoriesAt *time.Time `json:"advisories_at"`
	// Where a verdict is given: a whole address, or else the port on the
	// host the browser is on already.
	PageURL  string `json:"page_url,omitempty"`
	PagePort int    `json:"page_port"`
	Rows     []Row  `json:"rows"`
}

// Client asks Tyrin.
type Client struct {
	base      string
	http      *http.Client
	authorize func() (string, error)
	timeout   time.Duration
	page      string
	now       func() time.Time
}

// FromEnv is the client the environment describes, or ErrNotConfigured.
func FromEnv(cfg auth.ServiceAuthConfig) (*Client, error) {
	raw := strings.TrimRight(os.Getenv(EnvURL), "/")
	if raw == "" {
		return nil, ErrNotConfigured
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || raw != "https://"+u.Host {
		return nil, fmt.Errorf("%s: want https://host:port and nothing else", EnvURL)
	}
	timeout := defaultTimeout
	if v := os.Getenv(EnvTimeout); v != "" {
		if timeout, err = time.ParseDuration(v); err != nil || timeout < 100*time.Millisecond || timeout > 25*time.Second {
			return nil, fmt.Errorf("%s=%q: want a duration from 100ms to 25s", EnvTimeout, v)
		}
	}
	m, err := auth.LoadServiceTokenMinter(cfg.ServiceName, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("%s needs this service's own key (AUTH_KEY_FILE): %w", EnvURL, err)
	}
	tr, err := pqtls.TransportTrustingDeploymentCA()
	if err != nil {
		return nil, err
	}
	c := newClient(raw, &http.Client{Transport: tr}, timeout, func() (string, error) { return m.AuthorizationHeader(audience) })
	if c.page, err = pageURL(os.Getenv(EnvPageURL)); err != nil {
		return nil, err
	}
	return c, nil
}

// pageURL checks the address the page links to: https and no more than a
// host and a path, because it goes into every row's link.
func pageURL(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%s: want https://host[:port][/path]", EnvPageURL)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func newClient(base string, c *http.Client, timeout time.Duration, authorize func() (string, error)) *Client {
	// The token is for this address alone.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: base, http: c, timeout: timeout, authorize: authorize, now: time.Now}
}

// get reads one answer into out. found is false for a 404.
func (c *Client) get(ctx context.Context, path string, out any) (found bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return false, fmt.Errorf("%w: the request", ErrDown)
	}
	authz, err := c.authorize()
	if err != nil {
		return false, fmt.Errorf("service token: %w", err)
	}
	req.Header.Set("Authorization", authz)
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return false, ctx.Err()
		}
		return false, fmt.Errorf("%w: %w", ErrDown, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return false, nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return false, fmt.Errorf("%w: status %d", ErrRefused, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return false, fmt.Errorf("%w: status %d", ErrDown, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return false, fmt.Errorf("%w: the answer broke off", ErrDown)
	}
	if len(b) > maxAnswer {
		return false, ErrTooLarge
	}
	if err := json.Unmarshal(b, out); errors.Is(err, ErrTooLarge) {
		return false, ErrTooLarge
	} else if err != nil {
		return false, fmt.Errorf("%w: an answer that does not read", ErrDown)
	}
	return true, nil
}

// atMost reads a list of no more than max entries.
func atMost[T any](b []byte, max int) ([]T, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	switch t, err := d.Token(); {
	case err != nil:
		return nil, err
	case t == nil: // null: Go's empty list
		return nil, nil
	case t != json.Delim('['):
		return nil, errors.New("not a list")
	}
	var out []T
	for d.More() {
		if len(out) == max {
			return nil, ErrTooLarge
		}
		var v T
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// UnmarshalJSON reads an object of no more than maxRows names.
func (m *byID[T]) UnmarshalJSON(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	switch t, err := d.Token(); {
	case err != nil:
		return err
	case t == nil:
		return nil
	case t != json.Delim('{'):
		return errors.New("not an object")
	}
	out := byID[T]{}
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return err
		}
		name, ok := k.(string)
		if !ok {
			return errors.New("not a name")
		}
		if len(out) == maxRows {
			return ErrTooLarge
		}
		var v T
		if err := d.Decode(&v); err != nil {
			return err
		}
		out[name] = v
	}
	*m = out
	return nil
}

func (l *items) UnmarshalJSON(b []byte) (err error) {
	*l, err = atMost[item](b, maxRows)
	return err
}

func (l *findings) UnmarshalJSON(b []byte) (err error) {
	*l, err = atMost[finding](b, maxFindings)
	return err
}

// What is read of Tyrin's GET /api/v1/state and /api/v1/advisories.
type (
	state struct {
		Snapshot string        `json:"snapshot"`
		Items    items         `json:"items"`
		Recs     byID[rec]     `json:"recs"`
		Verdicts byID[verdict] `json:"verdicts"`
	}
	byID[T any] map[string]T
	rec         struct {
		Verdict string `json:"verdict"`
		Tier    string `json:"tier"`
		Reason  string `json:"reason"`
	}
	verdict struct {
		V    string    `json:"v"`
		Note string    `json:"note"`
		By   string    `json:"by"`
		At   time.Time `json:"at"`
	}
	advisories struct {
		ScannedAt time.Time `json:"scanned_at"`
		Findings  findings  `json:"findings"`
	}
	items []item
	item  struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Ver   string `json:"ver"`
		Where string `json:"where"`
		Sec   string `json:"sec"`
		Date  string `json:"date"`
		Note  string `json:"note"`
		CN    string `json:"cn"`
	}
	findings []finding
	finding  struct {
		Item string `json:"item"`
		ID   string `json:"id"`
		KEV  bool   `json:"kev"`
	}
)

// Undecided is the verdict of a row without one.
const Undecided = "undecided"

// Table asks Tyrin for both answers and joins them.
func (c *Client) Table(ctx context.Context) (*Table, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var st state
	// Without each verdict's history, which only grows and is not shown.
	found, err := c.get(ctx, "/api/v1/state?history=none", &st)
	if err != nil {
		return nil, err
	}
	if !found || st.Snapshot == "" || len(st.Items) == 0 {
		return nil, fmt.Errorf("%w: it has no register", ErrDown)
	}
	var adv advisories
	checked, err := c.get(ctx, "/api/v1/advisories", &adv)
	if err != nil {
		return nil, err
	}
	out := &Table{GeneratedAt: c.now().UTC(), Inventory: st.Snapshot, PageURL: c.page, PagePort: ports.Tyrin, Rows: make([]Row, 0, len(st.Items))}
	named, exploited := map[string][]string{}, map[string]bool{}
	if checked && !adv.ScannedAt.IsZero() {
		out.AdvisoriesAt = &adv.ScannedAt
		seen := map[finding]bool{}
		for _, f := range adv.Findings {
			if one := (finding{Item: f.Item, ID: f.ID}); f.Item != "" && !seen[one] {
				seen[one] = true
				named[f.Item] = append(named[f.Item], f.ID)
			}
			exploited[f.Item] = exploited[f.Item] || f.KEV
		}
	}
	rows := make(map[string]bool, len(st.Items))
	for _, it := range st.Items {
		// An id names one component: twice, every advisory would be twice too.
		if it.ID == "" || rows[it.ID] {
			return nil, fmt.Errorf("%w: a register with an id twice, or without one", ErrDown)
		}
		rows[it.ID] = true
		rec, v := st.Recs[it.ID], st.Verdicts[it.ID]
		row := Row{
			ID: it.ID, Name: it.Name, Version: it.Ver, Section: it.Sec, Where: it.Where, Added: it.Date,
			Recommendation: rec.Verdict, Tier: rec.Tier, Reason: rec.Reason,
			Verdict: v.V, Note: v.Note, By: v.By,
			Advisories: named[it.ID], Exploited: exploited[it.ID],
			About: strings.Join(slices.DeleteFunc([]string{it.Note, it.CN}, func(s string) bool { return s == "" }), " "),
		}
		if row.Verdict == "" {
			// A verdict that was taken back leaves who did it and when.
			row.Verdict = Undecided
		}
		if !v.At.IsZero() {
			row.At = &v.At
		}
		if row.Advisories == nil {
			row.Advisories = []string{}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}
