package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

var start2023 = time.UnixMilli(1_700_000_000_000)

func makeCode(t *testing.T, home string) string {
	t.Helper()
	code, err := CreatePairingCode(home, start2023)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func tryPair(t *testing.T, home, code string, now time.Time) pairResult {
	t.Helper()
	result, err := pair(home, code, now)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func mode(t *testing.T, file string) os.FileMode {
	t.Helper()
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return 0o600
	}
	return info.Mode().Perm()
}

func TestPairingCodeWorksOnce(t *testing.T) {
	home := t.TempDir()
	code := makeCode(t, home)
	if mode(t, pairingFile(home)) != 0o600 {
		t.Fatal("the pairing code is not private")
	}
	if !tryPair(t, home, strings.ToLower(code), start2023.Add(time.Second)).ok {
		t.Fatal("the code was refused")
	}
	if _, err := os.Stat(pairingFile(home)); !os.IsNotExist(err) {
		t.Fatal("the used code is still on disk")
	}
	if tryPair(t, home, code, start2023.Add(time.Second)).ok {
		t.Fatal("the code worked two times")
	}
}

func TestPairingCodeExpires(t *testing.T) {
	home := t.TempDir()
	if !tryPair(t, home, makeCode(t, home), start2023.Add(PairingTTL-time.Millisecond)).ok {
		t.Fatal("a fresh code was refused")
	}
	if got := tryPair(t, home, makeCode(t, home), start2023.Add(PairingTTL+time.Millisecond)); got.ok || got.reason != "expired" {
		t.Fatalf("got %+v", got)
	}
}

func TestPairingBacksOffThenBurnsTheCode(t *testing.T) {
	home := t.TempDir()
	code, now := makeCode(t, home), start2023
	for attempt := 1; attempt < PairingMaxAttempts; attempt++ {
		if got := tryPair(t, home, "WRONGCODE", now); got.reason != "invalid" {
			t.Fatalf("attempt %d: got %+v", attempt, got)
		}
		locked := tryPair(t, home, code, now)
		if locked.reason != "locked" || locked.retryAfter != time.Second<<(attempt-1) {
			t.Fatalf("attempt %d: got %+v", attempt, locked)
		}
		now = now.Add(locked.retryAfter + time.Millisecond)
	}
	if got := tryPair(t, home, "WRONGCODE", now); got.reason != "exhausted" {
		t.Fatalf("got %+v", got)
	}
	if tryPair(t, home, code, now).ok {
		t.Fatal("a burned code worked")
	}
}

func cookieRequest(token string) *http.Request {
	return &http.Request{Header: http.Header{"Cookie": {"other=1; spndr_session=" + token}}}
}

func TestSessionsExpireAndRevoke(t *testing.T) {
	home := t.TempDir()
	first := tryPair(t, home, makeCode(t, home), start2023).session
	if got := readSession(home, cookieRequest(first.ID), start2023.Add(time.Second)); got == nil || got.CSRF != first.CSRF {
		t.Fatalf("got %+v", got)
	}
	if readSession(home, cookieRequest(first.ID), start2023.Add(SessionTTL)) != nil {
		t.Fatal("an expired session works")
	}
	second := tryPair(t, home, makeCode(t, home), start2023).session
	if revoked, err := RevokeSessions(home, start2023); err != nil || revoked != 1 {
		t.Fatalf("got %d %v", revoked, err)
	}
	if readSession(home, cookieRequest(second.ID), start2023) != nil {
		t.Fatal("a revoked session works")
	}
	if mode(t, sessionsFile(home)) != 0o600 {
		t.Fatal("the sessions file is not private")
	}
}

func TestSessionFileFromVersionOne(t *testing.T) {
	home := t.TempDir()
	token := "0123456789abcdef"
	file := `{"sessions":[{"hash":"9f9f5111f7b27a781f1f1ddde5ebc2dd2b796bfc7365c9c28b548e564176929f","csrf":"c","createdAt":"2023-11-14T00:00:00.000Z","expiresAt":"2033-11-14T00:00:00.000Z"}]}`
	if err := os.WriteFile(filepath.Join(home, "sessions.json"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readSession(home, cookieRequest(token), start2023); got == nil || got.CSRF != "c" {
		t.Fatalf("got %+v", got)
	}
}

var cookiePattern = regexp.MustCompile(`spndr_session=([^;]+)`)

func (f *fixture) code() string {
	f.t.Helper()
	record := readPairing(f.home)
	if record == nil {
		f.t.Fatal("there is no pairing code")
	}
	return record.Code
}

func (f *fixture) browser(method, path string, body any, extra map[string]string) reply {
	f.t.Helper()
	header := map[string]string{"Origin": f.d.URL()}
	for name, value := range extra {
		header[name] = value
	}
	return f.do(method, "/api/v1"+path, body, header)
}

func (f *fixture) pairBrowser(code string) (string, string) {
	f.t.Helper()
	paired := f.want(f.browser("POST", "/session/pair", map[string]string{"code": code}, nil), 200)
	match := cookiePattern.FindStringSubmatch(paired.header.Get("Set-Cookie"))
	if match == nil {
		f.t.Fatal("there is no session cookie")
	}
	return "spndr_session=" + match[1], paired.field(f.t, "csrfToken").(string)
}

func TestBrowserSessionNeedsCSRF(t *testing.T) {
	f := start(t, setup{})
	code := f.code()
	paired := f.want(f.browser("POST", "/session/pair", map[string]string{"code": strings.ToLower(code)}, nil), 200)
	parts := strings.Split(paired.header.Get("Set-Cookie"), "; ")
	for _, want := range []string{"HttpOnly", "SameSite=Strict", "Path=/api", "Max-Age=2592000"} {
		found := false
		for _, part := range parts {
			found = found || part == want
		}
		if !found {
			t.Fatalf("the cookie has no %s: %v", want, parts)
		}
	}
	f.want(f.browser("POST", "/session/pair", map[string]string{"code": code}, nil), 401)
	cookie := "spndr_session=" + cookiePattern.FindStringSubmatch(parts[0])[1]
	session := f.want(f.browser("GET", "/session", nil, map[string]string{"Cookie": cookie}), 200)
	csrf := session.field(t, "csrfToken").(string)
	f.want(f.browser("GET", "/apps", nil, map[string]string{"Cookie": cookie}), 403)
	f.want(f.browser("POST", "/apps", map[string]string{"name": "from-browser"}, map[string]string{"Cookie": cookie}), 403)
	both := map[string]string{"Cookie": cookie, "X-CSRF-Token": csrf}
	f.want(f.browser("POST", "/apps", map[string]string{"name": "from-browser"}, both), 201)
	keys := f.want(f.browser("GET", "/keys", nil, both), 200)
	if strings.Contains(keys.body, "hint") {
		t.Fatal("the browser got a key hint")
	}
	events := f.events(map[string]string{"Cookie": cookie, "Origin": f.d.URL()})
	events.until("event: hello")
	f.want(f.browser("GET", "/session", nil, map[string]string{"Cookie": cookie, "X-CSRF-Token": "wrong"}), 403)
	f.want(f.browser("GET", "/apps", nil, map[string]string{"Cookie": cookie, "X-CSRF-Token": csrf, "Sec-Fetch-Site": "cross-site"}), 403)
}

func TestPairingLockExpiryAndRevokeOverHTTP(t *testing.T) {
	f := start(t, setup{})
	code := f.code()
	try := func(code string, status int) reply {
		t.Helper()
		return f.want(f.browser("POST", "/session/pair", map[string]string{"code": code}, nil), status)
	}
	try("WRONGCODE", 401)
	if locked := try(code, 429); locked.kind() != "pairing_backoff" || !strings.Contains(locked.body, "retryAfterMs") {
		t.Fatalf("got %s", locked.body)
	}
	write := func(expires time.Time) {
		t.Helper()
		if err := writePairing(f.home, pairingRecord{Code: code, ExpiresAt: expires.UnixMilli()}); err != nil {
			t.Fatal(err)
		}
	}
	write(time.Now().Add(-time.Second))
	try(code, 401)
	write(time.Now().Add(time.Minute))
	cookie, _ := f.pairBrowser(code)
	raw, err := os.ReadFile(sessionsFile(f.home))
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Sessions []storedSession `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil || len(stored.Sessions) != 1 {
		t.Fatalf("got %s %v", raw, err)
	}
	stored.Sessions[0].ExpiresAt = "2020-01-01T00:00:00.000Z"
	if err := writeSessions(f.home, stored.Sessions); err != nil {
		t.Fatal(err)
	}
	f.want(f.browser("GET", "/session", nil, map[string]string{"Cookie": cookie}), 401)
	write(time.Now().Add(time.Minute))
	cookie, _ = f.pairBrowser(code)
	if revoked, err := RevokeSessions(f.home, time.Now()); err != nil || revoked != 1 {
		t.Fatalf("got %d %v", revoked, err)
	}
	f.want(f.browser("GET", "/session", nil, map[string]string{"Cookie": cookie}), 401)
}
