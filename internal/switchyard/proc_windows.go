//go:build windows

package switchyard

import (
	"os/exec"
	"syscall"
)

const engineName = "spndr-engine.exe"

const createNewProcessGroup = 0x00000200

func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewProcessGroup, HideWindow: true}
}

func killTree(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
