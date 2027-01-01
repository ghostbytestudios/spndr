package switchyard

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/store"
)

const schemaV1 = `
CREATE TABLE settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE workflows (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  app TEXT NOT NULL,
  example INTEGER NOT NULL DEFAULT 0,
  sample_input TEXT,
  current_version INTEGER NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE workflow_versions (
  workflow_id TEXT NOT NULL REFERENCES workflows(id) ON DELETE CASCADE,
  version INTEGER NOT NULL,
  graph TEXT NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  PRIMARY KEY (workflow_id, version)
);
CREATE TABLE runs (
  id TEXT PRIMARY KEY,
  workflow_id TEXT NOT NULL REFERENCES workflows(id) ON DELETE CASCADE,
  version INTEGER NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('queued', 'running', 'waiting', 'succeeded', 'failed', 'cancelled')),
  origin TEXT NOT NULL CHECK (origin IN ('manual', 'schedule', 'webhook', 'api')),
  input TEXT NOT NULL,
  seed INTEGER NOT NULL,
  chaos TEXT NOT NULL,
  snapshot TEXT,
  output TEXT,
  error TEXT,
  tokens INTEGER NOT NULL DEFAULT 0,
  cost_micros INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  queued_at TEXT NOT NULL,
  started_at TEXT,
  waiting_at TEXT,
  finished_at TEXT
);
CREATE INDEX runs_workflow ON runs (workflow_id, created_at);
CREATE INDEX runs_created ON runs (created_at);
CREATE INDEX runs_status ON runs (status, queued_at);
CREATE TABLE run_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  body TEXT NOT NULL
);
CREATE INDEX run_events_run ON run_events (run_id, id);
CREATE TABLE approvals (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  node_id TEXT NOT NULL,
  iteration INTEGER NOT NULL,
  decision TEXT NOT NULL CHECK (decision IN ('approved', 'rejected')),
  comment TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX approvals_run ON approvals (run_id, created_at);
CREATE TABLE variables (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  value TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL
);
CREATE TABLE connections (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  kind TEXT NOT NULL CHECK (kind IN ('bearer', 'header', 'basic', 'query')),
  host TEXT NOT NULL,
  param TEXT NOT NULL DEFAULT '',
  hint TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE custom_tools (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  description TEXT NOT NULL,
  method TEXT NOT NULL,
  url TEXT NOT NULL,
  parameters TEXT NOT NULL,
  headers TEXT NOT NULL,
  body TEXT NOT NULL DEFAULT '',
  connection_id TEXT REFERENCES connections(id) ON DELETE SET NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE mcp_servers (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  url TEXT NOT NULL,
  connection_id TEXT REFERENCES connections(id) ON DELETE SET NULL,
  status TEXT NOT NULL CHECK (status IN ('ok', 'error', 'pending')),
  error TEXT,
  tools TEXT NOT NULL DEFAULT '[]',
  synced_at TEXT,
  created_at TEXT NOT NULL
);
CREATE TABLE api_keys (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  hash TEXT NOT NULL UNIQUE,
  hint TEXT NOT NULL,
  created_at TEXT NOT NULL,
  last_used_at TEXT
);
CREATE TABLE webhooks (
  id TEXT PRIMARY KEY,
  workflow_id TEXT NOT NULL UNIQUE REFERENCES workflows(id) ON DELETE CASCADE,
  scheme TEXT NOT NULL CHECK (scheme IN ('hmac-sha256', 'stripe', 'standard')),
  header TEXT NOT NULL DEFAULT '',
  hint TEXT NOT NULL,
  created_at TEXT NOT NULL,
  last_received_at TEXT
);
CREATE TABLE webhook_deliveries (
  webhook_id TEXT NOT NULL REFERENCES webhooks(id) ON DELETE CASCADE,
  delivery TEXT NOT NULL,
  run_id TEXT NOT NULL,
  received_at TEXT NOT NULL,
  PRIMARY KEY (webhook_id, delivery)
);
CREATE TABLE schedules (
  workflow_id TEXT PRIMARY KEY REFERENCES workflows(id) ON DELETE CASCADE,
  cron TEXT NOT NULL,
  timezone TEXT NOT NULL,
  next_run_at TEXT
);
CREATE TABLE audit (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  action TEXT NOT NULL,
  target TEXT NOT NULL DEFAULT '',
  data TEXT NOT NULL DEFAULT '{}',
  via TEXT,
  created_at TEXT NOT NULL
);
`

var migrations = []string{schemaV1}

func openDatabase(home string) (*sql.DB, error) {
	if err := core.EnsureHome(home); err != nil {
		return nil, err
	}
	db, err := store.OpenDatabase(core.SwitchyardFile(home))
	if err != nil {
		return nil, fmt.Errorf("open the Switchyard database: %w", err)
	}
	if _, err := db.Exec("PRAGMA secure_delete = ON"); err != nil {
		db.Close()
		return nil, err
	}
	if err := store.Migrate(db, migrations, "This Switchyard database was written by a newer version of Spndr.", nil); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

type queryer interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

type scanner interface{ Scan(dest ...any) error }

func collect[T any](q queryer, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func exists(q queryer, query string, args ...any) (bool, error) {
	var found int
	err := q.QueryRow("SELECT EXISTS ("+query+")", args...).Scan(&found)
	return found == 1, err
}

func notFound(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func affected(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

func (s *Service) tx(fn func(tx *sql.Tx) error) error { return store.InTx(s.db, fn) }

func audit(q queryer, via, action, target string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	var origin any
	if via != "" && via != originManual {
		origin = via
	}
	_, err := q.Exec("INSERT INTO audit (action, target, data, via, created_at) VALUES (?, ?, ?, ?, ?)",
		action, target, encode(data), origin, core.ISO(time.Now()))
	return err
}

func encode(value any) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "null"
	}
	return string(bytes.TrimRight(buffer.Bytes(), "\n"))
}

func decode(raw []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("more than one JSON value")
	}
	return nil
}

func rawOrNull(text *string) json.RawMessage {
	if text == nil || *text == "" {
		return json.RawMessage("null")
	}
	return json.RawMessage(*text)
}

var uuid = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func isUUID(value string) bool { return uuid.MatchString(value) }
