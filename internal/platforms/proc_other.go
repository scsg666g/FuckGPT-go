//go:build !windows

package platforms

import "os/exec"

func configureHiddenProcess(cmd *exec.Cmd) {}
