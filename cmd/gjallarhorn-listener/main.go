// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

// Gjallarhorn listener — receives UPC trigger packets and prints them.
// Phase 9 validation tool. The full daemon will fold this into heimdall-daemon.
package main

import (
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"

	zlog "github.com/rs/zerolog/log"

	"unheaded/pkg/cmdline"
	"unheaded/pkg/gjallarhorn"
	"unheaded/pkg/logger"
)

func main() {
	var (
		multicast = flag.Bool("multicast", false, "join link-local multicast group")
		mcastAddr = flag.String("mcast-addr", gjallarhorn.MulticastGroup, "multicast group")
		iface     = flag.String("iface", "eth0", "interface for multicast")
		listenIP  = flag.String("listen", "::", "listen address (unicast)")
	)
	cmdline.Parse(cmdline.Spec{
		Name:     "gjallarhorn-listener",
		Purpose:  "Receive UPC trigger packets (Gjallarhorn) and print them; Mímir's Law phase 9 validation tool.",
		Examples: []string{"gjallarhorn-listener --iface eth0"},
	})

	logger.MustStart("gjallarhorn-listener")
	var conn *net.UDPConn
	var err error

	if *multicast {
		ifi, ierr := net.InterfaceByName(*iface)
		if ierr != nil {
			fatal("interface %s: %v", *iface, ierr)
		}
		group, gerr := udpAddr(*mcastAddr)
		if gerr != nil || !group.IP.IsMulticast() {
			fatal("--mcast-addr %q is not a multicast address", *mcastAddr)
		}
		conn, err = net.ListenMulticastUDP("udp6", ifi, group)
		if err != nil {
			fatal("multicast listen: %v", err)
		}
		fmt.Printf("Listening on multicast [%s]:%d via %s\n", *mcastAddr, gjallarhorn.Port, *iface)
	} else {
		addr, aerr := udpAddr(*listenIP)
		if aerr != nil {
			fatal("--listen: %v", aerr)
		}
		conn, err = net.ListenUDP("udp6", addr)
		if err != nil {
			fatal("listen: %v", err)
		}
		fmt.Printf("Listening on unicast [%s]:%d\n", *listenIP, gjallarhorn.Port)
	}
	defer conn.Close()

	buf := make([]byte, gjallarhorn.PacketSize+64)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			zlog.Warn().Msgf("read: %v", err)
			continue
		}
		fmt.Printf("[%s] %d bytes from %s: %x\n", "RECV", n, src, buf[:n])

		pkt, err := gjallarhorn.Unmarshal(buf[:n])
		if err != nil {
			fmt.Printf("  invalid: %v\n", err)
			continue
		}
		kindName := "BootstrapBroadcast"
		if pkt.Kind == gjallarhorn.ReverifyUnicast {
			kindName = "ReverifyUnicast"
		}
		fmt.Printf("  ✓ Gjallarhorn: kind=%s cluster=%d manifest=0x%x\n",
			kindName, pkt.ClusterID, pkt.ManifestPtr)
	}
}

// udpAddr is s with the Gjallarhorn port. What is no IP address is refused:
// a UDPAddr without one listens on every address.
func udpAddr(s string) (*net.UDPAddr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return nil, err
	}
	return net.UDPAddrFromAddrPort(netip.AddrPortFrom(a, gjallarhorn.Port)), nil
}

func fatal(f string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, "gjallarhorn-listener: "+f+"\n", args...)
	os.Exit(1)
}
