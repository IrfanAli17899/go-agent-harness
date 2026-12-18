//go:build unix

package tools

import (
	"os/exec"
	"syscall"
)

// setGroup starts the command in its own process group, so killGroup can stop it together
// with everything it started. Killing only bash would leave its children (a server,
// "sleep") running.
func setGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killGroup(cmd *exec.Cmd) error {
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
