//go:build linux

package engine

import (
	"os/exec"
	"syscall"
)

// SyncDisks forza il flush di tutte le cache su disco nel kernel Linux.
func SyncDisks() {
	syscall.Sync()
}

// PowerOffSystem arresta in modo sicuro il PC sincronizzando prima tutti i buffer su disco.
func PowerOffSystem() error {
	syscall.Sync()
	if err := syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF); err == nil {
		return nil
	}
	return exec.Command("/sbin/poweroff", "-f").Run()
}

// RebootSystem riavvia in modo sicuro il sistema.
func RebootSystem() error {
	syscall.Sync()
	if err := syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART); err == nil {
		return nil
	}
	return exec.Command("/sbin/reboot", "-f").Run()
}
