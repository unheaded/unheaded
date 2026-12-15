// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package logsource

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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The environment of the reader. Without an address or a password there is
// no reader, and the page says so.
const (
	EnvURL      = "DASHBOARD_LOGS_URL"
	EnvUser     = "DASHBOARD_LOGS_USER"
	EnvPassword = "DASHBOARD_LOGS_PASSWORD"

	defaultUser = "dashboard_logs"
)

const (
	// maxBody is the most of an answer that is read: MaxLimit rows of 4,096
	// characters (queryLines) and some.
	maxBody = 8 << 20
	// requestTimeout is longer than the store's own limit (max_execution_time
	// of the user's profile, 5 s), so its refusal is what is heard.
	requestTimeout = 8 * time.Second
)

// ClickHouse reads unheaded_logs.logs over ClickHouse's HTTP interface, as a
// user that can read that table and nothing else
// (config/clickhouse/dashboard-logs-user.sh). The limits on rows, memory and
// time are that user's, held by the server.
type ClickHouse struct {
	endpoint url.URL
	user     string
	password string
	client   *http.Client
}

// FromEnv is the reader the environment describes, or ErrNotConfigured.
func FromEnv() (*ClickHouse, error) {
	addr, password := os.Getenv(EnvURL), os.Getenv(EnvPassword)
	if addr == "" || password == "" {
		return nil, ErrNotConfigured
	}
	user := os.Getenv(EnvUser)
	if user == "" {
		user = defaultUser
	}
	return NewClickHouse(addr, user, password)
}

// NewClickHouse is a reader of the ClickHouse at addr (http or https, host
// and port only).
func NewClickHouse(addr, user, password string) (*ClickHouse, error) {
	u, err := url.Parse(addr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		// Not the address itself: one with a password in it is the likeliest mistake.
		return nil, fmt.Errorf("%s: want http(s)://host:port and nothing else", EnvURL)
	}
	return &ClickHouse{
		endpoint: url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"},
		user:     user,
		password: password,
		client: &http.Client{
			Timeout: requestTimeout,
			// The credentials are for this address alone.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// level is a line's level as the page names it: the program's own where the
// line carries one (zerolog's JSON or console form, the dashboard's console
// form), else the journal's priority. Beside the messages it is the only
// place that knows how the programs write.
const level = `transform(lower(multiIf(
    startsWith(message, '{'), if(JSONExtractString(message, 'level') = '', level, JSONExtractString(message, 'level')),
    match(head, '^\\S+ +(TRC|DBG|INF|WRN|ERR|FTL|PNC|trace|debug|info|warn|error|fatal) '), extract(head, '^\\S+ +([A-Za-z]+) '),
    level)),
  ['trc', 'trace', 'dbg', 'debug', 'inf', 'info', 'notice', 'wrn', 'warn', 'warning', 'err', 'error', 'ftl', 'fatal', 'pnc', 'panic', 'crit', 'alert', 'emerg'],
  ['trace', 'trace', 'debug', 'debug', 'info', 'info', 'info', 'warn', 'warn', 'warn', 'error', 'error', 'fatal', 'fatal', 'fatal', 'fatal', 'fatal', 'fatal', 'fatal'],
  'info')`

// The statements, whole. A value reaches them as a parameter of the request
// ({name:Type}), which ClickHouse parses as a value of that type.
const (
	queryLines = `WITH replaceRegexpAll(substring(message, 1, 200), '\\x1b\\[[0-9;]*m', '') AS head, ` + level + ` AS lvl
SELECT toString(toUnixTimestamp64Milli(timestamp)) AS ts, host, unit, lvl, substring(message, 1, 4096) AS msg, entry
FROM unheaded_logs.logs
WHERE timestamp >= fromUnixTimestamp64Milli({from:Int64}) AND timestamp < fromUnixTimestamp64Milli({to:Int64})
  AND ({service:String} = '' OR unit IN ({service:String}, concat('unheaded-', {service:String}), concat({service:String}, '.service'), concat('unheaded-', {service:String}, '.service')))
  AND ({level:String} = '' OR lvl = {level:String})
  AND ({search:String} = '' OR positionCaseInsensitiveUTF8(message, {search:String}) > 0)
ORDER BY timestamp DESC, entry DESC
LIMIT {limit:UInt32}
FORMAT JSONEachRow`

	queryServices = `SELECT DISTINCT unit
FROM unheaded_logs.logs
WHERE timestamp >= fromUnixTimestamp64Milli({from:Int64})
ORDER BY unit
LIMIT 1000
FORMAT JSONEachRow`
)

// escapeParam writes a value the way ClickHouse reads a parameter: in its
// "Escaped" (TSV) form, where a backslash and white space have a meaning.
var escapeParam = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`, "\x00", `\0`)

func (c *ClickHouse) do(ctx context.Context, statement string, params map[string]string) ([]byte, error) {
	q := url.Values{}
	for k, v := range params {
		q.Set("param_"+k, escapeParam.Replace(v))
	}
	u := c.endpoint
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(statement))
	if err != nil {
		return nil, fmt.Errorf("%w: the request", ErrUnavailable)
	}
	req.Header.Set("X-ClickHouse-User", c.user)
	req.Header.Set("X-ClickHouse-Key", c.password)
	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// *url.Error quotes the whole address, parameters and all.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d, code %s", ErrUnavailable, resp.StatusCode, code(resp.Header.Get("X-ClickHouse-Exception-Code")))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: the answer broke off", ErrUnavailable)
	}
	if len(b) > maxBody {
		return nil, fmt.Errorf("%w: an answer over %d MiB", ErrUnavailable, maxBody>>20)
	}
	return b, nil
}

// code is ClickHouse's error number, or "none": the header is the server's,
// and only a number of it goes into an error.
func code(h string) string {
	if n, err := strconv.Atoi(h); err == nil {
		return strconv.Itoa(n)
	}
	return "none"
}

// rows decodes JSONEachRow. An error ClickHouse meets after its first rows
// comes as text behind them, with status 200: that is not a row.
func rows[T any](b []byte) ([]T, error) {
	out := []T{}
	for line := range bytes.Lines(b) {
		if line = bytes.TrimSpace(line); len(line) == 0 {
			continue
		}
		var r T
		if err := json.Unmarshal(line, &r); err != nil {
			return nil, fmt.Errorf("%w: an answer that is not rows", ErrUnavailable)
		}
		out = append(out, r)
	}
	return out, nil
}

type lineRow struct {
	TS    string `json:"ts"`
	Host  string `json:"host"`
	Unit  string `json:"unit"`
	Level string `json:"lvl"`
	Msg   string `json:"msg"`
	Entry string `json:"entry"`
}

// Query implements Source.
func (c *ClickHouse) Query(ctx context.Context, f Filter) ([]Entry, error) {
	b, err := c.do(ctx, queryLines, map[string]string{
		"from": strconv.FormatInt(f.From.UnixMilli(), 10), "to": strconv.FormatInt(f.To.UnixMilli(), 10),
		"service": f.Service, "level": f.Level, "search": f.Search, "limit": strconv.Itoa(max(1, min(f.Limit, MaxLimit))),
	})
	if err != nil {
		return nil, err
	}
	rs, err := rows[lineRow](b)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(rs))
	for _, r := range rs {
		ms, err := strconv.ParseInt(r.TS, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: an answer that is not rows", ErrUnavailable)
		}
		e := Entry{ID: r.Entry, Timestamp: time.UnixMilli(ms).UTC(), Host: r.Host, Service: r.Unit, Level: r.Level}
		e.Message, e.Fields = readMessage(r.Msg)
		out = append(out, e)
	}
	slices.Reverse(out)
	return out, nil
}

// Services implements Source.
func (c *ClickHouse) Services(ctx context.Context, since time.Time) ([]string, error) {
	b, err := c.do(ctx, queryServices, map[string]string{"from": strconv.FormatInt(since.UnixMilli(), 10)})
	if err != nil {
		return nil, err
	}
	rs, err := rows[struct {
		Unit string `json:"unit"`
	}](b)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		if r.Unit != "" {
			out = append(out, r.Unit)
		}
	}
	return out, nil
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// readMessage is a line's text for a person: a JSON line (zerolog's) is its
// message and the fields it has beside the ones shown already; terminal
// colours go.
func readMessage(raw string) (string, map[string]any) {
	if strings.HasPrefix(raw, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(raw), &obj) == nil {
			for _, k := range []string{"message", "msg"} {
				if m, ok := obj[k].(string); ok {
					for _, seen := range []string{k, "level", "time", "timestamp", "service"} {
						delete(obj, seen)
					}
					if len(obj) == 0 {
						obj = nil
					}
					return ansi.ReplaceAllString(m, ""), obj
				}
			}
		}
	}
	return ansi.ReplaceAllString(raw, ""), nil
}
