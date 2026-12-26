// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
)

// Duration is a time.Duration written as "5m" in a file.
type Duration time.Duration

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	*d = Duration(v)
	return err
}

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// Config is the receiver's file (deploy/audit-receiver/receiver.json.example).
type Config struct {
	Name     string `json:"name"`   // this receiver, in the mails
	Listen   string `json:"listen"` // host:port
	DataDir  string `json:"data_dir"`
	StateDir string `json:"state_dir"`
	KeyFile  string `json:"key_file"`
	CertFile string `json:"cert_file"`
	Senders  []struct {
		Name     string   `json:"name"`
		CertFile string   `json:"cert_file"`
		Streams  []string `json:"streams"`
	} `json:"senders"`
	Mail   *Mail  `json:"mail"`
	Limits Limits `json:"limits"`
}

// ReadConfig reads a config file. A key it does not know is an error.
func ReadConfig(name string) (*Config, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	c := &Config{Limits: DefaultLimits()}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("%s: something after the settings", name)
	}
	var errs []error
	if c.Name == "" || c.Listen == "" || c.DataDir == "" || c.StateDir == "" || c.KeyFile == "" || c.CertFile == "" || len(c.Senders) == 0 {
		errs = append(errs, errors.New("name, listen, data_dir, state_dir, key_file, cert_file and senders have to be there"))
	}
	if c.Mail != nil {
		errs = append(errs, c.Mail.check())
	}
	errs = append(errs, c.Limits.check())
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return c, nil
}

// Options opens what the config names.
func (c *Config) Options() (Options, error) {
	opt := Options{Name: c.Name, Limits: c.Limits}
	key, err := os.ReadFile(c.KeyFile)
	if err != nil {
		return opt, err
	}
	cert, err := os.ReadFile(c.CertFile)
	if err != nil {
		return opt, err
	}
	if opt.Key, err = auditstream.ParseKey(key, cert); err != nil {
		return opt, fmt.Errorf("%s: %w", c.KeyFile, err)
	}
	for _, s := range c.Senders {
		b, err := os.ReadFile(s.CertFile)
		if err != nil {
			return opt, err
		}
		cert, err := auditstream.ParseCert(b)
		if err != nil {
			return opt, fmt.Errorf("%s: %w", s.CertFile, err)
		}
		opt.Senders = append(opt.Senders, Sender{Name: s.Name, Cert: cert, Streams: s.Streams})
	}
	if opt.Data, err = disk.Dir(c.DataDir); err != nil {
		return opt, err
	}
	if opt.State, err = disk.Dir(c.StateDir); err != nil {
		return opt, err
	}
	if c.Mail != nil {
		opt.Send = c.Mail.Send
	}
	return opt, nil
}
