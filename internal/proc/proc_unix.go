//go:build unix

package proc

import (
	"os/exec"
	"syscall"
)

// SetGroup makes the command start in its own process group, so KillGroup stops it
// together with everything it started. Killing only the parent would leave its children
// (a server, "sleep") running.
func SetGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// KillGroup kills a started command's whole process group.
func KillGroup(cmd *exec.Cmd) error {
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
