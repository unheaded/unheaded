// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package database

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/lib/pq"
)

// EnvStartWait is how long a program that cannot work without the Well waits
// at its start for one that is not there yet: a duration, up to startWaitMax.
// Unset or 0s it does not wait, and its start fails as it always did. A host
// that does not start the Well at boot (west, ADR-150 answer 15) sets it in
// the unit: a program that exits instead is started again every ten seconds
// for as long as nobody starts the stack, and reads as a restart loop.
const EnvStartWait = "WELL_START_WAIT"

const startWaitMax = 7 * 24 * time.Hour

// startWaitStep is the time between two tries, startWaitSay how often a long
// wait is said again. Tests shorten them.
var startWaitStep, startWaitSay = 5 * time.Second, 10 * time.Minute

func startWait() (time.Duration, error) {
	v := strings.TrimSpace(os.Getenv(EnvStartWait))
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 || d > startWaitMax {
		return 0, fmt.Errorf("%s=%q: want a duration from 0s to %s, such as 24h", EnvStartWait, v, startWaitMax)
	}
	return d, nil
}

// AtStart runs open, and while it fails because the Well is not there yet
// runs it again until WELL_START_WAIT is over or ctx ends. say is told why it
// waits: once, and again every ten minutes. Any other failure (a refused
// password, a certificate, a missing database or migration) is returned at
// once: no waiting mends it.
func AtStart(ctx context.Context, say func(why error, waited time.Duration), open func(context.Context) error) error {
	limit, err := startWait()
	if err != nil {
		return err
	}
	start, said := time.Now(), time.Duration(-1)
	for {
		err := open(ctx)
		if err == nil || !NotThereYet(err) {
			return err
		}
		waited := time.Since(start)
		if waited+startWaitStep > limit {
			return err
		}
		if said < 0 || waited-said >= startWaitSay {
			said = waited
			say(err, waited)
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(startWaitStep):
		}
	}
}

// NotThereYet reports whether err is a Well that is not up: nobody listens,
// the port's proxy closes the connection before the database behind it runs,
// no answer came in time, or the server says that it is starting or stopping.
func NotThereYet(err error) bool {
	var pe *pq.Error
	if errors.As(err, &pe) {
		switch pe.Code {
		case "57P01", "57P02", "57P03": // admin_shutdown, crash_shutdown, cannot_connect_now
			return true
		}
		return false
	}
	for _, e := range []error{
		syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.EPIPE, syscall.EHOSTUNREACH, syscall.ENETUNREACH,
		io.EOF, io.ErrUnexpectedEOF, driver.ErrBadConn, context.DeadlineExceeded,
	} {
		if errors.Is(err, e) {
			return true
		}
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
