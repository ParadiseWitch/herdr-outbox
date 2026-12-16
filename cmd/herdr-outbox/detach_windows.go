package main

import (
	"errors"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func startDetached(newCmd func() *exec.Cmd) error {
	// The service must leave the terminal's job as well as its console. Rex
	// closes the job when the hosting block exits.
	cmd := newCmd()
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_BREAKAWAY_FROM_JOB}
	if err := cmd.Start(); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return err
	}
	// Some enclosing jobs forbid breakaway. A fresh command can still use the
	// normal detached launch when the enclosing job does not kill its children.
	cmd = newCmd()
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS}
	return cmd.Start()
}
