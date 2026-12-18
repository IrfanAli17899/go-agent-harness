//go:build !unix

package tools

import "os/exec"

// Without process groups only the shell itself is stopped; its children may keep running.

func setGroup(*exec.Cmd) {}

func killGroup(cmd *exec.Cmd) error { return cmd.Process.Kill() }

func killGroupOnCancel(*exec.Cmd) {}
