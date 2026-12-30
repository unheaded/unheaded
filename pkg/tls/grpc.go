// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package tls

import (
	"crypto/tls"

	"google.golang.org/grpc/credentials"
)

// NewServerTransportCredentials returns gRPC transport credentials for a TLS server.
// It wraps NewServerTLSConfig and converts to gRPC's credentials.TransportCredentials.
func NewServerTransportCredentials(cfg ServerConfig) (credentials.TransportCredentials, error) {
	tlsCfg, err := NewServerTLSConfig(cfg)
	if err != nil {
		return nil, err
	}
	return ServerTLSConfigToCredentials(tlsCfg), nil
}

// NewClientTransportCredentials returns gRPC transport credentials for a TLS client.
// It wraps NewClientTLSConfig and converts to gRPC's credentials.TransportCredentials.
func NewClientTransportCredentials(cfg ClientConfig) (credentials.TransportCredentials, error) {
	tlsCfg, err := NewClientTLSConfig(cfg)
	if err != nil {
		return nil, err
	}
	return credentials.NewTLS(tlsCfg), nil
}

// ServerTLSConfigToCredentials wraps an existing *tls.Config into gRPC server
// credentials. A gRPC server takes its credentials from here and not from
// credentials.NewTLS: gRPC makes the TLS listener itself, and only here do the
// hellos it refuses and the certificate it serves reach the metrics.
func ServerTLSConfigToCredentials(cfg *tls.Config) credentials.TransportCredentials {
	cfg = observeHellos(cfg.Clone())
	noteServer(cfg, "grpc")
	creds := credentials.NewTLS(cfg)
	if rule := ruleOf(cfg); rule != nil {
		return watchedCreds{creds, rule}
	}
	return creds
}

// ClientTLSConfigToCredentials wraps an existing *tls.Config into gRPC client credentials.
func ClientTLSConfigToCredentials(cfg *tls.Config) credentials.TransportCredentials {
	return credentials.NewTLS(cfg)
}
