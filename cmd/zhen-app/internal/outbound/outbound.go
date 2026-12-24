// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package outbound is what the app's calls to other services share: how a
// failed one is written to the log, and the small reads that carry nobody's
// name (is it up, which model is loaded).
package outbound

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	maxModelsReply = 1 << 20
	maxHealthReply = 64 << 10
	maxModelRunes  = 200
)

var (
	errNoHTTP = errors.New("the answer was no usable HTTP")
	errLong   = errors.New("the answer is longer than is read")
)

// Reason is err for the log, without the URL that was called, which can hold
// a question or a secret, and without what the other side sent: net/http
// quotes an answer it cannot read.
func Reason(err error) error {
	var u *url.Error
	if !errors.As(err, &u) {
		return err
	}
	err = u.Err
	var n net.Error
	var unknown x509.UnknownAuthorityError
	var other x509.HostnameError
	var invalid x509.CertificateInvalidError
	if errors.As(err, &n) || errors.As(err, &unknown) || errors.As(err, &other) || errors.As(err, &invalid) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.Canceled) {
		return err
	}
	return errNoHTTP
}

// NoRedirect is an http.Client's CheckRedirect that follows none: a call goes
// where the setting says and nowhere else.
func NoRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Probes asks services small questions, each inside Timeout.
type Probes struct {
	Client  *http.Client
	Timeout time.Duration
}

// Up reports for each URL whether it answers a GET with a 2xx in time. They
// are asked at once.
func (p Probes) Up(ctx context.Context, urls ...string) []bool {
	up := make([]bool, len(urls))
	var all sync.WaitGroup
	for i, u := range urls {
		all.Go(func() {
			_, err := p.get(ctx, u, 0)
			up[i] = err == nil
		})
	}
	all.Wait()
	return up
}

// Health is what a service says of itself at target: a JSON object, or nil
// when it answers with a 2xx and something else. up is false when it does not.
func (p Probes) Health(ctx context.Context, target string) (says json.RawMessage, up bool) {
	b, err := p.get(ctx, target, maxHealthReply)
	if err != nil {
		return nil, errors.Is(err, errLong)
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(b, &object) != nil || object == nil {
		return nil, true
	}
	return b, true
}

// LoadedModel is the name of the model llama-server at base has loaded, as
// one short line, or "" when it does not say.
func (p Probes) LoadedModel(ctx context.Context, base string) string {
	name, _ := p.Model(ctx, base)
	return name
}

// Model is LoadedModel, and whether llama-server answers at all: it may have
// nothing loaded.
func (p Probes) Model(ctx context.Context, base string) (name string, up bool) {
	b, err := p.get(ctx, base+"/v1/models", maxModelsReply)
	var reply struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err != nil {
		return "", false
	}
	if json.Unmarshal(b, &reply) != nil || len(reply.Data) == 0 {
		return "", true
	}
	name = strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) {
			return ' '
		} else if !unicode.IsPrint(c) {
			return -1
		}
		return c
	}, reply.Data[0].ID)
	name = strings.TrimSuffix(strings.TrimSpace(name), ".gguf")
	if r := []rune(name); len(r) > maxModelRunes {
		name = string(r[:maxModelRunes])
	}
	return name, true
}

// Origin is the scheme and host of a checked URL, for the log and the page: a
// path or a query may hold a secret.
func Origin(checked string) string {
	u, err := url.Parse(checked)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// get reads the body of a 2xx, of at most most bytes. With most 0 the body is
// not read.
func (p Probes) get(ctx context.Context, target string, most int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, errNoHTTP
	}
	if most == 0 {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, most+1))
	if err == nil && int64(len(b)) > most {
		err = errLong
	}
	return b, err
}
