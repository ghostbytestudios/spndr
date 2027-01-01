package store

import (
	"bytes"
	"database/sql"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
)

func open(t *testing.T, home string) *Store {
	t.Helper()
	s, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openApp(t *testing.T) (*Store, App) {
	t.Helper()
	s := open(t, t.TempDir())
	t.Cleanup(func() { s.Close() })
	app, _, err := s.CreateApp("cursor", time.Now())
	must(t, err)
	must(t, s.SetCap("cursor", core.Daily, 1, time.Now()))
	return s, app
}

func reserve(t *testing.T, s *Store, app string, estimate int64, now time.Time) Reservation {
	t.Helper()
	reservation, err := s.Reserve(app, estimate, now, nil)
	must(t, err)
	return reservation
}

func at(text string) time.Time {
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		panic(err)
	}
	return parsed
}

func sample(app App, cost int64, created time.Time) Usage {
	return Usage{AppID: app.ID, AppName: app.Name, Provider: core.OpenAI, Model: "gpt-4o", InputTokens: 11, OutputTokens: 13,
		CostMicros: cost, CostSource: "usage", Status: "ok", HTTPStatus: 200, RequestID: "req-1", CreatedAt: core.ISO(created)}
}

func schema(t *testing.T, s *Store) string {
	t.Helper()
	rows, err := s.db.Query("SELECT COALESCE(sql, '') FROM sqlite_master")
	must(t, err)
	defer rows.Close()
	var all strings.Builder
	for rows.Next() {
		var text string
		must(t, rows.Scan(&text))
		all.WriteString(text)
	}
	return all.String()
}

func TestTokenHashCapsAndUsage(t *testing.T) {
	home := t.TempDir()
	s := open(t, home)
	defer s.Close()
	app, token, err := s.CreateApp("cursor", time.Now())
	must(t, err)
	raw, err := os.ReadFile(core.DatabaseFile(home))
	must(t, err)
	wal, _ := os.ReadFile(core.DatabaseFile(home) + "-wal")
	if bytes.Contains(append(raw, wal...), []byte(token)) {
		t.Fatal("the token is on disk")
	}
	found, err := s.AppByToken(token)
	must(t, err)
	if found == nil || found.Name != "cursor" {
		t.Fatalf("got %+v", found)
	}
	if _, _, err := s.CreateApp("cursor", time.Now()); core.CodeOf(err) != "app_exists" {
		t.Fatalf("got %v", err)
	}
	if _, _, err := s.CreateApp("Bad Name", time.Now()); core.CodeOf(err) != "app_name" {
		t.Fatalf("got %v", err)
	}
	must(t, s.SetCap("cursor", core.Daily, 1, time.Now()))
	first := reserve(t, s, app.ID, 600_000, time.Now())
	second := reserve(t, s, app.ID, 600_000, time.Now())
	if !first.OK || second.OK || second.Period != core.Daily {
		t.Fatalf("got %+v and %+v", first, second)
	}
	must(t, s.Settle(first.ID, sample(app, 9, time.Now())))
	rows, err := s.Usage(UsageFilter{Limit: 10})
	must(t, err)
	if len(rows) != 1 || rows[0].InputTokens != 11 || rows[0].OutputTokens != 13 || rows[0].Status != "ok" {
		t.Fatalf("got %+v", rows)
	}
	lower := strings.ToLower(schema(t, s))
	for _, word := range []string{"prompt", "content", "message", "body"} {
		if strings.Contains(lower, word) {
			t.Fatalf("the schema holds %q", word)
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(core.DatabaseFile(home) + suffix)
		must(t, err)
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("%s has mode %o", suffix, info.Mode().Perm())
		}
	}
}

func TestReopenExpiresPendingApprovals(t *testing.T) {
	home := t.TempDir()
	s := open(t, home)
	app, _, err := s.CreateApp("cursor", time.Now())
	must(t, err)
	request := Approval{AppID: app.ID, AppName: "cursor", Provider: "openai", Model: "gpt-4o-mini", EstimateMicros: 50_000}
	pending, err := s.CreateApproval(request, 2*time.Minute, time.Now())
	must(t, err)
	kept, err := s.CreateApproval(request, 2*time.Minute, time.Now())
	must(t, err)
	must(t, s.ResolveApproval(kept.ID, "allowed"))
	must(t, s.Close())
	s = open(t, home)
	defer s.Close()
	for status, want := range map[string]string{"pending": "", "expired": pending.ID, "allowed": kept.ID} {
		rows, err := s.Approvals(status)
		must(t, err)
		if want == "" && len(rows) != 0 || want != "" && (len(rows) != 1 || rows[0].ID != want) {
			t.Fatalf("%s: got %+v", status, rows)
		}
	}
	must(t, s.ResolveApproval(pending.ID, "allowed"))
	if rows, _ := s.Approvals("allowed"); len(rows) != 1 {
		t.Fatal("an expired approval was allowed")
	}
}

func TestReservationExpiryAndHeartbeat(t *testing.T) {
	s, app := openApp(t)
	start := at("2026-06-01T00:00:00Z")
	held := reserve(t, s, app.ID, 800_000, start)
	for now := start; now.Before(start.Add(23 * time.Hour)); now = now.Add(time.Minute) {
		if now.Minute() == 0 {
			s.touch(now)
		}
	}
	s.touch(start.Add(23 * time.Hour))
	if reserve(t, s, app.ID, 300_000, start.Add(23*time.Hour)).OK {
		t.Fatal("a refreshed reservation was dropped")
	}
	s.disarm(held.ID)
	s.touch(start.Add(23*time.Hour + 20*time.Minute))
	if !reserve(t, s, app.ID, 800_000, start.Add(23*time.Hour+20*time.Minute)).OK {
		t.Fatal("a stale reservation still counts")
	}
}

func TestReservationCrossesDayAndMonth(t *testing.T) {
	s, app := openApp(t)
	before, after := at("2026-11-29T23:55:00Z"), at("2026-11-30T00:05:00Z")
	held := reserve(t, s, app.ID, 800_000, before)
	if next := reserve(t, s, app.ID, 300_000, after); !held.OK || next.OK || next.Period != core.Daily {
		t.Fatalf("got %+v", next)
	}
	must(t, s.Release(held.ID))
	must(t, s.InsertUsage(sample(app, 900_000, before)))
	today := reserve(t, s, app.ID, 200_000, after)
	if !today.OK {
		t.Fatal("the spend of yesterday counts today")
	}
	other, _, err := s.CreateApp("other", time.Now())
	must(t, err)
	must(t, s.SetCap("other", core.Monthly, 1, time.Now()))
	november, december := at("2026-11-30T23:55:00Z"), at("2026-12-01T00:05:00Z")
	crossing := reserve(t, s, other.ID, 800_000, november)
	if next := reserve(t, s, other.ID, 300_000, december); next.OK || next.Period != core.Monthly {
		t.Fatalf("got %+v", next)
	}
	must(t, s.Release(crossing.ID))
	must(t, s.InsertUsage(sample(other, 900_000, november)))
	if !reserve(t, s, other.ID, 200_000, december).OK {
		t.Fatal("the spend of the last month counts this month")
	}
}

func TestQuoteSeesRemainingHeadroom(t *testing.T) {
	s, app := openApp(t)
	var seen []int64
	first, err := s.Reserve(app.ID, 0, time.Now(), func(remaining int64) Quote {
		seen = append(seen, remaining)
		return Quote{OK: true, EstimateMicros: 600_000, OutputTokens: 10}
	})
	must(t, err)
	second, err := s.Reserve(app.ID, 1, time.Now(), func(remaining int64) Quote {
		seen = append(seen, remaining)
		return Quote{OK: true, EstimateMicros: min(remaining, 600_000), OutputTokens: 4, Rewrite: true}
	})
	must(t, err)
	third, err := s.Reserve(app.ID, 1, time.Now(), func(int64) Quote { return Quote{EstimateMicros: 1} })
	must(t, err)
	if seen[0] != 1_000_000 || seen[1] != 400_000 {
		t.Fatalf("got %v", seen)
	}
	if first.Estimate != 600_000 || first.OutputTokens != 10 || second.Estimate != 400_000 || !second.Rewrite {
		t.Fatalf("got %+v and %+v", first, second)
	}
	if third.OK || third.Period != core.Daily || third.Estimate != 1 {
		t.Fatalf("got %+v", third)
	}
}

func TestParallelReservationsStayUnderTheCap(t *testing.T) {
	s, app := openApp(t)
	results := make(chan bool, 40)
	for range 40 {
		go func() {
			reservation, err := s.Reserve(app.ID, 100_000, time.Now(), nil)
			results <- err == nil && reservation.OK
		}()
	}
	accepted := 0
	for range 40 {
		if <-results {
			accepted++
		}
	}
	if accepted != 10 {
		t.Fatalf("%d reservations passed, want 10", accepted)
	}
}

func TestDiscardReservations(t *testing.T) {
	s, app := openApp(t)
	reserve(t, s, app.ID, 900_000, time.Now())
	must(t, s.DiscardReservations())
	if !reserve(t, s, app.ID, 900_000, time.Now()).OK {
		t.Fatal("a discarded reservation still counts")
	}
}

func TestRemoveAppKeepsUsage(t *testing.T) {
	s, app := openApp(t)
	must(t, s.InsertUsage(sample(app, 5, time.Now())))
	removed, err := s.RemoveApp("cursor")
	must(t, err)
	again, err := s.RemoveApp("cursor")
	must(t, err)
	rows, err := s.Usage(UsageFilter{Limit: 10})
	must(t, err)
	if !removed || again || len(rows) != 1 {
		t.Fatalf("removed=%v again=%v rows=%d", removed, again, len(rows))
	}
}

func TestRunTotals(t *testing.T) {
	s, app := openApp(t)
	for _, run := range []string{"run-1", "run-1", "run-2", ""} {
		usage := sample(app, 5, time.Now())
		usage.RunID = run
		must(t, s.InsertUsage(usage))
	}
	requests, tokens, cost, err := s.RunTotals("run-1")
	must(t, err)
	if requests != 2 || tokens != 48 || cost != 10 {
		t.Fatalf("got %d %d %d", requests, tokens, cost)
	}
	rows, err := s.Usage(UsageFilter{RunID: "run-2", Limit: 10})
	must(t, err)
	if len(rows) != 1 {
		t.Fatalf("got %d rows", len(rows))
	}
}

func legacyDatabase(t *testing.T, home string, steps int) {
	t.Helper()
	db, err := sql.Open("sqlite", core.DatabaseFile(home))
	must(t, err)
	defer db.Close()
	created := core.ISO(time.Now().Add(-2 * time.Hour))
	statements := []string{"CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)"}
	statements = append(statements, migrations[:steps]...)
	statements = append(statements,
		"INSERT INTO meta (key, value) VALUES ('schema_version', '"+string(rune('0'+steps))+"')",
		"INSERT INTO apps (id, name, token_hash, token_hint, created_at) VALUES ('app-1', 'cursor', 'hash', 'hint', '"+created+"')",
		"INSERT INTO caps (app_id, period, amount_micros, updated_at) VALUES ('app-1', 'daily', 1000000, '"+created+"')",
		"INSERT INTO reservations (id, app_id, estimate_micros, created_at) VALUES ('res-old', 'app-1', 900000, '"+created+"')",
		`INSERT INTO usage VALUES ('u1', 'app-1', 'cursor', 'openai', 'gpt-4o', 1, 2, 3, 'usage', 'ok', 200, 'req', '`+created+`')`)
	for _, statement := range statements {
		_, err := db.Exec(statement)
		must(t, err)
	}
}

func TestMigrationsKeepDataAndMakeABackup(t *testing.T) {
	for _, steps := range []int{2, 3} {
		home := t.TempDir()
		legacyDatabase(t, home, steps)
		s := open(t, home)
		rows, err := s.Usage(UsageFilter{Limit: 10})
		must(t, err)
		if len(rows) != 1 || rows[0].RunID != "" || rows[0].CostMicros != 3 {
			t.Fatalf("version %d: got %+v", steps, rows)
		}
		if !reserve(t, s, "app-1", 900_000, time.Now()).OK {
			t.Fatalf("version %d: an old reservation still counts", steps)
		}
		must(t, s.Close())
		backup := core.DatabaseFile(home) + ".v" + string(rune('0'+steps)) + ".bak"
		info, err := os.Stat(backup)
		must(t, err)
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("the backup has mode %o", info.Mode().Perm())
		}
		db, err := sql.Open("sqlite", backup)
		must(t, err)
		count := 0
		must(t, db.QueryRow("SELECT COUNT(*) FROM usage").Scan(&count))
		db.Close()
		if count != 1 {
			t.Fatalf("the backup holds %d rows", count)
		}
		must(t, open(t, home).Close())
	}
}

func TestNewerDatabaseIsRefused(t *testing.T) {
	home := t.TempDir()
	s := open(t, home)
	_, err := s.db.Exec("UPDATE meta SET value = '99' WHERE key = 'schema_version'")
	must(t, err)
	must(t, s.Close())
	if _, err := Open(home); core.CodeOf(err) != "schema" {
		t.Fatalf("got %v", err)
	}
}
