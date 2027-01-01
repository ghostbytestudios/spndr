package switchyard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
)

const (
	maxEngineLine  = 32 * 1024 * 1024
	maxRunOutput   = 128 * 1024 * 1024
	maxStderr      = 16 * 1024
	checkTimeout   = 20 * time.Second
	versionTimeout = 10 * time.Second
	engineMissing  = "The workflow engine (spndr-engine) is missing. Install Spndr again, or set SPNDR_ENGINE to the path of the engine. Spndr works without it, but workflows do not run."
)

var (
	flushEvery   = 120 * time.Millisecond
	cancelGrace  = 5 * time.Second
	maxRunEvents = 50_000
)

type engine struct {
	override string
	mu       sync.Mutex
	path     string
	version  string
}

type engineStatus struct {
	OK      bool    `json:"ok"`
	Version *string `json:"version"`
	Message *string `json:"message"`
}

func executable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return runtime.GOOS == "windows" || info.Mode()&0o111 != 0
}

func (e *engine) candidates() []string {
	if e.override != "" {
		return []string{e.override}
	}
	if chosen := strings.TrimSpace(os.Getenv("SPNDR_ENGINE")); chosen != "" {
		return []string{chosen}
	}
	var out []string
	if self, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(self); err == nil {
			self = real
		}
		folder := filepath.Dir(self)
		out = append(out, filepath.Join(folder, engineName), filepath.Join(folder, "..", "libexec", engineName))
	}
	if found, err := exec.LookPath(engineName); err == nil {
		if absolute, err := filepath.Abs(found); err == nil {
			out = append(out, absolute)
		}
	}
	return out
}

func (e *engine) locate() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.path != "" && executable(e.path) {
		return e.path, nil
	}
	e.path, e.version = "", ""
	for _, candidate := range e.candidates() {
		if executable(candidate) {
			e.path = candidate
			return candidate, nil
		}
	}
	return "", fail(503, "%s", engineMissing)
}

func (e *engine) status(ctx context.Context) engineStatus {
	problem := func(message string) engineStatus { return engineStatus{Message: &message} }
	path, err := e.locate()
	if err != nil {
		return problem(err.Error())
	}
	e.mu.Lock()
	version := e.version
	e.mu.Unlock()
	if version == "" {
		ctx, stop := context.WithTimeout(ctx, versionTimeout)
		defer stop()
		raw, err := e.output(ctx, path, "version", nil)
		if err != nil {
			return problem("The workflow engine did not start: " + err.Error())
		}
		version = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(raw)), "spndr-engine"))
		e.mu.Lock()
		e.version = version
		e.mu.Unlock()
	}
	status := engineStatus{OK: true, Version: &version}
	if version != core.Version {
		message := fmt.Sprintf("The workflow engine is version %s and Spndr is version %s. Install Spndr again to get the same version.", version, core.Version)
		status.Message = &message
	}
	return status
}

var passedEnvironment = []string{
	"PATH", "HOME", "USER", "LANG", "LC_ALL", "TMPDIR", "TEMP", "TMP", "SYSTEMROOT", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "PATHEXT",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
	"RUNNER_PYTHON", "RUNNER_NODE", "RUNNER_NPM", "RUNNER_INSTALL_TIMEOUT", "RUNNER_UID_BASE",
}

func engineEnvironment() []string {
	allowed := map[string]bool{}
	for _, name := range passedEnvironment {
		allowed[name] = true
	}
	var out []string
	for _, pair := range os.Environ() {
		name, _, _ := strings.Cut(pair, "=")
		if allowed[strings.ToUpper(name)] {
			out = append(out, pair)
		}
	}
	return out
}

type tail struct {
	mu   sync.Mutex
	data []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if extra := len(t.data) - maxStderr; extra > 0 {
		t.data = append([]byte(nil), t.data[extra:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(core.Redact(string(t.data)))
}

func (e *engine) output(ctx context.Context, path, command string, input []byte) ([]byte, error) {
	cmd := exec.Command(path, command)
	cmd.Env = engineEnvironment()
	isolate(cmd)
	cmd.Stdin = bytes.NewReader(input)
	var stdout bytes.Buffer
	var stderr tail
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	finished := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-ctx.Done():
			killTree(cmd)
		case <-finished:
		}
	}()
	err := cmd.Wait()
	close(finished)
	<-watched
	if ctx.Err() != nil {
		return nil, errors.New("the workflow engine did not answer in time")
	}
	if err != nil && stdout.Len() == 0 {
		if text := stderr.String(); text != "" {
			return nil, errors.New(core.Truncate(text, 500))
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

func (e *engine) ask(ctx context.Context, command string, request, reply any) error {
	path, err := e.locate()
	if err != nil {
		return err
	}
	raw, err := e.output(ctx, path, command, append([]byte(encode(request)), '\n'))
	if err != nil {
		return fail(503, "The workflow engine could not do this: %s", err)
	}
	if err := json.Unmarshal(raw, reply); err != nil {
		return fail(503, "The workflow engine gave an answer that Spndr cannot read.")
	}
	return nil
}

func (e *engine) check(ctx context.Context, graph json.RawMessage) (json.RawMessage, error) {
	ctx, stop := context.WithTimeout(ctx, checkTimeout)
	defer stop()
	var reply struct {
		OK    bool            `json:"ok"`
		Graph json.RawMessage `json:"graph"`
		Error string          `json:"error"`
	}
	if err := e.ask(ctx, "check", map[string]any{"graph": graph, "example": true}, &reply); err != nil {
		return nil, err
	}
	if !reply.OK {
		return nil, bad("%s", reply.Error)
	}
	return reply.Graph, nil
}

type engineResult struct {
	Status   string          `json:"status"`
	Snapshot json.RawMessage `json:"snapshot"`
	Output   json.RawMessage `json:"output"`
	Error    *string         `json:"error"`
	Tokens   int64           `json:"tokens"`
}

type engineLine struct {
	Type  string          `json:"type"`
	Event json.RawMessage `json:"event"`
	engineResult
}

func readLine(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := reader.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxEngineLine {
			return nil, errTooMuchOutput
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return bytes.TrimSpace(line), err
		}
		return bytes.TrimSpace(line), nil
	}
}

var (
	errTooMuchOutput = errors.New("The run made more output than Spndr keeps. Make the output of the nodes smaller.")
	errNoResult      = errors.New("The workflow engine stopped before it gave a result. The daemon log has the cause.")
)

func (e *engine) run(ctx context.Context, request any, store func([]json.RawMessage) error, log func(string, string)) (*engineResult, error) {
	path, err := e.locate()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path, "run")
	cmd.Env = engineEnvironment()
	isolate(cmd)
	var stderr tail
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("the workflow engine did not start: %w", err)
	}

	lines := make(chan engineLine, 256)
	readDone := make(chan error, 1)
	abandon := make(chan struct{})
	go func() {
		defer close(lines)
		reader := bufio.NewReaderSize(stdout, 64*1024)
		total := 0
		for {
			raw, err := readLine(reader)
			total += len(raw)
			if total > maxRunOutput {
				err = errTooMuchOutput
				raw = nil
			}
			if len(raw) > 0 {
				var line engineLine
				if json.Unmarshal(raw, &line) == nil {
					select {
					case lines <- line:
					case <-abandon:
						readDone <- nil
						return
					}
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed) {
					err = nil
				}
				readDone <- err
				return
			}
		}
	}()

	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		_, _ = stdin.Write(append([]byte(encode(request)), '\n'))
	}()
	go func() {
		select {
		case <-ctx.Done():
			select {
			case <-writeDone:
				_, _ = io.WriteString(stdin, "{\"type\":\"cancel\"}\n")
			case <-time.After(cancelGrace):
			}
			stdin.Close()
		case <-abandon:
		}
	}()

	var (
		result  *engineResult
		pending []json.RawMessage
		failure error
		stored  int
	)
	cancelled := ctx.Done()
	var kill <-chan time.Time
	ticker := time.NewTicker(flushEvery)
	defer ticker.Stop()
	flush := func() {
		if len(pending) == 0 || failure != nil {
			return
		}
		batch := mergeTokens(pending)
		pending = nil
		stored += len(batch)
		if stored > maxRunEvents {
			failure = errTooMuchOutput
		} else if err := store(batch); err != nil {
			failure = err
		}
		if failure != nil {
			killTree(cmd)
		}
	}
loop:
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				break loop
			}
			switch line.Type {
			case "event":
				if result == nil && len(line.Event) > 0 {
					pending = append(pending, line.Event)
				}
			case "result":
				found := line.engineResult
				result = &found
				if kill == nil {
					kill = time.After(cancelGrace)
				}
			}
		case <-ticker.C:
			flush()
		case <-cancelled:
			cancelled = nil
			kill = time.After(cancelGrace)
		case <-kill:
			kill = nil
			killTree(cmd)
		}
	}
	flush()
	readErr := <-readDone
	close(abandon)
	if readErr != nil {
		killTree(cmd)
	}
	waitErr := cmd.Wait()
	stdin.Close()
	if text := stderr.String(); text != "" {
		log("warn", "Workflow engine: "+text)
	}
	switch {
	case failure != nil:
		return nil, failure
	case readErr != nil:
		return nil, readErr
	case result != nil:
		return result, nil
	case ctx.Err() != nil:
		return &engineResult{Status: "cancelled"}, nil
	default:
		log("error", fmt.Sprintf("The workflow engine ended with no result: %v", waitErr))
		return nil, errNoResult
	}
}

func mergeTokens(events []json.RawMessage) []json.RawMessage {
	type token struct {
		Type   string `json:"type"`
		NodeID string `json:"nodeId"`
		Text   string `json:"text"`
		T      int64  `json:"t"`
	}
	out := make([]json.RawMessage, 0, len(events))
	var open *token
	closeOpen := func() {
		if open != nil {
			out = append(out, json.RawMessage(encode(open)))
			open = nil
		}
	}
	for _, event := range events {
		var next token
		if bytes.Contains(event, []byte(`"node.token"`)) && json.Unmarshal(event, &next) == nil && next.Type == "node.token" {
			if open != nil && open.NodeID == next.NodeID {
				open.Text += next.Text
				continue
			}
			closeOpen()
			open = &next
			continue
		}
		closeOpen()
		out = append(out, event)
	}
	closeOpen()
	return out
}
