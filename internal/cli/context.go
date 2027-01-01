package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"golang.org/x/term"

	"github.com/ghostbytestudios/spndr/internal/core"
	"github.com/ghostbytestudios/spndr/internal/daemon"
)

type Options struct {
	Stdout     io.Writer
	Stderr     io.Writer
	Switchyard func(daemon.Runtime) (daemon.Switchyard, error)
}

type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

type session struct {
	json   bool
	home   string
	width  int
	stdout io.Writer
	stderr io.Writer
	start  func(daemon.Runtime) (daemon.Switchyard, error)
}

func (s *session) write(text string) { _, _ = io.WriteString(s.stdout, text) }
func (s *session) fail(text string)  { _, _ = io.WriteString(s.stderr, text) }

func (s *session) emit(human string, data any) error {
	if s.json {
		return s.printJSON(data)
	}
	if !strings.HasSuffix(human, "\n") {
		human += "\n"
	}
	s.write(human)
	return nil
}

func (s *session) printJSON(data any) error {
	encoder := json.NewEncoder(s.stdout)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(data)
}

func usageError(text string) error { return core.Errorf("error", "%s", text) }

func version() string { return core.Version }

func splitArgs(args []string) (asJSON bool, home string, rest []string, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--json" {
			asJSON = true
			continue
		}
		if arg == "--home" {
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "--") {
				return false, "", nil, usageError("Missing the directory after --home.")
			}
			i++
			home = args[i]
			continue
		}
		if value, ok := strings.CutPrefix(arg, "--home="); ok {
			home = value
			continue
		}
		rest = append(rest, arg)
	}
	return asJSON, home, rest, nil
}

func terminalWidth(w io.Writer) int {
	if file, ok := w.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		if width, _, err := term.GetSize(int(file.Fd())); err == nil && width > 0 {
			return width
		}
	}
	return 80
}

func Run(args []string, options Options) int {
	if options.Stdout == nil {
		options.Stdout = os.Stdout
	}
	if options.Stderr == nil {
		options.Stderr = os.Stderr
	}
	s := &session{stdout: options.Stdout, stderr: options.Stderr, width: terminalWidth(options.Stdout), start: options.Switchyard}
	asJSON, override, rest, err := splitArgs(args)
	if err == nil {
		s.home, err = core.Home(override)
	}
	if err != nil {
		s.fail("spndr: " + core.Redact(err.Error()) + "\n")
		return 1
	}
	s.json = asJSON
	err = program().execute(s, rest)
	var code exitCode
	if errors.As(err, &code) {
		return int(code)
	}
	if err != nil {
		s.report(err)
		return 1
	}
	return 0
}

func (s *session) report(err error) {
	text := core.Redact(err.Error())
	if s.json {
		_ = s.printJSON(failureReply{Error: failureText{text}})
		return
	}
	s.fail("spndr: " + text + "\n")
}

type failureText struct {
	Message string `json:"message"`
}

type failureReply struct {
	OK    bool        `json:"ok"`
	Error failureText `json:"error"`
}

func untilInterrupt() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}

func promptSecret(s *session, label string) (string, error) {
	stdin := int(os.Stdin.Fd())
	if !term.IsTerminal(stdin) {
		return "", usageError("Pass --key, or run this in a terminal so the key is not echoed.")
	}
	before, err := term.GetState(stdin)
	if err != nil {
		return "", err
	}
	ctx, stop := untilInterrupt()
	defer stop()
	type answer struct {
		secret []byte
		err    error
	}
	done := make(chan answer, 1)
	s.fail(label)
	go func() {
		secret, err := term.ReadPassword(stdin)
		done <- answer{secret, err}
	}()
	select {
	case <-ctx.Done():
		_ = term.Restore(stdin, before)
		s.fail("\n")
		return "", exitCode(130)
	case got := <-done:
		s.fail("\n")
		return string(got.secret), got.err
	}
}
