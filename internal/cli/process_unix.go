//go:build !windows

package cli

import (
	"errors"
	"os/exec"
	"syscall"
)

func detach(child *exec.Cmd) { child.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func terminate(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !finished(err) {
		return err
	}
	return nil
}

func kill(pid int) { _ = syscall.Kill(pid, syscall.SIGKILL) }
