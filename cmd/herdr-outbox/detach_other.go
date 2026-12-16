//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

func startDetached(newCmd func() *exec.Cmd) error {
	cmd := newCmd()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
	return cmd.Start()
}
