// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"unheaded/pkg/uids"
)

// Config is the huginn YAML configuration. All fields are optional; missing
// values fall back to the defaults defined in defaultConfig(). CLI flags
// override whatever the config file sets.
//
// Config file path: /etc/huginn.yaml (override with -config flag).
type Config struct {
	Listen    string `yaml:"listen"`
	HostLabel string `yaml:"host_label"`

	Collection CollectionConfig `yaml:"collection"`
	Sinks      SinksConfig      `yaml:"sinks"`
	Databases  []DBConfig       `yaml:"databases"`
	// TextfileDir holds <name>.prom files other jobs write (textfile.go);
	// empty disables it.
	TextfileDir string `yaml:"textfile_dir"`
	// TextfileWardenUID is the account whose files in TextfileDir may carry
	// the warden's series (unheaded_expectation_*, unheaded_warden_*): the
	// warden's own. From any other file those lines are dropped.
	TextfileWardenUID uint32 `yaml:"textfile_warden_uid"`
	// TextfilePlannedStopUID is the same for the marks of a planned stop
	// (unheaded_planned_stop_*): the account planned-stop.sh writes as, root
	// unless set.
	TextfilePlannedStopUID uint32 `yaml:"textfile_planned_stop_uid"`
}

type CollectionConfig struct {
	// Interval is the default polling interval for all collectors.
	Interval duration `yaml:"interval"`
	// DiskInterval overrides Interval for filesystem stats (disks change slowly).
	DiskInterval duration `yaml:"disk_interval"`
	// ProcessInterval overrides Interval for process counts.
	ProcessInterval duration `yaml:"process_interval"`
}

type SinksConfig struct {
	VictoriaMetrics VMSinkConfig `yaml:"victoria_metrics"`
}

type VMSinkConfig struct {
	Enabled      bool     `yaml:"enabled"`
	URL          string   `yaml:"url"`
	PushInterval duration `yaml:"push_interval"`
}

// duration is a yaml-unmarshallable wrapper around time.Duration.
type duration struct{ time.Duration }

func (d *duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

func defaultConfig() Config {
	return Config{
		Listen:            "127.0.0.1:9110",
		HostLabel:         "",
		TextfileWardenUID: uids.Warden,
		Collection: CollectionConfig{
			Interval:        duration{10 * time.Second},
			DiskInterval:    duration{30 * time.Second},
			ProcessInterval: duration{15 * time.Second},
		},
		Sinks: SinksConfig{
			VictoriaMetrics: VMSinkConfig{
				Enabled:      true,
				URL:          "http://localhost:8428",
				PushInterval: duration{10 * time.Second},
			},
		},
	}
}

// loadConfig reads path over the defaults. A key it does not know is an error
// that names the key: a misspelt one would leave its default in place without
// a word.
func loadConfig(path string) (Config, error) {
	cfg := defaultConfig()
	if path == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(path) // #nosec G304 -- operator-supplied configuration file path
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil // config file is optional
		}
		return cfg, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) { // an empty file is all defaults
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return cfg, fmt.Errorf("%s: more than one YAML document", path)
	}
	return cfg, nil
}
