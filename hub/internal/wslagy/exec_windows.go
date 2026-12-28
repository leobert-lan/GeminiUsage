//go:build windows

package wslagy

import (
	"os/exec"
	"syscall"
)

// configureHiddenProcess ensures background wsl.exe invocations from the hidden Windows Hub
// never flash a transient console window on the desktop.
func configureHiddenProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow: true,
	}
}
