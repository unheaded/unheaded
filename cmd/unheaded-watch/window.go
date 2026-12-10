// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var errNoWindow = errors.New("no such window")

func (c Config) window(name string) (Window, error) {
	for _, w := range c.Windows {
		if w.Name == name {
			return w, nil
		}
	}
	return Window{}, fmt.Errorf("%w: %q", errNoWindow, name)
}

func flushes(w Window) string {
	return fmt.Sprintf("flush set inet %s window_%s_v4\nflush set inet %s window_%s_v6\n", table, w.Name, table, w.Name)
}

// openWindow opens a window for d (0: its default), its max at most, in one
// nft transaction, and returns how long it is now open for. One that is open
// for longer already stays as it is. The kernel closes it.
func openWindow(ctx context.Context, c Config, run nft, name string, d time.Duration) (time.Duration, error) {
	w, err := c.window(name)
	if err != nil {
		return 0, err
	}
	if d < 0 || d > 0 && d < time.Second {
		return 0, errors.New("a window opens for a second or more")
	}
	if d == 0 {
		d = w.Default
	}
	d = min(d, w.Max).Truncate(time.Second)
	s, err := readTable(ctx, run)
	if err != nil {
		return 0, err
	}
	if s.left[name] >= d {
		return s.left[name], nil
	}
	var v4, v6 []string
	for _, f := range w.Out {
		to := f.To
		if len(to) == 0 {
			to = []string{"0.0.0.0/0", "::/0"}
		}
		for _, t := range to {
			p, err := prefix(t)
			if err != nil {
				return 0, err
			}
			for _, port := range f.Ports {
				el := fmt.Sprintf("%s . %s . %d timeout %ds", text(p), f.Proto, port, int(d.Seconds()))
				if p.Addr().Is4() {
					v4 = append(v4, el)
				} else {
					v6 = append(v6, el)
				}
			}
		}
	}
	tx := flushes(w)
	for _, e := range []struct {
		fam string
		els []string
	}{{"v4", v4}, {"v6", v6}} {
		if len(e.els) > 0 {
			tx += fmt.Sprintf("add element inet %s window_%s_%s { %s }\n", table, w.Name, e.fam, strings.Join(e.els, ", "))
		}
	}
	if out, err := run(ctx, tx, "-f", "-"); err != nil {
		return 0, fmt.Errorf("nft: %w: %s", err, bytes.TrimSpace(out))
	}
	return d, nil
}

// closeWindow shuts a window now.
func closeWindow(ctx context.Context, c Config, run nft, name string) error {
	w, err := c.window(name)
	if err != nil {
		return err
	}
	if out, err := run(ctx, flushes(w), "-f", "-"); err != nil {
		return fmt.Errorf("nft: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}
