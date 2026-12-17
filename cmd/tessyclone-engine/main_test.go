package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tessyclone/internal/disks"
	"tessyclone/internal/engine"
)

func sampleDisksForTest() []disks.DiskInfo {
	return []disks.DiskInfo{
		{
			Name:       "nvme0n1",
			DevicePath: "/dev/nvme0n1",
			BusType:    "NVMe",
			TableType:  "GPT",
			TotalBytes: 256 * 1024 * 1024 * 1024,
		},
		{
			Name:       "nvme1n1",
			DevicePath: "/dev/nvme1n1",
			BusType:    "NVMe",
			TableType:  "GPT",
			TotalBytes: 256 * 1024 * 1024 * 1024,
		},
	}
}

func TestCoordinator_WipeReleasesOperationRunningBeforeDoneAndPostScan(t *testing.T) {
	var (
		evMu   sync.Mutex
		events []ipcEvent
	)
	wipeDoneCh := make(chan struct{})
	postScanEntered := make(chan struct{})
	releasePostScan := make(chan struct{})
	var scanCount atomic.Int32
	var postScanOnce sync.Once
	var wipeDoneOnce sync.Once

	var coord *engineCoordinator
	coord = newEngineCoordinator(func(ev ipcEvent) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
		if ev.Type == "done" && ev.OpName == "Pulizia Dischi" {
			wipeDoneOnce.Do(func() { close(wipeDoneCh) })
		}
	})
	coord.cachedList = sampleDisksForTest()
	coord.scanFn = func() ([]disks.DiskInfo, error) {
		n := scanCount.Add(1)
		// La seconda chiamata di scanFn e' quella post-wipe: resta in pausa per verificare che operationRunning sia GIA' false!
		if n == 2 {
			postScanOnce.Do(func() { close(postScanEntered) })
			<-releasePostScan
		}
		return sampleDisksForTest(), nil
	}
	coord.wipeFn = func(targets []disks.DiskInfo, logMsg func(string)) error {
		logMsg("[OK] Pulizia dischi eseguita su test target.")
		return nil
	}
	coord.cloneFn = func(ctx context.Context, src disks.DiskInfo, tgts []disks.DiskInfo, maxBatchSize int, onProg func(engine.ProgressEvent)) (engine.CloneSummary, error) {
		return engine.CloneSummary{
			StartTime:      time.Now(),
			EndTime:        time.Now(),
			TargetStatuses: map[string]string{tgts[0].DevicePath: "Completato (OK)"},
		}, nil
	}

	coord.handleWipe(ipcCommand{Cmd: "wipe", Targets: []string{"/dev/nvme1n1"}})

	select {
	case <-wipeDoneCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timeout attesa evento done Pulizia Dischi")
	}

	// Attendi l'ingresso nella scansione post-wipe: in questo istante operationRunning DEVE essere gia' false
	select {
	case <-postScanEntered:
	case <-time.After(3 * time.Second):
		t.Fatalf("scansione post-wipe non avviata")
	}

	coord.stateMu.Lock()
	runningDuringPostScan := coord.operationRunning
	scanningDuringPostScan := coord.isScanning
	coord.stateMu.Unlock()
	if runningDuringPostScan {
		t.Fatalf("operationRunning era ancora true durante la scansione post-wipe!")
	}
	if !scanningDuringPostScan {
		t.Fatalf("isScanning atteso true mentre postScan e' attivo")
	}

	// Sblocca la scansione post-wipe e verifica che Clona immediatamente dopo Pulizia Dischi riesca
	close(releasePostScan)
	coord.waitIdle()

	coord.stateMu.Lock()
	if coord.operationRunning || coord.isScanning {
		t.Fatalf("stato residuo sporco dopo wipe: operationRunning=%v isScanning=%v", coord.operationRunning, coord.isScanning)
	}
	coord.stateMu.Unlock()

	coord.handleClone(ipcCommand{
		Cmd:          "clone",
		Source:       "/dev/nvme0n1",
		Targets:      []string{"/dev/nvme1n1"},
		MaxBatchSize: 2,
	})
	coord.waitIdle()

	evMu.Lock()
	defer evMu.Unlock()
	var sawWipeDoneOK, sawCloneDoneOK, sawScanDone bool
	for _, ev := range events {
		if ev.Type == "done" && ev.OpName == "Pulizia Dischi" && ev.Ok {
			sawWipeDoneOK = true
		}
		if ev.Type == "done" && ev.OpName == "Clonazione" {
			if !ev.Ok {
				t.Fatalf("Clonazione subito dopo wipe fallita inaspettatamente: %s", ev.Error)
			}
			sawCloneDoneOK = true
		}
		if ev.Type == "scan_done" {
			sawScanDone = true
		}
	}
	if !sawWipeDoneOK || !sawCloneDoneOK || !sawScanDone {
		t.Fatalf("eventi mancanti: wipe=%v clone=%v scan_done=%v", sawWipeDoneOK, sawCloneDoneOK, sawScanDone)
	}
}

func TestCoordinator_ScanEarlyExitAlwaysResetsIsScanningAndEmitsScanDone(t *testing.T) {
	var (
		evMu   sync.Mutex
		events []ipcEvent
	)
	var scanCalled atomic.Bool
	coord := newEngineCoordinator(func(ev ipcEvent) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
	})
	coord.scanFn = func() ([]disks.DiskInfo, error) {
		scanCalled.Store(true)
		return nil, nil
	}

	coord.stateMu.Lock()
	coord.operationRunning = true
	coord.stateMu.Unlock()

	coord.handleScan()

	coord.stateMu.Lock()
	stillScanning := coord.isScanning
	coord.stateMu.Unlock()

	if stillScanning {
		t.Fatalf("isScanning non resettato su uscita anticipata durante operazione!")
	}
	if scanCalled.Load() {
		t.Fatalf("ScanDisks non doveva essere chiamato mentre operationRunning=true")
	}

	evMu.Lock()
	defer evMu.Unlock()
	var sawWarn, sawScanDone bool
	for _, ev := range events {
		if ev.Type == "log" && ev.LogLine == "[AVVISO] Impossibile aggiornare i dischi durante un'operazione." {
			sawWarn = true
		}
		if ev.Type == "scan_done" {
			sawScanDone = true
		}
	}
	if !sawWarn || !sawScanDone {
		t.Fatalf("attesi log avviso + scan_done su uscita anticipata, got events: %+v", events)
	}
}
