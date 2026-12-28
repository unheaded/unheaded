// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// audit-sender takes what shows who did what on this host (auditd's commands,
// logins and sudo, the services' login decisions, the Well's audit_events),
// blanks secrets, numbers and chains it, keeps it on disk and sends it out of the
// house (ADR-167): everything to one receiver, a small part to a second.
// wiki/Audit-Stream.md.
//
//	audit-sender run --config /etc/unheaded/audit-stream/sender.json
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk"
	"unheaded/pkg/auditstream/hub"
	"unheaded/pkg/auditstream/send"
	"unheaded/pkg/auditstream/spool"
	"unheaded/pkg/auditstream/tap"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/database"
	"unheaded/pkg/statefile"
)

const defaultConfig = "/etc/unheaded/audit-stream/sender.json"

var spec = cmdline.Spec{
	Name:     "audit-sender",
	Purpose:  "Send what shows who did what on this host out of the house, live (ADR-167).",
	Operands: "COMMAND [OPTION]...",
	Commands: []cmdline.Command{
		{Name: "run", Purpose: "read the sources and send (--config)"},
		{Name: "keygen", Purpose: "make this end's key and certificate (--dir, --name)"},
		{Name: "show", Purpose: "read command lines and print them as they would be sent (--programs FILE to try; one a line on stdin)"},
		{Name: "fingerprint", Purpose: "print a certificate's SHA-384, to compare by eye (--cert)"},
	},
	Examples: []string{"audit-sender run --config " + defaultConfig},
	Details: "The Well: WELL_HOST, WELL_PORT, WELL_DB (unheaded_ops), WELL_USER (audit_verifier), WELL_SSLMODE,\n" +
		"WELL_SSLROOTCERT, and the password in the file WELL_PASSWORD_FILE.\n" +
		"Exit codes: 0 stopped, 2 usage or error.",
}

// config is the sender's file (deploy/audit-sender/sender.json.example).
type config struct {
	Sender   string `json:"sender"` // this host's name in the streams
	StateDir string `json:"state_dir"`
	KeyFile  string `json:"key_file"`
	CertFile string `json:"cert_file"`

	Full receiver  `json:"full"`
	Zhen *receiver `json:"zhen"` // null: no second stream

	ZhenFilter hub.Filter `json:"zhen_filter"`

	Exec *struct {
		Dir     string `json:"dir"`
		File    string `json:"file"`
		MaxArgs int    `json:"max_args_bytes"`
	} `json:"exec"`
	Journal *struct {
		Match []string `json:"match"`
		Units []string `json:"units"`
		Max   int      `json:"max_message_bytes"`
	} `json:"journal"`
	AuditEvents bool `json:"audit_events"`
	// ProgramsFile adds to what of a command line is shown (the form and what is
	// built in: pkg/auditstream/tap/programs.json). It is read at the start; one
	// that cannot be used is told of and left out.
	ProgramsFile string `json:"programs_file"`

	Textfile string               `json:"textfile"` // metrics for node_exporter; none when empty
	Beat     auditstream.Duration `json:"beat"`
	Farewell auditstream.Duration `json:"farewell"`
}

type receiver struct {
	Address  string `json:"address"` // host:port; empty: the lines wait on this disk
	CertFile string `json:"cert_file"`
	Max      int64  `json:"max_bytes"`
	Reserve  int64  `json:"reserve_bytes"` // of max_bytes, for everything but commands
	Keep     int64  `json:"keep_bytes"`    // of lines the receiver has
}

func defaults() config {
	return config{
		Full:       receiver{Max: 4 << 30, Reserve: 800 << 20, Keep: 256 << 20},
		ZhenFilter: hub.Filter{Sources: []string{auditstream.SourceAuditEvents, "asked"}, Units: []string{"zhen-agentd.service", "unheaded-zhen-ui-front.service", "unheaded-zhen-app.service"}},
		Beat:       auditstream.Duration(hub.DefaultBeat),
		Farewell:   auditstream.Duration(hub.DefaultFarewell),
	}
}

func readConfig(name string) (*config, error) {
	c := defaults()
	if err := auditstream.ReadConfig(name, &c); err != nil {
		return nil, err
	}
	if c.Zhen != nil {
		if c.Zhen.Max == 0 {
			c.Zhen.Max = 256 << 20
		}
		if c.Zhen.Keep == 0 {
			c.Zhen.Keep = 32 << 20
		}
	}
	var errs []error
	if c.Sender == "" || c.StateDir == "" || c.KeyFile == "" || c.CertFile == "" {
		errs = append(errs, errors.New("sender, state_dir, key_file and cert_file have to be there"))
	}
	if !auditstream.ValidStream(c.Sender + "/" + auditstream.PartFull) {
		errs = append(errs, fmt.Errorf("sender %q: want a name of small letters, digits and -", c.Sender))
	}
	for name, r := range map[string]*receiver{"full": &c.Full, "zhen": c.Zhen} {
		if r == nil {
			continue
		}
		if (r.Address == "") != (r.CertFile == "") {
			errs = append(errs, fmt.Errorf("%s: address and cert_file go together", name))
		}
		if r.Max < 1<<20 || r.Reserve < 0 || r.Reserve >= r.Max || r.Keep < 0 || r.Keep >= r.Max {
			errs = append(errs, fmt.Errorf("%s: max_bytes has to be 1 MiB at least and more than reserve_bytes and keep_bytes", name))
		}
	}
	if c.Exec == nil && c.Journal == nil && !c.AuditEvents {
		errs = append(errs, errors.New("no source: exec, journal or audit_events"))
	}
	if c.Exec != nil && (c.Exec.Dir == "" || c.Exec.File == "" || c.Exec.MaxArgs < 0 || c.Exec.MaxArgs > 64<<10) {
		errs = append(errs, errors.New("exec: dir and file have to be there, max_args_bytes at most 65536"))
	}
	if c.Journal != nil && (c.Journal.Max < 0 || c.Journal.Max > 64<<10) {
		errs = append(errs, errors.New("journal: max_message_bytes at most 65536"))
	}
	// A beat has to come well before a receiver calls the stream silent.
	if b := time.Duration(c.Beat); b < time.Second || b > 2*time.Minute {
		errs = append(errs, errors.New("beat: 1s to 2m"))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return &c, nil
}

// stdin is a variable for the test.
var stdin io.Reader = os.Stdin

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 0:
		return cmdline.ReportUsageError(stderr, spec, "a command is missing")
	case cmdline.IsHelpArg(args[0]):
		cmdline.Usage(stdout, flag.NewFlagSet(spec.Name, flag.ContinueOnError), spec)
		return 0
	case cmdline.IsVersionArg(args[0]):
		cmdline.PrintVersion(stdout, spec)
		return 0
	case cmdline.IsManArg(args[0]):
		cmdline.Man(stdout, nil, spec)
		return 0
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	parse := func() (int, bool) {
		return cmdline.ParseSet(fs, cmdline.Spec{Name: spec.Name + " " + args[0], Purpose: purpose(args[0])}, args[1:], stdout, stderr)
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "audit-sender: %v\n", err)
		return 2
	}
	switch args[0] {
	case "run":
		name := fs.String("config", defaultConfig, "`FILE` with the settings")
		if code, done := parse(); done {
			return code
		}
		c, err := readConfig(*name)
		if err != nil {
			return fail(err)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := c.run(ctx, func(s string) { fmt.Fprintln(stderr, s) }); err != nil {
			return fail(err)
		}
		return 0
	case "show":
		programs := fs.String("programs", "", "`FILE` to try (programs_file); the table that is built in alone when empty")
		if code, done := parse(); done {
			return code
		}
		if *programs != "" {
			if err := useTable(*programs); err != nil {
				return fail(err)
			}
		}
		in := bufio.NewScanner(stdin)
		in.Buffer(nil, 1<<20)
		for in.Scan() {
			fmt.Fprintln(stdout, tap.Script(in.Text()))
		}
		if err := in.Err(); err != nil {
			return fail(err)
		}
		return 0
	case "keygen":
		dir := fs.String("dir", "", "`DIR` to write "+auditstream.KeyFile+" and "+auditstream.CertFile+" to; nothing is overwritten")
		name := fs.String("name", "audit-sender", "the name in the certificate, for people")
		if code, done := parse(); done {
			return code
		}
		if *dir == "" {
			return cmdline.ReportUsageError(stderr, spec, "keygen wants --dir")
		}
		c, err := auditstream.WriteKey(*dir, *name)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, c.Fingerprint())
		return 0
	case "fingerprint":
		cert := fs.String("cert", "", "`FILE` with the certificate")
		if code, done := parse(); done {
			return code
		}
		c, err := auditstream.ReadCert(*cert)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, c.Fingerprint())
		return 0
	}
	return cmdline.ReportUnknownCommand(stderr, spec, args[0])
}

func purpose(cmd string) string {
	for _, c := range spec.Commands {
		if c.Name == cmd {
			return c.Purpose
		}
	}
	return ""
}

func (c *config) road(part string, r *receiver, key *auditstream.Key, placeOf string, log func(string)) (hub.Road, error) {
	state, err := disk.Dir(c.StateDir)
	if err != nil {
		return hub.Road{}, err
	}
	if err := state.MkdirAll(part); err != nil {
		return hub.Road{}, err
	}
	dir, err := disk.Dir(c.StateDir + "/" + part)
	if err != nil {
		return hub.Road{}, err
	}
	stream := c.Sender + "/" + part
	s, err := spool.Open(dir, spool.Options{Stream: stream, Max: r.Max, Reserve: r.Reserve, Keep: r.Keep, PlaceOf: placeOf})
	if err != nil {
		return hub.Road{}, fmt.Errorf("the spool of %s: %w", stream, err)
	}
	road := hub.Road{Spool: s}
	if r.Address == "" {
		log(stream + " has no receiver: its lines wait on this disk")
		return road, nil
	}
	cert, err := auditstream.ReadCert(r.CertFile)
	if err != nil {
		return road, err
	}
	road.Send = &send.Sender{Spool: s, Stream: stream, Addr: r.Address, Key: key, Receiver: cert, Log: log}
	return road, nil
}

// table is what of a command line may be shown, for the start line.
type table struct{ Table, TableError string }

// prepare gives the taps their key and what of a command line they may show. A
// file of programs that cannot be used is no reason to be down: the table that is
// built in stands alone, which shows less, and both receivers are told.
func (c *config) prepare(log func(string)) (table, error) {
	if err := c.hashKey(); err != nil {
		return table{}, err
	}
	tap.UseBuiltin()
	var t table
	if c.ProgramsFile != "" {
		if err := useTable(c.ProgramsFile); err != nil {
			t.TableError = tap.Text(err.Error())
			log("WARNING: programs_file is not used, the table that is built in stands alone: " + t.TableError)
		}
	}
	t.Table = tap.TableSum()
	return t, nil
}

func useTable(name string) error {
	b, err := disk.ReadOwned(name, 4<<20)
	if err != nil {
		return err
	}
	if err := tap.UseTable(b); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

const (
	hashKeyFile = "blank.key"
	hashKeySize = 48
)

// hashKey gives the taps the key of the hashes that stand for what they do not
// understand. It is made once and never leaves this host.
func (c *config) hashKey() error {
	state, err := disk.Dir(c.StateDir)
	if err != nil {
		return err
	}
	k, err := disk.ReadFile(state, hashKeyFile)
	if errors.Is(err, fs.ErrNotExist) {
		k = make([]byte, hashKeySize)
		_, _ = rand.Read(k)
		err = disk.Replace(state, hashKeyFile, k)
	}
	if err != nil {
		return err
	}
	if len(k) != hashKeySize {
		return fmt.Errorf("%s in the state directory is not the key it was", hashKeyFile)
	}
	tap.UseKey(k)
	return nil
}

func (c *config) run(ctx context.Context, log func(string)) error {
	key, err := auditstream.ReadKey(c.KeyFile, c.CertFile)
	if err != nil {
		return err
	}
	shows, err := c.prepare(log)
	if err != nil {
		return err
	}
	full, err := c.road(auditstream.PartFull, &c.Full, key, "", log)
	if err != nil {
		return err
	}
	h := &hub.Hub{Sender: c.Sender, Table: shows.Table, TableError: shows.TableError, Full: full, Filter: c.ZhenFilter, Key: key, Log: log, Slow: map[string]bool{tap.SourceExec: true},
		Booted: booted(), HostEnding: hostEnding, Beat: time.Duration(c.Beat), Farewell: time.Duration(c.Farewell)}
	if c.Zhen != nil {
		zhen, err := c.road(hub.PartName, c.Zhen, key, auditstream.PartFull, log)
		if err != nil {
			return err
		}
		h.Part = &zhen
	}
	if c.Exec != nil {
		h.Taps = append(h.Taps, &tap.Exec{Dir: c.Exec.Dir, File: c.Exec.File, Max: c.Exec.MaxArgs})
	}
	if c.Journal != nil {
		h.Taps = append(h.Taps, &tap.Journal{Match: c.Journal.Match, Units: c.Journal.Units, Max: c.Journal.Max})
	}
	if c.AuditEvents {
		cfg, err := wellConfig()
		if err != nil {
			return err
		}
		db, err := database.OpenDSN(cfg.DSN())
		if err != nil {
			return errors.New("the Well's settings cannot be read") // the cause may hold the DSN
		}
		defer func() { _ = db.Close() }()
		db.SetMaxOpenConns(1)
		h.Taps = append(h.Taps, &tap.AuditEvents{Rows: tap.WellRows(db)})
	}
	if c.Textfile != "" {
		done := make(chan struct{})
		mctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		go func() { defer close(done); metrics(mctx, h, c.Textfile, log) }()
		defer func() { cancel(); <-done }()
	}
	return h.Run(ctx)
}

const metricsEvery = 15 * time.Second

// metrics writes the textfile until ctx ends, and once more then.
func metrics(ctx context.Context, h *hub.Hub, name string, log func(string)) {
	said := ""
	write := func() {
		var b bytes.Buffer
		err := h.Metrics(&b)
		if err == nil {
			err = statefile.WriteShared(name, b.Bytes(), 0o644)
		}
		if err != nil && err.Error() != said {
			said = err.Error()
			log("the metrics could not be written: " + said)
		}
	}
	tick := time.NewTicker(metricsEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			write()
			return
		case <-tick.C:
			write()
		}
	}
}

func wellConfig() (database.Config, error) {
	cfg := database.OpsWriterConfig()
	if cfg.User = os.Getenv("WELL_USER"); cfg.User == "" {
		cfg.User = "audit_verifier"
	}
	cfg.ReadOnly = true
	file := os.Getenv("WELL_PASSWORD_FILE")
	if file == "" {
		return cfg, database.ErrMissingCredentials
	}
	b, err := disk.ReadPath(file, 1<<20)
	if err != nil {
		return cfg, err
	}
	cfg.Password = strings.TrimSpace(string(b))
	return cfg, errors.Join(database.ValidateConfig(cfg), database.CheckTLS(cfg))
}

// booted is when the host started, by the kernel.
func booted() time.Time {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}
	}
	return bootTime(string(b))
}

func bootTime(stat string) time.Time {
	for l := range strings.Lines(stat) {
		if s, ok := strings.CutPrefix(l, "btime "); ok {
			if sec, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
				return time.Unix(sec, 0)
			}
		}
	}
	return time.Time{}
}

// hostEnding asks systemd whether the whole host is stopping, or only we are.
func hostEnding() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "systemctl", "is-system-running").Output() // it exits 1 for "stopping"
	return strings.TrimSpace(string(out)) == "stopping"
}
