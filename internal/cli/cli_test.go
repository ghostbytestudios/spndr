package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/daemon"
	"github.com/ghostbytestudios/spndr/internal/store"
)

const stubNonce = "SPNDR_TEST_STUB"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "start" {
		os.Exit(Run(os.Args[1:], Options{}))
	}
	if nonce := os.Getenv(stubNonce); nonce != "" {
		healthStub(nonce)
		return
	}
	os.Exit(m.Run())
}

func healthStub(nonce string) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		os.Exit(1)
	}
	fmt.Println(listener.Addr().(*net.TCPAddr).Port)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	go http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok":true,"service":"spndr","pid":%d,"nonce":%q}`, os.Getpid(), nonce)
	}))
	<-stop
}

type output struct {
	code           int
	stdout, stderr string
}

func spndr(home string, args ...string) output {
	var stdout, stderr bytes.Buffer
	code := Run(append([]string{"--home", home}, args...), Options{Stdout: &stdout, Stderr: &stderr})
	return output{code, stdout.String(), stderr.String()}
}

func pass(t *testing.T, home string, args ...string) string {
	t.Helper()
	got := spndr(home, args...)
	if got.code != 0 {
		t.Fatalf("spndr %v: code %d: %s%s", args, got.code, got.stdout, got.stderr)
	}
	return got.stdout
}

func refuse(t *testing.T, home, wanted string, args ...string) {
	t.Helper()
	got := spndr(home, args...)
	if got.code != 1 || !strings.Contains(got.stderr, wanted) {
		t.Fatalf("spndr %v: code %d, stderr %q, want %q", args, got.code, got.stderr, wanted)
	}
}

type fakeSwitchyard struct{ enabled bool }

func (f *fakeSwitchyard) Start()                      {}
func (f *fakeSwitchyard) Close(context.Context) error { return nil }
func (f *fakeSwitchyard) Public() http.Handler        { return http.NotFoundHandler() }
func (f *fakeSwitchyard) Control() http.Handler {
	mux := http.NewServeMux()
	const base = "/api/v1/switchyard"
	run := `{"id":"run-1","workflowName":"Triage","status":"%s","trigger":"manual","tokens":12,"costMicros":2500,"createdAt":"2026-12-31T00:00:00.000Z","output":%s,"error":null,"approvals":[]}`
	send := func(format string, args ...any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, format, args...) }
	}
	mux.HandleFunc("GET "+base+"/workflows", send(`{"workflows":[{"id":"w1","name":"Triage","app":"switchyard","version":3,"updatedAt":"u","lastRun":null},{"id":"w2","name":"Twin"},{"id":"w3","name":"twin"}]}`))
	mux.HandleFunc("POST "+base+"/workflows/w1/runs", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input struct {
				Text string `json:"text"`
			} `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Input.Text != "Hello" {
			w.WriteHeader(400)
			return
		}
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"run":`+run+`}`, "queued", "null")
	})
	mux.HandleFunc("GET "+base+"/runs/run-1", send(`{"run":`+run+`}`, "succeeded", `{"text":"done"}`))
	mux.HandleFunc("GET "+base+"/runs", send(`{"runs":[`+run+`]}`, "succeeded", "null"))
	mux.HandleFunc("GET "+base+"/workflows/w1/export", send(`{"format":"switchyard.workflow/v1","name":"Triage","graph":{"nodes":[]}}`))
	mux.HandleFunc("POST "+base+"/workflows", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Import struct {
				Name  string         `json:"name"`
				Graph map[string]any `json:"graph"`
			} `json:"import"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Import.Graph == nil {
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, `{"workflow":{"id":"w9","name":%q}}`, body.Import.Name)
	})
	mux.HandleFunc("PATCH "+base+"/settings", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.enabled = body.Enabled
		fmt.Fprintf(w, `{"enabled":%v}`, body.Enabled)
	})
	return mux
}

func boot(t *testing.T, service daemon.Switchyard) string {
	t.Helper()
	t.Setenv("SPNDR_KEYSTORE", "memory")
	home, port := t.TempDir(), 0
	options := daemon.Options{Home: home, Port: &port}
	if service != nil {
		options.Switchyard = func(daemon.Runtime) (daemon.Switchyard, error) { return service, nil }
	}
	d, err := daemon.New(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	save(t, home, daemonState{PID: os.Getpid(), Port: d.Port(), Nonce: d.Nonce})
	return home
}

func save(t *testing.T, home string, state daemonState) {
	t.Helper()
	state.Host, state.StartedAt = core.DefaultHost, core.ISO(time.Now())
	if err := writeState(home, state); err != nil {
		t.Fatal(err)
	}
}

func TestAppsAndCaps(t *testing.T) {
	home := boot(t, nil)
	var created struct {
		App   string `json:"app"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(pass(t, home, "--json", "apps", "add", "cursor")), &created); err != nil || !strings.HasPrefix(created.Token, "spndr_") {
		t.Fatalf("got %+v %v", created, err)
	}
	if listed := pass(t, home, "--json", "apps", "list"); strings.Contains(listed, created.Token) || !strings.Contains(listed, `"name":"cursor"`) {
		t.Fatalf("got %s", listed)
	}
	refuse(t, home, "already exists", "apps", "add", "cursor")
	pass(t, home, "caps", "set", "cursor", "daily", "5")
	pass(t, home, "caps", "set", "cursor", "--monthly=40")
	if got := pass(t, home, "--json", "caps", "get", "cursor"); got != `{"ok":true,"app":"cursor","dailyUsd":5,"monthlyUsd":40}`+"\n" {
		t.Fatalf("got %s", got)
	}
	refuse(t, home, "dollar amount", "caps", "set", "cursor", "daily", "abc")
	refuse(t, home, "not both", "caps", "set", "cursor", "daily", "1", "--monthly", "2")
	refuse(t, home, "daily or monthly", "caps", "set", "cursor", "weekly", "1")
	refuse(t, home, "No app named", "caps", "get", "nope")
	pass(t, home, "caps", "clear", "cursor", "--daily")
	if got := pass(t, home, "--json", "caps", "get", "cursor"); !strings.Contains(got, `"dailyUsd":null,"monthlyUsd":40`) {
		t.Fatalf("got %s", got)
	}
	pass(t, home, "apps", "remove", "cursor")
	if got := pass(t, home, "apps", "list"); !strings.Contains(got, "No apps yet") {
		t.Fatalf("got %s", got)
	}
}

func TestKeysAreNotEchoed(t *testing.T) {
	home := boot(t, nil)
	secret := "sk-test-UNIQUE-SECRET-9999"
	added := spndr(home, "--json", "keys", "add", "openai", "--key", secret)
	if added.code != 0 || strings.Contains(added.stdout, secret) || !strings.Contains(added.stderr, "plaintext") {
		t.Fatalf("got %+v", added)
	}
	listed := pass(t, home, "keys", "list")
	if !strings.Contains(listed, "openai\tset\t····9999") || strings.Contains(listed, "UNIQUE-SECRET") || !strings.Contains(listed, "ollama\tnot required") {
		t.Fatalf("got %s", listed)
	}
	pass(t, home, "keys", "remove", "openai")
	if got := pass(t, home, "keys", "list"); !strings.Contains(got, "openai\tnot set") {
		t.Fatalf("got %s", got)
	}
	refuse(t, home, "does not use a provider key", "keys", "add", "ollama", "--key", "abcdefgh")
	refuse(t, home, "Pass --key", "keys", "add", "openai")
}

func TestUsageAndLog(t *testing.T) {
	home := boot(t, nil)
	data, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	app, _, err := data.CreateApp("cursor", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := data.InsertUsage(store.Usage{AppID: app.ID, AppName: "cursor", Provider: core.OpenAI, Model: "gpt-4o-mini", InputTokens: 10, OutputTokens: 4,
		CostMicros: 1234, CostSource: "usage", Status: "ok", HTTPStatus: 200, RequestID: "req-1", CreatedAt: "2026-11-30T12:00:00.000Z"}); err != nil {
		t.Fatal(err)
	}
	data.Close()
	if got := pass(t, home, "usage", "--by", "model"); !strings.Contains(got, "gpt-4o-mini") || !strings.Contains(got, "$0.001234") {
		t.Fatalf("got %s", got)
	}
	want := "2026-11-30T12:00:00.000Z  cursor  openai  gpt-4o-mini  in 10  out 4  $0.001234  ok  200\n"
	if got := pass(t, home, "log", "--app", "cursor", "--tail", "5", "--since", "2026-11-30", "--until", "2026-11-30"); got != want {
		t.Fatalf("got %q", got)
	}
	if got := pass(t, home, "log", "--since", "2026-12-01"); got != "No usage yet.\n" {
		t.Fatalf("got %q", got)
	}
	file := filepath.Join(home, "usage.csv")
	pass(t, home, "log", "--csv", file)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(file); !strings.Contains(string(raw), "input_tokens") || regexp.MustCompile("prompt|content").Match(raw) || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("got %s", raw)
	}
	refuse(t, home, "Omit --json and --csv", "log", "--follow", "--csv", "-")
	refuse(t, home, "is not a date", "log", "--since", "soon")
	refuse(t, home, "between 1 and 1000", "log", "--tail", "0")
}

func TestApprovalRuleCommands(t *testing.T) {
	home := boot(t, nil)
	pass(t, home, "apps", "add", "cursor")
	if got := pass(t, home, "approvals", "set", "cursor", "--above", "0.25", "--timeout", "30"); !strings.Contains(got, "$0.2500. Denied after 30s.") {
		t.Fatalf("got %s", got)
	}
	pass(t, home, "approvals", "clear", "cursor")
	refuse(t, home, "required option '--above <usd>' not specified", "approvals", "set", "cursor")
	refuse(t, home, "not waiting", "approve", "x", "allow")
	refuse(t, home, "spndr approve <id> allow", "approve", "x")
}

func TestSessionsRevoke(t *testing.T) {
	home := t.TempDir()
	expires := core.ISO(time.Now().Add(time.Minute))
	file := filepath.Join(home, "sessions.json")
	body := fmt.Sprintf(`{"sessions":[{"hash":"abc","csrf":"def","createdAt":%q,"expiresAt":%q}]}`, expires, expires)
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := pass(t, home, "sessions", "revoke"); !strings.Contains(got, "Revoked 1 dashboard session.") {
		t.Fatalf("got %s", got)
	}
	if raw, _ := os.ReadFile(file); string(raw) != `{"sessions":[]}`+"\n" {
		t.Fatalf("got %s", raw)
	}
	if got := pass(t, home, "--json", "sessions", "revoke"); got != `{"ok":true,"revoked":0}`+"\n" {
		t.Fatalf("got %s", got)
	}
}

func TestSwitchyardCommands(t *testing.T) {
	service := &fakeSwitchyard{}
	home := boot(t, service)
	if got := pass(t, home, "workflows", "list"); !strings.Contains(got, "w1") || !strings.Contains(got, "never") {
		t.Fatalf("got %s", got)
	}
	if got := pass(t, home, "workflows", "run", "triage", "--input", "Hello"); !strings.Contains(got, "Started run run-1 of Triage") {
		t.Fatalf("got %s", got)
	}
	if got := pass(t, home, "workflows", "run", "w1", "--input", "Hello", "--wait"); !strings.Contains(got, "succeeded. 12 tokens, $0.002500.") || !strings.Contains(got, `"text": "done"`) {
		t.Fatalf("got %s", got)
	}
	refuse(t, home, "No workflow has", "workflows", "run", "nope")
	refuse(t, home, "2 workflows have the name", "workflows", "run", "Twin")
	file := filepath.Join(home, "flow.json")
	pass(t, home, "workflows", "export", "Triage", file)
	if got := pass(t, home, "workflows", "import", file, "--name", "Copy"); got != "Imported Copy (w9).\n" {
		t.Fatalf("got %s", got)
	}
	if err := os.WriteFile(file, []byte(`{"name":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	refuse(t, home, "has no graph", "workflows", "import", file)
	if got := pass(t, home, "runs", "--workflow", "Triage", "--status", "succeeded"); !strings.Contains(got, "run-1") {
		t.Fatalf("got %s", got)
	}
	refuse(t, home, "--status must be", "runs", "--status", "bad")
	pass(t, home, "switchyard", "on")
	if !service.enabled {
		t.Fatal("Switchyard is still off")
	}
	pass(t, home, "switchyard", "off")
	if service.enabled {
		t.Fatal("Switchyard is still on")
	}
}

func TestSwitchyardMissing(t *testing.T) {
	home := boot(t, nil)
	refuse(t, home, "Switchyard is not in this build", "workflows", "list")
}

func TestCustomProviderCommands(t *testing.T) {
	home := boot(t, nil)
	refuse(t, home, "Set --url, --input, and --output", "providers", "custom", "--url", "http://127.0.0.1:1")
	pass(t, home, "providers", "custom", "--url", "http://127.0.0.1:1234/v1", "--input", "1", "--output", "2.5")
	if got := pass(t, home, "providers", "list"); !strings.Contains(got, "http://127.0.0.1:1234/v1") || !strings.Contains(got, "/groq/v1") {
		t.Fatalf("got %s", got)
	}
	pass(t, home, "providers", "custom", "--clear")
	if got := pass(t, home, "providers", "list"); !strings.Contains(got, "not configured") {
		t.Fatalf("got %s", got)
	}
}

func TestServiceUnits(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "unit")
	t.Setenv("SPNDR_SERVICE_DIR", dir)
	t.Setenv("SPNDR_SERVICE_DRY_RUN", "1")
	systemd := renderSystemd("/opt/my apps/spndr", home)
	if !strings.Contains(systemd, `ExecStart="/opt/my apps/spndr" start --foreground`) || !strings.Contains(systemd, "Restart=on-failure") || strings.Contains(systemd, "Restart=always") {
		t.Fatal(systemd)
	}
	launchd := renderLaunchd("/opt/a&b/spndr", home)
	if !strings.Contains(launchd, "com.ghostbytestudios.spndr") || !strings.Contains(launchd, "a&amp;b") || !strings.Contains(launchd, "<key>SuccessfulExit</key>\n    <false/>") {
		t.Fatal(launchd)
	}
	if got := strings.Join(stopPlan(serviceUnit{kind: "systemd"}), " "); got != "systemctl --user stop spndr.service" {
		t.Fatal(got)
	}
	if got := stopPlan(serviceUnit{kind: "launchd", file: "/x.plist"}); got[0] != "launchctl" || got[1] != "bootout" || got[3] != "/x.plist" {
		t.Fatal(got)
	}
	if runtime.GOOS == "windows" {
		return
	}
	if unit, err := stopInstalledUnit(home); err != nil || unit.installed {
		t.Fatalf("got %+v %v", unit, err)
	}
	pass(t, home, "service", "install")
	unit, err := stopInstalledUnit(home)
	if err != nil || !unit.installed || !unit.ok || !strings.Contains(unit.detail, "dry-run") {
		t.Fatalf("got %+v %v", unit, err)
	}
	sleeper := sleep(t)
	save(t, home, daemonState{PID: sleeper.Process.Pid, Port: 1, Nonce: "fedcba9876543210"})
	stopped, err := stopDaemon(home)
	if err != nil || !stopped.Stopped || stopped.PID == nil || *stopped.PID != sleeper.Process.Pid || !processAlive(sleeper.Process.Pid) {
		t.Fatalf("got %+v %v", stopped, err)
	}
	pass(t, home, "service", "uninstall")
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatal("the unit file is still there")
	}
}

func sleep(t *testing.T) *exec.Cmd {
	t.Helper()
	sleeper := exec.Command("sleep", "60")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		sleeper.Process.Kill()
		sleeper.Wait()
	})
	return sleeper
}

func TestStopLeavesAReusedPID(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SPNDR_SERVICE_DIR", filepath.Join(home, "no-unit"))
	sleeper := sleep(t)
	save(t, home, daemonState{PID: sleeper.Process.Pid, Port: 1, Nonce: "0123456789abcdef"})
	if got, err := stopDaemon(home); err != nil || got.Stopped || !processAlive(sleeper.Process.Pid) {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestStopChecksTheHealthNonce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SPNDR_SERVICE_DIR", filepath.Join(home, "no-unit"))
	nonce := "abcdef0123456789"
	stub := exec.Command(os.Args[0])
	stub.Env = append(os.Environ(), stubNonce+"="+nonce)
	pipe, err := stub.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := stub.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	port := 0
	if _, err := fmt.Fscan(pipe, &port); err != nil {
		t.Fatal(err)
	}
	go func() { exited <- stub.Wait() }()
	t.Cleanup(func() { stub.Process.Kill() })
	for _, state := range []daemonState{{PID: os.Getpid(), Port: port, Nonce: nonce}, {PID: stub.Process.Pid, Port: port, Nonce: "0000000000000000"}} {
		save(t, home, state)
		if got, err := stopDaemon(home); err != nil || got.Stopped || !processAlive(stub.Process.Pid) {
			t.Fatalf("%+v: got %+v %v", state, got, err)
		}
	}
	save(t, home, daemonState{PID: stub.Process.Pid, Port: port, Nonce: nonce})
	got, err := stopDaemon(home)
	if err != nil || !got.Stopped || *got.PID != stub.Process.Pid {
		t.Fatalf("got %+v %v", got, err)
	}
	if err := <-exited; err != nil && runtime.GOOS != "windows" {
		t.Fatalf("the process did not stop cleanly: %v", err)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func TestStartStatusStop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SPNDR_KEYSTORE", "memory")
	t.Setenv("SPNDR_SERVICE_DIR", filepath.Join(home, "no-unit"))
	port := freePort(t)
	if got := pass(t, home, "stop"); got != "Spndr is not running.\n" {
		t.Fatal(got)
	}
	refuse(t, home, "Spndr is not running. Start it with: spndr start", "apps", "list")
	if got := pass(t, home, "start", "--port", fmt.Sprint(port)); !strings.HasPrefix(got, fmt.Sprintf("Spndr is listening on http://127.0.0.1:%d (pid ", port)) {
		t.Fatal(got)
	}
	t.Cleanup(func() { spndr(home, "stop") })
	refuse(t, home, "already running", "start")
	var status statusReply
	if err := json.Unmarshal([]byte(pass(t, home, "--json", "status")), &status); err != nil || !status.Running || *status.Port != port || !strings.Contains(string(status.Health), `"service":"spndr"`) {
		t.Fatalf("got %+v %v", status, err)
	}
	state := readState(home)
	if state == nil || state.PID != *status.PID || len(state.Nonce) < 16 || !strings.Contains(string(status.Health), state.Nonce) {
		t.Fatalf("got %+v", state)
	}
	other := t.TempDir()
	refuse(t, other, "already in use", "start", "--port", fmt.Sprint(port))
	pass(t, home, "apps", "add", "cursor")
	if got := pass(t, home, "stop"); got != fmt.Sprintf("Stopped Spndr (pid %d).\n", state.PID) {
		t.Fatal(got)
	}
	if processAlive(state.PID) && probeHealth(port).reached {
		t.Fatal("the daemon still answers")
	}
	if readState(home) != nil {
		t.Fatal("daemon.json is still there")
	}
	if config, err := core.ReadConfig(home); err != nil || config.Port != port {
		t.Fatalf("the port was not stored: %+v %v", config, err)
	}
}

func TestParserMessages(t *testing.T) {
	home := t.TempDir()
	if got := pass(t, home, "--version"); got != core.Version+"\n" {
		t.Fatal(got)
	}
	for _, args := range [][]string{{"--help"}, {"help"}, {"-h"}} {
		if got := pass(t, home, args...); !strings.HasPrefix(got, "Usage: spndr [options] [command]\n") || !strings.Contains(got, "--home <dir>") {
			t.Fatal(got)
		}
	}
	if got := pass(t, home, "help", "caps"); !strings.HasPrefix(got, "Usage: spndr caps [options] [command]\n") {
		t.Fatal(got)
	}
	refuse(t, home, "error: unknown command 'stat'\n(Did you mean start?)\n\nUsage: spndr", "stat")
	refuse(t, home, "error: unknown option '--nope'", "log", "--nope")
	refuse(t, home, "error: missing required argument 'app'", "caps", "set")
	refuse(t, home, "error: option '--tail <n>' argument missing", "log", "--tail")
	refuse(t, home, "Usage: spndr keys", "keys")
	var stderr bytes.Buffer
	if code := Run([]string{"--home"}, Options{Stdout: &stderr, Stderr: &stderr}); code != 1 || !strings.Contains(stderr.String(), "Missing the directory after --home.") {
		t.Fatalf("got %d %s", code, stderr.String())
	}
}
