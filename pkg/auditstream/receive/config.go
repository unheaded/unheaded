// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"errors"
	"fmt"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
)

// Duration is written as "5m" in a file.
type Duration = auditstream.Duration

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
	c := &Config{Limits: DefaultLimits()}
	if err := auditstream.ReadConfig(name, c); err != nil {
		return nil, err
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
	var err error
	if opt.Key, err = auditstream.ReadKey(c.KeyFile, c.CertFile); err != nil {
		return opt, err
	}
	for _, s := range c.Senders {
		cert, err := auditstream.ReadCert(s.CertFile)
		if err != nil {
			return opt, err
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
