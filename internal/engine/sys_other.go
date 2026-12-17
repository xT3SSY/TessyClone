//go:build !linux

package engine

import (
	"os"
	"os/exec"
)

func setupChildProcAttr(cmd *exec.Cmd) {}

func killCommandGroup(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func tunePipeBuffer(f *os.File, desiredBytes int) {}
