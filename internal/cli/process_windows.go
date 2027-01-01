package cli

import (
	"os"
	"os/exec"
	"syscall"
)

const (
	detachedProcess = 0x00000008
	queryLimited    = 0x1000
	stillActive     = 259
)

func detach(child *exec.Cmd) {
	child.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: detachedProcess | syscall.CREATE_NEW_PROCESS_GROUP}
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := syscall.OpenProcess(queryLimited, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(handle)
	var code uint32
	return syscall.GetExitCodeProcess(handle, &code) == nil && code == stillActive
}

func terminate(pid int) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	if err := process.Kill(); err != nil && !finished(err) {
		return err
	}
	return nil
}

func kill(pid int) { _ = terminate(pid) }
