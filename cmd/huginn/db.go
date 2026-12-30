// SPDX-License-Identifier: GPL-3.0-or-later
//
// db.go — optional PostgreSQL health metrics for huginn.
//
// Activated when the YAML config contains a non-empty `databases:` section.
// One connection is opened per DSN; metrics are collected on the push interval.
//
// Emitted metrics (all labelled host= and db=):
//   huginn_pg_up                  1 if reachable, 0 if not
//   huginn_pg_size_bytes          total on-disk size of the database
//   huginn_pg_connections         active backend connections
//   huginn_pg_commits_total       cumulative transaction commits
//   huginn_pg_rollbacks_total     cumulative transaction rollbacks
//   huginn_pg_cache_hit_ratio     blks_hit / (blks_hit + blks_read), 0-1
//   huginn_pg_deadlocks_total     cumulative deadlocks detected
//   huginn_pg_locks               current lock count
//   huginn_pg_ssl_connections     client connections by TLS version and cipher
//                                 ("none" without TLS; the Unix socket too)
//   huginn_pg_setting_info        1 per TLS setting of the server, its value a
//                                 label (ADR-160 layer A)

package main

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
	zlog "github.com/rs/zerolog/log"

	"unheaded/pkg/database"
)

// DBConfig is one monitored database entry in huginn.yaml.
type DBConfig struct {
	Name string `yaml:"name"` // logical label used in metrics
	// DSN without the password, e.g. postgres://huginn_reader@localhost:5432/unheaded_app?sslmode=require.
	// lib/pq takes the password from PGPASSWORD (huginn.service's EnvironmentFile,
	// root-only), so the world-readable huginn.yaml holds no credential.
	DSN string `yaml:"dsn"`
}

// DBSnapshot holds one scrape of pg_stat_database for a single DB.
type DBSnapshot struct {
	Name        string
	Up          float64
	StatsRead   bool // the readings from SizeBytes to Deadlocks were taken
	LocksRead   bool
	SizeBytes   float64
	Connections float64
	Commits     float64
	Rollbacks   float64
	CacheHit    float64
	Deadlocks   float64
	Locks       float64
	SSL         []SSLCount
	Settings    []PGSetting
}

// SSLCount is how many client connections speak one TLS version and cipher.
type SSLCount struct {
	Version, Cipher string
	N               float64
}

// PGSetting is one of the server's TLS settings.
type PGSetting struct{ Name, Value string }

// pgTLSSettings are the settings reported; a server without one (16 has no
// ssl_groups, 18 no ssl_ecdh_curve) leaves it out.
var pgTLSSettings = []string{"ssl", "ssl_min_protocol_version", "ssl_max_protocol_version", "ssl_ciphers", "ssl_tls13_ciphers", "ssl_ecdh_curve", "ssl_groups", "password_encryption"}

const (
	maxSSLRows      = 16  // TLS version and cipher pairs reported
	maxSettingValue = 200 // characters of a setting's value reported
)

// dbCollector manages open connections and periodic scrapes.
type dbCollector struct {
	cfgs []DBConfig
	dbs  []*sql.DB
}

func newDBCollector(cfgs []DBConfig) *dbCollector {
	c := &dbCollector{cfgs: cfgs}
	for _, cfg := range cfgs {
		db, err := database.OpenDSN(cfg.DSN)
		if err != nil {
			zlog.Warn().Msgf("db open %q: %v", cfg.Name, err)
			c.dbs = append(c.dbs, nil)
			continue
		}
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		db.SetConnMaxLifetime(5 * time.Minute)
		c.dbs = append(c.dbs, db)
	}
	return c
}

func (c *dbCollector) collect() []DBSnapshot {
	snaps := make([]DBSnapshot, len(c.cfgs))
	for i, cfg := range c.cfgs {
		snaps[i].Name = cfg.Name
		db := c.dbs[i]
		if db == nil {
			continue
		}

		// Ping first — drives huginn_pg_up
		if err := db.Ping(); err != nil {
			snaps[i].Up = 0
			continue
		}
		snaps[i].Up = 1

		// pg_stat_database row for the connected database
		row := db.QueryRow(`
			SELECT
				pg_database_size(current_database()),
				numbackends,
				xact_commit,
				xact_rollback,
				CASE WHEN blks_hit + blks_read = 0 THEN 0
				     ELSE blks_hit::float / (blks_hit + blks_read)
				END,
				deadlocks
			FROM pg_stat_database
			WHERE datname = current_database()`)

		var size, conns, commits, rollbacks, cacheHit, deadlocks float64
		if err := row.Scan(&size, &conns, &commits, &rollbacks, &cacheHit, &deadlocks); err == nil {
			snaps[i].SizeBytes = size
			snaps[i].Connections = conns
			snaps[i].Commits = commits
			snaps[i].Rollbacks = rollbacks
			snaps[i].CacheHit = cacheHit
			snaps[i].Deadlocks = deadlocks
			snaps[i].StatsRead = true
		}

		// Total lock count across all relations
		lockRow := db.QueryRow(`SELECT count(*) FROM pg_locks`)
		var locks float64
		if err := lockRow.Scan(&locks); err == nil {
			snaps[i].Locks, snaps[i].LocksRead = locks, true
		}
		snaps[i].SSL, snaps[i].Settings = collectTLS(db)
	}
	return snaps
}

// collectTLS reads what this database's clients negotiated, and the server's
// TLS settings: counts and settings, no user, address or query.
func collectTLS(db *sql.DB) ([]SSLCount, []PGSetting) {
	var conns []SSLCount
	rows, err := db.Query(`
		SELECT coalesce(s.version, 'none'), coalesce(s.cipher, 'none'), count(*)
		FROM pg_stat_ssl s JOIN pg_stat_activity a USING (pid)
		WHERE a.datname = current_database() AND a.backend_type = 'client backend'
		GROUP BY 1, 2 ORDER BY 3 DESC, 1, 2 LIMIT $1`, maxSSLRows)
	if err == nil {
		for rows.Next() {
			var c SSLCount
			if rows.Scan(&c.Version, &c.Cipher, &c.N) == nil {
				conns = append(conns, c)
			}
		}
		_ = rows.Close()
	}
	var settings []PGSetting
	rows, err = db.Query(`SELECT name, left(setting, $1) FROM pg_settings WHERE name = ANY($2) ORDER BY name`, maxSettingValue, pq.Array(pgTLSSettings))
	if err == nil {
		for rows.Next() {
			var s PGSetting
			if rows.Scan(&s.Name, &s.Value) == nil {
				settings = append(settings, s)
			}
		}
		_ = rows.Close()
	}
	return conns, settings
}

// promTextDB renders DB snapshots as Prometheus exposition lines.
func promTextDB(host string, snaps []DBSnapshot) string {
	if len(snaps) == 0 {
		return ""
	}
	var b strings.Builder
	for _, s := range snaps {
		lbl := fmt.Sprintf("{host=%q,db=%q}", host, s.Name)
		fmt.Fprintf(&b, "huginn_pg_up%s %g\n", lbl, s.Up)
		if s.Up == 0 {
			continue
		}
		// A query that failed has no reading. A zero in its place is a counter
		// that was reset, and the next reading counts everything once more.
		if s.StatsRead {
			fmt.Fprintf(&b, "huginn_pg_size_bytes%s %g\n", lbl, s.SizeBytes)
			fmt.Fprintf(&b, "huginn_pg_connections%s %g\n", lbl, s.Connections)
			fmt.Fprintf(&b, "huginn_pg_commits_total%s %g\n", lbl, s.Commits)
			fmt.Fprintf(&b, "huginn_pg_rollbacks_total%s %g\n", lbl, s.Rollbacks)
			fmt.Fprintf(&b, "huginn_pg_cache_hit_ratio%s %g\n", lbl, s.CacheHit)
			fmt.Fprintf(&b, "huginn_pg_deadlocks_total%s %g\n", lbl, s.Deadlocks)
		}
		if s.LocksRead {
			fmt.Fprintf(&b, "huginn_pg_locks%s %g\n", lbl, s.Locks)
		}
		for _, c := range s.SSL {
			fmt.Fprintf(&b, "huginn_pg_ssl_connections{host=%q,db=%q,version=%q,cipher=%q} %g\n", host, s.Name, c.Version, c.Cipher, c.N)
		}
		for _, p := range s.Settings {
			fmt.Fprintf(&b, "huginn_pg_setting_info{host=%q,db=%q,name=%q,value=%q} 1\n", host, s.Name, p.Name, p.Value)
		}
	}
	return b.String()
}
