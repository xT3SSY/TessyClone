package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"tessyclone/internal/disks"
	"tessyclone/internal/engine"
)

type ipcCommand struct {
	Cmd          string   `json:"cmd"`
	Source       string   `json:"source,omitempty"`
	Targets      []string `json:"targets,omitempty"`
	PreLogs      []string `json:"pre_logs,omitempty"`
	MaxBatchSize int      `json:"max_batch_size,omitempty"`
}

type ipcDiskView struct {
	disks.DiskInfo
	FillRatio      float64 `json:"fill_ratio"`
	TotalFormatted string  `json:"total_formatted"`
	UsedFormatted  string  `json:"used_formatted"`
}

type ipcEvent struct {
	Type           string            `json:"type"`
	Disks          []ipcDiskView     `json:"disks,omitempty"`
	TargetStatuses map[string]string `json:"target_statuses,omitempty"`
	BytesCopied    uint64            `json:"bytes_copied,omitempty"`
	TotalBytes     uint64            `json:"total_bytes,omitempty"`
	SpeedMBs       float64           `json:"speed_mbs,omitempty"`
	Percentage     float64           `json:"percentage,omitempty"`
	ElapsedSec     float64           `json:"elapsed_sec,omitempty"`
	ETASec         float64           `json:"eta_sec,omitempty"`
	PhaseMessage   string            `json:"phase_message,omitempty"`
	LogLine        string            `json:"log_line,omitempty"`
	OpName         string            `json:"op_name,omitempty"`
	Ok             bool              `json:"ok,omitempty"`
	Error          string            `json:"error,omitempty"`
}

type ipcEmitter struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func (e *ipcEmitter) emit(ev ipcEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	_ = e.enc.Encode(ev)
}

func buildDiskViews(list []disks.DiskInfo) []ipcDiskView {
	out := make([]ipcDiskView, len(list))
	for i, d := range list {
		out[i] = ipcDiskView{
			DiskInfo:       d,
			FillRatio:      d.FillRatio(),
			TotalFormatted: disks.FormatSize(d.TotalBytes),
			UsedFormatted:  disks.FormatSize(d.UsedBytes),
		}
	}
	return out
}

func findDiskByPath(list []disks.DiskInfo, devPath string) (disks.DiskInfo, bool) {
	for _, d := range list {
		if d.DevicePath == devPath {
			return d, true
		}
	}
	return disks.DiskInfo{}, false
}

type engineCoordinator struct {
	stateMu          sync.Mutex
	cachedList       []disks.DiskInfo
	operationRunning bool
	isScanning       bool
	cancelFn         context.CancelFunc

	opWg   sync.WaitGroup
	scanWg sync.WaitGroup

	emit    func(ipcEvent)
	scanFn  func() ([]disks.DiskInfo, error)
	wipeFn  func([]disks.DiskInfo, func(string)) error
	cloneFn func(context.Context, disks.DiskInfo, []disks.DiskInfo, int, func(engine.ProgressEvent)) (engine.CloneSummary, error)
}

func newEngineCoordinator(emit func(ipcEvent)) *engineCoordinator {
	return &engineCoordinator{
		emit:    emit,
		scanFn:  disks.ScanDisks,
		wipeFn:  engine.WipeDisks,
		cloneFn: engine.CloneOneToManyWithOptions,
	}
}

func (c *engineCoordinator) waitIdle() {
	c.opWg.Wait()
	c.scanWg.Wait()
}

func (c *engineCoordinator) handleScan() {
	c.stateMu.Lock()
	if c.isScanning {
		c.stateMu.Unlock()
		return
	}
	busy := c.operationRunning
	c.isScanning = true
	c.stateMu.Unlock()

	var (
		list       []disks.DiskInfo
		scanErr    error
		shouldEmit bool
	)
	defer func() {
		c.stateMu.Lock()
		c.isScanning = false
		c.stateMu.Unlock()

		if shouldEmit {
			ev := ipcEvent{Type: "disks"}
			if scanErr != nil {
				ev.Error = scanErr.Error()
			} else {
				ev.Disks = buildDiskViews(list)
			}
			c.emit(ev)
		}
		// Garantisce sempre il ripristino del pulsante Scansione... -> Aggiorna su qualsiasi uscita.
		c.emit(ipcEvent{Type: "scan_done"})
	}()

	if busy {
		c.emit(ipcEvent{Type: "log", LogLine: "[AVVISO] Impossibile aggiornare i dischi durante un'operazione."})
		return
	}

	shouldEmit = true
	list, scanErr = c.scanFn()
	if scanErr == nil {
		c.stateMu.Lock()
		c.cachedList = list
		c.stateMu.Unlock()
	}
}

func (c *engineCoordinator) triggerAsyncScan() {
	c.scanWg.Add(1)
	go func() {
		defer c.scanWg.Done()
		c.handleScan()
	}()
}

func (c *engineCoordinator) handleWipe(cmd ipcCommand) {
	c.stateMu.Lock()
	if c.operationRunning {
		c.stateMu.Unlock()
		c.emit(ipcEvent{Type: "done", OpName: "Pulizia Dischi", Ok: false, Error: "Operazione già in corso"})
		return
	}
	_, cancel := context.WithCancel(context.Background())
	c.operationRunning = true
	c.cancelFn = cancel
	snapshot := append([]disks.DiskInfo(nil), c.cachedList...)
	c.stateMu.Unlock()

	c.opWg.Add(1)
	go func(targetPaths []string, initialCached []disks.DiskInfo) {
		defer c.opWg.Done()

		var (
			doneEv         ipcEvent
			postScanNeeded bool
		)
		defer func() {
			if doneEv.Type != "" {
				c.emit(doneEv)
			}
			if postScanNeeded {
				c.handleScan()
			}
		}()

		func() {
			defer func() {
				cancel()
				c.stateMu.Lock()
				c.operationRunning = false
				c.cancelFn = nil
				c.stateMu.Unlock()
			}()

			cached := initialCached
			if fresh, err := c.scanFn(); err == nil {
				cached = fresh
				c.stateMu.Lock()
				c.cachedList = fresh
				c.stateMu.Unlock()
			}

			var targets []disks.DiskInfo
			for _, tp := range targetPaths {
				if d, ok := findDiskByPath(cached, tp); ok {
					targets = append(targets, d)
				}
			}
			if len(targets) == 0 {
				doneEv = ipcEvent{Type: "done", OpName: "Pulizia Dischi", Ok: false, Error: "Nessun disco di destinazione valido selezionato"}
				return
			}

			postScanNeeded = true
			werr := c.wipeFn(targets, func(msg string) {
				c.emit(ipcEvent{Type: "log", LogLine: msg})
			})
			doneEv = ipcEvent{Type: "done", OpName: "Pulizia Dischi", Ok: werr == nil}
			if werr != nil {
				doneEv.Error = werr.Error()
			}
		}()
	}(append([]string(nil), cmd.Targets...), snapshot)
}

func (c *engineCoordinator) handleClone(cmd ipcCommand) {
	c.stateMu.Lock()
	if c.operationRunning {
		c.stateMu.Unlock()
		c.emit(ipcEvent{Type: "done", OpName: "Clonazione", Ok: false, Error: "Operazione già in corso"})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.operationRunning = true
	c.cancelFn = cancel
	snapshot := append([]disks.DiskInfo(nil), c.cachedList...)
	c.stateMu.Unlock()

	preLogs := append([]string(nil), cmd.PreLogs...)
	maxBatchSize := cmd.MaxBatchSize
	sourcePath := cmd.Source
	targetPaths := append([]string(nil), cmd.Targets...)

	c.opWg.Add(1)
	go func() {
		defer c.opWg.Done()

		var (
			doneEv         ipcEvent
			postScanNeeded bool
		)
		defer func() {
			if doneEv.Type != "" {
				c.emit(doneEv)
			}
			if postScanNeeded {
				c.handleScan()
			}
		}()

		func() {
			defer func() {
				cancel()
				c.stateMu.Lock()
				c.operationRunning = false
				c.cancelFn = nil
				c.stateMu.Unlock()
			}()

			cached := snapshot
			if fresh, err := c.scanFn(); err == nil {
				cached = fresh
				c.stateMu.Lock()
				c.cachedList = fresh
				c.stateMu.Unlock()
			}

			srcDisk, srcOk := findDiskByPath(cached, sourcePath)
			var targets []disks.DiskInfo
			for _, tp := range targetPaths {
				if d, ok := findDiskByPath(cached, tp); ok {
					targets = append(targets, d)
				}
			}
			if !srcOk || len(targets) == 0 {
				doneEv = ipcEvent{Type: "done", OpName: "Clonazione", Ok: false, Error: "Sorgente o destinazioni non valide"}
				return
			}

			postScanNeeded = true
			var logsMu sync.Mutex
			sessionLogs := make([]string, 0, len(preLogs)+64)
			sessionLogs = append(sessionLogs, preLogs...)
			recordLog := func(rawLine string) {
				ts := time.Now().Format("15:04:05")
				logsMu.Lock()
				sessionLogs = append(sessionLogs, fmt.Sprintf("[%s] %s", ts, rawLine))
				logsMu.Unlock()
			}

			summary, cerr := c.cloneFn(ctx, srcDisk, targets, maxBatchSize, func(pev engine.ProgressEvent) {
				if pev.LogLine != "" {
					recordLog(pev.LogLine)
				}
				c.emit(ipcEvent{
					Type:           "progress",
					TargetStatuses: pev.TargetStatuses,
					BytesCopied:    pev.BytesCopied,
					TotalBytes:     pev.TotalBytes,
					SpeedMBs:       pev.SpeedMBs,
					Percentage:     pev.Percentage,
					ElapsedSec:     pev.Elapsed.Seconds(),
					ETASec:         pev.ETA.Seconds(),
					PhaseMessage:   pev.PhaseMessage,
					LogLine:        pev.LogLine,
				})
			})

			outcome := "SUCCESSO"
			errDetail := ""
			if cerr != nil {
				if errors.Is(cerr, context.Canceled) {
					outcome = "ANNULLATO"
					errDetail = "Operazione interrotta dall'utente"
				} else {
					outcome = "ERRORE"
					errDetail = cerr.Error()
				}
				recordLog("[ERRORE] Clonazione fallita: " + errDetail)
			} else {
				recordLog("[OK] Clonazione completata con successo.")
			}

			logsMu.Lock()
			logsCopy := append([]string(nil), sessionLogs...)
			logsMu.Unlock()

			engine.GenerateAndSaveReport(engine.CloneReportData{
				StartTime:      summary.StartTime,
				EndTime:        summary.EndTime,
				Outcome:        outcome,
				ErrorDetail:    errDetail,
				BytesCopied:    summary.BytesCopied,
				AvgSpeedMBs:    summary.AvgSpeedMBs,
				Source:         srcDisk,
				Targets:        targets,
				TargetStatuses: summary.TargetStatuses,
				ConsoleLogs:    logsCopy,
			}, func(msg string) {
				c.emit(ipcEvent{Type: "log", LogLine: msg})
			})

			doneEv = ipcEvent{
				Type:           "done",
				OpName:         "Clonazione",
				Ok:             cerr == nil,
				TargetStatuses: summary.TargetStatuses,
			}
			if cerr != nil {
				doneEv.Error = cerr.Error()
			}
		}()
	}()
}

func main() {
	emitter := &ipcEmitter{enc: json.NewEncoder(os.Stdout)}
	coord := newEngineCoordinator(emitter.emit)

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var cmd ipcCommand
		if err := json.Unmarshal([]byte(line), &cmd); err != nil {
			emitter.emit(ipcEvent{Type: "log", LogLine: fmt.Sprintf("[ERRORE IPC] Comando non valido: %v", err)})
			continue
		}

		switch cmd.Cmd {
		case "scan":
			coord.triggerAsyncScan()

		case "wipe":
			coord.handleWipe(cmd)

		case "clone":
			coord.handleClone(cmd)

		case "cancel":
			coord.stateMu.Lock()
			fn := coord.cancelFn
			coord.stateMu.Unlock()
			if fn != nil {
				fn()
				emitter.emit(ipcEvent{Type: "log", LogLine: "Richiesta annullamento operazione inviata al motore..."})
			}

		case "poweroff":
			_ = engine.PowerOffSystem()
			return

		case "reboot":
			_ = engine.RebootSystem()
			return

		case "quit":
			return
		}
	}
}
