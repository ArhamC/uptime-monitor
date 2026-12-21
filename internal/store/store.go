// Package store persists users, monitored sites and check results in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver (no C compiler needed)
)

var (
	// ErrNotFound is returned when a row does not exist (or belongs to someone else).
	ErrNotFound = errors.New("not found")
	// ErrEmailTaken is returned when registering an email that already has an account.
	ErrEmailTaken = errors.New("email already registered")
)

// User is an account that owns sites.
type User struct {
	ID             int64     `json:"id"`
	Email          string    `json:"email"`
	CreatedAt      time.Time `json:"created_at"`
	DiscordWebhook string    `json:"discord_webhook"`
	AlertEmail     string    `json:"alert_email"`
}

// Site is a URL that is checked on a fixed interval.
type Site struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"-"`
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

// migrations are applied in order; SQLite's user_version pragma records how
// many have run, so each one runs exactly once per database.
var migrations = []string{
	// 1: sites and checks
	`CREATE TABLE IF NOT EXISTS sites (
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
	CREATE INDEX IF NOT EXISTS idx_checks_site_time ON checks(site_id, checked_at);`,

	// 2: user accounts, login sessions, and site ownership
	`CREATE TABLE users (
		id              INTEGER PRIMARY KEY AUTOINCREMENT,
		email           TEXT    NOT NULL UNIQUE COLLATE NOCASE,
		password_hash   TEXT    NOT NULL,
		created_at      INTEGER NOT NULL,
		discord_webhook TEXT    NOT NULL DEFAULT '',
		alert_email     TEXT    NOT NULL DEFAULT ''
	);
	CREATE TABLE sessions (
		token_hash TEXT    PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		expires_at INTEGER NOT NULL
	);
	ALTER TABLE sites ADD COLUMN user_id INTEGER REFERENCES users(id) ON DELETE CASCADE;
	CREATE INDEX idx_sites_user ON sites(user_id);`,

	// 3: public sites shown on the homepage to everyone, owned by no user
	`ALTER TABLE sites ADD COLUMN public INTEGER NOT NULL DEFAULT 0;`,
}

// Open opens (or creates) the database at path and brings its schema up to date.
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
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		// PRAGMA can't take a bound parameter, but i is our own integer.
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// ---------- users ----------

// CreateUser adds an account. The first account ever created also takes
// ownership of any sites left over from before accounts existed.
func (s *Store) CreateUser(ctx context.Context, email, passwordHash string) (User, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users (email, password_hash, created_at) VALUES (?, ?, ?)`,
		email, passwordHash, now.Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return User{}, ErrEmailTaken
		}
		return User{}, fmt.Errorf("insert user: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return User{}, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sites SET user_id = ? WHERE user_id IS NULL AND public = 0`, id); err != nil {
		return User{}, fmt.Errorf("adopt sites: %w", err)
	}
	return User{ID: id, Email: email, CreatedAt: now.Truncate(time.Second)}, nil
}

const userColumns = `id, email, created_at, discord_webhook, alert_email`

func scanUser(row interface{ Scan(...any) error }, extra ...any) (User, error) {
	var u User
	var created int64
	dest := append([]any{&u.ID, &u.Email, &created, &u.DiscordWebhook, &u.AlertEmail}, extra...)
	if err := row.Scan(dest...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return User{}, ErrNotFound
		}
		return User{}, err
	}
	u.CreatedAt = time.Unix(created, 0).UTC()
	return u, nil
}

// UserByEmail returns an account and its password hash, for logging in.
func (s *Store) UserByEmail(ctx context.Context, email string) (User, string, error) {
	var hash string
	u, err := scanUser(s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+`, password_hash FROM users WHERE email = ?`, email), &hash)
	return u, hash, err
}

// UserByID returns an account.
func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ?`, id))
}

// UpdateAlertSettings sets where a user's down alerts are sent ("" turns one off).
func (s *Store) UpdateAlertSettings(ctx context.Context, userID int64, discordWebhook, alertEmail string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET discord_webhook = ?, alert_email = ? WHERE id = ?`,
		discordWebhook, alertEmail, userID)
	return err
}

// ---------- sessions ----------

// CreateSession stores a login session. Only a hash of the token is kept, so
// a leaked database can't be used to log in.
func (s *Store) CreateSession(ctx context.Context, tokenHash string, userID int64, expires time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, expires_at) VALUES (?, ?, ?)`,
		tokenHash, userID, expires.UTC().Unix())
	return err
}

// UserBySession returns the user a non-expired session belongs to.
func (s *Store) UserBySession(ctx context.Context, tokenHash string) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx,
		`SELECT u.id, u.email, u.created_at, u.discord_webhook, u.alert_email
		 FROM sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = ? AND s.expires_at > ?`,
		tokenHash, time.Now().UTC().Unix()))
}

// DeleteSession logs a session out.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// ---------- sites ----------

// AddSite inserts a new site owned by userID.
func (s *Store) AddSite(ctx context.Context, userID int64, name, url string, interval int) (Site, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO sites (user_id, name, url, interval_seconds, created_at) VALUES (?, ?, ?, ?, ?)`,
		userID, name, url, interval, now.Unix())
	if err != nil {
		return Site{}, fmt.Errorf("insert site: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Site{}, err
	}
	return Site{ID: id, UserID: userID, Name: name, URL: url, Interval: interval, CreatedAt: now.Truncate(time.Second)}, nil
}

const siteColumns = `id, COALESCE(user_id, 0), name, url, interval_seconds, created_at`

func (s *Store) querySites(ctx context.Context, where string, args ...any) ([]Site, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+siteColumns+` FROM sites `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list sites: %w", err)
	}
	defer rows.Close()

	sites := []Site{}
	for rows.Next() {
		var site Site
		var created int64
		if err := rows.Scan(&site.ID, &site.UserID, &site.Name, &site.URL, &site.Interval, &created); err != nil {
			return nil, err
		}
		site.CreatedAt = time.Unix(created, 0).UTC()
		sites = append(sites, site)
	}
	return sites, rows.Err()
}

// ListSites returns one user's sites, oldest first.
func (s *Store) ListSites(ctx context.Context, userID int64) ([]Site, error) {
	return s.querySites(ctx, `WHERE user_id = ?`, userID)
}

// ListPublicSites returns the sites shown on the public homepage.
func (s *Store) ListPublicSites(ctx context.Context) ([]Site, error) {
	return s.querySites(ctx, `WHERE public = 1`)
}

// AddPublicSite inserts a site that everyone can see and no user owns.
func (s *Store) AddPublicSite(ctx context.Context, name, url string, interval int) (Site, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO sites (public, name, url, interval_seconds, created_at) VALUES (1, ?, ?, ?, ?)`,
		name, url, interval, now.Unix())
	if err != nil {
		return Site{}, fmt.Errorf("insert public site: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Site{}, err
	}
	return Site{ID: id, Name: name, URL: url, Interval: interval, CreatedAt: now.Truncate(time.Second)}, nil
}

// ListAllSites returns every user's sites, for the monitor to start up with.
func (s *Store) ListAllSites(ctx context.Context) ([]Site, error) {
	return s.querySites(ctx, ``)
}

// GetSite returns one of a user's sites. Another user's site counts as
// ErrNotFound, so the API never reveals that it exists.
func (s *Store) GetSite(ctx context.Context, id, userID int64) (Site, error) {
	sites, err := s.querySites(ctx, `WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return Site{}, err
	}
	if len(sites) == 0 {
		return Site{}, ErrNotFound
	}
	return sites[0], nil
}

// DeleteSite removes a user's site and (through ON DELETE CASCADE) its checks.
func (s *Store) DeleteSite(ctx context.Context, id, userID int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sites WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return fmt.Errorf("delete site: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- checks ----------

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

// PruneBefore deletes checks older than cutoff, and expired sessions, so the
// database stays small.
func (s *Store) PruneBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM checks WHERE checked_at < ?`, cutoff.UTC().UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("prune: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, time.Now().UTC().Unix()); err != nil {
		return 0, fmt.Errorf("prune sessions: %w", err)
	}
	return res.RowsAffected()
}
