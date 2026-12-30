//go:build live_e2e

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package live

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/lib/pq"
)

const (
	// runLimit bounds the whole test. It is under the -timeout of
	// `make test-e2e-live`: go test's own timeout is a panic, which cleans
	// nothing up.
	runLimit = 8 * time.Minute
	// stopLimit bounds how long a program may take to end after SIGTERM.
	// Wotan has the longest drain, --shutdown-timeout, 15 s by default.
	stopLimit = 25 * time.Second
	// readyLimit bounds a start, and recoverLimit a return to work after an
	// outage: a Wotan client that fell back to polling asks for its stream
	// again every 30 s, on top of a backoff.
	readyLimit   = 60 * time.Second
	recoverLimit = 100 * time.Second

	tailLines = 40

	// The issuer's two users of a run.
	operator, viewer = "live-operator", "live-viewer"
)

// image is the Well's (docker-compose.yml), as in scripts/well/test-*.sh.
func image() string {
	if v := os.Getenv("LIVE_E2E_POSTGRES_IMAGE"); v != "" {
		return v
	}
	return "postgres:16.15-alpine"
}

// current is the stack of this process, for the interrupt handler.
var (
	currentMu sync.Mutex
	current   *stack
)

func TestMain(m *testing.M) {
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	end := func(why string, code int) {
		currentMu.Lock() // kept: nothing new starts
		fmt.Fprintf(os.Stderr, "live: %s; cleaning up\n", why)
		if current != nil {
			if code == 1 {
				fmt.Fprint(os.Stderr, current.tails())
			}
			current.close()
		}
		os.Exit(code)
	}
	go func() {
		select {
		case s := <-sig:
			end(s.String(), 130)
		case <-time.After(runLimit):
			end("not finished after "+runLimit.String(), 1)
		}
	}()
	os.Exit(m.Run())
}

// program is one of the services under test.
type program struct {
	spec programSpec
	bin  string
	port int
	log  string

	cmd  *exec.Cmd
	done chan struct{} // closed when cmd has been waited for
	err  error         // its result, once done
}

func (p *program) running() bool {
	if p.cmd == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

type stack struct {
	repo, dir string
	container string
	bounds    bounds
	http      *http.Client // shows the operator's certificate
	bare      *http.Client // shows none
	db        *sql.DB      // the superuser of the throwaway server

	wotan, issuer, timeguru, board *program
	wotanGRPC, pgPort              int
	operatorPW, viewerPW           string

	mu       sync.Mutex
	all      []*program
	secrets  []string
	strayed  error // what the watch saw that is not of this run
	closed   bool
	closing  sync.Once
	stopLook chan struct{}
	spawn    chan func()
}

// newStack chooses the addresses, builds the programs and starts everything.
func newStack(t *testing.T) *stack {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatal("docker is needed for the throwaway PostgreSQL")
	}
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	// LIVE_E2E_DIR is where the run's directory is made: the binaries take
	// some 200 MB, which a small /tmp may not have.
	base := os.Getenv("LIVE_E2E_DIR")
	dir, err := os.MkdirTemp(base, "live-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	s := &stack{repo: repo, dir: dir, stopLook: make(chan struct{}), spawn: make(chan func()),
		container: containerPrefix + strconv.Itoa(os.Getpid()) + "-" + random(t, 4)}
	// A child gets SIGKILL when the thread that started it ends (Pdeathsig),
	// so one thread starts them all, and it lives as long as the process.
	go func() {
		runtime.LockOSThread()
		for f := range s.spawn {
			f()
		}
		select {}
	}()
	currentMu.Lock()
	current = s
	currentMu.Unlock()
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(s.tails())
		}
		s.close()
	})

	s.bounds = bounds{dir: dir, files: []string{filepath.Join(repo, "configs/wotan.yaml")}}
	s.bounds.ports = choosePorts(t, 7)
	s.configure(t)

	// The proof, before anything runs: every program is told of this run's
	// own addresses and files only.
	for _, p := range s.all {
		if err := checkProgram(p.spec, s.bounds); err != nil {
			t.Fatalf("refusing to start: %v", err)
		}
	}
	go s.look()

	s.build(t)
	s.operatorPW = s.addUser(t, operator, "operator")
	s.viewerPW = s.addUser(t, viewer, "viewer")
	s.startWell(t)
	// Wotan first: the board that finds none at its start runs without one.
	for _, p := range []*program{s.wotan, s.issuer, s.timeguru, s.board} {
		s.start(t, p)
		s.waitReady(t, p, readyLimit)
	}
	return s
}

// choosePorts takes n free ports below the range the kernel hands out by
// itself (32768 and up), so that nobody is given one while its program is
// being restarted.
func choosePorts(t *testing.T, n int) []int {
	t.Helper()
	var out []int
	for range 2000 {
		if len(out) == n {
			return out
		}
		r, err := rand.Int(rand.Reader, big.NewInt(5000))
		if err != nil {
			t.Fatal(err)
		}
		p := 27000 + int(r.Int64())
		if slices.Contains(out, p) || slices.Contains(livePorts, p) {
			continue
		}
		l, err := net.Listen("tcp", ":"+strconv.Itoa(p)) // closed at once: asks whether the port is free on every address
		if err != nil {
			continue
		}
		_ = l.Close()
		out = append(out, p)
	}
	t.Fatal("no free ports between 27000 and 32000")
	return nil
}

func random(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// secret is a new random value that no log may show.
func (s *stack) secret(t *testing.T) string {
	t.Helper()
	v := random(t, 24)
	s.hide(v)
	return v
}

func (s *stack) hide(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(v) >= 8 && !slices.Contains(s.secrets, v) {
		s.secrets = append(s.secrets, v)
	}
}

// configure writes down how each program is started. Every environment is
// complete: nothing comes from the one this test runs in.
func (s *stack) configure(t *testing.T) {
	t.Helper()
	at := func(parts ...string) string { return filepath.Join(append([]string{s.dir}, parts...)...) }
	addr := func(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }
	p := s.bounds.ports
	s.pgPort, s.wotanGRPC = p[0], p[1]
	issuerURL := "https://" + addr(p[3])

	// What every program reads, whether it uses it or not: a variable with a
	// live default is set for all of them.
	common := func(name string) map[string]string {
		return map[string]string{
			"PATH": "/usr/bin:/bin", "HOME": at("home"), "TMPDIR": at("home"),
			"UNHEADED_TLS_ENABLED":   "true",
			"UNHEADED_TLS_CA_CERT":   at("tls", name, "ca.pem"),
			"UNHEADED_TLS_CERT":      at("tls", name, name+".pem"),
			"UNHEADED_TLS_KEY_FILE":  at("tls", name, name+"-key.pem"),
			"UNHEADED_CRYPTO_POLICY": at("etc", "crypto-policy.yaml"),
			"UNHEADED_MODULES_DIR":   at("modules"),
			"AUTH_ENABLED":           "true",
			"AUTH_KEY_FILE":          at("keys", name+".key"),
			"AUTH_TRUST_DIR":         at("trust.d"),
			"AUTH_CANARY_FILE":       at("etc", "canary.sha256"),
			"DISCOVERY_ADDR":         "127.0.0.1",
			"KINGDOM_NODE":           "live-e2e",
			"WOTAN_ADDR":             addr(p[2]),
			"WOTAN_GRPC_ADDR":        addr(p[1]),
		}
	}
	must := []string{"UNHEADED_TLS_CA_CERT", "UNHEADED_TLS_CERT", "UNHEADED_TLS_KEY_FILE", "UNHEADED_CRYPTO_POLICY",
		"UNHEADED_MODULES_DIR", "AUTH_KEY_FILE", "AUTH_TRUST_DIR", "AUTH_CANARY_FILE",
		"DISCOVERY_ADDR", "WOTAN_ADDR", "WOTAN_GRPC_ADDR"}
	well := []string{"WELL_HOST", "WELL_PORT", "WELL_USER", "WELL_PASSWORD", "WELL_DB", "WELL_SSLROOTCERT"}
	add := func(name, bin string, port int, args []string, env map[string]string, more ...string) *program {
		e := common(name)
		for k, v := range env {
			e[k] = v
		}
		pr := &program{bin: at("bin", bin), port: port, log: at("log", name+".log"),
			spec: programSpec{name: name, args: args, env: e, must: append(slices.Clone(must), more...)}}
		s.all = append(s.all, pr)
		return pr
	}
	wellEnv := func(user string, env map[string]string) map[string]string {
		for k, v := range map[string]string{"WELL_HOST": "127.0.0.1", "WELL_PORT": strconv.Itoa(s.pgPort), "WELL_USER": user,
			"WELL_PASSWORD": s.secret(t), "WELL_DB": "unheaded_app", "WELL_ZHEN_DB": "unheaded_zhen",
			"WELL_SSLMODE": "verify-full", "WELL_SSLROOTCERT": at("tls", "postgres", "ca.pem")} {
			env[k] = v
		}
		return env
	}

	s.wotan = add("wotan", "wotan", p[2], []string{"--bind", "127.0.0.1", "--http-port", strconv.Itoa(p[2]), "--grpc-port", strconv.Itoa(p[1]),
		"--enable-tls", "--tls-cert", at("tls", "wotan", "wotan.pem"), "--tls-key", at("tls", "wotan", "wotan-key.pem"),
		"--topic-config", filepath.Join(s.repo, "configs/wotan.yaml"),
		"--store-data-dir", at("wotan"), "--cluster-pki-dir", at("wotan", "pki")},
		map[string]string{"AUTH_ALLOW_CALLERS": "dashboard-backend,kanban-app,timeguru"},
		"--bind", "--http-port", "--grpc-port", "--tls-cert", "--tls-key", "--topic-config", "--store-data-dir", "--cluster-pki-dir")

	s.issuer = add("unheaded-auth", "unheaded-auth", p[3], []string{"-listen", addr(p[3]), "-issuer-url", issuerURL,
		"-key-file", at("keys", "unheaded-auth.key"), "-users-file", at("etc", "users.json"), "-audiences", "unheaded,kanban-app"},
		map[string]string{"AUTH_LOCKOUT_FILE": at("etc", "lockout.conf"), "AUTH_CLIENTS_FILE": at("etc", "clients.yaml"),
			"AUTH_PROVIDERS_FILE": at("etc", "providers.yaml"), "AUTH_STATE_DIR": at("state")},
		"-listen", "-issuer-url", "-key-file", "-users-file", "AUTH_LOCKOUT_FILE", "AUTH_CLIENTS_FILE", "AUTH_PROVIDERS_FILE", "AUTH_STATE_DIR")

	s.timeguru = add("timeguru", "timeguru", p[4], nil, wellEnv("app_timeguru", map[string]string{
		"TIMEGURU_LISTEN": addr(p[4]), "AUTH_ALLOW_CALLERS": "kanban-app",
		"TIMELINE_PATH": at("timeline.md"), "SYNC_DIR": at("sync")}),
		append(slices.Clone(well), "TIMEGURU_LISTEN", "TIMELINE_PATH", "SYNC_DIR")...)

	s.board = add("kanban-app", "kanban-app", p[5], nil, wellEnv("app_kanban", map[string]string{
		"KANBAN_LISTEN": addr(p[5]), "TIMEGURU_ADDR": addr(p[4]), "AUTH_ISSUER_URL": issuerURL,
		"AUTH_ALLOW_CALLERS": "zhen-agentd",
		// Reads are open to the networks named here. This one is a
		// documentation network (RFC 5737), so this test needs a login even
		// to read.
		"AUTH_ANONYMOUS_FROM": "192.0.2.0/24",
		"KANBAN_RUNBOOKS_DIR": at("runbooks")}),
		append(slices.Clone(well), "KANBAN_LISTEN", "TIMEGURU_ADDR", "AUTH_ISSUER_URL", "KANBAN_RUNBOOKS_DIR")...)
}

// build makes the binaries, the certificates and the service keys, by the
// repository's own programs.
func (s *stack) build(t *testing.T) {
	t.Helper()
	for _, d := range []string{"bin", "log", "home", "etc", "keys", "trust.d", "state", "wotan", "sync", "runbooks", "modules", "db"} {
		if err := os.MkdirAll(filepath.Join(s.dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pkgs := []string{"./services/wotan/cmd/wotan", "./cmd/unheaded-auth", "./services/timeguru/cmd/timeguru", "./cmd/kanban-app", "./cmd/cert-gen", "./cmd/unheaded-keygen"}
	begin := time.Now()
	s.tool(t, s.repo, nil, "", "go", append([]string{"build", "-p", "2", "-o", filepath.Join(s.dir, "bin") + "/"}, pkgs...)...)
	t.Logf("built the programs in %s", time.Since(begin).Round(time.Second))

	bin := func(n string) string { return filepath.Join(s.dir, "bin", n) }
	s.tool(t, s.dir, nil, "", bin("cert-gen"), "-out", filepath.Join(s.dir, "tls"), "-layout", "per-service",
		"-services", "wotan,unheaded-auth,timeguru,kanban-app,postgres,dashboard-backend,unheaded-cli", "-ttl", "2h")
	for _, n := range []string{"wotan", "unheaded-auth", "timeguru", "kanban-app", "dashboard-backend"} {
		s.tool(t, s.dir, nil, "", bin("unheaded-keygen"), "-dir", filepath.Join(s.dir, "keys"), "-trust-dir", filepath.Join(s.dir, "trust.d"), n)
	}
	// The shipped policy, by name: with none named a program looks in /etc.
	s.copyFile(t, filepath.Join(s.repo, "pkg/cryptopolicy/crypto-policy.yaml"), filepath.Join(s.dir, "etc", "crypto-policy.yaml"))
	s.writeTimeline(t, "first light")

	ca, err := os.ReadFile(filepath.Join(s.dir, "tls", "kanban-app", "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("cert-gen wrote no CA")
	}
	own, err := tls.LoadX509KeyPair(filepath.Join(s.dir, "tls", "unheaded-cli", "unheaded-cli.pem"), filepath.Join(s.dir, "tls", "unheaded-cli", "unheaded-cli-key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	client := func(certs ...tls.Certificate) *http.Client {
		return &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, Certificates: certs, MinVersion: tls.VersionTLS13}, ForceAttemptHTTP2: true}}
	}
	s.http, s.bare = client(own), client()
}

// writeTimeline is timeguru's source file, with one milestone of this name.
func (s *stack) writeTimeline(t *testing.T, milestone string) {
	t.Helper()
	text := "# Timeline\n\n### Phase 1: Live test (IN PROGRESS)\n\n#### Milestone 1.1: " + milestone + "\n\n- [x] one\n- [ ] two\n"
	tmp := filepath.Join(s.dir, "home", "timeline.new")
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(s.dir, "timeline.md")); err != nil {
		t.Fatal(err)
	}
}

func (s *stack) copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from) // a file of the repository
	if err == nil {
		err = os.WriteFile(to, b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// addUser gives the issuer a user, as its operator does.
func (s *stack) addUser(t *testing.T, name, role string) (password string) {
	t.Helper()
	password = s.secret(t)
	s.tool(t, s.dir, s.issuer.spec.environ(), password+"\n", filepath.Join(s.dir, "bin", "unheaded-auth"),
		"user", "add", name, "--roles", role, "--password-stdin", "--users-file", filepath.Join(s.dir, "etc", "users.json"))
	return password
}

// tool runs a helper to its end. env nil is this process's own.
func (s *stack) tool(t *testing.T, dir string, env []string, stdin, name string, args ...string) {
	t.Helper()
	if out, err := s.output(dir, env, stdin, name, args...); err != nil {
		t.Fatalf("%s: %v\n%s", filepath.Base(name), err, s.scrub(out))
	}
}

func (s *stack) output(dir string, env []string, stdin, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...) // this test's own programs, go and docker
	cmd.Dir, cmd.Env, cmd.Stdin = dir, env, strings.NewReader(stdin)
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := s.launch(cmd); err != nil {
		return "", err
	}
	stop := time.AfterFunc(5*time.Minute, func() { _ = cmd.Process.Kill() })
	defer stop.Stop()
	err := cmd.Wait()
	return out.String(), err
}

// launch starts cmd so that it cannot outlive this process, even one that is
// killed with SIGKILL.
func (s *stack) launch(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setpgid: true}
	res := make(chan error)
	s.spawn <- func() { res <- cmd.Start() }
	return <-res
}

// docker runs one docker command on this run's container, after the guard.
func (s *stack) docker(env []string, args ...string) (string, error) {
	if err := checkDocker(args, s.container, s.bounds); err != nil {
		return "", fmt.Errorf("refused: %w", err)
	}
	return s.output(s.dir, append(os.Environ(), env...), "", "docker", args...)
}

// startWell starts the throwaway PostgreSQL and lets db/init.sh migrate it,
// which is what a new Well does. A password goes in by the environment, so
// it is on no command line.
func (s *stack) startWell(t *testing.T) {
	t.Helper()
	db := filepath.Join(s.dir, "db")
	if err := os.CopyFS(filepath.Join(db, "migrations"), os.DirFS(filepath.Join(s.repo, "db/migrations"))); err != nil {
		t.Fatal(err)
	}
	s.copyFile(t, filepath.Join(s.repo, "db/init.sh"), filepath.Join(db, "init.sh"))
	for from, to := range map[string]string{"postgres.pem": "server.crt", "postgres-key.pem": "server.key"} {
		s.copyFile(t, filepath.Join(s.dir, "tls", "postgres", from), filepath.Join(db, to))
	}
	// The server's account copies the pair to its own directory: it refuses a
	// key that belongs to another user.
	ssl := "cp /well/server.crt /well/server.key \"$PGDATA/\"\nchmod 600 \"$PGDATA/server.key\"\necho \"ssl = on\" >>\"$PGDATA/postgresql.conf\"\n"
	if err := os.WriteFile(filepath.Join(db, "tls.sh"), []byte(ssl), 0o600); err != nil {
		t.Fatal(err)
	}
	// The container's users read these; on the host the directory above is
	// this user's alone.
	if err := filepath.WalkDir(db, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(p, 0o755)
		}
		return os.Chmod(p, 0o644)
	}); err != nil {
		t.Fatal(err)
	}

	super := s.secret(t)
	currentMu.Lock() // an interrupt waits, or it would clean up before the container is there
	// timeout: the server ends by itself if this process is killed before it
	// can clean up.
	out, err := s.docker([]string{"POSTGRES_PASSWORD=" + super, "APP_KANBAN_PASSWORD=" + s.board.spec.env["WELL_PASSWORD"],
		"APP_TIMEGURU_PASSWORD=" + s.timeguru.spec.env["WELL_PASSWORD"]},
		"run", "-d", "--name", s.container, "--label", "live-e2e", "--memory", "512m",
		"-p", "127.0.0.1:"+strconv.Itoa(s.pgPort)+":5432",
		"-e", "POSTGRES_USER=unheaded", "-e", "POSTGRES_DB=postgres", "-e", "POSTGRES_PASSWORD", "-e", "APP_KANBAN_PASSWORD", "-e", "APP_TIMEGURU_PASSWORD",
		"-v", db+":/well:ro", "-v", filepath.Join(db, "migrations")+":/migrations:ro",
		"-v", filepath.Join(db, "init.sh")+":/docker-entrypoint-initdb.d/00-init.sh:ro",
		"-v", filepath.Join(db, "tls.sh")+":/docker-entrypoint-initdb.d/99-tls.sh:ro",
		"--entrypoint", "timeout", image(), "-s", "INT", strconv.Itoa(int((runLimit+2*time.Minute)/time.Second)), "docker-entrypoint.sh", "postgres", "-c", "fsync=off")
	currentMu.Unlock()
	if err != nil {
		t.Fatalf("start PostgreSQL: %v\n%s", err, s.scrub(out))
	}
	conn, err := pq.NewConnector(fmt.Sprintf("host=127.0.0.1 port=%d user=unheaded password=%s dbname=unheaded_app sslmode=verify-full sslrootcert=%s connect_timeout=5",
		s.pgPort, super, filepath.Join(s.dir, "tls", "postgres", "ca.pem")))
	if err != nil {
		t.Fatal(err)
	}
	s.db = sql.OpenDB(conn)
	s.db.SetMaxIdleConns(0) // an outage leaves no dead connection behind
	s.waitWell(t)
}

func (s *stack) waitWell(t *testing.T) {
	t.Helper()
	s.wait(t, "PostgreSQL answers", 2*time.Minute, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return s.db.PingContext(ctx)
	})
}

func (s *stack) start(t *testing.T, p *program) {
	t.Helper()
	currentMu.Lock() // not while an interrupt is cleaning up
	defer currentMu.Unlock()
	f, err := os.OpenFile(p.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()           // the child has its own
	cmd := exec.Command(p.bin, p.spec.args...) // a program this test built
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = s.dir, p.spec.environ(), f, f
	if err := s.launch(cmd); err != nil {
		t.Fatalf("start %s: %v", p.spec.name, err)
	}
	done := make(chan struct{})
	s.mu.Lock()
	p.cmd, p.done = cmd, done
	s.mu.Unlock()
	go func() {
		err := cmd.Wait()
		s.mu.Lock()
		p.err = err
		s.mu.Unlock()
		close(done)
	}()
}

// stop sends SIGTERM and wants a clean end: exit status 0, in time.
func (s *stack) stop(t *testing.T, p *program) {
	t.Helper()
	begin := time.Now()
	if !p.running() {
		t.Fatalf("%s is not running", p.spec.name)
	}
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM to %s: %v", p.spec.name, err)
	}
	select {
	case <-p.done:
	case <-time.After(stopLimit):
		t.Fatalf("%s still runs %s after SIGTERM", p.spec.name, stopLimit)
	}
	if p.err != nil {
		t.Fatalf("%s on SIGTERM: %v, want exit status 0", p.spec.name, p.err)
	}
	t.Logf("%s ended %s after SIGTERM", p.spec.name, time.Since(begin).Round(10*time.Millisecond))
}

func (s *stack) waitReady(t *testing.T, p *program, limit time.Duration) {
	t.Helper()
	s.wait(t, p.spec.name+" is ready", limit, func() error {
		if !p.running() {
			s.noStray(t) // it may be this test that killed it
			t.Fatalf("%s ended at its start", p.spec.name)
		}
		a, err := s.call(http.MethodGet, p, "/ready", nil, nil)
		if err != nil {
			return err
		}
		return a.want(http.StatusOK)
	})
}

// wait asks until cond holds. There is no fixed wait anywhere in this test.
// It asks quickly at first and then once a second: the board takes 120
// requests a minute from one address, probes included.
func (s *stack) wait(t *testing.T, what string, limit time.Duration, cond func() error) {
	t.Helper()
	begin := time.Now()
	pause := 50 * time.Millisecond
	for {
		err := cond()
		s.noStray(t)
		if err == nil {
			if d := time.Since(begin); d > time.Second {
				t.Logf("%s: after %s", what, d.Round(100*time.Millisecond))
			}
			return
		}
		if time.Since(begin) > limit {
			t.Fatalf("not within %s: %s: %s", limit, what, s.scrub(err.Error()))
		}
		time.Sleep(pause)
		pause = min(pause*3/2, time.Second)
	}
}

// look watches what every program, and this one, holds open.
func (s *stack) look() {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-s.stopLook:
			return
		case <-tick.C:
		}
		s.mu.Lock()
		pids := map[string]int{"this test": os.Getpid()}
		for _, p := range s.all {
			if p.running() {
				pids[p.spec.name] = p.cmd.Process.Pid
			}
		}
		s.mu.Unlock()
		for name, pid := range pids {
			if err := checkOpen(pid, s.bounds); err != nil {
				s.mu.Lock()
				if s.strayed == nil {
					s.strayed = fmt.Errorf("%s: %w", name, err)
				}
				s.mu.Unlock()
				s.killAll()
				return
			}
		}
	}
}

func (s *stack) noStray(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.strayed != nil {
		t.Fatalf("a program left this run, everything was killed: %v", s.strayed)
	}
}

func (s *stack) killAll() {
	s.mu.Lock()
	var ps []*program
	for _, p := range s.all {
		if p.running() {
			ps = append(ps, p)
		}
	}
	s.mu.Unlock()
	for _, p := range ps {
		_ = p.cmd.Process.Kill()
	}
	for _, p := range ps {
		<-p.done
	}
}

// close leaves nothing behind: no process, no container, no file.
func (s *stack) close() {
	s.closing.Do(func() {
		close(s.stopLook)
		s.killAll()
		if s.db != nil {
			_ = s.db.Close()
		}
		if out, err := s.docker(nil, "rm", "-f", "-v", s.container); err != nil && !strings.Contains(out, "No such container") {
			fmt.Fprintf(os.Stderr, "live: remove container %s: %v %s\n", s.container, err, s.scrub(out))
		}
		if err := os.RemoveAll(s.dir); err != nil {
			fmt.Fprintf(os.Stderr, "live: remove %s: %v\n", s.dir, err)
		}
	})
}

// tokenRE is a JWT, whoever made it.
var tokenRE = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)

func (s *stack) scrub(text string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.secrets {
		text = strings.ReplaceAll(text, v, "[secret]")
	}
	return tokenRE.ReplaceAllString(text, "[token]")
}

// tails is the end of every log, without secrets.
func (s *stack) tails() string {
	var b strings.Builder
	section := func(name, text string) {
		lines := strings.Split(strings.TrimRight(s.scrub(text), "\n"), "\n")
		if len(lines) > tailLines {
			lines = lines[len(lines)-tailLines:]
		}
		fmt.Fprintf(&b, "\n--- %s, last lines ---\n%s\n", name, strings.Join(lines, "\n"))
	}
	for _, p := range s.all {
		text, err := os.ReadFile(p.log)
		if err != nil {
			text = []byte("(never started)")
		}
		section(p.spec.name, string(text))
	}
	out, err := s.docker(nil, "logs", "--tail", strconv.Itoa(tailLines), s.container)
	if err != nil {
		out = "(never started)"
	}
	section("postgres", out)
	return b.String()
}

// leaks names every log that shows a secret.
func (s *stack) leaks() error {
	var errs []error
	for _, p := range s.all {
		text, err := os.ReadFile(p.log)
		if err != nil {
			return err
		}
		if string(text) != s.scrub(string(text)) {
			errs = append(errs, fmt.Errorf("the log of %s shows a password, a session or a token", p.spec.name))
		}
	}
	return errors.Join(errs...)
}

// answer is an HTTP answer, read.
type answer struct {
	from    string
	status  int
	body    string
	cookies []*http.Cookie
}

func (a answer) want(status int) error {
	if a.status != status {
		return fmt.Errorf("%s: status %d, want %d: %.300s", a.from, a.status, status, a.body)
	}
	return nil
}

// call sends one request to p; body is JSON or nil.
func (s *stack) call(method string, p *program, path string, body io.Reader, change func(*http.Request)) (answer, error) {
	return s.callAs(s.http, method, p, path, body, change)
}

func (s *stack) callAs(client *http.Client, method string, p *program, path string, body io.Reader, change func(*http.Request)) (answer, error) {
	req, err := http.NewRequest(method, "https://127.0.0.1:"+strconv.Itoa(p.port)+path, body)
	if err != nil {
		return answer{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if change != nil {
		change(req)
	}
	res, err := client.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return answer{}, err
	}
	return answer{from: method + " " + p.spec.name + path, status: res.StatusCode, body: string(b), cookies: res.Cookies()}, nil
}
