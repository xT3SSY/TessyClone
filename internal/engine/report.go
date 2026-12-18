package engine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"tessyclone/internal/disks"
)

const tessyVersion = "TessyClone v2 (Linux UEFI Edition)"

// CloneReportData contiene tutti i dati necessari per generare il report .txt finale.
type CloneReportData struct {
	StartTime      time.Time
	EndTime        time.Time
	Outcome        string // "SUCCESSO", "ERRORE", "ANNULLATO"
	ErrorDetail    string
	BytesCopied    uint64
	AvgSpeedMBs    float64
	Source         disks.DiskInfo
	Targets        []disks.DiskInfo
	TargetStatuses map[string]string
	ConsoleLogs    []string
}

type writableUSBCandidate struct {
	DiskPath string
	PartPath string
	FSType   string
	Label    string
	Size     uint64
	Score    int
}

var reDmesgDiag = regexp.MustCompile(`(?i)(nvme|blk|i/o error|pcie|reset|controller is down|csts=|timeout|aer\b|dmar|disabling device|iommu)`)

func filterDmesgDiagnostics(rawDmesg string) string {
	var matched []string
	for _, line := range strings.Split(rawDmesg, "\n") {
		t := strings.TrimRight(line, "\r")
		if t == "" {
			continue
		}
		if strings.Contains(strings.ToLower(t), "lost async page write") {
			continue
		}
		if reDmesgDiag.MatchString(t) {
			matched = append(matched, t)
		}
	}
	if len(matched) > 160 {
		head := matched[:60]
		tail := matched[len(matched)-100:]
		combined := make([]string, 0, len(head)+1+len(tail))
		combined = append(combined, head...)
		combined = append(combined, "... [righe intermedie omesse per brevita'] ...")
		combined = append(combined, tail...)
		matched = combined
	}
	return strings.Join(matched, "\n")
}

// BuildReportText formatta il contenuto completo del report .txt di fine sessione.
func BuildReportText(data CloneReportData, lsblkOut, dmesgFiltered string) string {
	var b strings.Builder

	elapsed := data.EndTime.Sub(data.StartTime)
	if elapsed < 0 {
		elapsed = 0
	}
	mins := int(elapsed.Minutes())
	secs := int(elapsed.Seconds()) % 60

	cmdlineBytes, err := os.ReadFile("/proc/cmdline")
	cmdline := "(non disponibile)"
	if err == nil {
		if t := strings.TrimSpace(string(cmdlineBytes)); t != "" {
			cmdline = t
		}
	}

	b.WriteString("========================================================================\n")
	b.WriteString("  " + tessyVersion + " - Report Sessione di Clonazione\n")
	b.WriteString("========================================================================\n")
	b.WriteString(fmt.Sprintf("Data/Ora Inizio : %s\n", data.StartTime.Format("2006-01-02 15:04:05")))
	b.WriteString(fmt.Sprintf("Data/Ora Fine   : %s\n", data.EndTime.Format("2006-01-02 15:04:05")))
	b.WriteString(fmt.Sprintf("Versione        : %s\n", tessyVersion))
	b.WriteString(fmt.Sprintf("Parametri Kernel: %s\n", cmdline))
	b.WriteString(fmt.Sprintf("Esito Sessione  : %s\n", data.Outcome))
	if data.ErrorDetail != "" {
		b.WriteString(fmt.Sprintf("Dettaglio Errore: %s\n", data.ErrorDetail))
	}
	gbCopied := float64(data.BytesCopied) / (1024.0 * 1024.0 * 1024.0)
	b.WriteString(fmt.Sprintf("Tempo Totale    : %02d:%02d (%.1f s)\n", mins, secs, elapsed.Seconds()))
	b.WriteString(fmt.Sprintf("Dati Trasferiti : %.2f GB (%d byte)\n", gbCopied, data.BytesCopied))
	b.WriteString(fmt.Sprintf("Velocita' Media : %.1f MB/s\n", data.AvgSpeedMBs))
	b.WriteString("\n")

	b.WriteString("------------------------------------------------------------------------\n")
	b.WriteString("RIEPILOGO DISCHI\n")
	b.WriteString("------------------------------------------------------------------------\n")
	srcPCIe := nonEmpty(data.Source.PCIeAddress, "N/D")
	b.WriteString("SORGENTE (Master):\n")
	b.WriteString(fmt.Sprintf("  Unita'          : %s\n", data.Source.DevicePath))
	b.WriteString(fmt.Sprintf("  Modello         : %s\n", data.Source.Model))
	b.WriteString(fmt.Sprintf("  Indirizzo PCIe  : %s\n", srcPCIe))
	b.WriteString(fmt.Sprintf("  Bus / Tabella   : %s / %s\n", data.Source.BusType, data.Source.TableType))
	b.WriteString(fmt.Sprintf("  Capacita'       : %s (%d byte)\n\n", disks.FormatSize(data.Source.TotalBytes), data.Source.TotalBytes))

	b.WriteString(fmt.Sprintf("DESTINAZIONI (%d):\n", len(data.Targets)))
	for _, t := range data.Targets {
		st := strings.TrimSpace(data.TargetStatuses[t.DevicePath])
		outcome := "ERRORE"
		if data.Outcome == "ANNULLATO" && !strings.Contains(strings.ToUpper(st), "COMPLETATO") {
			outcome = "ANNULLATO"
		} else if strings.Contains(strings.ToUpper(st), "COMPLETATO") {
			outcome = "OK"
		} else if strings.Contains(strings.ToUpper(st), "ERRORE") || strings.Contains(strings.ToUpper(st), "FALLITO") {
			outcome = "ERRORE"
		} else if data.Outcome == "SUCCESSO" {
			outcome = "OK"
		}
		if st == "" {
			st = outcome
		}
		b.WriteString(fmt.Sprintf("  - %s | %s | PCIe: %s | %s | %s | Esito: %s (%s)\n",
			t.DevicePath,
			t.Model,
			nonEmpty(t.PCIeAddress, "N/D"),
			t.BusType,
			disks.FormatSize(t.TotalBytes),
			outcome,
			st,
		))
	}
	b.WriteString("\n")

	b.WriteString("------------------------------------------------------------------------\n")
	b.WriteString("LOG COMPLETO CONSOLE\n")
	b.WriteString("------------------------------------------------------------------------\n")
	if len(data.ConsoleLogs) == 0 {
		b.WriteString("(nessuna riga di log registrata)\n")
	} else {
		for _, line := range data.ConsoleLogs {
			b.WriteString(line)
			if !strings.HasSuffix(line, "\n") {
				b.WriteByte('\n')
			}
		}
	}
	b.WriteString("\n")

	b.WriteString("------------------------------------------------------------------------\n")
	b.WriteString("DIAGNOSTICA DI SISTEMA: lsblk -o NAME,MODEL,SIZE,PTTYPE,FSTYPE,MOUNTPOINT\n")
	b.WriteString("------------------------------------------------------------------------\n")
	if strings.TrimSpace(lsblkOut) == "" {
		b.WriteString("(output lsblk non disponibile)\n")
	} else {
		b.WriteString(strings.TrimRight(lsblkOut, "\r\n"))
		b.WriteByte('\n')
	}
	b.WriteString("\n")

	b.WriteString("------------------------------------------------------------------------\n")
	b.WriteString("DIAGNOSTICA DI SISTEMA: dmesg (nvme|blk|I/O error|pcie|reset)\n")
	b.WriteString("------------------------------------------------------------------------\n")
	if strings.TrimSpace(dmesgFiltered) == "" {
		b.WriteString("(nessun evento corrispondente in dmesg)\n")
	} else {
		b.WriteString(strings.TrimRight(dmesgFiltered, "\r\n"))
		b.WriteByte('\n')
	}
	b.WriteString("========================================================================\n")

	return b.String()
}

func collectSystemDiagnostics() (lsblkOut, dmesgFiltered string) {
	if out, err := disks.RunCommandWithTimeout(disks.DefaultScanCmdTimeout, true, "lsblk", "-o", "NAME,MODEL,SIZE,PTTYPE,FSTYPE,MOUNTPOINT"); err == nil {
		lsblkOut = string(out)
	} else {
		lsblkOut = fmt.Sprintf("errore lsblk: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	if out, err := disks.RunCommandWithTimeout(disks.DefaultScanCmdTimeout, true, "dmesg"); err == nil {
		dmesgFiltered = filterDmesgDiagnostics(string(out))
	} else {
		dmesgFiltered = fmt.Sprintf("errore dmesg: %v", err)
	}
	return lsblkOut, dmesgFiltered
}

func findWritableUSBPartitions(excludedDevs map[string]bool) (candidates []writableUSBCandidate, sawReadOnlyISO bool) {
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return nil, false
	}

	mountsRaw, _ := os.ReadFile("/proc/mounts")
	mountsStr := string(mountsRaw)

	for _, e := range entries {
		diskName := e.Name()
		if !strings.HasPrefix(diskName, "sd") && !strings.HasPrefix(diskName, "nvme") {
			continue
		}
		// Escludi partizioni di primo livello o partizioni numerate
		if strings.HasPrefix(diskName, "sd") {
			last := diskName[len(diskName)-1]
			if last >= '0' && last <= '9' {
				continue
			}
		} else if strings.Contains(diskName, "p") {
			continue
		}

		diskDev := "/dev/" + diskName
		if excludedDevs[diskDev] {
			continue
		}

		sysDir := filepath.Join("/sys/block", diskName)
		resolved, _ := filepath.EvalSymlinks(filepath.Join(sysDir, "device"))
		isUSB := strings.Contains(strings.ToLower(resolved), "/usb")
		remBytes, _ := os.ReadFile(filepath.Join(sysDir, "removable"))
		isRemovable := strings.TrimSpace(string(remBytes)) == "1"

		if !isUSB && !isRemovable {
			continue
		}

		diskBlkid, _ := disks.RunCommandWithTimeout(disks.DefaultScanCmdTimeout, true, "blkid", diskDev)
		diskSig := strings.ToUpper(string(diskBlkid))
		diskHasBootSig := strings.Contains(diskSig, "TESSYCLONE") ||
			strings.Contains(diskSig, "TESSY_EFI") ||
			strings.Contains(diskSig, "VENTOY") ||
			strings.Contains(diskSig, "VTOYEFI")
		if strings.Contains(diskSig, "ISO9660") {
			sawReadOnlyISO = true
		}

		isMountedBoot := strings.Contains(mountsStr, diskDev)

		// Enumera partizioni del dispositivo USB
		var partNames []string
		if subEntries, err := os.ReadDir(sysDir); err == nil {
			for _, sub := range subEntries {
				pName := sub.Name()
				if strings.HasPrefix(pName, diskName) && pName != diskName {
					if _, err := os.Stat(filepath.Join(sysDir, pName, "partition")); err == nil {
						partNames = append(partNames, pName)
					}
				}
			}
		}

		// Controlla anche il disco intero se privo di partizioni (superfloppy FAT32)
		nodesToInspect := make([]string, 0, len(partNames)+1)
		for _, pn := range partNames {
			nodesToInspect = append(nodesToInspect, pn)
		}
		if len(partNames) == 0 {
			nodesToInspect = append(nodesToInspect, diskName)
		}

		// Verifica se una qualsiasi partizione porta l'etichetta della ISO / Ventoy
		diskMatchesBoot := diskHasBootSig || isMountedBoot
		type partProbe struct {
			dev    string
			fsType string
			label  string
			size   uint64
		}
		var probed []partProbe
		for _, node := range nodesToInspect {
			nodeDev := "/dev/" + node
			out, err := disks.RunCommandWithTimeout(disks.DefaultScanCmdTimeout, false, "blkid", "-o", "export", nodeDev)
			if err != nil {
				continue
			}
			var fsType, label string
			for _, ln := range strings.Split(string(out), "\n") {
				if strings.HasPrefix(ln, "TYPE=") {
					fsType = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(ln, "TYPE=")))
				} else if strings.HasPrefix(ln, "LABEL=") {
					label = strings.TrimSpace(strings.TrimPrefix(ln, "LABEL="))
				}
			}
			upLbl := strings.ToUpper(label)
			if strings.Contains(upLbl, "TESSYCLONE") || strings.Contains(upLbl, "TESSY_EFI") ||
				strings.Contains(upLbl, "VENTOY") || strings.Contains(upLbl, "VTOYEFI") {
				diskMatchesBoot = true
			}
			if fsType == "iso9660" || fsType == "udf" || fsType == "squashfs" {
				sawReadOnlyISO = true
				continue
			}
			if fsType != "vfat" && fsType != "exfat" && fsType != "ntfs" {
				continue
			}

			var sizeBytes uint64
			sizePath := filepath.Join(sysDir, "size")
			if node != diskName {
				sizePath = filepath.Join(sysDir, node, "size")
			}
			if sb, err := os.ReadFile(sizePath); err == nil {
				if secs, err := strconv.ParseUint(strings.TrimSpace(string(sb)), 10, 64); err == nil {
					sizeBytes = secs * 512
				}
			}
			probed = append(probed, partProbe{dev: nodeDev, fsType: fsType, label: label, size: sizeBytes})
		}

		for _, pp := range probed {
			upLbl := strings.ToUpper(pp.label)
			// Salta le piccole partizioni ESP di boot EFI (es. efiboot 4 MB o VTOYEFI 32 MB) se troppo piccole o marcate EFI stub
			if (upLbl == "TESSY_EFI" || upLbl == "VTOYEFI") && pp.size <= 64*1024*1024 {
				continue
			}
			if pp.size > 0 && pp.size <= 8*1024*1024 {
				continue
			}

			score := 10
			if isUSB {
				score += 20
			}
			if diskMatchesBoot {
				score += 100
			}
			if strings.Contains(upLbl, "TESSYCLONE") || strings.Contains(upLbl, "VENTOY") {
				score += 50
			}
			if pp.fsType == "vfat" || pp.fsType == "exfat" {
				score += 5
			}

			candidates = append(candidates, writableUSBCandidate{
				DiskPath: diskDev,
				PartPath: pp.dev,
				FSType:   pp.fsType,
				Label:    pp.label,
				Size:     pp.size,
				Score:    score,
			})
		}
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		return candidates[i].Size > candidates[j].Size
	})

	return candidates, sawReadOnlyISO
}

func findExistingMount(devPath string) (mountPoint string, readOnly bool) {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && fields[0] == devPath {
			opts := strings.Split(fields[3], ",")
			ro := false
			for _, o := range opts {
				if o == "ro" {
					ro = true
					break
				}
			}
			return fields[1], ro
		}
	}
	return "", false
}

// reportFileName è il nome fisso del report: ogni nuova clonazione sostituisce il precedente,
// così sulla chiavetta resta sempre un solo report, quello dell'ultima sessione.
const reportFileName = "TessyClone_Report.txt"

// isOldReportFile riconosce i report delle versioni precedenti (Report_<data>.txt) da eliminare.
func isOldReportFile(name string) bool {
	low := strings.ToLower(name)
	return strings.HasPrefix(low, "report_") && strings.HasSuffix(low, ".txt")
}

// writeReportFile scrive il report in modo atomico (file temporaneo + rinomina) sostituendo
// quello esistente, e rimuove eventuali vecchi report con data nel nome.
func writeReportFile(dir, fileName string, content []byte) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	fullPath := filepath.Join(dir, fileName)
	tmpPath := fullPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	_ = f.Sync()
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, fullPath); err != nil {
		// Alcuni filesystem non sostituiscono un file esistente con rename: rimuove e riprova.
		_ = os.Remove(fullPath)
		if err2 := os.Rename(tmpPath, fullPath); err2 != nil {
			_ = os.Remove(tmpPath)
			return err2
		}
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && e.Name() != fileName && isOldReportFile(e.Name()) {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	return nil
}

func writeReportToMount(mountDir, fileName string, content []byte) error {
	if err := writeReportFile(filepath.Join(mountDir, "TessyClone_Reports"), fileName, content); err != nil {
		return err
	}
	SyncDisks()
	return nil
}

func tryWriteToUSBPartition(cand writableUSBCandidate, fileName string, content []byte) error {
	if existingMnt, ro := findExistingMount(cand.PartPath); existingMnt != "" {
		if ro {
			return fmt.Errorf("%s montata in sola lettura su %s", cand.PartPath, existingMnt)
		}
		return writeReportToMount(existingMnt, fileName, content)
	}

	mntDir := "/mnt/usb_logs"
	if err := os.MkdirAll(mntDir, 0755); err != nil {
		return err
	}
	_ = exec.Command("umount", mntDir).Run()

	var mountCmd *exec.Cmd
	if cand.FSType == "ntfs" {
		mountCmd = exec.Command("ntfs-3g", "-o", "rw", cand.PartPath, mntDir)
	} else {
		mountCmd = exec.Command("mount", "-t", cand.FSType, "-o", "rw", cand.PartPath, mntDir)
	}
	if out, err := mountCmd.CombinedOutput(); err != nil {
		// Tentativo generico senza -t esplicito
		if out2, err2 := exec.Command("mount", "-o", "rw", cand.PartPath, mntDir).CombinedOutput(); err2 != nil {
			return fmt.Errorf("mount %s (%s) fallito: %v (%s / %s)",
				cand.PartPath, cand.FSType, err2, strings.TrimSpace(string(out)), strings.TrimSpace(string(out2)))
		}
	}

	writeErr := writeReportToMount(mntDir, fileName, content)
	if uerr := exec.Command("umount", mntDir).Run(); uerr != nil {
		time.Sleep(250 * time.Millisecond)
		_ = exec.Command("umount", "-l", mntDir).Run()
	}
	return writeErr
}

// GenerateAndSaveReport costruisce il report .txt della sessione e tenta di salvarlo sulla chiavetta USB di avvio
// (cartella TessyClone_Reports), ripiegando su /tmp con un avviso in console se la partizione di boot è in sola lettura.
func GenerateAndSaveReport(data CloneReportData, logFn func(string)) {
	fileName := reportFileName
	lsblkOut, dmesgOut := collectSystemDiagnostics()
	reportText := BuildReportText(data, lsblkOut, dmesgOut)
	reportBytes := []byte(reportText)

	excluded := make(map[string]bool, 1+len(data.Targets))
	if data.Source.DevicePath != "" {
		excluded[data.Source.DevicePath] = true
	}
	for _, t := range data.Targets {
		excluded[t.DevicePath] = true
	}

	candidates, sawReadOnlyISO := findWritableUSBPartitions(excluded)
	var lastUSBerr error
	for _, cand := range candidates {
		if err := tryWriteToUSBPartition(cand, fileName, reportBytes); err == nil {
			logFn(fmt.Sprintf("[OK] Report salvato su USB: TessyClone_Reports/%s", fileName))
			return
		} else {
			lastUSBerr = err
		}
	}

	// Fallback in /tmp con avviso giallo in console
	tmpPath := filepath.Join("/tmp", fileName)
	if err := writeReportFile("/tmp", fileName, reportBytes); err != nil {
		logFn(fmt.Sprintf("[ERRORE] Impossibile salvare il report in %s: %v", tmpPath, err))
		return
	}

	if sawReadOnlyISO || len(candidates) == 0 {
		logFn(fmt.Sprintf("[AVVISO] Partizione USB di avvio in sola lettura o non rilevata (es. modalita' DD/ISO9660): report salvato in %s", tmpPath))
	} else if lastUSBerr != nil {
		logFn(fmt.Sprintf("[AVVISO] Scrittura report su USB fallita (%v): report salvato in %s", lastUSBerr, tmpPath))
	} else {
		logFn(fmt.Sprintf("[AVVISO] Report salvato in %s", tmpPath))
	}
}
