package disks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultScanCmdTimeout limita ogni comando esterno (lsblk, blkid, sgdisk, ntfsresize, dumpe2fs)
// a 10 secondi per evitare blocchi infiniti su SSD o adattatori PCIe difettosi.
const DefaultScanCmdTimeout = 10 * time.Second

// RunCommandWithTimeout esegue un comando esterno con timeout massimo garantito,
// terminando l'intero gruppo di processi se il comando non risponde entro timeout.
func RunCommandWithTimeout(timeout time.Duration, combined bool, name string, args ...string) ([]byte, error) {
	if timeout <= 0 {
		timeout = DefaultScanCmdTimeout
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}

	cmd := exec.Command(name, args...)
	setupDiskCmdProcAttr(cmd)
	cmd.Stdout = pw
	if combined {
		cmd.Stderr = pw
	} else {
		cmd.Stderr = io.Discard
	}

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return nil, err
	}
	_ = pw.Close()

	type readRes struct {
		data []byte
		err  error
	}
	readCh := make(chan readRes, 1)
	go func() {
		data, rerr := io.ReadAll(pr)
		_ = pr.Close()
		readCh <- readRes{data: data, err: rerr}
	}()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case werr := <-waitCh:
		select {
		case rr := <-readCh:
			return rr.data, werr
		case <-time.After(300 * time.Millisecond):
			_ = pr.Close()
			return nil, werr
		}
	case <-timer.C:
		killDiskCmdGroup(cmd)
		select {
		case <-waitCh:
			select {
			case <-readCh:
			case <-time.After(100 * time.Millisecond):
				_ = pr.Close()
			}
		case <-time.After(200 * time.Millisecond):
			_ = pr.Close()
			go func() {
				<-waitCh
				select {
				case <-readCh:
				case <-time.After(1 * time.Second):
				}
			}()
		}
		return nil, fmt.Errorf("comando %s %v scaduto dopo %v: %w", name, args, timeout, context.DeadlineExceeded)
	}
}

// PartitionInfo descrive una singola partizione su un disco fisico.
type PartitionInfo struct {
	Number      int    `json:"number"`
	DevicePath  string `json:"device_path"`
	StartSector uint64 `json:"start_sector"`
	EndSector   uint64 `json:"end_sector"`
	SectorCount uint64 `json:"sector_count"`
	TypeGUID    string `json:"type_guid"`
	UniqueGUID  string `json:"unique_guid"`
	AttrFlags   string `json:"attr_flags"`
	Name        string `json:"name"`
	Filesystem  string `json:"filesystem"`
	Label       string `json:"label"`
	SizeBytes   uint64 `json:"size_bytes"`
	UsedBytes   uint64 `json:"used_bytes"`
	MbrActive   bool   `json:"mbr_active"`
}

// DiskInfo descrive un disco fisico rilevato dal kernel Linux.
type DiskInfo struct {
	Name          string          `json:"name"`
	DevicePath    string          `json:"device_path"`
	Model         string          `json:"model"`
	BusType       string          `json:"bus_type"`
	PCIeAddress   string          `json:"pcie_address"`
	PCIeLinkWidth int             `json:"pcie_link_width,omitempty"`
	TableType     string          `json:"table_type"` // "GPT", "MBR", "RAW"
	DiskGUID      string          `json:"disk_guid"`
	SectorSize    uint64          `json:"sector_size"`
	TotalSectors  uint64          `json:"total_sectors"`
	TotalBytes    uint64          `json:"total_bytes"`
	UsedBytes     uint64          `json:"used_bytes"`
	HasUsage      bool            `json:"has_usage"`
	Partitions    []PartitionInfo `json:"partitions"`
	PartSummary   string          `json:"part_summary"`
}

const (
	GptEfiTypeGUID  = "C12A7328-F81F-11D2-BA4B-00A0C93EC93B"
	GptMsrTypeGUID  = "E3C9E316-0B5C-4DB8-817D-F92DF00215AE"
	GptDataTypeGUID = "EBD0A0A2-B9E5-4433-87C0-68B6B72699C7"
	GptWinReGUID    = "DE94BBA4-06D1-4D40-A16A-BFD50179D6AC"
)

// FormatSize formatta una dimensione in byte in formato leggibile (GB / TB).
func FormatSize(bytes uint64) string {
	if bytes == 0 {
		return "0 GB"
	}
	gb := float64(bytes) / (1024.0 * 1024.0 * 1024.0)
	if gb >= 1000.0 {
		tb := gb / 1024.0
		if tb == float64(int(tb)) {
			return fmt.Sprintf("%.0f TB", tb)
		}
		return fmt.Sprintf("%.1f TB", tb)
	}
	if gb < 1.0 {
		mb := float64(bytes) / (1024.0 * 1024.0)
		return fmt.Sprintf("%.0f MB", mb)
	}
	return fmt.Sprintf("%.0f GB", gb)
}

func (d DiskInfo) DisplayLabel() string {
	if d.PCIeAddress != "" {
		return fmt.Sprintf("[%s] %s (%s — %s — %s — %s)", d.DevicePath, d.Model, FormatSize(d.TotalBytes), d.TableType, d.BusType, d.PCIeAddress)
	}
	return fmt.Sprintf("[%s] %s (%s — %s — %s)", d.DevicePath, d.Model, FormatSize(d.TotalBytes), d.TableType, d.BusType)
}

func (d DiskInfo) FillRatio() float64 {
	if d.TotalBytes == 0 || !d.HasUsage || d.UsedBytes == 0 {
		return 0.0
	}
	r := float64(d.UsedBytes) / float64(d.TotalBytes)
	if r < 0 {
		return 0
	}
	if r > 1 {
		return 1
	}
	return r
}

// ScanDisks enumera tutti i dischi fisici NVMe / SATA / USB / VirtIO collegati.
func ScanDisks() ([]DiskInfo, error) {
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return nil, fmt.Errorf("impossibile leggere /sys/block: %w", err)
	}

	mountsData, _ := os.ReadFile("/proc/mounts")
	mountedStr := string(mountsData)

	var result []DiskInfo

	for _, entry := range entries {
		name := entry.Name()
		if !isPhysicalDiskName(name) {
			continue
		}

		sysDir := filepath.Join("/sys/block", name)
		devPath := "/dev/" + name

		sectors, _ := readUint64File(filepath.Join(sysDir, "size"))
		if sectors == 0 {
			continue
		}
		sectorSize, err := readUint64File(filepath.Join(sysDir, "queue", "logical_block_size"))
		if err != nil || sectorSize == 0 {
			sectorSize = 512
		}
		totalBytes := sectors * 512 // In Linux /sys/block/*/size è sempre espresso in blocchi da 512 byte

		bus := detectBusType(name, sysDir)
		removable, _ := readTrimmedFile(filepath.Join(sysDir, "removable"))

		// Escludi la chiavetta USB di avvio TessyClone o piccoli dispositivi USB rimovibili (< 16 GB)
		if isLiveBootDevice(devPath, bus, removable == "1", totalBytes, mountedStr) {
			continue
		}

		model := readDiskModel(sysDir, name)
		pcieAddr := readPCIeAddress(sysDir)
		pcieWidth := readPCIeLinkWidth(sysDir, pcieAddr)
		tableType := detectPartitionTable(devPath)

		disk := DiskInfo{
			Name:          name,
			DevicePath:    devPath,
			Model:         model,
			BusType:       bus,
			PCIeAddress:   pcieAddr,
			PCIeLinkWidth: pcieWidth,
			TableType:     tableType,
			SectorSize:    sectorSize,
			TotalSectors:  totalBytes / sectorSize,
			TotalBytes:    totalBytes,
		}

		populatePartitions(&disk)
		result = append(result, disk)
	}

	sortDisksByPCIe(result)

	return result, nil
}

func isPhysicalDiskName(name string) bool {
	if strings.HasPrefix(name, "nvme") {
		// Include nvme0n1, esclude partizioni nvme0n1p1
		return !strings.Contains(name, "p")
	}
	if strings.HasPrefix(name, "sd") || strings.HasPrefix(name, "vd") {
		// Esclude eventuali partizioni numerate
		last := name[len(name)-1]
		return last < '0' || last > '9'
	}
	return false
}

var rePCIeBDF = regexp.MustCompile(`^[0-9a-fA-F]{4,8}:[0-9a-fA-F]{2}:[0-9a-fA-F]{2}\.[0-9a-fA-F]$`)

func readPCIeAddress(sysDir string) string {
	for _, cand := range []string{
		filepath.Join(sysDir, "device", "address"),
		filepath.Join(sysDir, "device", "device", "address"),
	} {
		if addr, err := readTrimmedFile(cand); err == nil && rePCIeBDF.MatchString(addr) {
			return strings.ToLower(addr)
		}
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(sysDir, "device"))
	if err == nil {
		parts := strings.Split(filepath.ToSlash(resolved), "/")
		for i := len(parts) - 1; i >= 0; i-- {
			if rePCIeBDF.MatchString(parts[i]) {
				return strings.ToLower(parts[i])
			}
		}
	}
	return ""
}

func parsePCIeLinkWidth(raw string) int {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.ToLower(s), "x")
	if s == "" {
		return 0
	}
	v, err := strconv.Atoi(s)
	if err != nil || v <= 0 || v >= 255 {
		return 0
	}
	return v
}

func readPCIeLinkWidthFromDir(dir string) int {
	for _, fname := range []string{"current_link_width", "max_link_width"} {
		if raw, err := readTrimmedFile(filepath.Join(dir, fname)); err == nil {
			if w := parsePCIeLinkWidth(raw); w > 0 {
				return w
			}
		}
	}
	return 0
}

// readPCIeLinkWidth legge la larghezza minima (x1, x2, x4...) del link PCIe
// lungo il percorso sysfs del dispositivo e dei bridge a monte, così un SSD
// collegato su adattatore/slot PCIe x1 viene riconosciuto come x1.
func readPCIeLinkWidth(sysDir, pcieAddr string) int {
	minWidth := 0
	consider := func(w int) {
		if w > 0 && (minWidth == 0 || w < minWidth) {
			minWidth = w
		}
	}

	if pcieAddr != "" {
		consider(readPCIeLinkWidthFromDir(filepath.Join("/sys/bus/pci/devices", pcieAddr)))
	}

	resolved, err := filepath.EvalSymlinks(filepath.Join(sysDir, "device"))
	if err == nil {
		cur := resolved
		for cur != "" && cur != "/" && cur != "." {
			base := filepath.Base(cur)
			if rePCIeBDF.MatchString(base) || base == "device" || strings.HasPrefix(base, "nvme") {
				consider(readPCIeLinkWidthFromDir(cur))
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}

	return minWidth
}

type pcieTuple struct {
	valid  bool
	domain uint64
	bus    uint64
	dev    uint64
	fn     uint64
}

func parsePCIeTuple(addr string) pcieTuple {
	if !rePCIeBDF.MatchString(addr) {
		return pcieTuple{}
	}
	colon1 := strings.IndexByte(addr, ':')
	colon2 := strings.LastIndexByte(addr, ':')
	dot := strings.LastIndexByte(addr, '.')
	if colon1 <= 0 || colon2 <= colon1 || dot <= colon2 {
		return pcieTuple{}
	}
	dom, e1 := strconv.ParseUint(addr[:colon1], 16, 64)
	bus, e2 := strconv.ParseUint(addr[colon1+1:colon2], 16, 64)
	dev, e3 := strconv.ParseUint(addr[colon2+1:dot], 16, 64)
	fn, e4 := strconv.ParseUint(addr[dot+1:], 16, 64)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
		return pcieTuple{}
	}
	return pcieTuple{valid: true, domain: dom, bus: bus, dev: dev, fn: fn}
}

func diskBusRank(bus string) int {
	switch bus {
	case "NVMe":
		return 0
	case "USB":
		return 2
	default:
		return 1
	}
}

func sortDisksByPCIe(list []DiskInfo) {
	sort.SliceStable(list, func(i, j int) bool {
		ri := diskBusRank(list[i].BusType)
		rj := diskBusRank(list[j].BusType)
		if ri != rj {
			return ri < rj
		}
		pi := parsePCIeTuple(list[i].PCIeAddress)
		pj := parsePCIeTuple(list[j].PCIeAddress)
		if pi.valid != pj.valid {
			return pi.valid
		}
		if pi.valid && pj.valid {
			if pi.domain != pj.domain {
				return pi.domain < pj.domain
			}
			if pi.bus != pj.bus {
				return pi.bus < pj.bus
			}
			if pi.dev != pj.dev {
				return pi.dev < pj.dev
			}
			if pi.fn != pj.fn {
				return pi.fn < pj.fn
			}
		}
		return list[i].DevicePath < list[j].DevicePath
	})
}

func isBootSignatureText(s string) bool {
	up := strings.ToUpper(s)
	return strings.Contains(up, "TESSYCLONE") ||
		strings.Contains(up, "TESSY_EFI") ||
		strings.Contains(up, "VENTOY") ||
		strings.Contains(up, "VTOYEFI") ||
		strings.Contains(up, "ALPINE")
}

func isLiveBootDevice(devPath, bus string, removable bool, totalBytes uint64, mounts string) bool {
	if strings.Contains(mounts, devPath) {
		return true
	}
	if bus == "USB" {
		if removable && totalBytes < 16*1024*1024*1024 {
			return true
		}
		if totalBytes < 16*1024*1024*1024 {
			return true
		}
		if out, err := RunCommandWithTimeout(DefaultScanCmdTimeout, true, "blkid", devPath); err == nil && isBootSignatureText(string(out)) {
			return true
		}
		if matches, err := filepath.Glob(devPath + "*"); err == nil {
			for _, m := range matches {
				if out, err := RunCommandWithTimeout(DefaultScanCmdTimeout, true, "blkid", m); err == nil && isBootSignatureText(string(out)) {
					return true
				}
			}
		}
	}
	return false
}

func detectBusType(name, sysDir string) string {
	if strings.HasPrefix(name, "nvme") {
		return "NVMe"
	}
	if strings.HasPrefix(name, "vd") {
		return "VirtIO"
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(sysDir, "device"))
	if err == nil {
		low := strings.ToLower(resolved)
		if strings.Contains(low, "/usb") {
			return "USB"
		}
		if strings.Contains(low, "/ata") {
			return "SATA/AHCI"
		}
		if strings.Contains(low, "/vmd") {
			return "VMD"
		}
	}
	return "SATA/SCSI"
}

func readDiskModel(sysDir, fallbackName string) string {
	vendor, _ := readTrimmedFile(filepath.Join(sysDir, "device", "vendor"))
	model, _ := readTrimmedFile(filepath.Join(sysDir, "device", "model"))
	if strings.EqualFold(vendor, "ATA") {
		vendor = ""
	}
	full := strings.TrimSpace(strings.TrimSpace(vendor) + " " + strings.TrimSpace(model))
	if full == "" {
		return "Unità " + fallbackName
	}
	return full
}

func detectPartitionTable(devPath string) string {
	out, err := RunCommandWithTimeout(DefaultScanCmdTimeout, false, "blkid", "-p", "-s", "PTTYPE", "-o", "value", devPath)
	if err != nil {
		return "RAW"
	}
	pt := strings.ToLower(strings.TrimSpace(string(out)))
	switch pt {
	case "gpt":
		return "GPT"
	case "dos", "mbr":
		return "MBR"
	default:
		return "RAW"
	}
}

var reSgdiskDiskGUID = regexp.MustCompile(`Disk identifier \(GUID\):\s*([0-9A-Fa-f-]+)`)
var reSgdiskTypeGUID = regexp.MustCompile(`Partition GUID code:\s*([0-9A-Fa-f-]+)`)
var reSgdiskUniqueGUID = regexp.MustCompile(`Partition unique GUID:\s*([0-9A-Fa-f-]+)`)
var reSgdiskFirstSec = regexp.MustCompile(`First sector:\s*(\d+)`)
var reSgdiskLastSec = regexp.MustCompile(`Last sector:\s*(\d+)`)
var reSgdiskAttr = regexp.MustCompile(`Attribute flags:\s*([0-9A-Fa-f]+)`)
var reSgdiskName = regexp.MustCompile(`Partition name:\s*'([^']*)'`)
var reNtfsResizeUsed = regexp.MustCompile(`Space in use\s*:\s*(\d+)\s*MB`)
var reDumpe2fsBlockCount = regexp.MustCompile(`(?m)^Block count:\s*(\d+)`)
var reDumpe2fsFreeBlocks = regexp.MustCompile(`(?m)^Free blocks:\s*(\d+)`)
var reDumpe2fsBlockSize = regexp.MustCompile(`(?m)^Block size:\s*(\d+)`)

// IsExtFilesystem reports whether fs is an ext2, ext3, or ext4 filesystem.
func IsExtFilesystem(fs string) bool {
	switch strings.ToLower(strings.TrimSpace(fs)) {
	case "ext2", "ext3", "ext4":
		return true
	default:
		return false
	}
}

func parseDumpe2fsUsedBytes(output string, maxBytes uint64) uint64 {
	mCnt := reDumpe2fsBlockCount.FindStringSubmatch(output)
	mFree := reDumpe2fsFreeBlocks.FindStringSubmatch(output)
	mSz := reDumpe2fsBlockSize.FindStringSubmatch(output)
	if len(mCnt) != 2 || len(mFree) != 2 || len(mSz) != 2 {
		return 0
	}
	cnt, err1 := strconv.ParseUint(mCnt[1], 10, 64)
	free, err2 := strconv.ParseUint(mFree[1], 10, 64)
	blkSz, err3 := strconv.ParseUint(mSz[1], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || cnt <= free || blkSz == 0 {
		return 0
	}
	used := (cnt - free) * blkSz
	if maxBytes > 0 && used > maxBytes {
		return maxBytes
	}
	return used
}

func populatePartitions(disk *DiskInfo) {
	if disk.TableType == "RAW" {
		disk.PartSummary = "Non partizionato (RAW)"
		return
	}

	if disk.TableType == "GPT" {
		out, err := RunCommandWithTimeout(DefaultScanCmdTimeout, true, "sgdisk", "-p", disk.DevicePath)
		if err == nil {
			if m := reSgdiskDiskGUID.FindStringSubmatch(string(out)); len(m) == 2 {
				disk.DiskGUID = strings.ToUpper(m[1])
			}
		} else if errors.Is(err, context.DeadlineExceeded) {
			disk.PartSummary = "Timeout lettura GPT (>10s)"
			return
		}
	}

	sysDir := filepath.Join("/sys/block", disk.Name)
	entries, err := os.ReadDir(sysDir)
	if err != nil {
		return
	}

	var parts []PartitionInfo
	var usedTotal uint64
	hasFsUsage := false

	for _, e := range entries {
		pName := e.Name()
		if !strings.HasPrefix(pName, disk.Name) {
			continue
		}
		pNumStr, err := readTrimmedFile(filepath.Join(sysDir, pName, "partition"))
		if err != nil {
			continue
		}
		pNum, err := strconv.Atoi(pNumStr)
		if err != nil || pNum <= 0 {
			continue
		}

		startSec512, _ := readUint64File(filepath.Join(sysDir, pName, "start"))
		sizeSec512, _ := readUint64File(filepath.Join(sysDir, pName, "size"))

		pPath := "/dev/" + pName
		pi := PartitionInfo{
			Number:      pNum,
			DevicePath:  pPath,
			StartSector: (startSec512 * 512) / disk.SectorSize,
			SectorCount: (sizeSec512 * 512) / disk.SectorSize,
			SizeBytes:   sizeSec512 * 512,
		}
		if pi.SectorCount > 0 {
			pi.EndSector = pi.StartSector + pi.SectorCount - 1
		}

		if disk.TableType == "GPT" {
			if errors.Is(fillGptPartitionMeta(disk.DevicePath, &pi), context.DeadlineExceeded) {
				disk.PartSummary = "Timeout lettura partizioni (>10s)"
				return
			}
		}

		if errors.Is(fillPartitionFsAndUsage(&pi), context.DeadlineExceeded) {
			disk.PartSummary = "Timeout lettura partizioni (>10s)"
			return
		}
		if pi.UsedBytes > 0 {
			usedTotal += pi.UsedBytes
			hasFsUsage = true
		}

		parts = append(parts, pi)
	}

	sort.Slice(parts, func(i, j int) bool {
		return parts[i].StartSector < parts[j].StartSector
	})
	disk.Partitions = parts
	disk.UsedBytes = usedTotal
	disk.HasUsage = hasFsUsage

	if len(parts) == 0 {
		disk.PartSummary = fmt.Sprintf("%s (nessuna partizione)", disk.TableType)
		return
	}

	var mainPart *PartitionInfo
	osKind := ""
	for i := range parts {
		if (strings.EqualFold(parts[i].Filesystem, "ntfs") || IsExtFilesystem(parts[i].Filesystem)) && !strings.EqualFold(parts[i].TypeGUID, GptWinReGUID) {
			if mainPart == nil || parts[i].SizeBytes > mainPart.SizeBytes {
				mainPart = &parts[i]
				if IsExtFilesystem(parts[i].Filesystem) {
					osKind = strings.ToUpper(parts[i].Filesystem)
				} else {
					osKind = "OS"
				}
			}
		}
	}
	if mainPart == nil {
		mainPart = &parts[0]
		for i := range parts {
			if parts[i].SizeBytes > mainPart.SizeBytes {
				mainPart = &parts[i]
			}
		}
	}

	if hasFsUsage {
		if osKind == "" {
			osKind = "OS"
		}
		disk.PartSummary = fmt.Sprintf("%s: %d part. (%s %s — %s usati)",
			disk.TableType, len(parts), osKind, FormatSize(mainPart.SizeBytes), FormatSize(usedTotal))
	} else {
		disk.PartSummary = fmt.Sprintf("%s: %d part. (Principale %s)",
			disk.TableType, len(parts), FormatSize(mainPart.SizeBytes))
	}
}

func fillGptPartitionMeta(diskPath string, pi *PartitionInfo) error {
	out, err := RunCommandWithTimeout(DefaultScanCmdTimeout, true, "sgdisk", "-i", strconv.Itoa(pi.Number), diskPath)
	if err != nil {
		return err
	}
	txt := string(out)
	if m := reSgdiskTypeGUID.FindStringSubmatch(txt); len(m) == 2 {
		pi.TypeGUID = strings.ToUpper(m[1])
	}
	if m := reSgdiskUniqueGUID.FindStringSubmatch(txt); len(m) == 2 {
		pi.UniqueGUID = strings.ToUpper(m[1])
	}
	if m := reSgdiskFirstSec.FindStringSubmatch(txt); len(m) == 2 {
		if v, err := strconv.ParseUint(m[1], 10, 64); err == nil {
			pi.StartSector = v
		}
	}
	if m := reSgdiskLastSec.FindStringSubmatch(txt); len(m) == 2 {
		if v, err := strconv.ParseUint(m[1], 10, 64); err == nil {
			pi.EndSector = v
		}
	}
	if m := reSgdiskAttr.FindStringSubmatch(txt); len(m) == 2 {
		pi.AttrFlags = strings.ToLower(m[1])
	}
	if m := reSgdiskName.FindStringSubmatch(txt); len(m) == 2 {
		pi.Name = m[1]
	}
	return nil
}

func fillPartitionFsAndUsage(pi *PartitionInfo) error {
	out, err := RunCommandWithTimeout(DefaultScanCmdTimeout, false, "blkid", "-o", "export", pi.DevicePath)
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "TYPE=") {
				pi.Filesystem = strings.TrimSpace(strings.TrimPrefix(line, "TYPE="))
			} else if strings.HasPrefix(line, "LABEL=") {
				pi.Label = strings.TrimSpace(strings.TrimPrefix(line, "LABEL="))
			}
		}
	} else if errors.Is(err, context.DeadlineExceeded) {
		return err
	}

	if strings.EqualFold(pi.Filesystem, "ntfs") && !strings.EqualFold(pi.TypeGUID, GptWinReGUID) {
		nout, err := RunCommandWithTimeout(DefaultScanCmdTimeout, true, "ntfsresize", "-i", "-f", "-P", pi.DevicePath)
		if err == nil {
			if m := reNtfsResizeUsed.FindStringSubmatch(string(nout)); len(m) == 2 {
				if mb, err := strconv.ParseUint(m[1], 10, 64); err == nil {
					pi.UsedBytes = mb * 1024 * 1024
				}
			}
		} else if errors.Is(err, context.DeadlineExceeded) {
			return err
		}
	} else if IsExtFilesystem(pi.Filesystem) {
		eout, err := RunCommandWithTimeout(DefaultScanCmdTimeout, true, "dumpe2fs", "-h", pi.DevicePath)
		if err == nil {
			pi.UsedBytes = parseDumpe2fsUsedBytes(string(eout), pi.SizeBytes)
		} else if errors.Is(err, context.DeadlineExceeded) {
			return err
		}
	}
	return nil
}

func readTrimmedFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func readUint64File(path string) (uint64, error) {
	s, err := readTrimmedFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(s, 10, 64)
}
