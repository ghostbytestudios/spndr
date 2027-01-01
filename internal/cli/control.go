package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/daemon"
)

const (
	startLimit = 8 * time.Second
	stopLimit  = 5 * time.Second
	stepWait   = 50 * time.Millisecond
)

type daemonState struct {
	PID       int    `json:"pid"`
	Port      int    `json:"port"`
	Host      string `json:"host"`
	StartedAt string `json:"startedAt"`
	Nonce     string `json:"nonce,omitempty"`
}

func readState(home string) *daemonState {
	raw, err := os.ReadFile(core.DaemonStateFile(home))
	if err != nil {
		return nil
	}
	var state daemonState
	if json.Unmarshal(raw, &state) != nil || state.PID <= 0 || state.Port < 1 || state.Port > 65535 ||
		state.Host != core.DefaultHost || state.StartedAt == "" || (state.Nonce != "" && len(state.Nonce) < 8) {
		return nil
	}
	return &state
}

func writeState(home string, state daemonState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return core.WritePrivate(core.DaemonStateFile(home), append(raw, '\n'))
}

func removeState(home string) { _ = os.Remove(core.DaemonStateFile(home)) }

func entryPath() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", usageError("Cannot find the spndr program path.")
	}
	if found, err := exec.LookPath("spndr"); err == nil {
		if absolute, err := filepath.Abs(found); err == nil && sameFile(absolute, executable) {
			return absolute, nil
		}
	}
	return executable, nil
}

func sameFile(a, b string) bool {
	left, leftErr := os.Stat(a)
	right, rightErr := os.Stat(b)
	return leftErr == nil && rightErr == nil && os.SameFile(left, right)
}

func (s *session) startDaemon(port int, foreground bool) (*daemonState, error) {
	if existing := readState(s.home); existing != nil {
		if processAlive(existing.PID) {
			return nil, core.Errorf("already_running", "Spndr is already running (pid %d) at http://127.0.0.1:%d.", existing.PID, existing.Port)
		}
		removeState(s.home)
	}
	config, err := core.EnsureConfig(s.home)
	if err != nil {
		return nil, err
	}
	if config.Port != port {
		config.Port = port
		if err := core.WriteConfig(s.home, config); err != nil {
			return nil, err
		}
	}
	if foreground {
		return nil, s.runForeground(port)
	}
	entry, err := entryPath()
	if err != nil {
		return nil, err
	}
	child := exec.Command(entry, "start", "--foreground", "--port", strconv.Itoa(port))
	child.Env = append(os.Environ(), "SPNDR_HOME="+s.home)
	detach(child)
	if err := child.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() {
		_ = child.Wait()
		close(exited)
	}()
	if state := waitForReady(s.home, port, exited); state != nil {
		return state, nil
	}
	message := fmt.Sprintf("Spndr did not answer /health on 127.0.0.1:%d.", port)
	if tail := tailLog(s.home); tail != "" {
		message += "\n" + tail
	}
	return nil, core.Errorf("start_failed", "%s", message)
}

func (s *session) runForeground(port int) error {
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	d, err := daemon.New(daemon.Options{Home: s.home, Port: &port, LogStderr: true, Switchyard: s.start})
	if err != nil {
		logStartFailure(s.home, err)
		return err
	}
	state := daemonState{PID: os.Getpid(), Port: d.Port(), Host: core.DefaultHost, StartedAt: core.ISO(time.Now()), Nonce: d.Nonce}
	if err := writeState(s.home, state); err != nil {
		d.Close()
		return err
	}
	received := <-signals
	err = d.Close()
	removeState(s.home)
	if received == os.Interrupt {
		return exitCode(130)
	}
	return err
}

func logStartFailure(home string, failure error) {
	logger, err := daemon.NewLogger(home, false)
	if err != nil {
		return
	}
	defer logger.Close()
	logger.Errorf("Spndr did not start: %s", failure)
}

type stopResult struct {
	OK      bool `json:"ok"`
	Stopped bool `json:"stopped"`
	PID     *int `json:"pid"`
}

func stopDaemon(home string) (stopResult, error) {
	state := readState(home)
	unit, err := stopInstalledUnit(home)
	if err != nil {
		return stopResult{}, err
	}
	if unit.installed && unit.ok {
		result := stopResult{OK: true, Stopped: true}
		if state != nil {
			result.PID = &state.PID
			if processAlive(state.PID) && verified(*state) {
				waitForExit(state.PID)
				if processAlive(state.PID) {
					kill(state.PID)
				}
			}
		}
		removeState(home)
		return result, nil
	}
	if state == nil {
		return stopResult{OK: true}, nil
	}
	if !processAlive(state.PID) || !verified(*state) {
		removeState(home)
		return stopResult{OK: true}, nil
	}
	if err := terminate(state.PID); err != nil {
		return stopResult{}, err
	}
	waitForExit(state.PID)
	if processAlive(state.PID) {
		kill(state.PID)
	}
	removeState(home)
	return stopResult{OK: true, Stopped: true, PID: &state.PID}, nil
}

type healthProbe struct {
	reached bool
	spndr   bool
	PID     int    `json:"pid"`
	Nonce   string `json:"nonce"`
	Service string `json:"service"`
}

func probeHealth(port int) healthProbe {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/health", port), nil)
	if err != nil {
		return healthProbe{}
	}
	response, err := localClient.Do(request)
	if err != nil {
		return healthProbe{}
	}
	defer response.Body.Close()
	probe := healthProbe{reached: true}
	if json.NewDecoder(response.Body).Decode(&probe) != nil {
		return healthProbe{reached: true}
	}
	probe.spndr = response.StatusCode == http.StatusOK && probe.Service == "spndr"
	return probe
}

func verified(state daemonState) bool {
	probe := probeHealth(state.Port)
	if !probe.reached {
		return commandLineIsSpndr(state.PID)
	}
	if !probe.spndr {
		return false
	}
	if state.Nonce == "" {
		return commandLineIsSpndr(state.PID)
	}
	if probe.Nonce != state.Nonce {
		return false
	}
	if probe.PID == 0 {
		return commandLineIsSpndr(state.PID)
	}
	return probe.PID == state.PID
}

func commandLineIsSpndr(pid int) bool {
	words := processCommandLine(pid)
	if len(words) < 3 {
		return false
	}
	entry, err := entryPath()
	if err != nil {
		return false
	}
	name := strings.TrimSuffix(filepath.Base(words[0]), ".exe")
	line := strings.Join(words, " ")
	return (words[0] == entry || name == "spndr") && strings.Contains(line, " start ") && strings.Contains(line, "--foreground")
}

func processCommandLine(pid int) []string {
	switch runtime.GOOS {
	case "linux":
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			return nil
		}
		return strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
		if err != nil {
			return nil
		}
		return strings.Fields(string(out))
	}
	return nil
}

func waitForExit(pid int) {
	deadline := time.Now().Add(stopLimit)
	for processAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(stepWait)
	}
}

func waitForReady(home string, port int, exited <-chan struct{}) *daemonState {
	deadline := time.Now().Add(startLimit)
	for time.Now().Before(deadline) {
		if state := readState(home); state != nil && processAlive(state.PID) {
			if probe := probeHealth(port); probe.spndr && probe.Nonce == state.Nonce {
				return state
			}
		}
		select {
		case <-exited:
			return nil
		case <-time.After(stepWait):
		}
	}
	return nil
}

type statusReply struct {
	OK      bool            `json:"ok"`
	Running bool            `json:"running"`
	PID     *int            `json:"pid"`
	Port    *int            `json:"port"`
	Host    string          `json:"host"`
	Health  json.RawMessage `json:"health"`
}

func daemonStatus(home string) statusReply {
	reply := statusReply{OK: true, Host: core.DefaultHost, Health: json.RawMessage("null")}
	state := readState(home)
	if state == nil {
		return reply
	}
	if !processAlive(state.PID) {
		removeState(home)
		return reply
	}
	reply.Running, reply.PID, reply.Port = true, &state.PID, &state.Port
	ctx, cancel := context.WithTimeout(context.Background(), stopLimit)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/health", state.Port), nil)
	if err != nil {
		return reply
	}
	if response, err := localClient.Do(request); err == nil {
		defer response.Body.Close()
		var health json.RawMessage
		if json.NewDecoder(response.Body).Decode(&health) == nil {
			reply.Health = health
		}
	}
	return reply
}

func tailLog(home string) string {
	raw, err := os.ReadFile(core.DaemonLogFile(home))
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	return core.Redact(strings.Join(lines[max(0, len(lines)-20):], "\n"))
}

func finished(err error) bool {
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
}
