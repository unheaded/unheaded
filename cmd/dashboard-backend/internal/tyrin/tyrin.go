// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package tyrin reads the third-party register from Tyrin (cmd/tyrin,
// ADR-113) for the dashboard's /verdicts page (ADR-163): every component with
// the recommendation, the verdict, and the advisories that name it, as one
// row. Tyrin is the only writer and the only source: when it does not answer,
// nothing is shown in its place.
package tyrin

import (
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
	// EnvTimeout ends a call that takes too long.
	EnvTimeout = "TYRIN_TIMEOUT"

	defaultTimeout = 5 * time.Second
	// maxAnswer is the most of an answer that is read; the register is some
	// 200 KB today.
	maxAnswer = 4 << 20
	// audience is Tyrin's name as a service.
	audience = "tyrin"
)

var (
	ErrNotConfigured = errors.New("Tyrin is not configured") //nolint:staticcheck // a name, and shown to a person as it is
	ErrDown          = errors.New("Tyrin is not answering")  //nolint:staticcheck // likewise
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
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.User != nil {
		return nil, fmt.Errorf("%s: want https://host:port and nothing else", EnvURL)
	}
	timeout := defaultTimeout
	if v := os.Getenv(EnvTimeout); v != "" {
		if timeout, err = time.ParseDuration(v); err != nil || timeout < 100*time.Millisecond || timeout > 30*time.Second {
			return nil, fmt.Errorf("%s=%q: want a duration from 100ms to 30s", EnvTimeout, v)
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
	c := newClient(u.String(), &http.Client{Timeout: timeout, Transport: tr}, func() (string, error) { return m.AuthorizationHeader(audience) })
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

func newClient(base string, c *http.Client, authorize func() (string, error)) *Client {
	// The token is for this address alone.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: base, http: c, authorize: authorize, now: time.Now}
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
	if err := json.Unmarshal(b, out); err != nil {
		return false, fmt.Errorf("%w: an answer that does not read", ErrDown)
	}
	return true, nil
}

// What is read of Tyrin's GET /api/v1/state and /api/v1/advisories.
type (
	state struct {
		Snapshot string `json:"snapshot"`
		Items    []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Ver   string `json:"ver"`
			Where string `json:"where"`
			Sec   string `json:"sec"`
			Date  string `json:"date"`
			Note  string `json:"note"`
			CN    string `json:"cn"`
		} `json:"items"`
		Recs map[string]struct {
			Verdict string `json:"verdict"`
			Tier    string `json:"tier"`
			Reason  string `json:"reason"`
		} `json:"recs"`
		Verdicts map[string]struct {
			V    string    `json:"v"`
			Note string    `json:"note"`
			By   string    `json:"by"`
			At   time.Time `json:"at"`
		} `json:"verdicts"`
	}
	advisories struct {
		ScannedAt time.Time `json:"scanned_at"`
		Findings  []struct {
			Item string `json:"item"`
			ID   string `json:"id"`
			KEV  bool   `json:"kev"`
		} `json:"findings"`
	}
)

// Undecided is the verdict of a row without one.
const Undecided = "undecided"

// Table asks Tyrin for both answers and joins them.
func (c *Client) Table(ctx context.Context) (*Table, error) {
	var st state
	found, err := c.get(ctx, "/api/v1/state", &st)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%w: it has no register", ErrDown)
	}
	var adv advisories
	checked, err := c.get(ctx, "/api/v1/advisories", &adv)
	if err != nil {
		return nil, err
	}
	out := &Table{GeneratedAt: c.now().UTC(), Inventory: st.Snapshot, PageURL: c.page, PagePort: ports.Tyrin, Rows: make([]Row, 0, len(st.Items))}
	named, exploited := map[string][]string{}, map[string]bool{}
	if checked {
		out.AdvisoriesAt = &adv.ScannedAt
		for _, f := range adv.Findings {
			if f.Item != "" && !slices.Contains(named[f.Item], f.ID) {
				named[f.Item] = append(named[f.Item], f.ID)
			}
			exploited[f.Item] = exploited[f.Item] || f.KEV
		}
	}
	for _, it := range st.Items {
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
