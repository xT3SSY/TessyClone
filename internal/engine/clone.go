package engine

import (
	"bufio"
	"bytes"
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
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"tessyclone/internal/disks"
)

// ProgressEvent trasporta gli aggiornamenti di stato alla GUI.
type ProgressEvent struct {
	TargetStatuses map[string]string
	BytesCopied    uint64
	TotalBytes     uint64
	SpeedMBs       float64
	Percentage     float64
	Elapsed        time.Duration
	ETA            time.Duration
	PhaseMessage   string
	LogLine        string
}

// CloneSummary riassume le metriche e gli stati finali della sessione di clonazione per il report.
type CloneSummary struct {
	StartTime      time.Time
	EndTime        time.Time
	BytesCopied    uint64
	AvgSpeedMBs    float64
	TargetStatuses map[string]string
}

const (
	directPartcloneBufBytes = 64 * 1024 * 1024 // 64 MB buffer per partclone.ntfs -b (1 destinazione)
	multicastRAMBufferBytes = 64 * 1024 * 1024 // 64 MB buffer RAM per pipeline multicast (2+ destinazioni)
	multicastChunkSize      = 1 * 1024 * 1024  // 1 MB per chunk pooled -> 64 slot = 64 MB buffer RAM senza blocco su chunk parziali
	multicastQueueSlots     = multicastRAMBufferBytes / multicastChunkSize
	pipeKernelBufBytes      = 16 * 1024 * 1024
)

var (
	rePartcloneCompleted = regexp.MustCompile(`Completed:\s*([0-9]+(?:\.[0-9]+)?)%`)
	rePartcloneRate      = regexp.MustCompile(`(?i)(?:Rate:\s*|/(?:sec|min)\b|byte/sec)`)
	rePartcloneBlocks    = regexp.MustCompile(`(?i)current\s+block:\s*(\d+)\s*[,;]\s*total\s+block:\s*(\d+)`)
	reWimScanned         = regexp.MustCompile(`(?i)([0-9]+(?:\.[0-9]+)?)\s*(TiB|GiB|MiB|KiB|TB|GB|MB|KB|B)\s+scanned\b`)
	reWimArchiving       = regexp.MustCompile(`(?i)Archiving file data:\s*([0-9]+(?:\.[0-9]+)?)\s*(TiB|GiB|MiB|KiB|TB|GB|MB|KB|B)\s+of\s+([0-9]+(?:\.[0-9]+)?)\s*(TiB|GiB|MiB|KiB|TB|GB|MB|KB|B)\s+\(([0-9]+(?:\.[0-9]+)?)%\)`)
	reWimExtracting      = regexp.MustCompile(`(?i)Extracting file data:\s*([0-9]+(?:\.[0-9]+)?)\s*(TiB|GiB|MiB|KiB|TB|GB|MB|KB|B)\s+of\s+([0-9]+(?:\.[0-9]+)?)\s*(TiB|GiB|MiB|KiB|TB|GB|MB|KB|B)\s+\(([0-9]+(?:\.[0-9]+)?)%\)`)
)

// PartitionDevPath restituisce il percorso blocco della partizione (es. /dev/nvme0n1p3 oppure /dev/sda3).
func PartitionDevPath(diskDev string, partNum int) string {
	last := diskDev[len(diskDev)-1]
	if last >= '0' && last <= '9' {
		return fmt.Sprintf("%sp%d", diskDev, partNum)
	}
	return fmt.Sprintf("%s%d", diskDev, partNum)
}

// UnmountDiskPartitions smonta eventuali volumi montati appartenenti al disco specificato.
func UnmountDiskPartitions(diskDev string) {
	data, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return
	}
	var mountPoints []string
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && isDiskOrPartitionOf(fields[0], diskDev) {
			mountPoints = append(mountPoints, fields[1])
		}
	}
	// Smonta in ordine inverso per gestire sotto-mount
	for i := len(mountPoints) - 1; i >= 0; i-- {
		_ = exec.Command("umount", "-f", mountPoints[i]).Run()
	}
}

// isDiskOrPartitionOf indica se dev è il disco diskDev stesso o una sua partizione
// (/dev/sda1 per /dev/sda, /dev/nvme0n1p2 per /dev/nvme0n1), senza confondere
// /dev/sdaa con /dev/sda o /dev/nvme0n10 con /dev/nvme0n1.
func isDiskOrPartitionOf(dev, diskDev string) bool {
	if dev == diskDev {
		return true
	}
	if diskDev == "" || !strings.HasPrefix(dev, diskDev) {
		return false
	}
	rest := dev[len(diskDev):]
	last := diskDev[len(diskDev)-1]
	if last >= '0' && last <= '9' {
		if !strings.HasPrefix(rest, "p") {
			return false
		}
		rest = rest[1:]
	}
	if rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return false
		}
	}
	return true
}

func waitForPartitionNodes(diskDev string, partNums []int) {
	_, _ = exec.Command("partx", "-u", diskDev).CombinedOutput()
	_, _ = exec.Command("mdev", "-s").CombinedOutput()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		allExist := true
		for _, num := range partNums {
			if _, err := os.Stat(PartitionDevPath(diskDev, num)); err != nil {
				allExist = false
				break
			}
		}
		if allExist {
			return
		}
		_, _ = exec.Command("partx", "-a", diskDev).CombinedOutput()
		_, _ = exec.Command("mdev", "-s").CombinedOutput()
		time.Sleep(150 * time.Millisecond)
	}
}

func alignUp(val, align uint64) uint64 {
	if align == 0 {
		return val
	}
	return ((val + align - 1) / align) * align
}

// bytesToSectorsCeil converte una dimensione in byte nel numero di settori (arrotondato per eccesso).
func bytesToSectorsCeil(sizeBytes, sectorSize uint64) uint64 {
	if sectorSize == 0 {
		sectorSize = 512
	}
	return (sizeBytes + sectorSize - 1) / sectorSize
}

// sameSectorSize indica se sorgente e destinazione usano la stessa dimensione di settore logico
// (sgdisk -R e il riposizionamento WinRE lavorano in settori: con dimensioni diverse il layout sarebbe errato).
func sameSectorSize(a, b disks.DiskInfo) bool {
	sa, sb := a.SectorSize, b.SectorSize
	if sa == 0 {
		sa = 512
	}
	if sb == 0 {
		sb = 512
	}
	return sa == sb
}

func alignDown(val, align uint64) uint64 {
	if align == 0 {
		return val
	}
	return (val / align) * align
}

const defaultTargetStallTimeout = 30 * time.Second

var errTargetTimeoutNVMe = errors.New("timeout scrittura NVMe (>30s)")

func formatTargetFailStatus(err error) string {
	if errors.Is(err, errTargetTimeoutNVMe) {
		return "ERRORE (Timeout NVMe)"
	}
	return "ERRORE (I/O)"
}

func targetBatchTier(d disks.DiskInfo) int {
	bus := strings.ToUpper(strings.TrimSpace(d.BusType))
	if bus == "NVME" || strings.HasPrefix(d.Name, "nvme") || strings.Contains(filepath.Base(d.DevicePath), "nvme") {
		if d.PCIeLinkWidth == 1 {
			return 1 // NVMe limitato a PCIe x1 (adattatore / slot x1)
		}
		return 0 // Slot M.2 NVMe nativo (x4 / x2 o non limitato a x1)
	}
	if bus == "USB" {
		return 3
	}
	return 2
}

func sortTargetsForSmartBatching(targets []disks.DiskInfo) []disks.DiskInfo {
	ordered := append([]disks.DiskInfo(nil), targets...)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		ta, tb := targetBatchTier(a), targetBatchTier(b)
		if ta != tb {
			return ta < tb
		}
		if ta == 0 && a.PCIeLinkWidth > 0 && b.PCIeLinkWidth > 0 && a.PCIeLinkWidth != b.PCIeLinkWidth {
			return a.PCIeLinkWidth > b.PCIeLinkWidth
		}
		return false
	})
	return ordered
}

func splitTargetBatches(targets []disks.DiskInfo, maxBatchSize int) [][]disks.DiskInfo {
	if len(targets) == 0 {
		return nil
	}
	if maxBatchSize <= 0 || maxBatchSize >= len(targets) {
		return [][]disks.DiskInfo{targets}
	}
	ordered := sortTargetsForSmartBatching(targets)
	var batches [][]disks.DiskInfo
	for start := 0; start < len(ordered); start += maxBatchSize {
		end := start + maxBatchSize
		if end > len(ordered) {
			end = len(ordered)
		}
		batches = append(batches, ordered[start:end])
	}
	return batches
}

func isFatalSourceCloneError(err error, sourceDev string) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "sorgente fallito") ||
		strings.Contains(msg, "apertura sorgente") ||
		strings.Contains(msg, "lettura raw su "+sourceDev)
}

// CloneOneToMany esegue la clonazione Smart 1-a-N su tutte le destinazioni simultaneamente.
func CloneOneToMany(
	ctx context.Context,
	source disks.DiskInfo,
	targets []disks.DiskInfo,
	emit func(ProgressEvent),
) (CloneSummary, error) {
	return CloneOneToManyWithOptions(ctx, source, targets, 0, emit)
}

// CloneOneToManyWithOptions esegue la clonazione Smart 1-a-N opzionalmente suddivisa
// in batch consecutivi da massimo maxBatchSize destinazioni (es. 2 dischi alla volta per PCH/3.3V).
func CloneOneToManyWithOptions(
	ctx context.Context,
	source disks.DiskInfo,
	targets []disks.DiskInfo,
	maxBatchSize int,
	emit func(ProgressEvent),
) (CloneSummary, error) {
	startTime := time.Now()
	summary := CloneSummary{
		StartTime:      startTime,
		TargetStatuses: make(map[string]string, len(targets)),
	}
	if len(targets) == 0 {
		summary.EndTime = time.Now()
		return summary, errors.New("nessun disco di destinazione selezionato")
	}

	statuses := make(map[string]string, len(targets))
	var statusMu sync.Mutex

	setStatus := func(dev, st string) {
		statusMu.Lock()
		statuses[dev] = st
		statusMu.Unlock()
	}
	copyStatuses := func() map[string]string {
		statusMu.Lock()
		defer statusMu.Unlock()
		cp := make(map[string]string, len(statuses))
		for k, v := range statuses {
			cp[k] = v
		}
		return cp
	}

	logMsg := func(msg string) {
		emit(ProgressEvent{
			TargetStatuses: copyStatuses(),
			LogLine:        msg,
		})
	}

	// Pre-controlli di sicurezza e suddivisione preventiva pari/maggiore vs più piccolo
	var srcUsed uint64
	if source.HasUsage && source.UsedBytes > 0 {
		srcUsed = source.UsedBytes
	} else {
		srcUsed = source.TotalBytes
	}

	for _, t := range targets {
		if t.DevicePath == source.DevicePath {
			summary.EndTime = time.Now()
			return summary, fmt.Errorf("SICUREZZA: il disco sorgente %s non può essere destinazione", t.DevicePath)
		}
		if t.TotalBytes < source.TotalBytes {
			if t.TotalBytes < srcUsed+1024*1024*1024 {
				statuses[t.DevicePath] = "ERRORE (Capienza)"
				summary.TargetStatuses = copyStatuses()
				summary.EndTime = time.Now()
				return summary, fmt.Errorf("capienza insufficiente su %s (%s): dati occupati sorgente = %s",
					t.DevicePath, disks.FormatSize(t.TotalBytes), disks.FormatSize(srcUsed))
			}
		}
	}

	// Stima byte totali per singolo passaggio sorgente
	var estSourceStreamBytes uint64
	for _, p := range source.Partitions {
		estSourceStreamBytes += estimatePartitionStreamBytes(p)
	}
	if estSourceStreamBytes == 0 {
		estSourceStreamBytes = srcUsed
		if estSourceStreamBytes == 0 {
			estSourceStreamBytes = source.TotalBytes / 4
		}
	}

	rawBatches := splitTargetBatches(targets, maxBatchSize)
	if len(rawBatches) > 1 {
		if maxBatchSize == 1 {
			labels := make([]string, 0, len(rawBatches))
			for bi, bt := range rawBatches {
				d := bt[0]
				lbl := d.DevicePath
				if d.PCIeLinkWidth > 0 {
					lbl = fmt.Sprintf("%s(x%d)", d.DevicePath, d.PCIeLinkWidth)
				}
				labels = append(labels, fmt.Sprintf("%d:%s", bi+1, lbl))
			}
			logMsg(fmt.Sprintf("[INFO] Sequenza sicura (1 alla volta, DIRECT -b): %s", strings.Join(labels, ", ")))
		} else {
			for bi, bt := range rawBatches {
				labels := make([]string, 0, len(bt))
				for _, d := range bt {
					lbl := d.DevicePath
					if d.PCIeLinkWidth > 0 {
						lbl = fmt.Sprintf("%s(x%d)", d.DevicePath, d.PCIeLinkWidth)
					}
					labels = append(labels, lbl)
				}
				logMsg(fmt.Sprintf("[INFO] Smart batch %d/%d: %s", bi+1, len(rawBatches), strings.Join(labels, ", ")))
			}
		}
	}
	type plannedBatch struct {
		targets       []disks.DiskInfo
		largerOrEqual []disks.DiskInfo
		smaller       []disks.DiskInfo
		plannedBytes  uint64
	}
	batches := make([]plannedBatch, 0, len(rawBatches))
	var totalPlannedStream uint64

	for bi, bt := range rawBatches {
		pb := plannedBatch{targets: bt}
		for _, t := range bt {
			if len(rawBatches) > 1 && bi > 0 {
				if maxBatchSize == 1 {
					statuses[t.DevicePath] = fmt.Sprintf("In coda (Disco %d/%d)...", bi+1, len(rawBatches))
				} else {
					statuses[t.DevicePath] = fmt.Sprintf("In attesa (batch %d/%d)...", bi+1, len(rawBatches))
				}
			} else {
				statuses[t.DevicePath] = "In attesa..."
			}
			if t.TotalBytes < source.TotalBytes {
				pb.smaller = append(pb.smaller, t)
			} else {
				pb.largerOrEqual = append(pb.largerOrEqual, t)
			}
		}
		if len(pb.largerOrEqual) > 0 {
			pb.plannedBytes += estSourceStreamBytes
		}
		if len(pb.smaller) > 0 {
			pb.plannedBytes += estSourceStreamBytes
		}
		totalPlannedStream += pb.plannedBytes
		batches = append(batches, pb)
	}
	if totalPlannedStream == 0 {
		totalPlannedStream = 1
	}

	var copiedSoFar atomic.Uint64
	var currentPhase atomic.Value
	currentPhase.Store("Preparazione dischi...")
	var activeBatchNum atomic.Int32
	totalBatches := len(batches)

	// Goroutine di monitoraggio progressi e velocità media mobile (2s)
	monDone := make(chan struct{})
	var monWg sync.WaitGroup
	monWg.Add(1)
	go func() {
		defer monWg.Done()
		type sample struct {
			t time.Time
			b uint64
		}
		samples := []sample{{t: time.Now(), b: 0}}
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()

		for {
			select {
			case <-monDone:
				return
			case <-ticker.C:
				curBytes := copiedSoFar.Load()
				now := time.Now()
				samples = append(samples, sample{t: now, b: curBytes})
				for len(samples) > 2 && now.Sub(samples[0].t) > 2*time.Second {
					samples = samples[1:]
				}
				var speedMBs float64
				if dt := now.Sub(samples[0].t).Seconds(); dt >= 0.25 && curBytes >= samples[0].b {
					speedMBs = float64(curBytes-samples[0].b) / (1024.0 * 1024.0) / dt
				}
				pct := float64(curBytes) / float64(totalPlannedStream) * 100.0
				if pct > 98.0 {
					pct = 98.0
				}
				var eta time.Duration
				if speedMBs > 0.5 && curBytes < totalPlannedStream {
					remBytes := float64(totalPlannedStream - curBytes)
					eta = time.Duration(remBytes/(speedMBs*1024.0*1024.0)) * time.Second
				}
				phase, _ := currentPhase.Load().(string)
				if bNum := int(activeBatchNum.Load()); totalBatches > 1 && bNum > 0 && phase != "" {
					if maxBatchSize == 1 {
						phase = fmt.Sprintf("Disco %d/%d — %s", bNum, totalBatches, phase)
					} else {
						phase = fmt.Sprintf("[Batch %d/%d] %s", bNum, totalBatches, phase)
					}
				}
				emit(ProgressEvent{
					TargetStatuses: copyStatuses(),
					BytesCopied:    curBytes,
					TotalBytes:     totalPlannedStream,
					SpeedMBs:       speedMBs,
					Percentage:     pct,
					Elapsed:        time.Since(startTime),
					ETA:            eta,
					PhaseMessage:   phase,
				})
			}
		}
	}()

	var batchErrors []string
	var cumulativePlanned uint64

	for bi, pb := range batches {
		if ctx.Err() != nil {
			break
		}
		activeBatchNum.Store(int32(bi + 1))
		if totalBatches > 1 {
			if maxBatchSize == 1 && len(pb.targets) == 1 {
				logMsg(fmt.Sprintf("[SEQUENZA] Disco %d/%d (%s) — avvio clonazione diretta DIRECT -b...",
					bi+1, totalBatches, pb.targets[0].DevicePath))
			} else {
				var devs []string
				for _, t := range pb.targets {
					devs = append(devs, t.DevicePath)
				}
				logMsg(fmt.Sprintf("[BATCH %d/%d] Avvio clonazione su %d destinazioni (%s)...",
					bi+1, totalBatches, len(pb.targets), strings.Join(devs, ", ")))
			}
		}

		var batchErr error
		if len(pb.largerOrEqual) > 0 && ctx.Err() == nil {
			if err := cloneSameOrLargerGroup(ctx, source, pb.largerOrEqual, &copiedSoFar, &currentPhase, setStatus, logMsg); err != nil {
				batchErr = err
			}
		}
		if ctx.Err() == nil && len(pb.smaller) > 0 && !isFatalSourceCloneError(batchErr, source.DevicePath) {
			if err := cloneSmallerGroup(ctx, source, pb.smaller, &copiedSoFar, &currentPhase, setStatus, logMsg); err != nil {
				if batchErr == nil {
					batchErr = err
				} else {
					batchErr = fmt.Errorf("%v | %v", batchErr, err)
				}
			}
		}

		cumulativePlanned += pb.plannedBytes
		if ctx.Err() == nil {
			advanceCopiedMonotonic(&copiedSoFar, cumulativePlanned)
		}

		if batchErr != nil {
			if totalBatches > 1 {
				batchErrors = append(batchErrors, fmt.Sprintf("Batch %d/%d: %v", bi+1, totalBatches, batchErr))
			} else {
				batchErrors = append(batchErrors, batchErr.Error())
			}
			if isFatalSourceCloneError(batchErr, source.DevicePath) {
				for ri := bi + 1; ri < len(batches); ri++ {
					for _, remT := range batches[ri].targets {
						setStatus(remT.DevicePath, "Annullato (errore sorgente)")
					}
				}
				break
			}
		}
	}

	var finalErr error
	if len(batchErrors) > 0 {
		finalErr = errors.New(strings.Join(batchErrors, " | "))
	}

	SyncDisks()

	close(monDone)
	monWg.Wait()

	elapsed := time.Since(startTime)
	totalCopied := copiedSoFar.Load()
	var avgSpeed float64
	if sec := elapsed.Seconds(); sec > 0.05 && totalCopied > 0 {
		avgSpeed = float64(totalCopied) / (1024.0 * 1024.0) / sec
	}
	summary.EndTime = time.Now()
	summary.BytesCopied = totalCopied
	summary.AvgSpeedMBs = avgSpeed
	summary.TargetStatuses = copyStatuses()

	if ctx.Err() != nil {
		logMsg("[ANNULLATO] Operazione interrotta dall'utente.")
		emit(ProgressEvent{
			TargetStatuses: summary.TargetStatuses,
			BytesCopied:    totalCopied,
			TotalBytes:     totalPlannedStream,
			SpeedMBs:       avgSpeed,
			Elapsed:        elapsed,
			PhaseMessage:   "Operazione annullata dall'utente.",
		})
		return summary, ctx.Err()
	}
	if finalErr != nil {
		emit(ProgressEvent{
			TargetStatuses: summary.TargetStatuses,
			BytesCopied:    totalCopied,
			TotalBytes:     totalPlannedStream,
			SpeedMBs:       avgSpeed,
			Elapsed:        elapsed,
			PhaseMessage:   fmt.Sprintf("Clonazione terminata con errori: %v", finalErr),
		})
		return summary, finalErr
	}

	emit(ProgressEvent{
		TargetStatuses: summary.TargetStatuses,
		BytesCopied:    totalPlannedStream,
		TotalBytes:     totalPlannedStream,
		SpeedMBs:       avgSpeed,
		Percentage:     100.0,
		Elapsed:        elapsed,
		PhaseMessage:   "Clonazione e finalizzazione completate al 100%!",
	})

	return summary, nil
}

// findKeyPartitions individua la partizione Windows NTFS principale e l'eventuale WinRE successiva.
func findKeyPartitions(source disks.DiskInfo) (winPart *disks.PartitionInfo, winRePart *disks.PartitionInfo) {
	for i := range source.Partitions {
		p := &source.Partitions[i]
		if strings.EqualFold(p.TypeGUID, disks.GptWinReGUID) {
			continue
		}
		if strings.EqualFold(p.Filesystem, "ntfs") {
			if winPart == nil || p.SizeBytes > winPart.SizeBytes {
				winPart = p
			}
		}
	}
	if winPart == nil {
		return nil, nil
	}
	for i := range source.Partitions {
		p := &source.Partitions[i]
		if p.Number == winPart.Number {
			continue
		}
		if p.StartSector > winPart.EndSector &&
			(strings.EqualFold(p.TypeGUID, disks.GptWinReGUID) ||
				(!strings.EqualFold(p.TypeGUID, disks.GptEfiTypeGUID) &&
					!strings.EqualFold(p.TypeGUID, disks.GptMsrTypeGUID) &&
					p.SizeBytes <= 2*1024*1024*1024)) {
			winRePart = p
			break
		}
	}
	return winPart, winRePart
}

func shouldSkipPreventiveTrim(t disks.DiskInfo) bool {
	return strings.EqualFold(strings.TrimSpace(t.TableType), "RAW")
}

func runPreventiveTrimIfNeeded(t disks.DiskInfo, logMsg func(string)) {
	if shouldSkipPreventiveTrim(t) {
		logMsg(fmt.Sprintf("[INFO] %s già in stato RAW: TRIM/blkdiscard preventivo saltato (evita doppio TRIM su NVMe).", t.DevicePath))
		return
	}
	if out, err := exec.Command("blkdiscard", "-f", t.DevicePath).CombinedOutput(); err == nil {
		logMsg(fmt.Sprintf("[OK] TRIM/blkdiscard preventivo completato su %s.", t.DevicePath))
	} else {
		logMsg(fmt.Sprintf("[AVVISO] blkdiscard non supportato su %s (%s).", t.DevicePath, strings.TrimSpace(string(out))))
	}
}

type multicastTargetTracker struct {
	mu         sync.Mutex
	targets    []disks.DiskInfo
	failed     map[string]error
	partToDisk map[string]string
	setStatus  func(string, string)
	logMsg     func(string)
}

func newMulticastTargetTracker(
	targets []disks.DiskInfo,
	partNums []int,
	setStatus func(string, string),
	logMsg func(string),
) *multicastTargetTracker {
	p2d := make(map[string]string, len(targets)*len(partNums))
	for _, t := range targets {
		for _, num := range partNums {
			p2d[PartitionDevPath(t.DevicePath, num)] = t.DevicePath
		}
	}
	return &multicastTargetTracker{
		targets:    targets,
		failed:     make(map[string]error),
		partToDisk: p2d,
		setStatus:  setStatus,
		logMsg:     logMsg,
	}
}

func (tr *multicastTargetTracker) resolveDisk(devOrPart string) string {
	if d, ok := tr.partToDisk[devOrPart]; ok {
		return d
	}
	best := ""
	for _, t := range tr.targets {
		if devOrPart == t.DevicePath {
			return t.DevicePath
		}
		if isDiskOrPartitionOf(devOrPart, t.DevicePath) && len(t.DevicePath) > len(best) {
			best = t.DevicePath
		}
	}
	if best != "" {
		return best
	}
	return devOrPart
}

func (tr *multicastTargetTracker) markFailed(devOrPart, status string, err error) {
	if err == nil {
		return
	}
	diskDev := tr.resolveDisk(devOrPart)
	tr.mu.Lock()
	_, already := tr.failed[diskDev]
	if !already {
		tr.failed[diskDev] = err
	}
	tr.mu.Unlock()

	if !already {
		if tr.setStatus != nil {
			tr.setStatus(diskDev, status)
		}
		if tr.logMsg != nil {
			tr.logMsg(fmt.Sprintf("[ERRORE] %s su %s: rimosso dallo stream multicast attivo (%v)", status, diskDev, err))
		}
	}
}

func (tr *multicastTargetTracker) isFailed(diskDev string) bool {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	_, ok := tr.failed[diskDev]
	return ok
}

func (tr *multicastTargetTracker) active() []disks.DiskInfo {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	out := make([]disks.DiskInfo, 0, len(tr.targets))
	for _, t := range tr.targets {
		if _, dead := tr.failed[t.DevicePath]; !dead {
			out = append(out, t)
		}
	}
	return out
}

func (tr *multicastTargetTracker) hasFailures() bool {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return len(tr.failed) > 0
}

func (tr *multicastTargetTracker) summaryError() error {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.failed) == 0 {
		return nil
	}
	var failedList []string
	var firstErr error
	for _, t := range tr.targets {
		if err, ok := tr.failed[t.DevicePath]; ok {
			if firstErr == nil {
				firstErr = err
			}
			failedList = append(failedList, fmt.Sprintf("%s (%v)", t.DevicePath, err))
		}
	}
	if len(tr.targets) == 1 || len(tr.failed) == len(tr.targets) {
		return firstErr
	}
	healthy := len(tr.targets) - len(tr.failed)
	return fmt.Errorf("%d su %d dischi falliti (%s); %d dischi sani completati", len(tr.failed), len(tr.targets), strings.Join(failedList, "; "), healthy)
}

// prepareTargetsParallel esegue fn su ogni destinazione. Con 1 destinazione gira inline e un errore
// viene restituito subito (comportamento originale); con N destinazioni gira in parallelo e il disco
// fallito viene isolato nel tracker lasciando proseguire gli altri.
// fn restituisce lo stato da mostrare in caso di errore ("" = nessuno stato specifico).
func prepareTargetsParallel(
	ctx context.Context,
	targets []disks.DiskInfo,
	tracker *multicastTargetTracker,
	setStatus func(string, string),
	fn func(disks.DiskInfo) (string, error),
) error {
	if len(targets) == 1 {
		t := targets[0]
		if failStatus, err := fn(t); err != nil {
			if failStatus != "" {
				setStatus(t.DevicePath, failStatus)
			}
			return err
		}
		return nil
	}
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Add(1)
		go func(t disks.DiskInfo) {
			defer wg.Done()
			failStatus, err := fn(t)
			if err == nil || ctx.Err() != nil {
				return
			}
			status := "ERRORE (I/O)"
			if strings.HasPrefix(failStatus, "ERRORE (") {
				status = failStatus
			}
			tracker.markFailed(t.DevicePath, status, err)
		}(t)
	}
	wg.Wait()
	return ctx.Err()
}

// finalizeTargetsParallel esegue la finalizzazione NTFS (ntfs-3g + ntfsresize) su tutte le destinazioni
// in parallelo: ogni disco ha il proprio punto di mount e non condivide stato con gli altri.
func finalizeTargetsParallel(
	ctx context.Context,
	targets []disks.DiskInfo,
	fn func(disks.DiskInfo) error,
) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func(i int, t disks.DiskInfo) {
			defer wg.Done()
			errs[i] = fn(t)
		}(i, t)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func cloneSameOrLargerGroup(
	ctx context.Context,
	source disks.DiskInfo,
	targets []disks.DiskInfo,
	copiedSoFar *atomic.Uint64,
	currentPhase *atomic.Value,
	setStatus func(string, string),
	logMsg func(string),
) error {
	winPart, winRePart := findKeyPartitions(source)
	partNums := make([]int, 0, len(source.Partitions))
	for _, p := range source.Partitions {
		partNums = append(partNums, p.Number)
	}

	tracker := newMulticastTargetTracker(targets, partNums, setStatus, logMsg)
	expandedMap := make(map[string]bool)

	var expandedMu sync.Mutex

	// Step A: blkdiscard preventivo (saltato se già RAW) + clonazione tabella GPT con sgdisk (GUID preservati).
	// Ogni destinazione è indipendente: la preparazione gira in parallelo (blkdiscard può durare decine di secondi).
	currentPhase.Store("Preparazione dischi e clonazione tabelle GPT (preservazione GUID)...")
	prepErr := prepareTargetsParallel(ctx, targets, tracker, setStatus, func(t disks.DiskInfo) (string, error) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if !sameSectorSize(source, t) {
			return "ERRORE (Settori)", fmt.Errorf("settore logico diverso tra sorgente %s (%d B) e destinazione %s (%d B): copia identica della tabella non possibile",
				source.DevicePath, source.SectorSize, t.DevicePath, t.SectorSize)
		}
		if shouldSkipPreventiveTrim(t) {
			setStatus(t.DevicePath, "Preparazione GPT (RAW, skip TRIM)...")
		} else {
			setStatus(t.DevicePath, "Preparazione (TRIM + GPT)...")
		}
		UnmountDiskPartitions(t.DevicePath)

		runPreventiveTrimIfNeeded(t, logMsg)

		_, _ = exec.Command("wipefs", "-a", "-f", t.DevicePath).CombinedOutput()
		_, _ = exec.Command("sgdisk", "--zap-all", t.DevicePath).CombinedOutput()

		if source.TableType == "GPT" {
			// Clona identica tabella GPT inclusi Disk GUID e Partition Unique GUIDs originali (BCD valido!)
			if out, err := exec.Command("sgdisk", "-R", t.DevicePath, source.DevicePath).CombinedOutput(); err != nil {
				sgErr := fmt.Errorf("sgdisk -R %s %s fallito: %v (%s)", t.DevicePath, source.DevicePath, err, strings.TrimSpace(string(out)))
				return "FALLITO (sgdisk)", sgErr
			}
			// Riposiziona header GPT di backup alla fine reale del disco
			_, _ = exec.Command("sgdisk", "-e", t.DevicePath).CombinedOutput()

			// Se destinazione più grande di almeno 256 MB, sposta eventuale WinRE in fondo ed espandi partizione Windows
			if winPart != nil && t.TotalBytes >= source.TotalBytes+256*1024*1024 {
				lastUsable := t.TotalSectors - 34
				alignSec := uint64(2048) // 1 MiB
				if t.SectorSize == 4096 {
					alignSec = 256
				}
				lastAligned := alignDown(lastUsable, alignSec)

				if err := relocateWinReAndExpandWinGPT(t.DevicePath, winPart, winRePart, lastAligned, alignSec, logMsg); err != nil {
					logMsg(fmt.Sprintf("[AVVISO] Riposizionamento partizioni su %s: %v", t.DevicePath, err))
				} else {
					expandedMu.Lock()
					expandedMap[t.DevicePath] = true
					expandedMu.Unlock()
				}
			}
		} else {
			// Disco sorgente MBR
			if err := replicateMBR(source.DevicePath, t.DevicePath); err != nil {
				return "FALLITO (MBR)", err
			}
		}

		waitForPartitionNodes(t.DevicePath, partNums)
		if len(targets) == 1 {
			setStatus(t.DevicePath, "Pronto per copia DIRECT...")
		} else {
			setStatus(t.DevicePath, "Pronto per multicast...")
		}
		return "", nil
	})
	if prepErr != nil {
		return prepErr
	}

	if len(tracker.active()) == 0 {
		return tracker.summaryError()
	}

	onTargetIOFail := func(dstPart string, ioErr error) {
		tracker.markFailed(dstPart, formatTargetFailStatus(ioErr), ioErr)
	}

	// Step B: Copia partizioni con pipeline multicast 1-a-N (la sorgente viene letta UNA SOLA VOLTA)
	for _, p := range source.Partitions {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		liveTargets := tracker.active()
		if len(liveTargets) == 0 {
			return tracker.summaryError()
		}

		srcPartDev := p.DevicePath
		dstPartDevs := make([]string, 0, len(liveTargets))
		for _, t := range liveTargets {
			dstPartDevs = append(dstPartDevs, PartitionDevPath(t.DevicePath, p.Number))
		}

		if len(liveTargets) == 1 {
			currentPhase.Store(fmt.Sprintf("Clonazione %s (%s) su %s (DIRECT)...", p.DevicePath, strings.ToUpper(p.Filesystem), liveTargets[0].DevicePath))
		} else {
			currentPhase.Store(fmt.Sprintf("Clonazione %s (%s) su %d dischi...", p.DevicePath, strings.ToUpper(p.Filesystem), len(liveTargets)))
		}
		for _, t := range liveTargets {
			setStatus(t.DevicePath, fmt.Sprintf("Clonazione part. %d (%s)...", p.Number, p.Filesystem))
		}

		partEstBytes := estimatePartitionStreamBytes(p)
		var err error
		if tool, fsLabel, ok := partcloneToolForFS(p.Filesystem); ok {
			if len(dstPartDevs) == 1 {
				logMsg(fmt.Sprintf("[DIRECT %s -b] %s (%s) -> %s (modalità device-to-device diretta senza pipe)",
					fsLabel, srcPartDev, disks.FormatSize(p.SizeBytes), dstPartDevs[0]))
				err = directPartcloneFS(ctx, tool, srcPartDev, dstPartDevs[0], partEstBytes, copiedSoFar, logMsg)
				if err != nil {
					tracker.markFailed(dstPartDevs[0], "ERRORE (I/O)", err)
				}
			} else {
				logMsg(fmt.Sprintf("[MULTICAST %s] %s (%s) -> %d destinazioni (buffer RAM 64 MB)",
					fsLabel, srcPartDev, disks.FormatSize(p.SizeBytes), len(dstPartDevs)))
				err = multicastPartcloneFSWithHandler(ctx, tool, srcPartDev, dstPartDevs, copiedSoFar, logMsg, onTargetIOFail)
			}
		} else {
			fsName := nonEmpty(p.Filesystem, "RAW/MSR")
			if len(dstPartDevs) == 1 {
				logMsg(fmt.Sprintf("[DIRECT RAW] %s (%s, %s) -> %s",
					srcPartDev, disks.FormatSize(p.SizeBytes), fsName, dstPartDevs[0]))
			} else {
				logMsg(fmt.Sprintf("[MULTICAST RAW] %s (%s, %s) -> %d destinazioni (buffer 64 MB)",
					srcPartDev, disks.FormatSize(p.SizeBytes), fsName, len(dstPartDevs)))
			}
			err = multicastRawBlockEx(ctx, srcPartDev, dstPartDevs, p.SizeBytes, copiedSoFar, logMsg, onTargetIOFail)
		}

		if err != nil {
			for _, t := range liveTargets {
				if !tracker.isFailed(t.DevicePath) {
					setStatus(t.DevicePath, "FALLITO (Copia)")
				}
			}
			return err
		}
	}

	healthyTargets := tracker.active()
	if len(healthyTargets) == 0 {
		return tracker.summaryError()
	}

	// Step C: Flush cache NVMe (sync + partprobe + pausa 2s) poi pulizia hiberfil.sys/swapfile.sys con ntfs-3g + ntfsresize expand
	if err := flushNVMeAndSettle(ctx, healthyTargets, currentPhase, logMsg); err != nil {
		return err
	}

	currentPhase.Store("Finalizzazione NTFS (pulizia hiberfil/swapfile + ntfsresize)...")
	postErr := finalizeTargetsParallel(ctx, healthyTargets, func(t disks.DiskInfo) error {
		if winPart == nil {
			setStatus(t.DevicePath, "Completato (OK)")
			return nil
		}
		return finalizeTargetNTFS(t, winPart.Number, expandedMap[t.DevicePath], setStatus, logMsg)
	})

	if postErr != nil {
		return postErr
	}
	return tracker.summaryError()
}

func flushNVMeAndSettle(
	ctx context.Context,
	targets []disks.DiskInfo,
	currentPhase *atomic.Value,
	logMsg func(string),
) error {
	currentPhase.Store("Flush cache NVMe (sync + partprobe + attesa 2s)...")
	logMsg("[INFO] Flush cache controller NVMe (sync + partprobe + pausa 2s)...")
	SyncDisks()
	for _, t := range targets {
		if out, err := exec.Command("partprobe", t.DevicePath).CombinedOutput(); err != nil {
			logMsg(fmt.Sprintf("[AVVISO] partprobe su %s: %v (%s)", t.DevicePath, err, strings.TrimSpace(string(out))))
			_, _ = exec.Command("partx", "-u", t.DevicePath).CombinedOutput()
		}
	}
	_, _ = exec.Command("mdev", "-s").CombinedOutput()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Second):
		return nil
	}
}

func finalizeTargetNTFS(
	t disks.DiskInfo,
	winPartNum int,
	expand bool,
	setStatus func(string, string),
	logMsg func(string),
) error {
	dstWinPart := PartitionDevPath(t.DevicePath, winPartNum)
	setStatus(t.DevicePath, "Pulizia Avvio Rapido (ntfs-3g)...")
	if err := cleanWindowsHibernationNTFS3G(dstWinPart, logMsg); err != nil {
		msg := fmt.Sprintf("ntfs-3g su %s fallito: %v", dstWinPart, err)
		logMsg("[ERRORE] " + msg)
		setStatus(t.DevicePath, "ERRORE (ntfs-3g)")
		return errors.New(msg)
	}
	if expand {
		setStatus(t.DevicePath, "Espansione NTFS (ntfsresize)...")
		if err := expandNTFSFilesystem(dstWinPart, logMsg); err != nil {
			msg := fmt.Sprintf("ntfsresize su %s fallito: %v", dstWinPart, err)
			logMsg("[ERRORE] " + msg)
			setStatus(t.DevicePath, "ERRORE (ntfsresize)")
			return errors.New(msg)
		}
	}
	setStatus(t.DevicePath, "Completato (OK)")
	return nil
}

func parseNonZeroAttrMask(attr string) (uint64, bool) {
	s := strings.TrimSpace(attr)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 16, 64)
	if err != nil || v == 0 {
		return 0, false
	}
	return v, true
}

// appendSgdiskAttrFlags imposta i bit di attributo GPT tramite `-A partnum:set:bit`.
// Su Alpine/musl sgdisk (gptfdisk 1.0.10) usa sscanf("%qx") per `:=:HEX`, che fallisce
// su musl libc con "Could not convert hex attribute mask"; `:set:<bit>` funziona sia su musl che su glibc.
func appendSgdiskAttrFlags(args []string, partNum int, mask uint64) []string {
	if mask == 0 {
		return args
	}
	for bit := 0; bit < 64; bit++ {
		if mask&(uint64(1)<<bit) != 0 {
			args = append(args, "-A", fmt.Sprintf("%d:set:%d", partNum, bit))
		}
	}
	return args
}

func appendPartRecreateArgs(args []string, p *disks.PartitionInfo, startSec, endSec uint64, defaultType, defaultName string) []string {
	args = append(args,
		"-n", fmt.Sprintf("%d:%d:%d", p.Number, startSec, endSec),
		"-t", fmt.Sprintf("%d:%s", p.Number, nonEmpty(p.TypeGUID, defaultType)),
	)
	if p.UniqueGUID != "" {
		args = append(args, "-u", fmt.Sprintf("%d:%s", p.Number, p.UniqueGUID))
	}
	args = append(args, "-c", fmt.Sprintf("%d:%s", p.Number, nonEmpty(p.Name, defaultName)))
	if mask, ok := parseNonZeroAttrMask(p.AttrFlags); ok {
		args = appendSgdiskAttrFlags(args, p.Number, mask)
	}
	return args
}

func buildRelocateSgdiskArgs(
	dstDisk string,
	winPart *disks.PartitionInfo,
	winRePart *disks.PartitionInfo,
	lastUsableAligned uint64,
	alignSec uint64,
) ([]string, uint64, error) {
	var args []string
	var newWinReStart uint64

	if winRePart != nil {
		winReSectors := winRePart.SectorCount
		newWinReStart = alignDown(lastUsableAligned-winReSectors+1, alignSec)
		newWinReEnd := newWinReStart + winReSectors - 1
		if newWinReStart <= winPart.StartSector+2048 || newWinReEnd > lastUsableAligned {
			return nil, 0, errors.New("spazio insufficiente per spostare WinRE in fondo")
		}
		newWinEnd := newWinReStart - 1

		args = append(args,
			"-d", strconv.Itoa(winRePart.Number),
			"-d", strconv.Itoa(winPart.Number),
		)
		args = appendPartRecreateArgs(args, winPart, winPart.StartSector, newWinEnd, disks.GptDataTypeGUID, "Basic data partition")
		args = appendPartRecreateArgs(args, winRePart, newWinReStart, newWinReEnd, disks.GptWinReGUID, "Windows Recovery Environment")
	} else {
		args = append(args, "-d", strconv.Itoa(winPart.Number))
		args = appendPartRecreateArgs(args, winPart, winPart.StartSector, lastUsableAligned, disks.GptDataTypeGUID, "Basic data partition")
	}

	args = append(args, dstDisk)
	return args, newWinReStart, nil
}

func relocateWinReAndExpandWinGPT(
	dstDisk string,
	winPart *disks.PartitionInfo,
	winRePart *disks.PartitionInfo,
	lastUsableAligned uint64,
	alignSec uint64,
	logMsg func(string),
) error {
	flatArgs, newWinReStart, err := buildRelocateSgdiskArgs(dstDisk, winPart, winRePart, lastUsableAligned, alignSec)
	if err != nil {
		return err
	}
	if winRePart != nil {
		logMsg(fmt.Sprintf("Spostamento WinRE (part. %d) a fine disco (settore %d) ed espansione partizione Windows (part. %d) su %s...",
			winRePart.Number, newWinReStart, winPart.Number, dstDisk))
	} else {
		logMsg(fmt.Sprintf("Espansione partizione Windows (part. %d) fino al settore %d su %s...",
			winPart.Number, lastUsableAligned, dstDisk))
	}

	out, err := exec.Command("sgdisk", flatArgs...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("sgdisk expand/move fallito: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func cloneSmallerGroup(
	ctx context.Context,
	source disks.DiskInfo,
	targets []disks.DiskInfo,
	copiedSoFar *atomic.Uint64,
	currentPhase *atomic.Value,
	setStatus func(string, string),
	logMsg func(string),
) error {
	winPart, winRePart := findKeyPartitions(source)
	if winPart == nil {
		return errors.New("nessuna partizione NTFS di Windows trovata sulla sorgente per clonazione su disco più piccolo")
	}

	var efiPart, msrPart *disks.PartitionInfo
	for i := range source.Partitions {
		p := &source.Partitions[i]
		if strings.EqualFold(p.TypeGUID, disks.GptEfiTypeGUID) && efiPart == nil {
			efiPart = p
		} else if strings.EqualFold(p.TypeGUID, disks.GptMsrTypeGUID) && msrPart == nil {
			msrPart = p
		}
	}

	currentPhase.Store("Preparazione GPT (GUID preservati) per dischi di capienza inferiore...")
	partNums := []int{1, 2, 3}
	if winRePart != nil {
		partNums = append(partNums, 4)
	}

	tracker := newMulticastTargetTracker(targets, partNums, setStatus, logMsg)
	winPartIndex := 3
	if msrPart == nil && source.TableType != "GPT" {
		// Per sorgente MBR adattata a GPT creiamo comunque schema standard GPT UEFI (EFI+MSR+Windows+WinRE)
	}

	prepErr := prepareTargetsParallel(ctx, targets, tracker, setStatus, func(t disks.DiskInfo) (string, error) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		setStatus(t.DevicePath, "Preparazione GPT (512->256)...")
		UnmountDiskPartitions(t.DevicePath)

		runPreventiveTrimIfNeeded(t, logMsg)

		_, _ = exec.Command("wipefs", "-a", "-f", t.DevicePath).CombinedOutput()
		_, _ = exec.Command("sgdisk", "--zap-all", t.DevicePath).CombinedOutput()

		alignSec := uint64(2048) // 1 MiB
		if t.SectorSize == 4096 {
			alignSec = 256
		}
		lastUsable := alignDown(t.TotalSectors-34, alignSec)

		efiSectors := (200 * 1024 * 1024) / t.SectorSize
		// Le dimensioni sorgente vanno convertite in settori della DESTINAZIONE (512 vs 4096 possono differire).
		if efiPart != nil && efiPart.SizeBytes > 0 && efiPart.SizeBytes <= 512*1024*1024 {
			efiSectors = bytesToSectorsCeil(efiPart.SizeBytes, t.SectorSize)
		}
		msrSectors := (16 * 1024 * 1024) / t.SectorSize
		if msrPart != nil && msrPart.SizeBytes > 0 {
			msrSectors = bytesToSectorsCeil(msrPart.SizeBytes, t.SectorSize)
		}

		p1Start := alignSec
		p1End := p1Start + efiSectors - 1
		p2Start := alignUp(p1End+1, alignSec)
		p2End := p2Start + msrSectors - 1
		p3Start := alignUp(p2End+1, alignSec)

		var p3End, p4Start, p4End uint64
		if winRePart != nil {
			winReSectors := bytesToSectorsCeil(winRePart.SizeBytes, t.SectorSize)
			if winReSectors < (600*1024*1024)/t.SectorSize || winReSectors > (1500*1024*1024)/t.SectorSize {
				winReSectors = (750 * 1024 * 1024) / t.SectorSize
			}
			p4Start = alignDown(lastUsable-winReSectors+1, alignSec)
			p4End = p4Start + winReSectors - 1
			p3End = p4Start - 1
		} else {
			p3End = lastUsable
		}

		var sgArgs []string
		sgArgs = append(sgArgs, "-o")
		if source.DiskGUID != "" {
			sgArgs = append(sgArgs, "-U", source.DiskGUID)
		}
		// Partizione 1: EFI
		sgArgs = append(sgArgs,
			"-n", fmt.Sprintf("1:%d:%d", p1Start, p1End),
			"-t", "1:"+disks.GptEfiTypeGUID,
			"-c", "1:EFI system partition",
		)
		if efiPart != nil && efiPart.UniqueGUID != "" {
			sgArgs = append(sgArgs, "-u", "1:"+efiPart.UniqueGUID)
		}
		// Partizione 2: MSR
		sgArgs = append(sgArgs,
			"-n", fmt.Sprintf("2:%d:%d", p2Start, p2End),
			"-t", "2:"+disks.GptMsrTypeGUID,
			"-c", "2:Microsoft reserved partition",
		)
		if msrPart != nil && msrPart.UniqueGUID != "" {
			sgArgs = append(sgArgs, "-u", "2:"+msrPart.UniqueGUID)
		}
		// Partizione 3: Windows NTFS (ridotta alla capienza disponibile preservando il Partition Unique GUID!)
		sgArgs = append(sgArgs,
			"-n", fmt.Sprintf("3:%d:%d", p3Start, p3End),
			"-t", "3:"+disks.GptDataTypeGUID,
			"-c", "3:"+nonEmpty(winPart.Name, "Basic data partition"),
		)
		if winPart.UniqueGUID != "" {
			sgArgs = append(sgArgs, "-u", "3:"+winPart.UniqueGUID)
		}
		// Partizione 4: WinRE in fondo (se presente sulla sorgente)
		if winRePart != nil {
			winReMask, ok := parseNonZeroAttrMask(winRePart.AttrFlags)
			if !ok {
				winReMask = 0x8000000000000001
			}
			sgArgs = append(sgArgs,
				"-n", fmt.Sprintf("4:%d:%d", p4Start, p4End),
				"-t", "4:"+disks.GptWinReGUID,
				"-c", "4:"+nonEmpty(winRePart.Name, "Windows Recovery Environment"),
			)
			sgArgs = appendSgdiskAttrFlags(sgArgs, 4, winReMask)
			if winRePart.UniqueGUID != "" {
				sgArgs = append(sgArgs, "-u", "4:"+winRePart.UniqueGUID)
			}
		}
		sgArgs = append(sgArgs, t.DevicePath)

		if out, err := exec.Command("sgdisk", sgArgs...).CombinedOutput(); err != nil {
			sgErr := fmt.Errorf("creazione schema GPT su %s fallita: %v (%s)", t.DevicePath, err, strings.TrimSpace(string(out)))
			return "FALLITO (sgdisk)", sgErr
		}

		waitForPartitionNodes(t.DevicePath, partNums)

		// Formatta NTFS veloce la partizione Windows di destinazione (e WinRE se presente)
		dstWinDev := PartitionDevPath(t.DevicePath, winPartIndex)
		if out, err := exec.Command("mkntfs", "-Q", "-F", "-L", nonEmpty(winPart.Label, "Windows"), dstWinDev).CombinedOutput(); err != nil {
			mkErr := fmt.Errorf("mkntfs su %s fallito: %v (%s)", dstWinDev, err, strings.TrimSpace(string(out)))
			return "ERRORE (mkntfs)", mkErr
		}
		logMsg(fmt.Sprintf("[OK] Formattazione rapida NTFS completata (mkntfs -Q -F) su %s.", dstWinDev))
		if winRePart != nil {
			dstRecDev := PartitionDevPath(t.DevicePath, 4)
			if out, err := exec.Command("mkntfs", "-Q", "-F", "-L", nonEmpty(winRePart.Label, "Recovery"), dstRecDev).CombinedOutput(); err != nil {
				logMsg(fmt.Sprintf("[AVVISO] mkntfs WinRE su %s fallito: %v (%s)", dstRecDev, err, strings.TrimSpace(string(out))))
			}
		}
		return "", nil
	})
	if prepErr != nil {
		return prepErr
	}

	onTargetIOFail := func(dstPart string, ioErr error) {
		tracker.markFailed(dstPart, formatTargetFailStatus(ioErr), ioErr)
	}

	// Copia EFI (se presente sulla sorgente)
	if efiPart != nil {
		liveTargets := tracker.active()
		if len(liveTargets) == 0 {
			return tracker.summaryError()
		}
		if len(liveTargets) == 1 {
			currentPhase.Store("Copia diretta partizione EFI (BCD preservato)...")
		} else {
			currentPhase.Store("Copia multicast partizione EFI (BCD preservato)...")
		}
		dstEfiDevs := make([]string, 0, len(liveTargets))
		for _, t := range liveTargets {
			dstEfiDevs = append(dstEfiDevs, PartitionDevPath(t.DevicePath, 1))
		}
		if err := multicastRawBlockEx(ctx, efiPart.DevicePath, dstEfiDevs, efiPart.SizeBytes, copiedSoFar, logMsg, onTargetIOFail); err != nil {
			for _, t := range liveTargets {
				if !tracker.isFailed(t.DevicePath) {
					setStatus(t.DevicePath, "ERRORE (EFI)")
				}
			}
			return err
		}
	}

	// Copia Windows NTFS in streaming diretto (1 target) o buffer RAM 64 MB (2+ target) tramite wimcapture --compress=none --pipable -> wimapply
	liveTargets := tracker.active()
	if len(liveTargets) == 0 {
		return tracker.summaryError()
	}
	currentPhase.Store("Streaming NTFS wimcapture -> wimapply (Sorgente > Destinazione)...")
	dstWinDevs := make([]string, 0, len(liveTargets))
	for _, t := range liveTargets {
		setStatus(t.DevicePath, "Streaming NTFS (wimcapture/wimapply)...")
		dstWinDevs = append(dstWinDevs, PartitionDevPath(t.DevicePath, winPartIndex))
	}
	if len(dstWinDevs) == 1 {
		logMsg(fmt.Sprintf("[DIRECT WIM 512->256] %s -> %s (streaming wimcapture | wimapply senza file .wim)",
			winPart.DevicePath, dstWinDevs[0]))
	} else {
		logMsg(fmt.Sprintf("[MULTICAST WIM 512->256] %s -> %d destinazioni (streaming wimcapture | buffer RAM 64 MB | wimapply)",
			winPart.DevicePath, len(dstWinDevs)))
	}
	winEstBytes := estimatePartitionStreamBytes(*winPart)
	if err := streamWimNTFSWithHandler(ctx, winPart.DevicePath, liveTargets, dstWinDevs, winEstBytes, copiedSoFar, currentPhase, setStatus, logMsg, onTargetIOFail); err != nil {
		return err
	}

	// Copia eventuale WinRE
	if winRePart != nil {
		liveWinRE := tracker.active()
		if len(liveWinRE) > 0 {
			currentPhase.Store("Streaming partizione WinRE (wimcapture -> wimapply)...")
			dstRecDevs := make([]string, 0, len(liveWinRE))
			for _, t := range liveWinRE {
				dstRecDevs = append(dstRecDevs, PartitionDevPath(t.DevicePath, 4))
			}
			if err := streamWimNTFSWithHandler(ctx, winRePart.DevicePath, liveWinRE, dstRecDevs, estimatePartitionStreamBytes(*winRePart), copiedSoFar, currentPhase, setStatus, logMsg, onTargetIOFail); err != nil {
				logMsg(fmt.Sprintf("[AVVISO] Copia WinRE incompleta: %v", err))
			}
		}
	}

	healthyTargets := tracker.active()
	if len(healthyTargets) == 0 {
		return tracker.summaryError()
	}

	// Flush cache NVMe (sync + partprobe + pausa 2s) poi pulizia hiberfil.sys / swapfile.sys con ntfs-3g
	if err := flushNVMeAndSettle(ctx, healthyTargets, currentPhase, logMsg); err != nil {
		return err
	}

	currentPhase.Store("Pulizia hiberfil.sys e swapfile.sys con ntfs-3g...")
	postErr := finalizeTargetsParallel(ctx, healthyTargets, func(t disks.DiskInfo) error {
		return finalizeTargetNTFS(t, winPartIndex, false, setStatus, logMsg)
	})

	if postErr != nil {
		return postErr
	}
	return tracker.summaryError()
}

func replicateMBR(srcDisk, dstDisk string) error {
	dumpOut, err := exec.Command("sfdisk", "-d", srcDisk).Output()
	if err != nil {
		// Fallback copia primi 512 byte MBR
		fSrc, err := os.Open(srcDisk)
		if err != nil {
			return err
		}
		defer fSrc.Close()
		mbr := make([]byte, 512)
		if _, err := io.ReadFull(fSrc, mbr); err != nil {
			return err
		}
		fDst, err := os.OpenFile(dstDisk, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer fDst.Close()
		_, err = fDst.Write(mbr)
		return err
	}
	cmd := exec.Command("sfdisk", "--force", dstDisk)
	cmd.Stdin = bytes.NewReader(dumpOut)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("sfdisk MBR fallito su %s: %v (%s)", dstDisk, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func partcloneToolForFS(fs string) (tool string, fsLabel string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(fs)) {
	case "ntfs":
		return "partclone.ntfs", "NTFS", true
	case "ext2":
		return "partclone.ext4", "EXT2", true
	case "ext3":
		return "partclone.ext4", "EXT3", true
	case "ext4":
		return "partclone.ext4", "EXT4", true
	default:
		return "", "", false
	}
}

func estimatePartitionStreamBytes(p disks.PartitionInfo) uint64 {
	if p.UsedBytes > 0 {
		return p.UsedBytes
	}
	if _, _, smart := partcloneToolForFS(p.Filesystem); smart {
		return p.SizeBytes / 4
	}
	return p.SizeBytes
}

func splitCRorLF(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func advanceCopiedMonotonic(copiedSoFar *atomic.Uint64, target uint64) {
	for {
		cur := copiedSoFar.Load()
		if target <= cur {
			return
		}
		if copiedSoFar.CompareAndSwap(cur, target) {
			return
		}
	}
}

func availableRAMBytes() uint64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemAvailable:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
					return kb * 1024
				}
			}
		}
	}
	return 0
}

func pickPartcloneBufferSize(desired int) int {
	avail := availableRAMBytes()
	if avail > 0 && avail < 512*1024*1024 && desired > 16*1024*1024 {
		return 16 * 1024 * 1024
	}
	return desired
}

type partcloneProgressParser struct {
	mu          sync.Mutex
	inBitmap    bool
	sawFSHeader bool
}

// Feed elabora una riga di partclone e restituisce la percentuale solo durante la fase
// di copia effettiva (ignorando completamente Calculating bitmap...).
func (p *partcloneProgressParser) Feed(rawLine string) (float64, bool) {
	line := strings.TrimSpace(rawLine)
	if line == "" {
		return 0, false
	}
	low := strings.ToLower(line)

	p.mu.Lock()
	defer p.mu.Unlock()

	if strings.Contains(low, "calculating bitmap") {
		p.inBitmap = true
		p.sawFSHeader = false
		return 0, false
	}
	if low == "done!" {
		p.inBitmap = false
		return 0, false
	}
	if strings.HasPrefix(low, "file system:") ||
		strings.HasPrefix(low, "device size:") ||
		strings.HasPrefix(low, "space in use:") ||
		strings.HasPrefix(low, "block size:") {
		p.inBitmap = false
		p.sawFSHeader = true
		return 0, false
	}
	if strings.Contains(low, "syncing...") || strings.Contains(low, "cloned successfully") {
		p.inBitmap = false
		return 0, false
	}

	if p.inBitmap {
		return 0, false
	}

	hasCopyTokens := p.sawFSHeader || rePartcloneRate.MatchString(line)
	if !hasCopyTokens {
		return 0, false
	}

	if m := rePartcloneCompleted.FindStringSubmatch(line); len(m) == 2 {
		if !strings.Contains(line, "Elapsed:") && !strings.Contains(line, "Remaining:") && !rePartcloneRate.MatchString(line) && !p.sawFSHeader {
			return 0, false
		}
		if pct, err := strconv.ParseFloat(m[1], 64); err == nil {
			if pct < 0 {
				pct = 0
			}
			if pct > 100 {
				pct = 100
			}
			return pct, true
		}
	}

	if p.sawFSHeader {
		if m := rePartcloneBlocks.FindStringSubmatch(line); len(m) == 3 {
			cur, err1 := strconv.ParseFloat(m[1], 64)
			tot, err2 := strconv.ParseFloat(m[2], 64)
			if err1 == nil && err2 == nil && tot > 0 {
				pct := (cur / tot) * 100.0
				if pct < 0 {
					pct = 0
				}
				if pct > 100 {
					pct = 100
				}
				return pct, true
			}
		}
	}

	return 0, false
}

// directPartcloneFS clona una singola partizione (ntfs/ext2/ext3/ext4) direttamente device-to-device (-b)
// senza overhead della pipe multicast, usando buffer aumentato e nessun checksum (-a0).
func directPartcloneFS(
	ctx context.Context,
	tool string,
	srcPart string,
	dstPart string,
	estBytes uint64,
	copiedSoFar *atomic.Uint64,
	logMsg func(string),
) error {
	bufSz := pickPartcloneBufferSize(directPartcloneBufBytes)
	baseCopied := copiedSoFar.Load()

	args := []string{
		"-b", "-I", "-F", "-a0",
		"-z", strconv.Itoa(bufSz),
		"-f", "1", "-B", "--prog-second",
		"-s", srcPart, "-O", dstPart,
	}

	cmd := exec.CommandContext(ctx, tool, args...)
	setupChildProcAttr(cmd)

	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("avvio %s -b fallito: %w", tool, err)
	}

	// Drain stdout e monitora stderr per progresso in tempo reale + errori
	var errLines []string
	var errMu sync.Mutex
	var readWg sync.WaitGroup
	var progParser partcloneProgressParser

	onLine := func(line string) {
		if pct, ok := progParser.Feed(line); ok && estBytes > 0 {
			advanceCopiedMonotonic(copiedSoFar, baseCopied+uint64((pct/100.0)*float64(estBytes)))
		}
	}
	isProg := func(line string) bool {
		return rePartcloneCompleted.MatchString(line) || rePartcloneBlocks.MatchString(line)
	}

	readWg.Add(2)
	go func() {
		defer readWg.Done()
		consumeTextStream(stderrPipe, &errLines, &errMu, isProg, onLine)
	}()
	go func() {
		defer readWg.Done()
		consumeTextStream(stdoutPipe, &errLines, &errMu, isProg, onLine)
	}()

	// Cancella subito il gruppo di processi su annullamento
	cancelDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			killCommandGroup(cmd)
		case <-cancelDone:
		}
	}()

	readWg.Wait()
	waitErr := cmd.Wait()
	close(cancelDone)

	if waitErr != nil {
		errMu.Lock()
		tail := strings.Join(errLines, " | ")
		errMu.Unlock()
		if strings.Contains(strings.ToLower(tail), "no such device") || strings.Contains(tail, "ENODEV") {
			logMsg("[ERRORE CRITICO] Il disco sorgente si è disconnesso durante la lettura!")
		}
		return fmt.Errorf("%s -b %s -> %s fallito: %w (%s)", tool, srcPart, dstPart, waitErr, tail)
	}

	if estBytes > 0 {
		advanceCopiedMonotonic(copiedSoFar, baseCopied+estBytes)
	}
	return nil
}

// multicastPartcloneFS esegue UNA lettura sorgente (<tool> -c -I -F -q -a0 -O -)
// e distribuisce lo stream tramite buffer RAM da 64 MB a N consumer (<tool> -r -F -q -s - -O <dst>).
func multicastPartcloneFS(
	ctx context.Context,
	tool string,
	srcPart string,
	dstParts []string,
	copiedSoFar *atomic.Uint64,
	logMsg func(string),
) error {
	return multicastPartcloneFSWithHandler(ctx, tool, srcPart, dstParts, copiedSoFar, logMsg, nil)
}

func multicastPartcloneFSWithHandler(
	ctx context.Context,
	tool string,
	srcPart string,
	dstParts []string,
	copiedSoFar *atomic.Uint64,
	logMsg func(string),
	onTargetFailed func(string, error),
) error {
	consBuf := strconv.Itoa(pickPartcloneBufferSize(16 * 1024 * 1024))
	prodArgs := []string{"-c", "-I", "-F", "-q", "-a0", "-z", consBuf, "-s", srcPart, "-O", "-"}
	consArgsFor := func(dst string) []string {
		return []string{"-r", "-F", "-q", "-z", consBuf, "-s", "-", "-O", dst}
	}
	return runMulticastPipelineEx(ctx, tool, prodArgs, tool, consArgsFor, dstParts, copiedSoFar, logMsg, nil, nil, onTargetFailed)
}

func consumeTextStream(r io.Reader, tail *[]string, mu *sync.Mutex, isProgress func(string) bool, onLine func(string)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 4096), 64*1024)
	sc.Split(splitCRorLF)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if onLine != nil {
			onLine(line)
		}
		if isProgress != nil && isProgress(line) {
			continue
		}
		if tail != nil && mu != nil {
			mu.Lock()
			if len(*tail) > 32 {
				*tail = (*tail)[1:]
			}
			*tail = append(*tail, line)
			mu.Unlock()
		}
	}
}

func parseHumanSizeBytes(numStr, unitStr string) uint64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(numStr), 64)
	if err != nil || v < 0 {
		return 0
	}
	var mult float64 = 1
	switch strings.ToLower(strings.TrimSpace(unitStr)) {
	case "b":
		mult = 1
	case "kib":
		mult = 1024
	case "kb":
		mult = 1000
	case "mib":
		mult = 1024 * 1024
	case "mb":
		mult = 1000 * 1000
	case "gib":
		mult = 1024 * 1024 * 1024
	case "gb":
		mult = 1000 * 1000 * 1000
	case "tib":
		mult = 1024 * 1024 * 1024 * 1024
	case "tb":
		mult = 1000 * 1000 * 1000 * 1000
	}
	return uint64(v * mult)
}

type wimProgressUpdate struct {
	kind       string // "scan", "archive", "extract"
	phaseText  string
	pct        float64
	curBytes   uint64
	totalBytes uint64
}

func parseWimProgressLine(line string) (wimProgressUpdate, bool) {
	if m := reWimExtracting.FindStringSubmatch(line); len(m) == 6 {
		cur := parseHumanSizeBytes(m[1], m[2])
		tot := parseHumanSizeBytes(m[3], m[4])
		pct, _ := strconv.ParseFloat(m[5], 64)
		return wimProgressUpdate{
			kind:       "extract",
			phaseText:  fmt.Sprintf("Scrittura NTFS (wimapply): %s %s / %s %s (%s%%)", m[1], m[2], m[3], m[4], m[5]),
			pct:        pct,
			curBytes:   cur,
			totalBytes: tot,
		}, true
	}
	if m := reWimArchiving.FindStringSubmatch(line); len(m) == 6 {
		cur := parseHumanSizeBytes(m[1], m[2])
		tot := parseHumanSizeBytes(m[3], m[4])
		pct, _ := strconv.ParseFloat(m[5], 64)
		return wimProgressUpdate{
			kind:       "archive",
			phaseText:  fmt.Sprintf("Lettura/Streaming NTFS (wimcapture): %s %s / %s %s (%s%%)", m[1], m[2], m[3], m[4], m[5]),
			pct:        pct,
			curBytes:   cur,
			totalBytes: tot,
		}, true
	}
	if m := reWimScanned.FindStringSubmatch(line); len(m) == 3 {
		cur := parseHumanSizeBytes(m[1], m[2])
		return wimProgressUpdate{
			kind:      "scan",
			phaseText: fmt.Sprintf("Scansione NTFS sorgente (%s): %s...", m[1]+" "+m[2], line),
			curBytes:  cur,
		}, true
	}
	return wimProgressUpdate{}, false
}

const wimCaptureConfigPath = "/tmp/wimcapture.cfg"

const wimCaptureConfigContent = `[ExclusionList]
\hiberfil.sys
\pagefile.sys
\swapfile.sys
\$ntfs.log
\System Volume Information
\$Recycle.Bin
\Windows\CSC
\Windows\ServiceProfiles\LocalService\AppData\Local\Intel\ipfsrv\*
*.dptf
`

func ensureWimCaptureConfig(path string) error {
	return os.WriteFile(path, []byte(wimCaptureConfigContent), 0644)
}

func streamWimNTFS(
	ctx context.Context,
	srcPart string,
	targets []disks.DiskInfo,
	dstParts []string,
	estBytes uint64,
	copiedSoFar *atomic.Uint64,
	currentPhase *atomic.Value,
	setStatus func(string, string),
	logMsg func(string),
) error {
	return streamWimNTFSWithHandler(ctx, srcPart, targets, dstParts, estBytes, copiedSoFar, currentPhase, setStatus, logMsg, nil)
}

func streamWimNTFSWithHandler(
	ctx context.Context,
	srcPart string,
	targets []disks.DiskInfo,
	dstParts []string,
	estBytes uint64,
	copiedSoFar *atomic.Uint64,
	currentPhase *atomic.Value,
	setStatus func(string, string),
	logMsg func(string),
	onTargetFailed func(string, error),
) error {
	if len(dstParts) == 0 {
		return nil
	}
	if err := ensureWimCaptureConfig(wimCaptureConfigPath); err != nil {
		return fmt.Errorf("scrittura %s: %w", wimCaptureConfigPath, err)
	}
	if logMsg != nil {
		logMsg(fmt.Sprintf("Configurazione esclusioni wimcapture: %s", wimCaptureConfigPath))
	}
	if len(dstParts) == 1 {
		err := directStreamWimNTFS(ctx, srcPart, dstParts[0], estBytes, copiedSoFar, currentPhase, logMsg)
		if err != nil {
			if onTargetFailed != nil && strings.Contains(err.Error(), "wimapply") {
				onTargetFailed(dstParts[0], err)
			} else if setStatus != nil && len(targets) == 1 {
				if strings.Contains(err.Error(), "wimapply") {
					setStatus(targets[0].DevicePath, "ERRORE (wimapply)")
				} else {
					setStatus(targets[0].DevicePath, "ERRORE (wimcapture)")
				}
			}
		}
		return err
	}

	prodArgs := []string{srcPart, "-", "--compress=none", "--pipable", "--config=" + wimCaptureConfigPath}
	consArgsFor := func(dst string) []string {
		return []string{"-", dst}
	}

	baseCopied := copiedSoFar.Load()
	onProdLine := func(line string) {
		if upd, ok := parseWimProgressLine(line); ok {
			if upd.kind == "scan" || upd.kind == "archive" {
				currentPhase.Store(upd.phaseText)
			}
		}
	}
	onConsLine := func(dst, line string) {
		if upd, ok := parseWimProgressLine(line); ok && upd.kind == "extract" {
			currentPhase.Store(upd.phaseText)
			if estBytes > 0 && upd.pct > 0 {
				p := upd.pct
				if p > 100 {
					p = 100
				}
				advanceCopiedMonotonic(copiedSoFar, baseCopied+uint64((p/100.0)*float64(estBytes)))
			}
		}
	}

	err := runMulticastPipelineEx(ctx, "wimcapture", prodArgs, "wimapply", consArgsFor, dstParts, copiedSoFar, logMsg, onProdLine, onConsLine, onTargetFailed)
	if err != nil {
		if setStatus != nil && onTargetFailed == nil {
			for _, t := range targets {
				tWin := PartitionDevPath(t.DevicePath, 3)
				tRec := PartitionDevPath(t.DevicePath, 4)
				if strings.Contains(err.Error(), tWin) || strings.Contains(err.Error(), tRec) {
					setStatus(t.DevicePath, "ERRORE (wimapply)")
				} else if strings.Contains(err.Error(), "wimcapture") {
					setStatus(t.DevicePath, "ERRORE (wimcapture)")
				} else {
					setStatus(t.DevicePath, "ERRORE (NTFS)")
				}
			}
		}
		return err
	}
	if estBytes > 0 {
		advanceCopiedMonotonic(copiedSoFar, baseCopied+estBytes)
	}
	return nil
}

func isPipeWriteBrokenErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.ErrClosedPipe) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "broken pipe") ||
		strings.Contains(low, "pipe is being closed") ||
		strings.Contains(low, "pipe has been ended")
}

func directStreamWimNTFS(
	ctx context.Context,
	srcPart string,
	dstPart string,
	estBytes uint64,
	copiedSoFar *atomic.Uint64,
	currentPhase *atomic.Value,
	logMsg func(string),
) error {
	capArgs := []string{srcPart, "-", "--compress=none", "--pipable", "--config=" + wimCaptureConfigPath}
	appArgs := []string{"-", dstPart}
	return runDirectWimPair(ctx, "wimcapture", capArgs, "wimapply", appArgs, srcPart, dstPart, estBytes, copiedSoFar, currentPhase, logMsg)
}

func runDirectWimPair(
	ctx context.Context,
	capBin string,
	capArgs []string,
	appBin string,
	appArgs []string,
	srcPart string,
	dstPart string,
	estBytes uint64,
	copiedSoFar *atomic.Uint64,
	currentPhase *atomic.Value,
	logMsg func(string),
) error {
	pipeCtx, pipeCancel := context.WithCancel(ctx)
	var pipeCancelOnce sync.Once
	cancelPipe := func() {
		pipeCancelOnce.Do(pipeCancel)
	}
	defer cancelPipe()

	capCmd := exec.CommandContext(pipeCtx, capBin, capArgs...)
	setupChildProcAttr(capCmd)
	appCmd := exec.CommandContext(pipeCtx, appBin, appArgs...)
	setupChildProcAttr(appCmd)

	capOut, err := capCmd.StdoutPipe()
	if err != nil {
		return err
	}
	capErrPipe, err := capCmd.StderrPipe()
	if err != nil {
		return err
	}
	appIn, err := appCmd.StdinPipe()
	if err != nil {
		return err
	}
	appOutPipe, err := appCmd.StdoutPipe()
	if err != nil {
		return err
	}
	appErrPipe, err := appCmd.StderrPipe()
	if err != nil {
		return err
	}

	if f, ok := capOut.(*os.File); ok {
		tunePipeBuffer(f, pipeKernelBufBytes)
	}
	if f, ok := appIn.(*os.File); ok {
		tunePipeBuffer(f, pipeKernelBufBytes)
	}

	if err := appCmd.Start(); err != nil {
		return fmt.Errorf("avvio %s su %s fallito: %w", appBin, dstPart, err)
	}
	if err := capCmd.Start(); err != nil {
		cancelPipe()
		killCommandGroup(appCmd)
		_ = appIn.Close()
		_ = appCmd.Wait()
		return fmt.Errorf("avvio %s su %s fallito: %w", capBin, srcPart, err)
	}

	baseCopied := copiedSoFar.Load()
	var capLines, appLines []string
	var capMu, appMu sync.Mutex

	isWimProg := func(s string) bool {
		_, ok := parseWimProgressLine(s)
		return ok
	}

	var capTextWg, appTextWg sync.WaitGroup
	capTextWg.Add(1)
	go func() {
		defer capTextWg.Done()
		consumeTextStream(capErrPipe, &capLines, &capMu, isWimProg, func(line string) {
			if upd, ok := parseWimProgressLine(line); ok {
				if upd.kind == "scan" || upd.kind == "archive" {
					currentPhase.Store(upd.phaseText)
				}
			}
		})
	}()

	appTextWg.Add(2)
	go func() {
		defer appTextWg.Done()
		consumeTextStream(appOutPipe, &appLines, &appMu, isWimProg, func(line string) {
			if upd, ok := parseWimProgressLine(line); ok && upd.kind == "extract" {
				currentPhase.Store(upd.phaseText)
				if estBytes > 0 && upd.pct > 0 {
					p := upd.pct
					if p > 100 {
						p = 100
					}
					advanceCopiedMonotonic(copiedSoFar, baseCopied+uint64((p/100.0)*float64(estBytes)))
				} else if upd.curBytes > 0 {
					advanceCopiedMonotonic(copiedSoFar, baseCopied+upd.curBytes)
				}
			}
		})
	}()
	go func() {
		defer appTextWg.Done()
		consumeTextStream(appErrPipe, &appLines, &appMu, isWimProg, nil)
	}()

	var abortOnce sync.Once
	var abortSource atomic.Value
	abortAll := func(source string) {
		abortOnce.Do(func() {
			abortSource.Store(source)
			cancelPipe()
			killCommandGroup(capCmd)
			killCommandGroup(appCmd)
			_ = capOut.Close()
			_ = appIn.Close()
		})
	}

	// Propaga subito l'annullamento utente (Annulla) ai gruppi di processi figli.
	cancelWatchStop := make(chan struct{})
	var cancelWatchWg sync.WaitGroup
	cancelWatchWg.Add(1)
	go func() {
		defer cancelWatchWg.Done()
		select {
		case <-ctx.Done():
			abortAll("ctx")
		case <-cancelWatchStop:
		}
	}()

	// Copia non bloccante WIM stream (capOut -> appIn): al termine normale del producer chiude SOLO appIn
	// (Close()) senza mai cancellare pipeCtx, così wimapply riceve EOF, completa il flush NTFS ed esce con 0.
	var copyErr error
	var writeErr error
	var writeBroken bool
	var copyDone sync.WaitGroup
	copyDone.Add(1)
	go func() {
		defer copyDone.Done()
		buf := make([]byte, 1024*1024)
		var streamed uint64
		for {
			n, rerr := capOut.Read(buf)
			if n > 0 {
				streamed += uint64(n)
				if !writeBroken {
					if _, werr := appIn.Write(buf[:n]); werr != nil {
						writeBroken = true
						writeErr = fmt.Errorf("%s pipe write su %s fallita: %w", appBin, dstPart, werr)
						_ = appIn.Close()
						// NON chiamare abortAll/cancelPipe qui: se wimapply ha appena chiuso stdin dopo
						// "Done applying WIM image.", appCmd.Wait() deve poter uscire con exit 0. Se invece
						// wimapply è terminato con errore reale, appCmd.Wait() scatterà abortAll.
					} else {
						advanceCap := streamed
						if estBytes > 0 {
							maxPre := (estBytes * 96) / 100
							if maxPre == 0 {
								maxPre = estBytes
							}
							if advanceCap > maxPre {
								advanceCap = maxPre
							}
						}
						advanceCopiedMonotonic(copiedSoFar, baseCopied+advanceCap)
					}
				}
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					copyErr = fmt.Errorf("%s pipe read su %s fallita: %w", capBin, srcPart, rerr)
					abortAll("wimcapture-read")
				}
				if !writeBroken {
					_ = appIn.Close()
				}
				return
			}
		}
	}()

	// Attende appCmd e capCmd in parallelo: cancella il context condiviso SOLO su errore reale (!= nil) o ctx.Done().
	appWaitCh := make(chan error, 1)
	go func() {
		appTextWg.Wait()
		werr := appCmd.Wait()
		if werr != nil {
			abortAll("wimapply")
		}
		appWaitCh <- werr
	}()

	copyDone.Wait()
	capTextWg.Wait()
	capWaitErr := capCmd.Wait()
	if capWaitErr != nil {
		abortAll("wimcapture")
	}
	appWaitErr := <-appWaitCh

	close(cancelWatchStop)
	cancelWatchWg.Wait()

	if ctx.Err() != nil {
		return ctx.Err()
	}

	capMu.Lock()
	capTail := strings.Join(capLines, " | ")
	capMu.Unlock()
	appMu.Lock()
	appTail := strings.Join(appLines, " | ")
	appMu.Unlock()

	reason, _ := abortSource.Load().(string)
	if reason == "wimapply" && appWaitErr != nil {
		errMsg := fmt.Sprintf("%s su %s fallito: %v (%s)", appBin, dstPart, appWaitErr, appTail)
		logMsg("[ERRORE] " + errMsg)
		return errors.New(errMsg)
	}
	if capWaitErr != nil {
		errMsg := fmt.Sprintf("%s su %s fallito: %v (%s)", capBin, srcPart, capWaitErr, capTail)
		logMsg("[ERRORE] " + errMsg)
		return errors.New(errMsg)
	}
	if appWaitErr != nil {
		errMsg := fmt.Sprintf("%s su %s fallito: %v (%s)", appBin, dstPart, appWaitErr, appTail)
		logMsg("[ERRORE] " + errMsg)
		return errors.New(errMsg)
	}
	if copyErr != nil {
		logMsg("[ERRORE] " + copyErr.Error())
		return copyErr
	}
	if writeErr != nil && !isPipeWriteBrokenErr(writeErr) {
		logMsg("[ERRORE] " + writeErr.Error())
		return writeErr
	}

	if estBytes > 0 {
		advanceCopiedMonotonic(copiedSoFar, baseCopied+estBytes)
	}
	return nil
}

type sharedChunk struct {
	buf  []byte
	n    int
	refs atomic.Int32
	pool *sync.Pool
}

func (c *sharedChunk) release() {
	if c.refs.Add(-1) == 0 && c.pool != nil {
		c.pool.Put(c.buf)
	}
}

func runMulticastPipeline(
	ctx context.Context,
	prodBin string,
	prodArgs []string,
	consBin string,
	consArgsFn func(string) []string,
	dstParts []string,
	copiedSoFar *atomic.Uint64,
	logMsg func(string),
	onProdLine func(string),
	onConsLine func(dst, line string),
) error {
	return runMulticastPipelineEx(ctx, prodBin, prodArgs, consBin, consArgsFn, dstParts, copiedSoFar, logMsg, onProdLine, onConsLine, nil)
}

func runMulticastPipelineEx(
	ctx context.Context,
	prodBin string,
	prodArgs []string,
	consBin string,
	consArgsFn func(string) []string,
	dstParts []string,
	copiedSoFar *atomic.Uint64,
	logMsg func(string),
	onProdLine func(string),
	onConsLine func(dst, line string),
	onTargetFailed func(dst string, err error),
) error {
	return runMulticastPipelineWithTimeout(
		ctx, prodBin, prodArgs, consBin, consArgsFn, dstParts,
		copiedSoFar, logMsg, onProdLine, onConsLine, onTargetFailed, defaultTargetStallTimeout,
	)
}

func runMulticastPipelineWithTimeout(
	ctx context.Context,
	prodBin string,
	prodArgs []string,
	consBin string,
	consArgsFn func(string) []string,
	dstParts []string,
	copiedSoFar *atomic.Uint64,
	logMsg func(string),
	onProdLine func(string),
	onConsLine func(dst, line string),
	onTargetFailed func(dst string, err error),
	stallTimeout time.Duration,
) error {
	if len(dstParts) == 0 {
		return nil
	}
	pipeCtx, pipeCancel := context.WithCancel(ctx)
	defer pipeCancel()

	prodCmd := exec.CommandContext(pipeCtx, prodBin, prodArgs...)
	setupChildProcAttr(prodCmd)
	prodOut, err := prodCmd.StdoutPipe()
	if err != nil {
		return err
	}
	prodErrPipe, err := prodCmd.StderrPipe()
	if err != nil {
		return err
	}
	if f, ok := prodOut.(*os.File); ok {
		tunePipeBuffer(f, pipeKernelBufBytes)
	}

	if err := prodCmd.Start(); err != nil {
		return fmt.Errorf("avvio %s fallito: %w", prodBin, err)
	}

	var prodErrLines []string
	var prodErrMu sync.Mutex
	var prodTextWg sync.WaitGroup
	prodTextWg.Add(1)
	go func() {
		defer prodTextWg.Done()
		consumeTextStream(prodErrPipe, &prodErrLines, &prodErrMu, nil, onProdLine)
	}()

	type targetPipe struct {
		dst             string
		cmd             *exec.Cmd
		stdin           io.WriteCloser
		ch              chan *sharedChunk
		stopCh          chan struct{}
		timeoutCh       chan struct{}
		doneCh          chan struct{}
		stopOnce        sync.Once
		timeoutOnce     sync.Once
		drainOnce       sync.Once
		failed          atomic.Bool
		timedOut        atomic.Bool
		writing         atomic.Bool
		done            atomic.Bool
		completedChunks atomic.Uint64
		errMu           sync.Mutex
		err             error
	}
	setTargetErr := func(t *targetPipe, e error) {
		if e == nil {
			return
		}
		t.errMu.Lock()
		if t.err == nil {
			t.err = e
		}
		t.errMu.Unlock()
	}
	getTargetErr := func(t *targetPipe) error {
		t.errMu.Lock()
		defer t.errMu.Unlock()
		return t.err
	}

	var pipesMu sync.Mutex
	pipes := make([]*targetPipe, 0, len(dstParts))
	var drainWg sync.WaitGroup
	var abortOnce sync.Once
	var aborted atomic.Bool
	var abortedByConsumer atomic.Bool
	var failedTargetsCount atomic.Int32
	totalTargets := len(dstParts)

	closeStopCh := func(t *targetPipe) {
		t.stopOnce.Do(func() {
			close(t.stopCh)
		})
	}
	closeTimeoutCh := func(t *targetPipe) {
		t.timeoutOnce.Do(func() {
			close(t.timeoutCh)
		})
	}
	drainChannel := func(t *targetPipe) {
		t.drainOnce.Do(func() {
			drainWg.Add(1)
			go func(ch <-chan *sharedChunk) {
				defer drainWg.Done()
				for rem := range ch {
					if rem != nil {
						rem.release()
					}
				}
			}(t.ch)
		})
	}

	abortPipeline := func(fromConsumer bool) {
		if fromConsumer {
			abortedByConsumer.Store(true)
		}
		aborted.Store(true)
		abortOnce.Do(func() {
			pipeCancel()
			killCommandGroup(prodCmd)
			_ = prodOut.Close()
			pipesMu.Lock()
			for _, p := range pipes {
				closeStopCh(p)
				killCommandGroup(p.cmd)
				_ = p.stdin.Close()
			}
			pipesMu.Unlock()
		})
	}
	notifyTargetFailure := func(t *targetPipe, terr error) {
		if terr == nil {
			return
		}
		setTargetErr(t, terr)
		if t.failed.Swap(true) {
			return
		}
		closeStopCh(t)
		if onTargetFailed != nil {
			onTargetFailed(t.dst, terr)
			// Isola il singolo disco fallito lasciando proseguire gli altri finché ne resta almeno uno sano.
			if int(failedTargetsCount.Add(1)) >= totalTargets {
				abortPipeline(true)
			}
		} else {
			failedTargetsCount.Add(1)
			abortPipeline(true)
		}
	}
	expelStalledTarget := func(t *targetPipe, stallDur time.Duration) {
		if t.failed.Load() || t.done.Load() || aborted.Load() {
			return
		}
		if t.timedOut.Swap(true) {
			return
		}
		tErr := fmt.Errorf("%w: nessuna scrittura su %s per %.0fs", errTargetTimeoutNVMe, t.dst, stallDur.Seconds())
		logMsg(fmt.Sprintf("[ERRORE] Timeout NVMe su %s: nessuna scrittura per %.0fs — espulsione dal multicast per sbloccare gli altri dischi", t.dst, stallDur.Seconds()))
		notifyTargetFailure(t, tErr)
		closeTimeoutCh(t)
		killCommandGroup(t.cmd)
		_ = t.stdin.Close()
		drainChannel(t)
	}

	waitStartedPipes := func(snapshot []*targetPipe) {
		for _, p := range snapshot {
			close(p.ch)
		}
		for _, p := range snapshot {
			<-p.doneCh
		}
		drainWg.Wait()
	}

	for _, dst := range dstParts {
		cmd := exec.CommandContext(pipeCtx, consBin, consArgsFn(dst)...)
		setupChildProcAttr(cmd)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			abortPipeline(false)
			pipesMu.Lock()
			snapshot := append([]*targetPipe(nil), pipes...)
			pipesMu.Unlock()
			waitStartedPipes(snapshot)
			return err
		}
		if f, ok := stdin.(*os.File); ok {
			tunePipeBuffer(f, pipeKernelBufBytes)
		}
		stdoutPipe, err := cmd.StdoutPipe()
		if err != nil {
			abortPipeline(false)
			pipesMu.Lock()
			snapshot := append([]*targetPipe(nil), pipes...)
			pipesMu.Unlock()
			waitStartedPipes(snapshot)
			return err
		}
		stderrPipe, err := cmd.StderrPipe()
		if err != nil {
			abortPipeline(false)
			pipesMu.Lock()
			snapshot := append([]*targetPipe(nil), pipes...)
			pipesMu.Unlock()
			waitStartedPipes(snapshot)
			return err
		}

		if err := cmd.Start(); err != nil {
			abortPipeline(false)
			pipesMu.Lock()
			snapshot := append([]*targetPipe(nil), pipes...)
			pipesMu.Unlock()
			waitStartedPipes(snapshot)
			return fmt.Errorf("avvio %s su %s fallito: %w", consBin, dst, err)
		}

		tp := &targetPipe{
			dst:       dst,
			cmd:       cmd,
			stdin:     stdin,
			ch:        make(chan *sharedChunk, multicastQueueSlots),
			stopCh:    make(chan struct{}),
			timeoutCh: make(chan struct{}),
			doneCh:    make(chan struct{}),
		}
		pipesMu.Lock()
		pipes = append(pipes, tp)
		pipesMu.Unlock()

		go func(t *targetPipe, outR, errR io.Reader) {
			defer func() {
				t.writing.Store(false)
				t.done.Store(true)
				close(t.doneCh)
			}()
			var textLines []string
			var textMu sync.Mutex
			var ioWg sync.WaitGroup
			ioWg.Add(2)
			go func() {
				defer ioWg.Done()
				consumeTextStream(outR, &textLines, &textMu, nil, func(line string) {
					if onConsLine != nil {
						onConsLine(t.dst, line)
					}
				})
			}()
			go func() {
				defer ioWg.Done()
				consumeTextStream(errR, &textLines, &textMu, nil, func(line string) {
					if onConsLine != nil {
						onConsLine(t.dst, line)
					}
				})
			}()

			var writeBroken bool
			var writeErr error
			for chunk := range t.ch {
				if !writeBroken && !t.failed.Load() && !t.timedOut.Load() && !aborted.Load() && chunk.n > 0 {
					t.writing.Store(true)
					_, werr := t.stdin.Write(chunk.buf[:chunk.n])
					t.writing.Store(false)
					if werr != nil {
						writeErr = werr
						writeBroken = true
						_ = t.stdin.Close()
						if !isPipeWriteBrokenErr(werr) && !t.timedOut.Load() {
							if !aborted.Load() && ctx.Err() == nil {
								// Passa da notifyTargetFailure: impostare solo t.failed qui farebbe uscire
								// subito la notifica successiva (Swap già true) senza avvisare il tracker,
								// lasciando il disco marcato come sano.
								notifyTargetFailure(t, fmt.Errorf("%s su %s scrittura fallita: %w", consBin, t.dst, werr))
							} else {
								t.failed.Store(true)
								closeStopCh(t)
							}
						}
						chunk.release()
						drainChannel(t)
						break
					}
					t.completedChunks.Add(1)
				} else if t.timedOut.Load() || writeBroken {
					chunk.release()
					drainChannel(t)
					break
				}
				chunk.release()
			}
			if !writeBroken {
				t.completedChunks.Add(1)
				t.writing.Store(true)
				_ = t.stdin.Close()
			}
			ioWg.Wait()
			werr := t.cmd.Wait()
			t.writing.Store(false)
			if werr != nil && getTargetErr(t) == nil && !t.timedOut.Load() {
				textMu.Lock()
				tail := strings.Join(textLines, " | ")
				textMu.Unlock()
				notifyTargetFailure(t, fmt.Errorf("%s su %s terminato con errore: %w (%s)", consBin, t.dst, werr, tail))
			} else if writeErr != nil && !aborted.Load() && ctx.Err() == nil && !isPipeWriteBrokenErr(writeErr) && getTargetErr(t) == nil && !t.timedOut.Load() {
				textMu.Lock()
				tail := strings.Join(textLines, " | ")
				textMu.Unlock()
				notifyTargetFailure(t, fmt.Errorf("%s su %s scrittura fallita: %w (%s)", consBin, t.dst, writeErr, tail))
			}
		}(tp, stdoutPipe, stderrPipe)
	}

	// Watchdog anti-stallo per espellere un singolo disco bloccato > 30s senza frenare il multicast
	watchdogStop := make(chan struct{})
	var watchdogWg sync.WaitGroup
	if stallTimeout > 0 && totalTargets >= 2 {
		pollInterval := stallTimeout / 6
		if pollInterval > time.Second {
			pollInterval = time.Second
		}
		if pollInterval < 20*time.Millisecond {
			pollInterval = 20 * time.Millisecond
		}
		watchdogWg.Add(1)
		go func() {
			defer watchdogWg.Done()
			ticker := time.NewTicker(pollInterval)
			defer ticker.Stop()

			lastSeq := make(map[*targetPipe]uint64, totalTargets)
			stallSince := make(map[*targetPipe]time.Time, totalTargets)

			for {
				select {
				case <-watchdogStop:
					return
				case <-pipeCtx.Done():
					return
				case now := <-ticker.C:
					pipesMu.Lock()
					snapshot := append([]*targetPipe(nil), pipes...)
					pipesMu.Unlock()

					for _, tp := range snapshot {
						if tp.failed.Load() || tp.done.Load() || tp.timedOut.Load() {
							delete(stallSince, tp)
							continue
						}
						seq := tp.completedChunks.Load()
						busy := tp.writing.Load() || len(tp.ch) > 0
						if !busy {
							lastSeq[tp] = seq
							delete(stallSince, tp)
							continue
						}
						prevSeq, seen := lastSeq[tp]
						if !seen || seq != prevSeq {
							lastSeq[tp] = seq
							stallSince[tp] = now
							continue
						}
						since := stallSince[tp]
						if since.IsZero() {
							stallSince[tp] = now
							continue
						}
						if elapsed := now.Sub(since); elapsed >= stallTimeout {
							expelStalledTarget(tp, elapsed)
							delete(stallSince, tp)
						}
					}
				}
			}
		}()
	}

	// Monitora annullamento per terminare subito produttore e consumatori
	cancelDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			abortPipeline(false)
		case <-cancelDone:
		}
	}()

	chunkPool := &sync.Pool{
		New: func() any {
			return make([]byte, multicastChunkSize)
		},
	}

	// Producer reader loop con dispatch immediato e rimozione dinamica delle destinazioni fallite (!tp.failed.Load())
	var readErr error
	for {
		if ctx.Err() != nil || aborted.Load() {
			break
		}
		buf := chunkPool.Get().([]byte)
		n, rerr := prodOut.Read(buf)
		if n > 0 {
			copiedSoFar.Add(uint64(n))
			eligible := make([]*targetPipe, 0, len(pipes))
			for _, tp := range pipes {
				if !tp.failed.Load() && !tp.timedOut.Load() {
					eligible = append(eligible, tp)
				}
			}
			if len(eligible) == 0 {
				chunkPool.Put(buf)
				break
			}
			sc := &sharedChunk{buf: buf, n: n, pool: chunkPool}
			sc.refs.Store(int32(len(eligible)))
			for _, tp := range eligible {
				select {
				case tp.ch <- sc:
				case <-tp.stopCh:
					sc.release()
				case <-pipeCtx.Done():
					sc.release()
				}
			}
		} else {
			chunkPool.Put(buf)
		}

		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				readErr = rerr
			}
			break
		}
	}

	for _, tp := range pipes {
		close(tp.ch)
	}
	for _, tp := range pipes {
		select {
		case <-tp.doneCh:
		case <-tp.timeoutCh:
			select {
			case <-tp.doneCh:
			case <-time.After(1 * time.Second):
				logMsg(fmt.Sprintf("[AVVISO] Processo %s su %s ancora bloccato nel kernel dopo espulsione; proseguo con gli altri dischi.", consBin, tp.dst))
			}
		}
	}
	drainWg.Wait()
	close(watchdogStop)
	watchdogWg.Wait()
	close(cancelDone)

	prodTextWg.Wait()
	prodWaitErr := prodCmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}

	allFailed := int(failedTargetsCount.Load()) >= totalTargets
	mustFailForTargets := allFailed || (onTargetFailed == nil && failedTargetsCount.Load() > 0)
	if prodWaitErr != nil && !abortedByConsumer.Load() {
		prodErrMu.Lock()
		errTxt := strings.TrimSpace(strings.Join(prodErrLines, " | "))
		prodErrMu.Unlock()
		if strings.Contains(strings.ToLower(errTxt), "no such device") || strings.Contains(errTxt, "ENODEV") {
			logMsg("[ERRORE CRITICO] Il disco sorgente si è disconnesso durante la lettura!")
		}
		errMsg := fmt.Sprintf("%s sorgente fallito: wait=%v (%s)", prodBin, prodWaitErr, errTxt)
		logMsg("[ERRORE] " + errMsg)
		return errors.New(errMsg)
	}

	if mustFailForTargets {
		for _, tp := range pipes {
			if terr := getTargetErr(tp); terr != nil {
				logMsg("[ERRORE] " + terr.Error())
				return terr
			}
		}
	}

	if (readErr != nil && !aborted.Load()) || (prodWaitErr != nil && !mustFailForTargets) {
		prodErrMu.Lock()
		errTxt := strings.TrimSpace(strings.Join(prodErrLines, " | "))
		prodErrMu.Unlock()
		if strings.Contains(strings.ToLower(errTxt), "no such device") || strings.Contains(errTxt, "ENODEV") {
			logMsg("[ERRORE CRITICO] Il disco sorgente si è disconnesso durante la lettura!")
		}
		errMsg := fmt.Sprintf("%s sorgente fallito: read=%v wait=%v (%s)", prodBin, readErr, prodWaitErr, errTxt)
		logMsg("[ERRORE] " + errMsg)
		return errors.New(errMsg)
	}

	return nil
}

type rawDestSink interface {
	Write([]byte) (int, error)
	Sync() error
	Close() error
}

type rawSinkOpener func(dst string) (rawDestSink, error)

func defaultRawSinkOpener(dst string) (rawDestSink, error) {
	return os.OpenFile(dst, os.O_WRONLY, 0)
}

func isIgnorableSyncErr(err error) bool {
	return errors.Is(err, syscall.EINVAL)
}

func multicastRawBlock(
	ctx context.Context,
	srcPart string,
	dstParts []string,
	expectedBytes uint64,
	copiedSoFar *atomic.Uint64,
	logMsg func(string),
) error {
	return multicastRawBlockEx(ctx, srcPart, dstParts, expectedBytes, copiedSoFar, logMsg, nil)
}

func multicastRawBlockEx(
	ctx context.Context,
	srcPart string,
	dstParts []string,
	expectedBytes uint64,
	copiedSoFar *atomic.Uint64,
	logMsg func(string),
	onTargetFailed func(dst string, err error),
) error {
	return multicastRawBlockWithOpener(ctx, srcPart, dstParts, expectedBytes, copiedSoFar, logMsg, onTargetFailed, defaultRawSinkOpener)
}

func multicastRawBlockWithOpener(
	ctx context.Context,
	srcPart string,
	dstParts []string,
	expectedBytes uint64,
	copiedSoFar *atomic.Uint64,
	logMsg func(string),
	onTargetFailed func(dst string, err error),
	openSink rawSinkOpener,
) error {
	return multicastRawBlockWithOptions(
		ctx, srcPart, dstParts, expectedBytes, copiedSoFar, logMsg, onTargetFailed, openSink, defaultTargetStallTimeout,
	)
}

func multicastRawBlockWithOptions(
	ctx context.Context,
	srcPart string,
	dstParts []string,
	expectedBytes uint64,
	copiedSoFar *atomic.Uint64,
	logMsg func(string),
	onTargetFailed func(dst string, err error),
	openSink rawSinkOpener,
	stallTimeout time.Duration,
) error {
	if len(dstParts) == 0 {
		return nil
	}
	fSrc, err := os.Open(srcPart)
	if err != nil {
		return fmt.Errorf("apertura sorgente %s fallita: %w", srcPart, err)
	}
	defer fSrc.Close()

	type rawSinkState struct {
		dst    string
		sink   rawDestSink
		failed bool
		err    error
	}

	sinks := make([]*rawSinkState, len(dstParts))
	var firstErr error
	activeCount := 0
	for i, dst := range dstParts {
		s := &rawSinkState{dst: dst}
		sink, err := openSink(dst)
		if err != nil {
			s.failed = true
			s.err = fmt.Errorf("apertura I/O destinazione %s fallita: %w", dst, err)
			if firstErr == nil {
				firstErr = s.err
			}
			if len(dstParts) > 1 && onTargetFailed != nil {
				onTargetFailed(dst, s.err)
			}
		} else {
			s.sink = sink
			activeCount++
		}
		sinks[i] = s
	}
	defer func() {
		for _, s := range sinks {
			if s != nil && s.sink != nil {
				_ = s.sink.Close()
			}
		}
	}()

	if activeCount == 0 {
		return firstErr
	}
	if firstErr != nil && len(dstParts) == 1 {
		if onTargetFailed != nil {
			onTargetFailed(dstParts[0], firstErr)
		}
		return firstErr
	}

	markSinkFailed := func(s *rawSinkState, err error) {
		if s.failed {
			return
		}
		s.failed = true
		s.err = err
		if s.sink != nil {
			_ = s.sink.Close()
			s.sink = nil
		}
		if onTargetFailed != nil {
			onTargetFailed(s.dst, err)
		}
	}

	type rawOutcome struct {
		st  *rawSinkState
		err error
	}

	bufSz := pickPartcloneBufferSize(multicastRAMBufferBytes)
	if expectedBytes > 0 && expectedBytes < uint64(bufSz) {
		bufSz = int(max(4*1024*1024, int(expectedBytes)))
		if bufSz > multicastRAMBufferBytes {
			bufSz = multicastRAMBufferBytes
		}
	}
	// Doppio buffer: una goroutine legge il blocco successivo dalla sorgente mentre il ciclo principale
	// scrive quello corrente sulle destinazioni (velocità ~min(lettura, scrittura) invece di 1/(1/R+1/W)).
	type rawBlock struct {
		buf []byte
		n   int
		err error
	}
	freeBufs := make(chan []byte, 2)
	freeBufs <- make([]byte, bufSz)
	freeBufs <- make([]byte, bufSz)
	filled := make(chan rawBlock, 1)
	readCtx, cancelRead := context.WithCancel(ctx)
	defer cancelRead()
	go func() {
		defer close(filled)
		for {
			var b []byte
			select {
			case b = <-freeBufs:
			case <-readCtx.Done():
				return
			}
			n, rerr := fSrc.Read(b)
			select {
			case filled <- rawBlock{buf: b, n: n, err: rerr}:
			case <-readCtx.Done():
				return
			}
			if rerr != nil {
				return
			}
		}
	}()

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var live []*rawSinkState
		for _, s := range sinks {
			if !s.failed && s.sink != nil {
				live = append(live, s)
			}
		}
		if len(live) == 0 {
			return firstErr
		}

		var blk rawBlock
		var ok bool
		select {
		case blk, ok = <-filled:
		case <-ctx.Done():
			return ctx.Err()
		}
		if !ok {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			break
		}
		buf, n, rerr := blk.buf, blk.n, blk.err
		reuseBuf := true
		if n > 0 {
			copiedSoFar.Add(uint64(n))
			if len(live) == 1 {
				if _, werr := live[0].sink.Write(buf[:n]); werr != nil {
					wErr := fmt.Errorf("scrittura I/O su %s fallita: %w", live[0].dst, werr)
					if firstErr == nil {
						firstErr = wErr
					}
					markSinkFailed(live[0], wErr)
					return wErr
				}
			} else {
				doneCh := make(chan rawOutcome, len(live))
				pending := make(map[*rawSinkState]struct{}, len(live))
				for _, s := range live {
					pending[s] = struct{}{}
					go func(st *rawSinkState, sink rawDestSink, data []byte) {
						_, werr := sink.Write(data)
						doneCh <- rawOutcome{st: st, err: werr}
					}(s, s.sink, buf[:n])
				}

				var timer *time.Timer
				var timeoutC <-chan time.Time
				if stallTimeout > 0 {
					timer = time.NewTimer(stallTimeout)
					timeoutC = timer.C
				}
				timedOutAny := false
				for len(pending) > 0 {
					select {
					case res := <-doneCh:
						delete(pending, res.st)
						if res.err != nil {
							wErr := fmt.Errorf("scrittura I/O su %s fallita: %w", res.st.dst, res.err)
							if firstErr == nil {
								firstErr = wErr
							}
							markSinkFailed(res.st, wErr)
						}
					case <-timeoutC:
						timedOutAny = true
						for st := range pending {
							tErr := fmt.Errorf("%w: scrittura su %s bloccata oltre %.0fs", errTargetTimeoutNVMe, st.dst, stallTimeout.Seconds())
							logMsg(fmt.Sprintf("[ERRORE] Timeout NVMe su %s: nessuna scrittura per %.0fs — espulsione dal multicast per sbloccare gli altri dischi", st.dst, stallTimeout.Seconds()))
							if firstErr == nil {
								firstErr = tErr
							}
							markSinkFailed(st, tErr)
							delete(pending, st)
						}
					case <-ctx.Done():
						if timer != nil && !timer.Stop() {
							select {
							case <-timer.C:
							default:
							}
						}
						return ctx.Err()
					}
				}
				if timer != nil && !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				if timedOutAny {
					// Non riciclare il buffer: una syscall Write bloccata potrebbe ancora leggerlo.
					reuseBuf = false
				}
			}
		}
		if reuseBuf {
			freeBufs <- buf
		} else {
			freeBufs <- make([]byte, len(buf))
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return fmt.Errorf("lettura raw su %s fallita: %w", srcPart, rerr)
		}
	}

	// Sync finale per rilevare immediatamente eventuali I/O error pendenti prima della chiusura
	var toSync []*rawSinkState
	for _, s := range sinks {
		if !s.failed && s.sink != nil {
			toSync = append(toSync, s)
		}
	}
	if len(toSync) > 0 {
		doneCh := make(chan rawOutcome, len(toSync))
		pending := make(map[*rawSinkState]struct{}, len(toSync))
		for _, s := range toSync {
			pending[s] = struct{}{}
			go func(st *rawSinkState, sink rawDestSink) {
				doneCh <- rawOutcome{st: st, err: sink.Sync()}
			}(s, s.sink)
		}
		var timer *time.Timer
		var timeoutC <-chan time.Time
		if stallTimeout > 0 && len(toSync) >= 2 {
			timer = time.NewTimer(stallTimeout)
			timeoutC = timer.C
		}
		for len(pending) > 0 {
			select {
			case res := <-doneCh:
				delete(pending, res.st)
				if res.err != nil && !isIgnorableSyncErr(res.err) {
					sErr := fmt.Errorf("sync I/O su %s fallita: %w", res.st.dst, res.err)
					if firstErr == nil {
						firstErr = sErr
					}
					markSinkFailed(res.st, sErr)
				}
			case <-timeoutC:
				for st := range pending {
					tErr := fmt.Errorf("%w: sync finale su %s bloccata oltre %.0fs", errTargetTimeoutNVMe, st.dst, stallTimeout.Seconds())
					logMsg(fmt.Sprintf("[ERRORE] Timeout NVMe su %s durante sync finale (>%.0fs) — espulsione dal multicast", st.dst, stallTimeout.Seconds()))
					if firstErr == nil {
						firstErr = tErr
					}
					markSinkFailed(st, tErr)
					delete(pending, st)
				}
			case <-ctx.Done():
				if timer != nil && !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				return ctx.Err()
			}
		}
		if timer != nil && !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}

	for _, s := range sinks {
		if !s.failed {
			_ = logMsg
			return nil
		}
	}
	return firstErr
}

// cleanWindowsHibernationNTFS3G monta temporaneamente la partizione Windows con ntfs-3g
// per rimuovere hiberfil.sys e swapfile.sys (evitando blocchi all'avvio sui portatili).
func cleanWindowsHibernationNTFS3G(winPartDev string, logMsg func(string)) error {
	mntDir := filepath.Join("/tmp", "tessy_mnt_"+strings.ReplaceAll(filepath.Base(winPartDev), "/", "_"))
	if err := os.MkdirAll(mntDir, 0755); err != nil {
		return err
	}
	defer os.RemoveAll(mntDir)

	if out, err := exec.Command("ntfs-3g", "-o", "rw,remove_hiberfile", winPartDev, mntDir).CombinedOutput(); err != nil {
		// Fallback se remove_hiberfile non applicabile
		if out2, err2 := exec.Command("ntfs-3g", "-o", "rw", winPartDev, mntDir).CombinedOutput(); err2 != nil {
			return fmt.Errorf("ntfs-3g fallito (%s / %s)", strings.TrimSpace(string(out)), strings.TrimSpace(string(out2)))
		}
	}
	defer func() {
		SyncDisks()
		_ = exec.Command("umount", mntDir).Run()
		waitDeviceReleased(winPartDev, 5*time.Second)
	}()

	entries, err := os.ReadDir(mntDir)
	if err == nil {
		for _, e := range entries {
			name := e.Name()
			if strings.EqualFold(name, "hiberfil.sys") || strings.EqualFold(name, "swapfile.sys") {
				p := filepath.Join(mntDir, name)
				if err := os.Remove(p); err == nil {
					logMsg(fmt.Sprintf("[OK] Eliminato %s su %s tramite ntfs-3g (avvio a freddo garantito).", name, winPartDev))
				} else {
					logMsg(fmt.Sprintf("[AVVISO] Impossibile rimuovere %s su %s: %v", name, winPartDev, err))
				}
			}
		}
	}
	return nil
}

// waitDeviceReleased attende che il demone FUSE ntfs-3g abbia davvero chiuso il dispositivo dopo umount
// (umount ritorna prima che il processo esca): un'apertura esclusiva riesce solo quando nessuno lo tiene aperto.
// Evita "Device or resource busy" intermittenti nel successivo ntfsresize.
func waitDeviceReleased(dev string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		f, err := os.OpenFile(dev, os.O_RDONLY|os.O_EXCL, 0)
		if err == nil {
			_ = f.Close()
			return
		}
		if !errors.Is(err, syscall.EBUSY) || time.Now().After(deadline) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func expandNTFSFilesystem(winPartDev string, logMsg func(string)) error {
	cmd := exec.Command("ntfsresize", "-f", "-P", winPartDev)
	cmd.Stdin = strings.NewReader("y\n")
	out, err := cmd.CombinedOutput()
	outStr := strings.TrimSpace(string(out))

	// Verifica comunque che la dimensione sia valida leggendo i log
	scanner := bufio.NewScanner(strings.NewReader(outStr))
	var lastLine string
	for scanner.Scan() {
		if t := strings.TrimSpace(scanner.Text()); t != "" {
			lastLine = t
		}
	}

	if err != nil {
		return fmt.Errorf("%v (%s)", err, lastLine)
	}
	logMsg(fmt.Sprintf("[OK] Partizione Windows %s espansa con successo (ntfsresize).", winPartDev))
	return nil
}

func nonEmpty(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}

// ParseSgdiskPartitionEnd helper utile in debug/verifica
func parseUint64(s string) uint64 {
	v, _ := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	return v
}
