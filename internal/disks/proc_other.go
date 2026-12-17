//go:build !linux

package disks

import "os/exec"

func setupDiskCmdProcAttr(cmd *exec.Cmd) {}

func killDiskCmdGroup(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
