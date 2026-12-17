//go:build linux

package engine

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

const (
	fSetPipeSz      = 1031
	pipeMaxSizePath = "/proc/sys/fs/pipe-max-size"
)

func setupChildProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Pdeathsig: syscall.SIGKILL,
		Setpgid:   true,
	}
}

func killCommandGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

func tunePipeBuffer(f *os.File, desiredBytes int) {
	if f == nil || desiredBytes <= 0 {
		return
	}
	maxSz := desiredBytes
	if data, err := os.ReadFile(pipeMaxSizePath); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && v > 0 && v < maxSz {
			// Il default del kernel è 1 MiB: senza alzarlo le pipe resterebbero a 1 MiB invece dei 16 MiB voluti.
			if os.WriteFile(pipeMaxSizePath, []byte(strconv.Itoa(desiredBytes)), 0644) != nil {
				maxSz = v
			}
		}
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), uintptr(fSetPipeSz), uintptr(maxSz)); errno != 0 && maxSz > 1024*1024 {
		// Fallback: almeno 1 MiB se la dimensione richiesta viene rifiutata (es. limite per-utente).
		_, _, _ = syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), uintptr(fSetPipeSz), uintptr(1024*1024))
	}
}
