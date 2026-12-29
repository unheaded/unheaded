// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

/*
 * This file is part of the Unheaded distributed system platform.
 *
 * Unheaded is licensed under the GNU General Public License v3.0 or later.
 * See the LICENSE file in the root directory for the full license text.
 *
 * For protocol specifications, see LICENSE-PROTOCOLS.
 * For GPL 2.0-licensed components (DOOM engine), see doom/LICENSE.
 */

// Command cert-gen generates TLS certificates for the Unheaded service mesh.
//
// Usage:
//
//	cert-gen -out ./certs                       # Generate CA + all default service certs
//	cert-gen -out ./certs -services timeguru    # Generate CA + specific service cert
//	cert-gen -out ./certs -services "timeguru,kanban-app,sword"
//	cert-gen -out ./certs -layout per-service -reuse-ca   # the compose layout
//
// Two CAs (ADR-159): a browser CA (ECDSA P-384) for every certificate a
// browser or a third-party tool verifies, and a mesh CA (ML-DSA-87) for
// links whose two ends are the Kingdom's own binaries.
//
// Generates (flat, the default):
//
//	<out>/ca.pem             the trust bundle: the browser root, the mesh
//	                         root, and a root from before ADR-159 if one
//	                         was found (the overlap)
//	<out>/ca-key.pem         the browser CA's private key
//	<out>/mesh-ca.pem        the mesh root alone
//	<out>/mesh-ca-key.pem    the mesh CA's private key
//	<out>/<service>.pem      service certificate (browser kind)
//	<out>/<service>-key.pem  its private key
//	<out>/<service>-mesh.pem, <service>-mesh-key.pem
//	                         for a service with a Strict server (Wotan's
//	                         gRPC): a mesh certificate beside the other
//
// With -layout per-service (S-IRON-GATE Phase 8: each container mounts only
// its own directory, so only its own key):
//
//	<out>/ca.pem, ca-key.pem, mesh-ca.pem, mesh-ca-key.pem
//	<out>/<service>/{<service>.pem,<service>-key.pem,ca.pem}   (ca.pem: the bundle)
//	<out>/<service>/{<service>-mesh.pem,<service>-mesh-key.pem} where it applies
//
// -reuse-ca keeps the CAs already in <out> (every service keeps trusting
// them on a re-run); without it new ones are made. A P-256 CA from before
// ADR-159 found there is moved to legacy-ca.pem (and its key to
// legacy-ca-key.pem, which nothing needs any more): it stays in the bundle
// so that certificates it signed keep verifying until they are reissued,
// and it issues nothing new.
package main

import (
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"unheaded/pkg/cmdline"
	unheadedtls "unheaded/pkg/tls"
)

// defaultServices is the set of first-party services that listen TLS
// (compose service names, which are the names callers dial), and every
// program that only calls one: our listeners refuse a caller without a
// certificate (ADR-168 D8; config/tls/links.yaml lists who calls whom). IPs, where set, are LXD bridge
// addresses (lxdbr0 10.10.10.0/24) added as SANs so certificates are valid
// over the bridge. localhost / 127.0.0.1 / ::1 SANs are added
// automatically by pkg/tls.IssueCert; DNS lists extra names (the auth
// identity when it differs from the compose name).
var defaultServices = []serviceSpec{
	{Name: "timeguru", IP: "10.10.10.20"},
	{Name: "dashboard-backend", IP: "10.10.10.26"},
	{Name: "kanban-app", IP: "10.10.10.27"},
	{Name: "wotan", IP: "10.10.10.10", Mesh: true}, // its gRPC listener is Strict: both ends ours
	{Name: "gateway", IP: "10.10.10.100"},
	{Name: "akira"},
	{Name: "cuirass", DNS: []string{"unheaded-daemon"}},
	{Name: "auth", DNS: []string{"unheaded-auth"}},
	{Name: "sword"},
	{Name: "logstore-writer"},
	{Name: "wiki-server"}, // a host unit, not compose; the same dev CA while the host has no Kingdom CA certificate
	{Name: "grafana"},     // third party; its LAN listener is TLS (ask 15, 2026-12-04)
	{Name: "zhen-ui-front"},
	{Name: "tyrin"},
	// Callers with no TLS listener, or not ours.
	{Name: "unheaded-cli"}, // the operator's own, scripts included
	{Name: "victoria"},
	{Name: "prometheus"},
	{Name: "vector"},
	{Name: "alert-mailer"},
	{Name: "warden"},
	{Name: "health-sweep"},
	{Name: "trace-collector"},
	{Name: "heimdall"},
	{Name: "kev-poller"},
	{Name: "anomaly"},
	{Name: "baseline"},
	{Name: "zhen-agentd"},
	{Name: "zhen-app"},
	{Name: "chaos-controller"},
	{Name: "compliance-evidence"},
}

type serviceSpec struct {
	Name string
	IP   string
	DNS  []string
	// Mesh: the service has a Strict server (gRPC, mTLS) and gets a mesh
	// (ML-DSA-87) certificate beside its browser one. Never for something a
	// browser or a third-party tool verifies.
	Mesh bool
}

type options struct {
	out      string
	services string
	ttl      time.Duration
	layout   string
	reuseCA  bool
}

func main() {
	var o options
	flag.StringVar(&o.out, "out", "./certs", "Output directory for certificates")
	flag.StringVar(&o.services, "services", "", "Comma-separated service names (default: all)")
	flag.DurationVar(&o.ttl, "ttl", 24*time.Hour, "Certificate TTL")
	flag.StringVar(&o.layout, "layout", "flat", "flat (<out>/<svc>.pem) or per-service (<out>/<svc>/<svc>.pem + ca.pem)")
	flag.BoolVar(&o.reuseCA, "reuse-ca", false, "keep an existing <out>/ca.pem + ca-key.pem instead of making a new CA")
	cmdline.Parse(cmdline.Spec{
		Name:     "cert-gen",
		Purpose:  "Generate TLS certificates for the Unheaded service mesh.",
		Examples: []string{"cert-gen -out /etc/unheaded/certs"},
	})
	if err := generate(o, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// readOut reads a file of the output directory the operator named.
func readOut(path string) ([]byte, error) {
	return os.ReadFile(path) // #nosec G304 -- operator-chosen output directory
}

// writePublic writes a certificate: public material, readable by all. The
// private keys beside it are written 0600.
func writePublic(path string, data []byte) error {
	return writeFile(path, data, 0644)
}

// writeFile writes path in place, with mode also when the file is there: the
// compose stack mounts single certificates, and a rename would leave those
// containers the old one. A symlink is refused: as root this writes into
// directories the services own (scripts/gen-dev-certs.sh), and a service must
// not choose which file root overwrites.
func writeFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, mode) // #nosec G304 -- operator-chosen output directory
	if err != nil {
		return err
	}
	err = f.Chmod(mode) // before the bytes: a key never lies under a wider mode
	if err == nil {
		err = f.Truncate(0)
	}
	if err == nil {
		_, err = f.Write(data)
	}
	return errors.Join(err, f.Close())
}

// firstCert is the first CERTIFICATE block of a PEM file, as PEM.
func firstCert(raw []byte) []byte {
	for {
		var b *pem.Block
		b, raw = pem.Decode(raw)
		if b == nil {
			return nil
		}
		if b.Type == "CERTIFICATE" {
			return pem.EncodeToMemory(b)
		}
	}
}

// loadCA reads the CA whose certificate is the first block of certFile and
// whose key is keyFile. found is false when neither file exists.
func loadCA(certFile, keyFile string) (ca *unheadedtls.CA, found bool, err error) {
	certPEM, cerr := readOut(certFile)
	keyPEM, kerr := readOut(keyFile)
	switch {
	case cerr == nil && kerr == nil:
		ca, err := unheadedtls.LoadCA(firstCert(certPEM), keyPEM)
		if err != nil {
			return nil, false, fmt.Errorf("reuse the CA in %s: %w", certFile, err)
		}
		return ca, true, nil
	case errors.Is(cerr, fs.ErrNotExist) && errors.Is(kerr, fs.ErrNotExist):
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("reuse the CA: need both %s and %s (cert: %v, key: %v)", certFile, keyFile, cerr, kerr)
}

// newCA makes a CA of kind and writes its key (0600) to keyFile.
func newCA(kind unheadedtls.Kind, keyFile string) (*unheadedtls.CA, error) {
	ca, err := unheadedtls.NewCAOf(kind)
	if err != nil {
		return nil, fmt.Errorf("NewCAOf(%s): %w", kind, err)
	}
	if err := writeFile(keyFile, ca.KeyPEM(), 0600); err != nil {
		return nil, fmt.Errorf("write %s: %w", keyFile, err)
	}
	return ca, nil
}

// authorities are the two CAs and the bundle every service trusts.
type authorities struct {
	browser, mesh *unheadedtls.CA
	bundle        []byte
}

// loadOrNewCAs returns the browser and mesh CAs in dir, kept when reuse is
// set and they are there, else new, and writes ca.pem (the bundle) and
// mesh-ca.pem. With reuse, a P-256 CA from before ADR-159 found as ca.pem is
// moved to legacy-ca.pem and stays in the bundle.
func loadOrNewCAs(dir string, reuse bool, stdout io.Writer) (*authorities, error) {
	at := func(name string) string { return filepath.Join(dir, name) }
	var a authorities
	var legacy []byte
	if reuse {
		ca, found, err := loadCA(at("ca.pem"), at("ca-key.pem"))
		if err != nil {
			return nil, err
		}
		switch {
		case found && ca.Kind() == unheadedtls.KindBrowser:
			a.browser = ca
			fmt.Fprintf(stdout, "browser CA (kept): %s\n", at("ca.pem"))
		case found && ca.Kind() == unheadedtls.KindLegacy:
			if err := writePublic(at("legacy-ca.pem"), ca.CertPEM()); err != nil {
				return nil, fmt.Errorf("write %s: %w", at("legacy-ca.pem"), err)
			}
			if err := os.Rename(at("ca-key.pem"), at("legacy-ca-key.pem")); err != nil {
				return nil, err
			}
			fmt.Fprintf(stdout, "the P-256 CA from before ADR-159 is now %s: it stays in the trust bundle until the certificates it signed are reissued, and issues nothing new. Its key, %s, is no longer needed.\n",
				at("legacy-ca.pem"), at("legacy-ca-key.pem"))
		case found:
			return nil, fmt.Errorf("%s holds a %s CA where the browser CA belongs", at("ca.pem"), ca.Kind())
		}
		mesh, found, err := loadCA(at("mesh-ca.pem"), at("mesh-ca-key.pem"))
		if err != nil {
			return nil, err
		}
		if found && mesh.Kind() != unheadedtls.KindMesh {
			return nil, fmt.Errorf("%s holds a %s CA where the mesh CA belongs", at("mesh-ca.pem"), mesh.Kind())
		}
		if found {
			a.mesh = mesh
			fmt.Fprintf(stdout, "mesh CA (kept): %s\n", at("mesh-ca.pem"))
		}
		if raw, err := readOut(at("legacy-ca.pem")); err == nil {
			legacy = firstCert(raw)
		}
	}
	if a.browser == nil {
		ca, err := newCA(unheadedtls.KindBrowser, at("ca-key.pem"))
		if err != nil {
			return nil, err
		}
		a.browser = ca
		fmt.Fprintf(stdout, "browser CA (new, ECDSA P-384): %s, key %s\n", at("ca.pem"), at("ca-key.pem"))
	}
	if a.mesh == nil {
		ca, err := newCA(unheadedtls.KindMesh, at("mesh-ca-key.pem"))
		if err != nil {
			return nil, err
		}
		a.mesh = ca
		fmt.Fprintf(stdout, "mesh CA (new, ML-DSA-87): %s, key %s\n", at("mesh-ca.pem"), at("mesh-ca-key.pem"))
	}
	// The browser root first: a reader that takes one certificate from
	// ca.pem (LoadCA here, a browser's import) takes that one.
	a.bundle = append(append(append([]byte{}, firstCert(a.browser.CertPEM())...), firstCert(a.mesh.CertPEM())...), legacy...)
	if err := writePublic(at("ca.pem"), a.bundle); err != nil {
		return nil, fmt.Errorf("write %s: %w", at("ca.pem"), err)
	}
	if err := writePublic(at("mesh-ca.pem"), firstCert(a.mesh.CertPEM())); err != nil {
		return nil, fmt.Errorf("write %s: %w", at("mesh-ca.pem"), err)
	}
	return &a, nil
}

func selectServices(list string) []serviceSpec {
	if list == "" {
		return defaultServices
	}
	var specs []serviceSpec
	for _, name := range strings.Split(list, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		spec := serviceSpec{Name: name}
		for _, d := range defaultServices {
			if d.Name == name {
				spec = d
			}
		}
		specs = append(specs, spec)
	}
	return specs
}

func generate(o options, stdout io.Writer) error {
	if o.layout != "flat" && o.layout != "per-service" {
		return fmt.Errorf("-layout %q: want flat or per-service", o.layout)
	}
	if err := os.MkdirAll(o.out, 0750); err != nil {
		return fmt.Errorf("mkdir %s: %w", o.out, err)
	}
	cas, err := loadOrNewCAs(o.out, o.reuseCA, stdout)
	if err != nil {
		return err
	}

	specs := selectServices(o.services)
	for _, svc := range specs {
		if strings.ContainsAny(svc.Name, `/\`) || svc.Name == "." || svc.Name == ".." {
			return fmt.Errorf("service name %q is not a file name", svc.Name)
		}
		var ips []net.IP
		if ip := net.ParseIP(svc.IP); ip != nil {
			ips = append(ips, ip)
		}
		req := unheadedtls.CertRequest{
			ServiceName: svc.Name,
			DNSNames:    svc.DNS,
			IPAddresses: ips,
			TTL:         o.ttl,
		}
		dir := o.out
		if o.layout == "per-service" {
			dir = filepath.Join(o.out, svc.Name)
			if err := os.MkdirAll(dir, 0750); err != nil {
				return fmt.Errorf("mkdir %s: %w", dir, err)
			}
			caCopy := filepath.Join(dir, "ca.pem")
			if err := writePublic(caCopy, cas.bundle); err != nil {
				return fmt.Errorf("write %s: %w", caCopy, err)
			}
		}
		// Every service: a browser-kind certificate, for its HTTP listener
		// and as its client certificate. A service with a Strict server: a
		// mesh certificate beside it.
		issue := []struct {
			ca     *unheadedtls.CA
			suffix string
		}{{cas.browser, ""}}
		if svc.Mesh {
			issue = append(issue, struct {
				ca     *unheadedtls.CA
				suffix string
			}{cas.mesh, "-mesh"})
		}
		for _, it := range issue {
			cert, err := it.ca.IssueCert(req)
			if err != nil {
				return fmt.Errorf("IssueCert(%s%s): %w", svc.Name, it.suffix, err)
			}
			certPath := filepath.Join(dir, svc.Name+it.suffix+".pem")
			keyPath := filepath.Join(dir, svc.Name+it.suffix+"-key.pem")
			if err := writePublic(certPath, cert.CertPEM); err != nil {
				return fmt.Errorf("write %s: %w", certPath, err)
			}
			if err := writeFile(keyPath, cert.KeyPEM, 0600); err != nil {
				return fmt.Errorf("write %s: %w", keyPath, err)
			}
			fmt.Fprintf(stdout, "  %s: cert=%s key=%s (%s, TTL=%s)\n", svc.Name, certPath, keyPath, it.ca.Kind(), o.ttl)
		}
	}

	fmt.Fprintf(stdout, "\nGenerated %d service certificates in %s\n", len(specs), o.out)
	return nil
}
