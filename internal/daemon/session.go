package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const (
	sessionCookie      = "spndr_session"
	codeAlphabet       = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	PairingTTL         = 10 * time.Minute
	PairingMaxAttempts = 5
	pairingBackoffBase = time.Second
	pairingBackoffCap  = time.Minute
	SessionTTL         = 30 * 24 * time.Hour
)

var sessionFiles sync.Mutex

type Session struct {
	ID   string
	CSRF string
}

type storedSession struct {
	Hash      string `json:"hash"`
	CSRF      string `json:"csrf"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt"`
}

func (s storedSession) expired(now time.Time) bool {
	expires, err := time.Parse(time.RFC3339, s.ExpiresAt)
	return err != nil || !expires.After(now)
}

type pairingRecord struct {
	Code        string `json:"code"`
	ExpiresAt   int64  `json:"expiresAt"`
	Attempts    int    `json:"attempts"`
	LockedUntil *int64 `json:"lockedUntil"`
}

type pairResult struct {
	ok         bool
	session    Session
	reason     string
	retryAfter time.Duration
}

func pairingFile(home string) string  { return filepath.Join(home, "pairing-code") }
func sessionsFile(home string) string { return filepath.Join(home, "sessions.json") }

func CreatePairingCode(home string, now time.Time) (string, error) {
	sessionFiles.Lock()
	defer sessionFiles.Unlock()
	return createPairingCode(home, now)
}

func createPairingCode(home string, now time.Time) (string, error) {
	seed := core.RandomBytes(8)
	code := make([]byte, len(seed))
	for i, value := range seed {
		code[i] = codeAlphabet[int(value)%len(codeAlphabet)]
	}
	record := pairingRecord{Code: string(code), ExpiresAt: now.Add(PairingTTL).UnixMilli()}
	return record.Code, writePairing(home, record)
}

func ensurePairingCode(home string, now time.Time) (bool, error) {
	sessionFiles.Lock()
	defer sessionFiles.Unlock()
	if record := readPairing(home); record != nil {
		if record.ExpiresAt > now.UnixMilli() {
			return true, nil
		}
		os.Remove(pairingFile(home))
	}
	for _, session := range readSessions(home) {
		if !session.expired(now) {
			return false, nil
		}
	}
	_, err := createPairingCode(home, now)
	return err == nil, err
}

func pair(home, code string, now time.Time) (pairResult, error) {
	sessionFiles.Lock()
	defer sessionFiles.Unlock()
	record := readPairing(home)
	if record == nil {
		return pairResult{reason: "invalid"}, nil
	}
	if record.ExpiresAt <= now.UnixMilli() {
		os.Remove(pairingFile(home))
		return pairResult{reason: "expired"}, nil
	}
	if record.LockedUntil != nil && *record.LockedUntil > now.UnixMilli() {
		wait := time.Duration(*record.LockedUntil-now.UnixMilli()) * time.Millisecond
		return pairResult{reason: "locked", retryAfter: wait}, nil
	}
	normal := func(value string) string { return strings.ToUpper(strings.TrimSpace(value)) }
	if !core.SecretEqual(normal(code), normal(record.Code)) {
		return pairingFailure(home, *record, now)
	}
	consumed := pairingFile(home) + ".consumed"
	if os.Rename(pairingFile(home), consumed) != nil {
		return pairResult{reason: "invalid"}, nil
	}
	os.Remove(consumed)
	session, err := issueSession(home, now)
	return pairResult{ok: err == nil, session: session}, err
}

func pairingFailure(home string, record pairingRecord, now time.Time) (pairResult, error) {
	record.Attempts++
	if record.Attempts >= PairingMaxAttempts {
		os.Remove(pairingFile(home))
		return pairResult{reason: "exhausted"}, nil
	}
	backoff := min(pairingBackoffBase<<(record.Attempts-1), pairingBackoffCap)
	until := now.Add(backoff).UnixMilli()
	record.LockedUntil = &until
	return pairResult{reason: "invalid"}, writePairing(home, record)
}

func issueSession(home string, now time.Time) (Session, error) {
	session := Session{ID: core.RandomString(32), CSRF: core.RandomString(32)}
	var active []storedSession
	for _, stored := range readSessions(home) {
		if !stored.expired(now) {
			active = append(active, stored)
		}
	}
	active = append(active, storedSession{
		Hash:      core.HashToken(session.ID),
		CSRF:      session.CSRF,
		CreatedAt: core.ISO(now),
		ExpiresAt: core.ISO(now.Add(SessionTTL)),
	})
	return session, writeSessions(home, active)
}

func readSession(home string, r *http.Request, now time.Time) *Session {
	token := cookieValue(r, sessionCookie)
	if token == "" {
		return nil
	}
	sessionFiles.Lock()
	defer sessionFiles.Unlock()
	stored := readSessions(home)
	active := make([]storedSession, 0, len(stored))
	for _, session := range stored {
		if !session.expired(now) {
			active = append(active, session)
		}
	}
	if len(active) != len(stored) {
		_ = writeSessions(home, active)
	}
	hash := core.HashToken(token)
	var match *Session
	for _, session := range active {
		if core.SecretEqual(session.Hash, hash) {
			match = &Session{ID: token, CSRF: session.CSRF}
		}
	}
	return match
}

func cookieValue(r *http.Request, name string) string {
	for _, line := range r.Header.Values("Cookie") {
		for _, part := range strings.Split(line, ";") {
			if key, value, _ := strings.Cut(strings.TrimSpace(part), "="); key == name {
				return value
			}
		}
	}
	return ""
}

func RevokeSessions(home string, now time.Time) (int, error) {
	sessionFiles.Lock()
	defer sessionFiles.Unlock()
	active := 0
	for _, session := range readSessions(home) {
		if !session.expired(now) {
			active++
		}
	}
	return active, writeSessions(home, nil)
}

func (s *Session) csrfMatches(header string) bool {
	return header != "" && core.SecretEqual(s.CSRF, header)
}

func sessionCookieHeader(token string) string {
	return fmt.Sprintf("%s=%s; HttpOnly; SameSite=Strict; Path=/api; Max-Age=%d",
		sessionCookie, token, int(SessionTTL/time.Second))
}

func allowedAPIRequest(r *http.Request, port int) bool {
	if !allowedOrigin(r.Header.Values("Origin"), port) {
		return false
	}
	return r.Header.Get("Sec-Fetch-Site") != "cross-site"
}

func allowedOrigin(values []string, port int) bool {
	if len(values) > 1 {
		return false
	}
	if len(values) == 0 {
		return true
	}
	switch value := strings.ToLower(strings.TrimSpace(values[0])); value {
	case "", fmt.Sprintf("http://127.0.0.1:%d", port), fmt.Sprintf("http://localhost:%d", port), fmt.Sprintf("http://[::1]:%d", port):
		return true
	}
	return false
}

func readPairing(home string) *pairingRecord {
	raw, err := os.ReadFile(pairingFile(home))
	if err != nil {
		return nil
	}
	var record pairingRecord
	if json.Unmarshal(raw, &record) != nil || record.Code == "" || record.ExpiresAt == 0 {
		return nil
	}
	return &record
}

func writePairing(home string, record pairingRecord) error {
	return writeJSON(pairingFile(home), record)
}

func readSessions(home string) []storedSession {
	raw, err := os.ReadFile(sessionsFile(home))
	if err != nil {
		return nil
	}
	var file struct {
		Sessions []storedSession `json:"sessions"`
	}
	if json.Unmarshal(raw, &file) != nil {
		return nil
	}
	var valid []storedSession
	for _, session := range file.Sessions {
		if session.Hash != "" && session.CSRF != "" && session.ExpiresAt != "" {
			valid = append(valid, session)
		}
	}
	return valid
}

func writeSessions(home string, sessions []storedSession) error {
	if sessions == nil {
		sessions = []storedSession{}
	}
	return writeJSON(sessionsFile(home), map[string]any{"sessions": sessions})
}

func writeJSON(file string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return core.WritePrivate(file, append(raw, '\n'))
}
