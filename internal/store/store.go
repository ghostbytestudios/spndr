package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const schemaVersion = 4

const migrationV1 = `
CREATE TABLE IF NOT EXISTS apps (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  token_hash TEXT NOT NULL UNIQUE,
  token_hint TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS caps (
  app_id TEXT NOT NULL,
  period TEXT NOT NULL CHECK (period IN ('daily', 'monthly')),
  amount_micros INTEGER NOT NULL CHECK (amount_micros >= 0),
  updated_at TEXT NOT NULL,
  PRIMARY KEY (app_id, period),
  FOREIGN KEY (app_id) REFERENCES apps(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS reservations (
  id TEXT PRIMARY KEY,
  app_id TEXT NOT NULL,
  estimate_micros INTEGER NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS usage (
  id TEXT PRIMARY KEY,
  app_id TEXT NOT NULL,
  app_name TEXT NOT NULL,
  provider TEXT NOT NULL,
  model TEXT NOT NULL,
  input_tokens INTEGER NOT NULL,
  output_tokens INTEGER NOT NULL,
  cost_micros INTEGER NOT NULL,
  cost_source TEXT NOT NULL CHECK (cost_source IN ('usage', 'estimate', 'none')),
  status TEXT NOT NULL CHECK (status IN ('ok', 'error', 'rejected')),
  http_status INTEGER NOT NULL,
  request_id TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS usage_created_at ON usage (created_at);
CREATE INDEX IF NOT EXISTS usage_app_created ON usage (app_id, created_at);
CREATE INDEX IF NOT EXISTS reservations_app ON reservations (app_id, created_at);
`

const migrationV2 = `
CREATE TABLE IF NOT EXISTS approval_rules (
  app_id TEXT PRIMARY KEY,
  above_micros INTEGER NOT NULL CHECK (above_micros >= 0),
  timeout_ms INTEGER NOT NULL CHECK (timeout_ms >= 1000),
  FOREIGN KEY (app_id) REFERENCES apps(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS approvals (
  id TEXT PRIMARY KEY,
  app_id TEXT NOT NULL,
  app_name TEXT NOT NULL,
  provider TEXT NOT NULL,
  model TEXT NOT NULL,
  estimate_micros INTEGER NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('pending', 'allowed', 'denied', 'expired')),
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  resolved_at TEXT
);
CREATE INDEX IF NOT EXISTS approvals_status ON approvals (status, created_at);
`

const migrationV3 = `
ALTER TABLE reservations ADD COLUMN expires_at TEXT;
UPDATE reservations SET expires_at = created_at WHERE expires_at IS NULL;
`

const migrationV4 = `
ALTER TABLE usage ADD COLUMN run_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS usage_run ON usage (run_id) WHERE run_id != '';
`

var migrations = []string{migrationV1, migrationV2, migrationV3, migrationV4}

var appName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type App struct {
	ID            string
	Name          string
	TokenHint     string
	CreatedAt     string
	DailyMicros   *int64
	MonthlyMicros *int64
}

func (a *App) Capped() bool { return a.DailyMicros != nil || a.MonthlyMicros != nil }

type Usage struct {
	ID           string
	AppID        string
	AppName      string
	Provider     core.Provider
	Model        string
	InputTokens  int64
	OutputTokens int64
	CostMicros   int64
	CostSource   string
	Status       string
	HTTPStatus   int
	RequestID    string
	RunID        string
	CreatedAt    string
}

type UsageFilter struct {
	App             string
	Provider        string
	Model           string
	Status          string
	Since           string
	Until           string
	Limit           int
	RunID           string
	ExcludeRejected bool
}

type UsageGroup struct {
	Bucket       string `json:"bucket"`
	Requests     int64  `json:"requests"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	CostMicros   int64  `json:"costMicros"`
}

type Approval struct {
	ID             string
	AppID          string
	AppName        string
	Provider       string
	Model          string
	EstimateMicros int64
	Status         string
	CreatedAt      string
	ExpiresAt      string
}

type ApprovalRule struct {
	AboveMicros int64
	TimeoutMS   int64
}

type Quote struct {
	OK             bool
	EstimateMicros int64
	OutputTokens   int64
	Rewrite        bool
}

type Reservation struct {
	core.CapDecision
	ID           string
	OutputTokens int64
	Quoted       bool
	Rewrite      bool
}

type Store struct {
	db     *sql.DB
	mu     sync.Mutex
	active map[string]struct{}
	stop   chan struct{}
	done   chan struct{}
}

func OpenDatabase(file string) (*sql.DB, error) {
	query := url.Values{}
	for _, pragma := range []string{"busy_timeout(5000)", "journal_mode(WAL)", "foreign_keys(ON)", "synchronous(NORMAL)"} {
		query.Add("_pragma", pragma)
	}
	query.Set("_txlock", "immediate")
	if existing, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		existing.Close()
	} else {
		return nil, err
	}
	target := url.URL{Scheme: "file", Opaque: (&url.URL{Path: file}).EscapedPath(), RawQuery: query.Encode()}
	db, err := sql.Open("sqlite", target.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Chmod(file+suffix, 0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
			db.Close()
			return nil, err
		}
	}
	return db, nil
}

func Migrate(db *sql.DB, steps []string, newer string, backup func(from int) error) error {
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)"); err != nil {
		return err
	}
	current := 0
	err := db.QueryRow("SELECT CAST(value AS INTEGER) FROM meta WHERE key = 'schema_version'").Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if current > len(steps) {
		return core.Errorf("schema", "%s", newer)
	}
	if current > 0 && current < len(steps) && backup != nil {
		if err := backup(current); err != nil {
			return fmt.Errorf("back up the database before the upgrade: %w", err)
		}
	}
	for version := current + 1; version <= len(steps); version++ {
		err := InTx(db, func(tx *sql.Tx) error {
			if _, err := tx.Exec(steps[version-1]); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('schema_version', ?)
				ON CONFLICT(key) DO UPDATE SET value = excluded.value`, fmt.Sprint(version))
			return err
		})
		if err != nil {
			return fmt.Errorf("upgrade the database to version %d: %w", version, err)
		}
	}
	return nil
}

func InTx(db *sql.DB, fn func(tx *sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func Open(home string) (*Store, error) {
	if err := core.EnsureHome(home); err != nil {
		return nil, err
	}
	file := core.DatabaseFile(home)
	db, err := OpenDatabase(file)
	if err != nil {
		return nil, fmt.Errorf("open the Spndr database: %w", err)
	}
	s := &Store{db: db, active: map[string]struct{}{}, stop: make(chan struct{}), done: make(chan struct{})}
	backup := func(from int) error {
		if _, err := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			return err
		}
		return copyFile(file, fmt.Sprintf("%s.v%d.bak", file, from))
	}
	if err := Migrate(db, migrations, "This Spndr database was written by a newer version.", backup); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.ExpireApprovals(time.Now()); err != nil {
		db.Close()
		return nil, err
	}
	go s.heartbeat()
	return s, nil
}

func copyFile(from, to string) error {
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := io.Copy(target, source); err != nil {
		target.Close()
		os.Remove(to)
		return err
	}
	return target.Close()
}

func (s *Store) Close() error {
	close(s.stop)
	<-s.done
	return s.db.Close()
}

func (s *Store) heartbeat() {
	defer close(s.done)
	ticker := time.NewTicker(core.ReservationHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case now := <-ticker.C:
			s.touch(now)
		}
	}
}

func (s *Store) touch(now time.Time) {
	s.mu.Lock()
	ids := make([]string, 0, len(s.active))
	for id := range s.active {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	expires := core.ISO(now.Add(core.ReservationTTL))
	for _, id := range ids {
		_, _ = s.db.Exec("UPDATE reservations SET expires_at = ? WHERE id = ?", expires, id)
	}
}

func (s *Store) arm(id string) {
	s.mu.Lock()
	s.active[id] = struct{}{}
	s.mu.Unlock()
}

func (s *Store) disarm(id string) {
	s.mu.Lock()
	delete(s.active, id)
	s.mu.Unlock()
}

func ParseAppName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !appName.MatchString(name) {
		return "", core.Errorf("app_name", "App names use lowercase letters, digits, dashes, and underscores")
	}
	return name, nil
}

func (s *Store) CreateApp(name string, now time.Time) (App, string, error) {
	parsed, err := ParseAppName(name)
	if err != nil {
		return App{}, "", err
	}
	token := core.GenerateToken(core.TokenPrefix)
	app := App{ID: core.NewID(), Name: parsed, TokenHint: token.Hint, CreatedAt: core.ISO(now)}
	_, err = s.db.Exec("INSERT INTO apps (id, name, token_hash, token_hint, created_at) VALUES (?, ?, ?, ?, ?)",
		app.ID, app.Name, token.Hash, token.Hint, app.CreatedAt)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return App{}, "", core.Errorf("app_exists", "An app named %q already exists.", parsed)
		}
		return App{}, "", err
	}
	return app, token.Token, nil
}

const appColumns = `SELECT a.id, a.name, a.token_hint, a.created_at,
  (SELECT amount_micros FROM caps WHERE app_id = a.id AND period = 'daily'),
  (SELECT amount_micros FROM caps WHERE app_id = a.id AND period = 'monthly')
  FROM apps a`

type scanner interface{ Scan(...any) error }

func scanApp(row scanner) (*App, error) {
	var app App
	err := row.Scan(&app.ID, &app.Name, &app.TokenHint, &app.CreatedAt, &app.DailyMicros, &app.MonthlyMicros)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &app, nil
}

func (s *Store) Apps() ([]App, error) {
	rows, err := s.db.Query(appColumns + " ORDER BY a.name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	apps := []App{}
	for rows.Next() {
		app, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		apps = append(apps, *app)
	}
	return apps, rows.Err()
}

func (s *Store) AppByName(name string) (*App, error) {
	return scanApp(s.db.QueryRow(appColumns+" WHERE a.name = ?", name))
}

func (s *Store) AppByToken(token string) (*App, error) {
	return scanApp(s.db.QueryRow(appColumns+" WHERE a.token_hash = ?", core.HashToken(token)))
}

func (s *Store) AppByID(id string) (*App, error) {
	return scanApp(s.db.QueryRow(appColumns+" WHERE a.id = ?", id))
}

func (s *Store) requireApp(name string) (*App, error) {
	parsed, err := ParseAppName(name)
	if err != nil {
		return nil, err
	}
	app, err := s.AppByName(parsed)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, core.Errorf("unknown_app", "No app named %q.", parsed)
	}
	return app, nil
}

func (s *Store) RemoveApp(name string) (bool, error) {
	app, err := s.AppByName(name)
	if err != nil || app == nil {
		return false, err
	}
	return true, InTx(s.db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM reservations WHERE app_id = ?", app.ID); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM apps WHERE id = ?", app.ID)
		return err
	})
}

func (s *Store) SetCap(name string, period core.CapPeriod, usd float64, now time.Time) error {
	app, err := s.requireApp(name)
	if err != nil {
		return err
	}
	if !(usd >= 0 && usd <= 1_000_000) {
		return core.Errorf("bad_request", "A cap must be between 0 and 1000000 dollars.")
	}
	micros, err := core.USDToMicros(usd)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO caps (app_id, period, amount_micros, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(app_id, period) DO UPDATE SET amount_micros = excluded.amount_micros, updated_at = excluded.updated_at`,
		app.ID, string(period), micros, core.ISO(now))
	return err
}

func (s *Store) ClearCap(name string, period core.CapPeriod) error {
	app, err := s.requireApp(name)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("DELETE FROM caps WHERE app_id = ? AND period = ?", app.ID, string(period))
	return err
}

func (s *Store) Reserve(appID string, estimate int64, now time.Time, quote func(remaining int64) Quote) (Reservation, error) {
	var result Reservation
	err := InTx(s.db, func(tx *sql.Tx) error {
		stamp := core.ISO(now)
		if _, err := tx.Exec("DELETE FROM reservations WHERE expires_at IS NULL OR expires_at <= ?", stamp); err != nil {
			return err
		}
		check, err := headroom(tx, appID, now)
		if err != nil {
			return err
		}
		if quote == nil {
			check.Estimate = estimate
			result.CapDecision = core.DecideCap(check)
		} else {
			remaining := int64(core.NoLimit)
			if check.DailyCap != nil {
				remaining = min(remaining, *check.DailyCap-check.DailySpent)
			}
			if check.MonthlyCap != nil {
				remaining = min(remaining, *check.MonthlyCap-check.MonthlySpent)
			}
			remaining = max(remaining, 0)
			quoted := quote(remaining)
			check.Estimate = quoted.EstimateMicros
			if !quoted.OK || quoted.EstimateMicros < 0 || quoted.EstimateMicros > remaining {
				result.CapDecision = rejection(check)
				return nil
			}
			result.CapDecision = core.CapDecision{OK: true, Estimate: quoted.EstimateMicros}
			result.OutputTokens, result.Quoted, result.Rewrite = quoted.OutputTokens, true, quoted.Rewrite
		}
		if !result.OK {
			return nil
		}
		result.ID = core.NewID()
		_, err = tx.Exec("INSERT INTO reservations (id, app_id, estimate_micros, created_at, expires_at) VALUES (?, ?, ?, ?, ?)",
			result.ID, appID, result.Estimate, stamp, core.ISO(now.Add(core.ReservationTTL)))
		return err
	})
	if err != nil {
		return Reservation{}, err
	}
	if result.OK {
		s.arm(result.ID)
	}
	return result, nil
}

func rejection(check core.CapCheck) core.CapDecision {
	if decision := core.DecideCap(check); !decision.OK {
		return decision
	}
	if check.DailyCap != nil {
		return core.CapDecision{Period: core.Daily, Cap: *check.DailyCap, Spent: check.DailySpent, Estimate: check.Estimate}
	}
	if check.MonthlyCap != nil {
		return core.CapDecision{Period: core.Monthly, Cap: *check.MonthlyCap, Spent: check.MonthlySpent, Estimate: check.Estimate}
	}
	return core.CapDecision{Period: core.Daily, Estimate: check.Estimate}
}

func headroom(tx *sql.Tx, appID string, now time.Time) (core.CapCheck, error) {
	var check core.CapCheck
	var reserved int64
	err := tx.QueryRow(`SELECT
		(SELECT amount_micros FROM caps WHERE app_id = ?1 AND period = 'daily'),
		(SELECT amount_micros FROM caps WHERE app_id = ?1 AND period = 'monthly'),
		(SELECT COALESCE(SUM(cost_micros), 0) FROM usage WHERE app_id = ?1 AND created_at >= ?2 AND status != 'rejected'),
		(SELECT COALESCE(SUM(cost_micros), 0) FROM usage WHERE app_id = ?1 AND created_at >= ?3 AND status != 'rejected'),
		(SELECT COALESCE(SUM(estimate_micros), 0) FROM reservations WHERE app_id = ?1)`,
		appID, core.PeriodStart(core.Daily, now), core.PeriodStart(core.Monthly, now)).
		Scan(&check.DailyCap, &check.MonthlyCap, &check.DailySpent, &check.MonthlySpent, &reserved)
	check.DailySpent += reserved
	check.MonthlySpent += reserved
	return check, err
}

func (s *Store) Release(id string) error {
	s.disarm(id)
	_, err := s.db.Exec("DELETE FROM reservations WHERE id = ?", id)
	return err
}

func (s *Store) Settle(reservationID string, usage Usage) error {
	err := InTx(s.db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM reservations WHERE id = ?", reservationID); err != nil {
			return err
		}
		return insertUsage(tx, usage)
	})
	if err == nil {
		s.disarm(reservationID)
	}
	return err
}

func (s *Store) DiscardReservations() error {
	s.mu.Lock()
	s.active = map[string]struct{}{}
	s.mu.Unlock()
	_, err := s.db.Exec("DELETE FROM reservations")
	return err
}

type execer interface {
	Exec(string, ...any) (sql.Result, error)
}

func (s *Store) InsertUsage(usage Usage) error { return insertUsage(s.db, usage) }

func insertUsage(db execer, usage Usage) error {
	if usage.CreatedAt == "" {
		usage.CreatedAt = core.ISO(time.Now())
	}
	_, err := db.Exec(`INSERT INTO usage (id, app_id, app_name, provider, model, input_tokens, output_tokens,
		cost_micros, cost_source, status, http_status, request_id, run_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		core.NewID(), usage.AppID, usage.AppName, string(usage.Provider), core.Truncate(usage.Model, 200),
		usage.InputTokens, usage.OutputTokens, usage.CostMicros, usage.CostSource, usage.Status,
		usage.HTTPStatus, usage.RequestID, usage.RunID, usage.CreatedAt)
	return err
}

func (s *Store) SetApprovalRule(name string, aboveUSD float64, timeoutMS int64) error {
	app, err := s.requireApp(name)
	if err != nil {
		return err
	}
	if timeoutMS < 1000 || timeoutMS > 24*60*60*1000 {
		return core.Errorf("approval", "Approval timeout must be between 1 second and 24 hours.")
	}
	above, err := core.USDToMicros(aboveUSD)
	if err != nil {
		return err
	}
	if above < 0 {
		return core.Errorf("approval", "The approval threshold cannot be negative.")
	}
	_, err = s.db.Exec(`INSERT INTO approval_rules (app_id, above_micros, timeout_ms) VALUES (?, ?, ?)
		ON CONFLICT(app_id) DO UPDATE SET above_micros = excluded.above_micros, timeout_ms = excluded.timeout_ms`,
		app.ID, above, timeoutMS)
	return err
}

func (s *Store) ClearApprovalRule(name string) error {
	app, err := s.requireApp(name)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("DELETE FROM approval_rules WHERE app_id = ?", app.ID)
	return err
}

func (s *Store) ApprovalRule(appID string) (*ApprovalRule, error) {
	var rule ApprovalRule
	err := s.db.QueryRow("SELECT above_micros, timeout_ms FROM approval_rules WHERE app_id = ?", appID).
		Scan(&rule.AboveMicros, &rule.TimeoutMS)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rule, nil
}

func (s *Store) ApprovalRuleByName(name string) (*ApprovalRule, error) {
	app, err := s.requireApp(name)
	if err != nil {
		return nil, err
	}
	return s.ApprovalRule(app.ID)
}

func (s *Store) CreateApproval(input Approval, timeout time.Duration, now time.Time) (Approval, error) {
	input.ID = core.NewID()
	input.Status = "pending"
	input.CreatedAt = core.ISO(now)
	input.ExpiresAt = core.ISO(now.Add(timeout))
	_, err := s.db.Exec(`INSERT INTO approvals (id, app_id, app_name, provider, model, estimate_micros, status, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, 'pending', ?, ?)`,
		input.ID, input.AppID, input.AppName, input.Provider, input.Model, input.EstimateMicros, input.CreatedAt, input.ExpiresAt)
	return input, err
}

func (s *Store) Approvals(status string) ([]Approval, error) {
	query := "SELECT id, app_id, app_name, provider, model, estimate_micros, status, created_at, expires_at FROM approvals"
	args := []any{}
	if status != "" {
		query += " WHERE status = ? ORDER BY created_at ASC LIMIT 1000"
		args = append(args, status)
	} else {
		query += " ORDER BY created_at DESC LIMIT 100"
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Approval{}
	for rows.Next() {
		var a Approval
		if err := rows.Scan(&a.ID, &a.AppID, &a.AppName, &a.Provider, &a.Model, &a.EstimateMicros, &a.Status, &a.CreatedAt, &a.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) ResolveApproval(id, status string) error {
	_, err := s.db.Exec("UPDATE approvals SET status = ?, resolved_at = ? WHERE id = ? AND status = 'pending'",
		status, core.ISO(time.Now()), id)
	return err
}

func (s *Store) ExpireApprovals(now time.Time) error {
	_, err := s.db.Exec("UPDATE approvals SET status = 'expired', resolved_at = ? WHERE status = 'pending'", core.ISO(now))
	return err
}

func (f UsageFilter) where() (string, []any) {
	var clauses []string
	var args []any
	for _, pair := range []struct{ clause, value string }{
		{"app_name = ?", f.App}, {"provider = ?", f.Provider}, {"model = ?", f.Model},
		{"status = ?", f.Status}, {"run_id = ?", f.RunID}, {"created_at >= ?", f.Since}, {"created_at <= ?", f.Until},
	} {
		if pair.value != "" {
			clauses = append(clauses, pair.clause)
			args = append(args, pair.value)
		}
	}
	if f.ExcludeRejected {
		clauses = append(clauses, "status != 'rejected'")
	}
	if len(clauses) == 0 {
		return " WHERE 1 = 1", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func clampLimit(limit int) int { return min(max(limit, 1), 10_000) }

const usageColumns = `SELECT id, app_id, app_name, provider, model, input_tokens, output_tokens,
  cost_micros, cost_source, status, http_status, request_id, run_id, created_at FROM usage`

func (s *Store) queryUsage(query string, args []any) ([]Usage, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Usage{}
	for rows.Next() {
		var u Usage
		if err := rows.Scan(&u.ID, &u.AppID, &u.AppName, &u.Provider, &u.Model, &u.InputTokens, &u.OutputTokens,
			&u.CostMicros, &u.CostSource, &u.Status, &u.HTTPStatus, &u.RequestID, &u.RunID, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) Usage(filter UsageFilter) ([]Usage, error) {
	where, args := filter.where()
	return s.queryUsage(usageColumns+where+" ORDER BY created_at DESC, id DESC LIMIT ?", append(args, clampLimit(filter.Limit)))
}

func (s *Store) UsageAfter(filter UsageFilter, createdAt, id string) ([]Usage, error) {
	where, args := filter.where()
	where += " AND (created_at > ? OR (created_at = ? AND id > ?))"
	args = append(args, createdAt, createdAt, id, clampLimit(filter.Limit))
	return s.queryUsage(usageColumns+where+" ORDER BY created_at ASC, id ASC LIMIT ?", args)
}

func (s *Store) Summarize(by string, filter UsageFilter) ([]UsageGroup, error) {
	bucket, ok := map[string]string{
		"app": "app_name", "provider": "provider", "model": "model", "day": "substr(created_at, 1, 10)",
	}[by]
	if !ok {
		return nil, core.Errorf("bad_request", "--by must be app, provider, model, or day.")
	}
	filter.ExcludeRejected = true
	where, args := filter.where()
	rows, err := s.db.Query(`SELECT `+bucket+` AS bucket, COUNT(*), COALESCE(SUM(input_tokens), 0),
		COALESCE(SUM(output_tokens), 0), COALESCE(SUM(cost_micros), 0) AS cost FROM usage`+where+
		` GROUP BY bucket ORDER BY cost DESC, bucket ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UsageGroup{}
	for rows.Next() {
		var g UsageGroup
		if err := rows.Scan(&g.Bucket, &g.Requests, &g.InputTokens, &g.OutputTokens, &g.CostMicros); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) RunTotals(runID string) (requests, tokens, costMicros int64, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(input_tokens + output_tokens), 0), COALESCE(SUM(cost_micros), 0)
		FROM usage WHERE run_id = ? AND status != 'rejected'`, runID).Scan(&requests, &tokens, &costMicros)
	return requests, tokens, costMicros, err
}
