package engine

import (
	"fmt"
	"os/exec"
	"strings"

	"tessyclone/internal/disks"
)

// WipeDisks esegue la pulizia profonda (unmount + blkdiscard + wipefs -a + sgdisk --zap-all) sui dischi selezionati.
func WipeDisks(targets []disks.DiskInfo, logFn func(string)) error {
	for _, d := range targets {
		logFn(fmt.Sprintf("Pulizia in corso su %s (%s)...", d.DevicePath, d.Model))

		UnmountDiskPartitions(d.DevicePath)

		// 1. blkdiscard preventivo (TRIM/Deallocate su SSD NVMe/SATA)
		out, err := exec.Command("blkdiscard", "-f", d.DevicePath).CombinedOutput()
		if err == nil {
			logFn(fmt.Sprintf("[OK] blkdiscard (TRIM completo) completato su %s.", d.DevicePath))
		} else {
			logFn(fmt.Sprintf("[INFO] blkdiscard non supportato su %s (%s), proseguo con wipefs/sgdisk.",
				d.DevicePath, strings.TrimSpace(string(out))))
		}

		// 2. wipefs -a sulle partizioni e sul disco intero
		for _, p := range d.Partitions {
			_, _ = exec.Command("wipefs", "-a", "-f", p.DevicePath).CombinedOutput()
		}
		if out, err := exec.Command("wipefs", "-a", "-f", d.DevicePath).CombinedOutput(); err != nil {
			logFn(fmt.Sprintf("[AVVISO] wipefs su %s: %s", d.DevicePath, strings.TrimSpace(string(out))))
		}

		// 3. Azzera tabelle GPT e MBR di backup
		if out, err := exec.Command("sgdisk", "--zap-all", d.DevicePath).CombinedOutput(); err != nil {
			// In caso di vecchia tabella corrotta riprova con secondo zap-all
			if out2, err2 := exec.Command("sgdisk", "--zap-all", d.DevicePath).CombinedOutput(); err2 != nil {
				return fmt.Errorf("sgdisk --zap-all fallito su %s: %v (%s)", d.DevicePath, err2, strings.TrimSpace(string(out2)))
			}
			_ = out
		}

		_, _ = exec.Command("partx", "-u", d.DevicePath).CombinedOutput()
		logFn(fmt.Sprintf("[OK] Disco %s pulito con successo (pronto per clonazione).", d.DevicePath))
	}
	return nil
}
