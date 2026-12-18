//go:build !unix

package proc

import "os/exec"

// Without process groups only the command itself is stopped; its children may keep running.

func SetGroup(*exec.Cmd) {}

func KillGroup(cmd *exec.Cmd) error { return cmd.Process.Kill() }
