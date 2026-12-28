//go:build !windows

package wslagy

import "os/exec"

func configureHiddenProcess(_ *exec.Cmd) {}
