package daemon

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ghostbytestudios/spndr/internal/core"
)

type Logger struct {
	mu     sync.Mutex
	file   *os.File
	stderr io.Writer
}

func NewLogger(home string, stderr bool) (*Logger, error) {
	if err := core.EnsureHome(home); err != nil {
		return nil, err
	}
	path := core.DaemonLogFile(home)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		file.Close()
		return nil, err
	}
	logger := &Logger{file: file}
	if stderr {
		logger.stderr = os.Stderr
	}
	return logger, nil
}

func (l *Logger) Log(level, message string) {
	line := fmt.Sprintf("%s %s %s\n", core.ISO(time.Now()), level, core.Redact(message))
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_, _ = io.WriteString(l.file, line)
	}
	if l.stderr != nil {
		_, _ = io.WriteString(l.stderr, line)
	}
}

func (l *Logger) Infof(format string, args ...any)  { l.Log("info", fmt.Sprintf(format, args...)) }
func (l *Logger) Warnf(format string, args ...any)  { l.Log("warn", fmt.Sprintf(format, args...)) }
func (l *Logger) Errorf(format string, args ...any) { l.Log("error", fmt.Sprintf(format, args...)) }

func (l *Logger) Write(line []byte) (int, error) {
	l.Log("error", strings.TrimSpace(string(line)))
	return len(line), nil
}

func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}
