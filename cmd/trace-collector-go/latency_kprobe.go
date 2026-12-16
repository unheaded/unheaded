// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

//go:build linux

// latency_kprobe.go — Direct cilium/ebpf loader for latency-probe kprobes.
// The standard loader only attaches a single kprobe. This uses cilium/ebpf's
// LoadCollectionSpec to properly load all kprobe/kretprobe functions from
// the Aya-compiled ELF and attach them to their kernel functions.

package main

import (
	"errors"
	"fmt"
	"os"

	ciliumebpf "github.com/cilium/ebpf"
	"github.com/cilium/ebpf/btf"
	"github.com/cilium/ebpf/link"

	"github.com/rs/zerolog/log"
	"unheaded/pkg/ebpf/objtrust"
)

// LatencyKprobeLoader loads and attaches all kprobe/kretprobe functions
// from the latency-probe BPF ELF using cilium/ebpf directly.
type LatencyKprobeLoader struct {
	collection *ciliumebpf.Collection
	links      []link.Link
	attached   map[string]bool // by program name
}

// latencyPrograms are the two programs that measure an operation, in the
// order of latencyOperations.
var latencyPrograms = [len(latencyOperations)][2]string{
	{"tcp_sendmsg_enter", "tcp_sendmsg_exit"},
	{"tcp_recvmsg_enter", "tcp_recvmsg_exit"},
	{"tcp_connect_enter", "tcp_connect_exit"},
	{"tcp_accept_enter", "tcp_accept_exit"},
}

// measures says whether both programs of an operation are attached.
func (l *LatencyKprobeLoader) measures(op int) bool {
	return l.attached[latencyPrograms[op][0]] && l.attached[latencyPrograms[op][1]]
}

// kernelPassesAcceptFlags says whether inet_csk_accept gets its flags the way
// the probe reads them, in a struct proto_accept_arg (Linux 6.10 and later).
// Without it every accept would be skipped, and a page would show nothing
// where it should say "not measured". A kernel without BTF is not judged.
func kernelPassesAcceptFlags() bool {
	spec, err := btf.LoadKernelSpec()
	if err != nil {
		return true
	}
	var arg *btf.Struct
	return !errors.Is(spec.TypeByName("proto_accept_arg", &arg), btf.ErrNotFound)
}

// kprobeAttachments maps BPF program names to kernel function attach targets.
var kprobeAttachments = []struct {
	progName   string
	kernelFunc string
	isRet      bool
}{
	{"tcp_sendmsg_enter", "tcp_sendmsg", false},
	{"tcp_sendmsg_exit", "tcp_sendmsg", true},
	{"tcp_recvmsg_enter", "tcp_recvmsg", false},
	{"tcp_recvmsg_exit", "tcp_recvmsg", true},
	{"tcp_connect_enter", "tcp_v4_connect", false},
	{"tcp_connect_exit", "tcp_v4_connect", true},
	{"tcp_accept_enter", "inet_csk_accept", false},
	{"tcp_accept_exit", "inet_csk_accept", true},
}

// LoadLatencyKprobes loads the latency-probe ELF and attaches all kprobe functions.
// Returns the LATENCY_MAP, whose entries are counted (latency_sweep.go).
// allowUntrusted is --allow-untrusted-ebpf-obj-dir, as for the native loader.
func LoadLatencyKprobes(elfPath string, allowUntrusted bool) (*LatencyKprobeLoader, *ciliumebpf.Map, error) {
	if !allowUntrusted {
		if err := objtrust.Check(elfPath); err != nil {
			return nil, nil, err
		}
	}
	f, err := os.Open(elfPath) // #nosec G304 -- the operator's ELF path, passed objtrust.Check above unless --allow-untrusted-ebpf-obj-dir
	if err != nil {
		return nil, nil, fmt.Errorf("open ELF: %w", err)
	}
	defer f.Close()

	spec, err := ciliumebpf.LoadCollectionSpecFromReader(f)
	if err != nil {
		return nil, nil, fmt.Errorf("load collection spec: %w", err)
	}

	// Log what programs were found
	for name, ps := range spec.Programs {
		log.Info().Str("name", name).Str("type", ps.Type.String()).Str("section", ps.SectionName).Msg("found BPF program in ELF")
	}
	for name := range spec.Maps {
		log.Info().Str("name", name).Msg("found BPF map in ELF")
	}

	// Refuse an object whose LATENCY_MAP is not the layout this binary reads,
	// before anything is loaded into the kernel. The probe and the collector
	// ship together; an old object under a new binary decoded nothing.
	if err := checkLatencyMapSpec(spec.Maps["LATENCY_MAP"]); err != nil {
		return nil, nil, fmt.Errorf("%s: %w (build latency-probe and trace-collector-go from the same commit and install both)", elfPath, err)
	}

	// Load the collection (all programs + maps)
	coll, err := ciliumebpf.NewCollection(spec)
	if err != nil {
		return nil, nil, fmt.Errorf("load collection: %w", err)
	}

	loader := &LatencyKprobeLoader{
		collection: coll,
		attached:   map[string]bool{},
	}
	acceptFlags := kernelPassesAcceptFlags()

	// Attach each kprobe/kretprobe function
	attached := 0
	for _, ka := range kprobeAttachments {
		if ka.kernelFunc == "inet_csk_accept" && !acceptFlags {
			log.Warn().Str("prog", ka.progName).Msg("this kernel is older than 6.10: accept is not measured")
			continue
		}
		prog, ok := coll.Programs[ka.progName]
		if !ok {
			log.Warn().Str("prog", ka.progName).Msg("program not found in collection, skipping")
			continue
		}

		var l link.Link
		if ka.isRet {
			l, err = link.Kretprobe(ka.kernelFunc, prog, nil)
		} else {
			l, err = link.Kprobe(ka.kernelFunc, prog, nil)
		}
		if err != nil {
			log.Error().Err(err).
				Str("prog", ka.progName).
				Str("kernel_func", ka.kernelFunc).
				Bool("kretprobe", ka.isRet).
				Msg("failed to attach kprobe")
			continue
		}

		loader.links = append(loader.links, l)
		loader.attached[ka.progName] = true
		attached++

		attachType := "kprobe"
		if ka.isRet {
			attachType = "kretprobe"
		}
		log.Info().
			Str("prog", ka.progName).
			Str("kernel_func", ka.kernelFunc).
			Str("type", attachType).
			Msg("kprobe attached")
	}

	if attached == 0 {
		coll.Close()
		return nil, nil, fmt.Errorf("no kprobes could be attached")
	}

	log.Info().Int("attached", attached).Int("total", len(kprobeAttachments)).Msg("latency kprobes loaded")

	// Return the LATENCY_MAP for reading
	latencyMap, ok := coll.Maps["LATENCY_MAP"]
	if !ok {
		log.Warn().Msg("LATENCY_MAP not found in collection")
	}

	return loader, latencyMap, nil
}

// checkLatencyMapSpec reports whether an object's LATENCY_MAP is the layout
// this binary reads: an LRU hash (a plain hash fills up and then refuses every
// new thread), a LatencyTraceKey key and a LatencyEntry value. nil means the
// object has no LATENCY_MAP at all.
func checkLatencyMapSpec(ms *ciliumebpf.MapSpec) error {
	if ms == nil {
		return fmt.Errorf("the object has no LATENCY_MAP")
	}
	if ms.KeySize != LatencyTraceKeySize {
		return fmt.Errorf("LATENCY_MAP has key %d bytes, want %d: the object is from another build than this binary", ms.KeySize, LatencyTraceKeySize)
	}
	if ms.ValueSize != LatencyEntrySize {
		return fmt.Errorf("LATENCY_MAP has value %d bytes, want %d: the object is from another build than this binary", ms.ValueSize, LatencyEntrySize)
	}
	if ms.Type != ciliumebpf.LRUHash {
		return fmt.Errorf("LATENCY_MAP is a %s map, want an LRU hash: the object is from before the map was bounded", ms.Type)
	}
	return nil
}

// EventsMap returns the probe's LATENCY_EVENTS ring, or nil if the object has
// none.
func (l *LatencyKprobeLoader) EventsMap() *ciliumebpf.Map {
	if l == nil || l.collection == nil {
		return nil
	}
	return l.collection.Maps["LATENCY_EVENTS"]
}

// StatsMap returns the probe's LATENCY_STATS map, or nil if the object has
// none. The map belongs to the collection: it is closed by Close.
func (l *LatencyKprobeLoader) StatsMap() *ciliumebpf.Map {
	if l == nil || l.collection == nil {
		return nil
	}
	return l.collection.Maps["LATENCY_STATS"]
}

// Close detaches all kprobes and releases the collection.
func (l *LatencyKprobeLoader) Close() {
	for _, lnk := range l.links {
		lnk.Close() // #nosec G104 -- failure here cannot change the outcome; the significant error is already being returned
	}
	if l.collection != nil {
		l.collection.Close()
	}
}
