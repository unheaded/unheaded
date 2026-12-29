// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package config

import (
	"strings"
	"testing"
)

// A list of proxies that cannot be read, or that trusts the internet, is
// refused before anything is served.
func TestValidate_TrustedProxies(t *testing.T) {
	for _, good := range [][]string{nil, {"192.0.2.1"}, {"10.0.0.0/8", "fc00::/7"}} {
		c := DefaultConfig()
		c.Auth.Enabled = false
		c.RateLimit.TrustedProxies = good
		if err := c.Validate(); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range [][]string{{"nonsense"}, {""}, {"0.0.0.0/0"}, {"192.0.2.1", "::/0"}} {
		c := DefaultConfig()
		c.Auth.Enabled = false
		c.RateLimit.TrustedProxies = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "rate_limit.trusted_proxies") {
			t.Errorf("%q: error %v, want one that names the key", bad, err)
		}
	}
	for _, bad := range []int{-1, 129} {
		c := DefaultConfig()
		c.Auth.Enabled = false
		c.RateLimit.ClientIPv6Prefix = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "rate_limit.client_ipv6_prefix") {
			t.Errorf("client_ipv6_prefix %d: error %v, want one that names the key", bad, err)
		}
	}
}

// The settings every service has reach the gateway too, over its file.
func TestProxySettingsFromTheEnvironment(t *testing.T) {
	for key, field := range map[string]string{
		"HTTP_TRUSTED_PROXIES":    "rate_limit.trusted_proxies",
		"HTTP_CLIENT_ADDR_HEADER": "rate_limit.client_addr_header",
		"HTTP_CLIENT_IPV6_PREFIX": "rate_limit.client_ipv6_prefix",
	} {
		for _, bad := range []string{"0", "a b"} {
			if key == "HTTP_CLIENT_ADDR_HEADER" && bad == "0" {
				continue // an odd name, and a header name all the same
			}
			t.Run(key+"="+bad, func(t *testing.T) {
				t.Setenv(key, bad)
				if err := LoadFromEnv().Validate(); err == nil || !strings.Contains(err.Error(), field) {
					t.Errorf("error %v, want one that names %s", err, field)
				}
			})
		}
	}
	t.Setenv("HTTP_CLIENT_IPV6_PREFIX", "56")
	if c := LoadFromEnv(); c.RateLimit.ClientIPv6Prefix != 56 || c.Validate() != nil {
		t.Errorf("56: %+v, %v", c.RateLimit, c.Validate())
	}
}
