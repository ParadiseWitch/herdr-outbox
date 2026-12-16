//go:build !windows

package rex

import "os/exec"

func setExecProcAttr(*exec.Cmd) {}
