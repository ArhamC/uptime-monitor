// Package store persists monitored sites and their check results in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver (no C compiler needed)
)

// ErrNotFound is returned when a site does not exist.
var ErrNotFound = errors.New("not found")

// Site is a URL that is checked on a fixed interval.
type Site struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Interval  int       `json:"interval_seconds"`
	CreatedAt time.Time `json:"created_at"`
}

// Check is the result of one request to a site.
type Check struct {
	ID         int64     `json:"id"`
	SiteID     int64     `json:"site_id"`
	CheckedAt  time.Time `json:"checked_at"`
	Up         bool      `json:"up"`
	StatusCode int       `json:"status_code"`
	ResponseMS int64     `json:"response_ms"`
	Error      string    `json:"error,omitempty"`
}

// Stats summarises a site's recent checks.
type Stats struct {
	UptimePercent float64 `json:"uptime_percent"`
	AvgResponseMS float64 `json:"avg_response_ms"`
	TotalChecks   int     `json:"total_checks"`
}

// Store wraps a SQLite database.
type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS sites (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	name             TEXT    NOT NULL,
	url              TEXT    NOT NULL,
	interval_seconds INTEGER NOT NULL,
	created_at       INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS checks (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	site_id     INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
	checked_at  INTEGER NOT NULL,
	up          INTEGER NOT NULL,
	status_code INTEGER NOT NULL,
	response_ms INTEGER NOT NULL,
	error       TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_checks_site_time ON checks(site_id, checked_at);
`

// Open opens (or creates) the database at path and applies the schema.
// Use ":memory:" for a throwaway in-memory database, handy in tests.
func Open(path string) (*Store, error) {
	dsn := path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	// SQLite allows one writer at a time; a single connection avoids
	// "database is locked" errors and keeps :memory: databases shared.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// AddSite inserts a new site and returns it with its ID filled in.
func (s *Store) AddSite(ctx context.Context, name, url string, interval int) (Site, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO sites (name, url, interval_seconds, created_at) VALUES (?, ?, ?, ?)`,
		name, url, interval, now.Unix())
	if err != nil {
		return Site{}, fmt.Errorf("insert site: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Site{}, err
	}
	return Site{ID: id, Name: name, URL: url, Interval: interval, CreatedAt: now.Truncate(time.Second)}, nil
}

// ListSites returns all sites, oldest first.
func (s *Store) ListSites(ctx context.Context) ([]Site, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, url, interval_seconds, created_at FROM sites ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list sites: %w", err)
	}
	defer rows.Close()

	sites := []Site{}
	for rows.Next() {
		var site Site
		var created int64
		if err := rows.Scan(&site.ID, &site.Name, &site.URL, &site.Interval, &created); err != nil {
			return nil, err
		}
		site.CreatedAt = time.Unix(created, 0).UTC()
		sites = append(sites, site)
	}
	return sites, rows.Err()
}

// GetSite returns one site, or ErrNotFound.
func (s *Store) GetSite(ctx context.Context, id int64) (Site, error) {
	var site Site
	var created int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, url, interval_seconds, created_at FROM sites WHERE id = ?`, id).
		Scan(&site.ID, &site.Name, &site.URL, &site.Interval, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Site{}, ErrNotFound
	}
	if err != nil {
		return Site{}, fmt.Errorf("get site: %w", err)
	}
	site.CreatedAt = time.Unix(created, 0).UTC()
	return site, nil
}

// DeleteSite removes a site and (through ON DELETE CASCADE) its checks.
func (s *Store) DeleteSite(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sites WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete site: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AddCheck records the result of one check.
func (s *Store) AddCheck(ctx context.Context, c Check) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO checks (site_id, checked_at, up, status_code, response_ms, error)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		c.SiteID, c.CheckedAt.UTC().UnixMilli(), c.Up, c.StatusCode, c.ResponseMS, c.Error)
	if err != nil {
		return fmt.Errorf("insert check: %w", err)
	}
	return nil
}

// RecentChecks returns up to limit of a site's latest checks, newest first.
func (s *Store) RecentChecks(ctx context.Context, siteID int64, limit int) ([]Check, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, site_id, checked_at, up, status_code, response_ms, error
		 FROM checks WHERE site_id = ? ORDER BY checked_at DESC, id DESC LIMIT ?`,
		siteID, limit)
	if err != nil {
		return nil, fmt.Errorf("recent checks: %w", err)
	}
	defer rows.Close()

	checks := []Check{}
	for rows.Next() {
		var c Check
		var at int64
		if err := rows.Scan(&c.ID, &c.SiteID, &at, &c.Up, &c.StatusCode, &c.ResponseMS, &c.Error); err != nil {
			return nil, err
		}
		c.CheckedAt = time.UnixMilli(at).UTC()
		checks = append(checks, c)
	}
	return checks, rows.Err()
}

// StatsSince computes uptime and average response time from checks after since.
func (s *Store) StatsSince(ctx context.Context, siteID int64, since time.Time) (Stats, error) {
	var st Stats
	var upCount sql.NullInt64
	var avg sql.NullFloat64
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), SUM(up), AVG(CASE WHEN up = 1 THEN response_ms END)
		 FROM checks WHERE site_id = ? AND checked_at >= ?`,
		siteID, since.UTC().UnixMilli()).Scan(&st.TotalChecks, &upCount, &avg)
	if err != nil {
		return Stats{}, fmt.Errorf("stats: %w", err)
	}
	if st.TotalChecks > 0 {
		st.UptimePercent = float64(upCount.Int64) / float64(st.TotalChecks) * 100
	}
	st.AvgResponseMS = avg.Float64
	return st, nil
}

// PruneBefore deletes checks older than cutoff so the database stays small.
func (s *Store) PruneBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM checks WHERE checked_at < ?`, cutoff.UTC().UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("prune: %w", err)
	}
	return res.RowsAffected()
}
