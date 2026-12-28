//go:build !windows

package flowcdp

import "os/exec"

func configureHiddenProcess(_ *exec.Cmd) {}

func detectDefaultChromePath() string {
	for _, name := range []string{"google-chrome-stable", "google-chrome", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil && p != "" {
			return p
		}
	}
	return ""
}
