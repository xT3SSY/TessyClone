package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tessyclone/internal/disks"
)

func TestParseNonZeroAttrMask(t *testing.T) {
	cases := []struct {
		in     string
		wantV  uint64
		wantOk bool
	}{
		{"", 0, false},
		{"0", 0, false},
		{"0000000000000000", 0, false},
		{"0x0000000000000000", 0, false},
		{"8000000000000001", 0x8000000000000001, true},
		{"0x8000000000000001", 0x8000000000000001, true},
		{"0X8000000000000001", 0x8000000000000001, true},
		{"  8000000000000001 ", 0x8000000000000001, true},
		{"not-hex", 0, false},
	}
	for _, tc := range cases {
		gotV, gotOk := parseNonZeroAttrMask(tc.in)
		if gotV != tc.wantV || gotOk != tc.wantOk {
			t.Fatalf("parseNonZeroAttrMask(%q) = (0x%x, %v), want (0x%x, %v)", tc.in, gotV, gotOk, tc.wantV, tc.wantOk)
		}
	}
}

func TestBuildRelocateSgdiskArgs_AttributesAndGUIDs(t *testing.T) {
	win := &disks.PartitionInfo{
		Number:      3,
		StartSector: 299008,
		SectorCount: 400000,
		TypeGUID:    disks.GptDataTypeGUID,
		UniqueGUID:  "11111111-2222-3333-4444-555555555555",
		AttrFlags:   "0000000000000000",
		Name:        "Basic data partition",
	}
	winRE := &disks.PartitionInfo{
		Number:      4,
		StartSector: 699008,
		SectorCount: 100000,
		TypeGUID:    disks.GptWinReGUID,
		UniqueGUID:  "AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE",
		AttrFlags:   "8000000000000001",
		Name:        "Windows Recovery Environment",
	}

	args, newReStart, err := buildRelocateSgdiskArgs("/dev/nvme1n1", win, winRE, 2095104, 2048)
	if err != nil {
		t.Fatalf("buildRelocateSgdiskArgs failed: %v", err)
	}
	if newReStart == 0 {
		t.Fatalf("expected non-zero newWinReStart")
	}

	// Zero attributes on winPart must omit -A 3:...
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-A" && len(args[i+1]) >= 2 && args[i+1][:2] == "3:" {
			t.Fatalf("unexpected -A flag for partition 3 with zero attributes: %v", args)
		}
	}

	// Non-zero attributes 0x8000000000000001 on WinRE must set bits 0 and 63 via :set:bit
	if !slices.Contains(args, "4:set:0") || !slices.Contains(args, "4:set:63") {
		t.Fatalf("expected 4:set:0 and 4:set:63 in args: %v", args)
	}

	// Unique GUIDs must be preserved
	if !slices.Contains(args, "3:11111111-2222-3333-4444-555555555555") {
		t.Fatalf("missing preserved Windows UniqueGUID in args: %v", args)
	}
	if !slices.Contains(args, "4:AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE") {
		t.Fatalf("missing preserved WinRE UniqueGUID in args: %v", args)
	}
}

func TestHelperWimProcess(t *testing.T) {
	role := os.Getenv("GO_TESSY_WIM_ROLE")
	if role == "" {
		return
	}
	switch role {
	case "prod-fast":
		count, _ := strconv.Atoi(os.Getenv("GO_TESSY_BYTES"))
		if count <= 0 {
			count = 64 * 1024
		}
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("A"), count))
		_, _ = fmt.Fprintln(os.Stderr, "Archiving file data: 64 KiB of 64 KiB (100%) done")
		os.Exit(0)
	case "prod-trailing":
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("B"), 32*1024))
		time.Sleep(40 * time.Millisecond)
		// Additional writes after consumer closes stdin (may trigger EPIPE or succeed)
		for i := 0; i < 4; i++ {
			_, _ = os.Stdout.Write(bytes.Repeat([]byte("Z"), 64*1024))
			time.Sleep(15 * time.Millisecond)
		}
		os.Exit(0)
	case "prod-slow-infinite":
		buf := bytes.Repeat([]byte("S"), 64*1024)
		for i := 0; i < 200; i++ {
			if _, err := os.Stdout.Write(buf); err != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		os.Exit(0)
	case "cons-slow-flush":
		_, _ = io.Copy(io.Discard, os.Stdin)
		_, _ = fmt.Fprintln(os.Stdout, "Extracting file data: 64 KiB of 64 KiB (100%) done")
		// Simulate NTFS flush after EOF on stdin (must NOT be canceled!)
		time.Sleep(160 * time.Millisecond)
		_, _ = fmt.Fprintln(os.Stdout, "Done applying WIM image.")
		os.Exit(0)
	case "cons-close-early-flush":
		need := make([]byte, 16*1024)
		_, _ = io.ReadFull(os.Stdin, need)
		_ = os.Stdin.Close()
		_, _ = fmt.Fprintln(os.Stdout, "Extracting file data: 32 KiB of 32 KiB (100%) done")
		_, _ = fmt.Fprintln(os.Stdout, "Done applying WIM image.")
		// Keep flushing after closing stdin & printing Done applying WIM image.
		time.Sleep(150 * time.Millisecond)
		os.Exit(0)
	case "cons-fail-58":
		tmp := make([]byte, 8*1024)
		_, _ = os.Stdin.Read(tmp)
		_, _ = fmt.Fprintln(os.Stderr, "ERROR: Failed to set reparse data on Intel/ipfsrv: Invalid argument")
		os.Exit(58)
	case "cons-hang-silent":
		// Simula un target NVMe bloccato in loop di reset dal kernel (nessuna lettura/scrittura)
		time.Sleep(10 * time.Second)
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

func runHelperArgs(role string, bytesN int) (string, []string) {
	return os.Args[0], []string{"-test.run=^TestHelperWimDispatch$", "--", role, strconv.Itoa(bytesN)}
}

func TestHelperWimDispatch(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_DISPATCH") != "1" {
		return
	}
	idx := slices.Index(os.Args, "--")
	if idx < 0 || idx+1 >= len(os.Args) {
		os.Exit(0)
	}
	role := os.Args[idx+1]
	bytesN := 64 * 1024
	if idx+2 < len(os.Args) {
		bytesN, _ = strconv.Atoi(os.Args[idx+2])
	}
	_ = os.Setenv("GO_TESSY_WIM_ROLE", role)
	_ = os.Setenv("GO_TESSY_BYTES", strconv.Itoa(bytesN))
	TestHelperWimProcess(t)
}

func TestRunDirectWimPair_SlowConsumerFlushAfterProducerEOF(t *testing.T) {
	t.Setenv("GO_WANT_HELPER_DISPATCH", "1")
	capBin, capArgs := runHelperArgs("prod-fast", 128*1024)
	appBin, appArgs := runHelperArgs("cons-slow-flush", 0)

	var copied atomic.Uint64
	var phase atomic.Value
	err := runDirectWimPair(context.Background(), capBin, capArgs, appBin, appArgs, "/dev/src", "/dev/dst", 128*1024, &copied, &phase, func(string) {})
	if err != nil {
		t.Fatalf("expected clean exit after delayed consumer flush, got: %v", err)
	}
	if copied.Load() < 128*1024 {
		t.Fatalf("expected copied >= 128KiB, got %d", copied.Load())
	}
}

func TestRunDirectWimPair_ConsumerClosesStdinEarlyAfterDone(t *testing.T) {
	t.Setenv("GO_WANT_HELPER_DISPATCH", "1")
	capBin, capArgs := runHelperArgs("prod-trailing", 0)
	appBin, appArgs := runHelperArgs("cons-close-early-flush", 0)

	var copied atomic.Uint64
	var phase atomic.Value
	err := runDirectWimPair(context.Background(), capBin, capArgs, appBin, appArgs, "/dev/src", "/dev/dst", 64*1024, &copied, &phase, func(string) {})
	if err != nil {
		t.Fatalf("expected nil when consumer closes stdin after Done applying WIM image and exits 0, got: %v", err)
	}
}

func TestRunDirectWimPair_ConsumerRealErrorReturnsExitStatus(t *testing.T) {
	t.Setenv("GO_WANT_HELPER_DISPATCH", "1")
	capBin, capArgs := runHelperArgs("prod-slow-infinite", 0)
	appBin, appArgs := runHelperArgs("cons-fail-58", 0)

	var copied atomic.Uint64
	var phase atomic.Value
	err := runDirectWimPair(context.Background(), capBin, capArgs, appBin, appArgs, "/dev/src", "/dev/dst", 1024*1024, &copied, &phase, func(string) {})
	if err == nil {
		t.Fatalf("expected error on exit 58 consumer")
	}
	msg := err.Error()
	if !strings.Contains(msg, "58") || !strings.Contains(msg, "Failed to set reparse data") {
		t.Fatalf("expected exit status 58 and stderr detail, got: %v", msg)
	}
	if strings.Contains(msg, "context canceled") {
		t.Fatalf("unexpected context canceled mask on real error 58: %v", msg)
	}
}

func TestRunDirectWimPair_ParentContextCanceled(t *testing.T) {
	t.Setenv("GO_WANT_HELPER_DISPATCH", "1")
	capBin, capArgs := runHelperArgs("prod-slow-infinite", 0)
	appBin, appArgs := runHelperArgs("cons-slow-flush", 0)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(80 * time.Millisecond)
		cancel()
	}()

	var copied atomic.Uint64
	var phase atomic.Value
	err := runDirectWimPair(ctx, capBin, capArgs, appBin, appArgs, "/dev/src", "/dev/dst", 1024*1024, &copied, &phase, func(string) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on explicit cancel, got: %v", err)
	}
}

func TestRunMulticastPipeline_EarlyCloseAndSlowSibling(t *testing.T) {
	t.Setenv("GO_WANT_HELPER_DISPATCH", "1")
	prodBin, prodArgs := runHelperArgs("prod-trailing", 0)
	consArgsFor := func(dst string) []string {
		if dst == "/dev/dst1" {
			return []string{"-test.run=^TestHelperWimDispatch$", "--", "cons-close-early-flush", "0"}
		}
		return []string{"-test.run=^TestHelperWimDispatch$", "--", "cons-slow-flush", "0"}
	}

	var copied atomic.Uint64
	err := runMulticastPipeline(context.Background(), prodBin, prodArgs, os.Args[0], consArgsFor, []string{"/dev/dst1", "/dev/dst2"}, &copied, func(string) {}, nil, nil)
	if err != nil {
		t.Fatalf("expected multicast nil when dst1 closes stdin early after Done and dst2 flushes cleanly, got: %v", err)
	}
}

func TestRunMulticastPipeline_TargetFailureReportsExitStatus(t *testing.T) {
	t.Setenv("GO_WANT_HELPER_DISPATCH", "1")
	prodBin, prodArgs := runHelperArgs("prod-slow-infinite", 0)
	consArgsFor := func(dst string) []string {
		if dst == "/dev/dst1" {
			return []string{"-test.run=^TestHelperWimDispatch$", "--", "cons-fail-58", "0"}
		}
		return []string{"-test.run=^TestHelperWimDispatch$", "--", "cons-slow-flush", "0"}
	}

	var copied atomic.Uint64
	err := runMulticastPipeline(context.Background(), prodBin, prodArgs, os.Args[0], consArgsFor, []string{"/dev/dst1", "/dev/dst2"}, &copied, func(string) {}, nil, nil)
	if err == nil {
		t.Fatalf("expected multicast failure when dst1 exits 58")
	}
	if !strings.Contains(err.Error(), "58") {
		t.Fatalf("expected exit 58 in error, got: %v", err)
	}
}

func TestPartcloneProgressParser_IgnoresBitmapTracksCopy(t *testing.T) {
	lines := []string{
		"Partclone v0.3.47 http://partclone.org",
		"Starting to back up device (/dev/nvme0n1p3) to device (/dev/nvme1n1p3)",
		"Calculating bitmap... Please wait...",
		"Elapsed: 00:00:01, Remaining: 00:01:39, Completed:   1.00%",
		"Elapsed: 00:00:02, Remaining: 00:00:00, Completed: 100.00%",
		"Total Time: 00:00:02, 100.00% completed!",
		"done!",
		"File system:  NTFS",
		"Device size:  250.0 GB = 61035156 Blocks",
		"Space in use:  50.0 GB = 12207031 Blocks",
		"Free Space:   200.0 GB = 48828125 Blocks",
		"Block size:   4096 Byte",
		"Elapsed: 00:00:01, Remaining: 00:01:39, Completed:   1.00%,   0.00byte/sec,",
		"Elapsed: 00:00:05, Remaining: 00:00:45, Completed:  10.00%, Rate: 450.25MB/sec,",
		"Elapsed: 00:00:10, Remaining: 00:00:10, Completed:  50.00%, Rate: 480.00MB/sec,",
		"Elapsed: 00:00:20, Remaining: 00:00:00, Completed: 100.00%, Rate: 490.10MB/sec,",
		"Total Time: 00:00:20, 100.00% completed!",
		"Syncing... OK!",
	}

	var parser partcloneProgressParser
	var got []float64
	for _, ln := range lines {
		if pct, ok := parser.Feed(ln); ok {
			got = append(got, pct)
		}
	}

	want := []float64{1.00, 10.00, 50.00, 100.00}
	if !slices.Equal(got, want) {
		t.Fatalf("parsed copy percentages = %v, want %v", got, want)
	}
}

func TestPartcloneProgressParser_Ext4AndBlockFallback(t *testing.T) {
	var parser partcloneProgressParser
	for _, ln := range []string{
		"Calculating bitmap... Please wait...",
		"Elapsed: 00:00:01, Remaining: 00:00:00, Completed: 100.00%",
		"Total Time: 00:00:01, 100.00% completed!",
		"done!",
	} {
		if pct, ok := parser.Feed(ln); ok {
			t.Fatalf("expected bitmap line %q to be ignored, got pct=%v", ln, pct)
		}
	}

	if _, ok := parser.Feed("File system:  EXTFS"); ok {
		t.Fatalf("did not expect header line to emit pct")
	}
	if pct, ok := parser.Feed("current block: 250, total block: 1000"); !ok || pct != 25.0 {
		t.Fatalf("expected 25.0 from block fallback, got (%v, %v)", pct, ok)
	}
}

func TestShouldSkipPreventiveTrim(t *testing.T) {
	if !shouldSkipPreventiveTrim(disks.DiskInfo{DevicePath: "/dev/nvme1n1", TableType: "RAW"}) {
		t.Fatalf("expected RAW disk to skip preventive TRIM")
	}
	if !shouldSkipPreventiveTrim(disks.DiskInfo{DevicePath: "/dev/nvme1n1", TableType: " raw "}) {
		t.Fatalf("expected lowercase/trimmed raw disk to skip preventive TRIM")
	}
	if shouldSkipPreventiveTrim(disks.DiskInfo{DevicePath: "/dev/nvme1n1", TableType: "GPT"}) {
		t.Fatalf("expected GPT disk NOT to skip preventive TRIM")
	}
	if shouldSkipPreventiveTrim(disks.DiskInfo{DevicePath: "/dev/sda", TableType: "MBR"}) {
		t.Fatalf("expected MBR disk NOT to skip preventive TRIM")
	}
}

func TestRunMulticastPipelineEx_IsolatesFailedTargetLetsHealthyFinish(t *testing.T) {
	t.Setenv("GO_WANT_HELPER_DISPATCH", "1")
	prodBin, prodArgs := runHelperArgs("prod-trailing", 0)
	consArgsFor := func(dst string) []string {
		if dst == "/dev/dst2" {
			return []string{"-test.run=^TestHelperWimDispatch$", "--", "cons-fail-58", "0"}
		}
		return []string{"-test.run=^TestHelperWimDispatch$", "--", "cons-slow-flush", "0"}
	}

	var failedMu sync.Mutex
	var failedTargets []string
	var copied atomic.Uint64
	err := runMulticastPipelineEx(
		context.Background(),
		prodBin, prodArgs,
		os.Args[0], consArgsFor,
		[]string{"/dev/dst1", "/dev/dst2", "/dev/dst3"},
		&copied,
		func(string) {},
		nil, nil,
		func(dst string, _ error) {
			failedMu.Lock()
			failedTargets = append(failedTargets, dst)
			failedMu.Unlock()
		},
	)
	if err != nil {
		t.Fatalf("expected healthy multicast siblings to finish without fatal error, got: %v", err)
	}
	failedMu.Lock()
	defer failedMu.Unlock()
	if !slices.Equal(failedTargets, []string{"/dev/dst2"}) {
		t.Fatalf("expected only /dev/dst2 failed, got: %v", failedTargets)
	}
}

func TestRunMulticastPipelineEx_AllTargetsFailReturnsError(t *testing.T) {
	t.Setenv("GO_WANT_HELPER_DISPATCH", "1")
	prodBin, prodArgs := runHelperArgs("prod-slow-infinite", 0)
	consArgsFor := func(dst string) []string {
		return []string{"-test.run=^TestHelperWimDispatch$", "--", "cons-fail-58", "0"}
	}

	var failedMu sync.Mutex
	failedMap := make(map[string]bool)
	var copied atomic.Uint64
	err := runMulticastPipelineEx(
		context.Background(),
		prodBin, prodArgs,
		os.Args[0], consArgsFor,
		[]string{"/dev/dst1", "/dev/dst2"},
		&copied,
		func(string) {},
		nil, nil,
		func(dst string, _ error) {
			failedMu.Lock()
			failedMap[dst] = true
			failedMu.Unlock()
		},
	)
	if err == nil {
		t.Fatalf("expected error when all multicast targets fail")
	}
	failedMu.Lock()
	defer failedMu.Unlock()
	if !failedMap["/dev/dst1"] || !failedMap["/dev/dst2"] {
		t.Fatalf("expected both targets reported failed, got: %v", failedMap)
	}
}

type fakeFaultyRawSink struct {
	buf          bytes.Buffer
	writeCount   int
	failOnWrite  int
	failOnSync   bool
	closed       atomic.Bool
	writeAfterFl atomic.Bool
}

func (s *fakeFaultyRawSink) Write(p []byte) (int, error) {
	if s.closed.Load() {
		s.writeAfterFl.Store(true)
		return 0, syscall.EIO
	}
	s.writeCount++
	if s.failOnWrite > 0 && s.writeCount >= s.failOnWrite {
		return 0, syscall.EIO
	}
	return s.buf.Write(p)
}

func (s *fakeFaultyRawSink) Sync() error {
	if s.closed.Load() {
		return syscall.EIO
	}
	if s.failOnSync {
		return syscall.EIO
	}
	return nil
}

func (s *fakeFaultyRawSink) Close() error {
	s.closed.Store(true)
	return nil
}

func TestMulticastRawBlockWithOpener_WriteAndSyncErrorIsolation(t *testing.T) {
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "src.bin")
	payload := bytes.Repeat([]byte{0x5A, 0xA5, 0x3C, 0xC3}, 2*1024*1024) // 8 MB -> 2 chunks (min chunk 4 MB)
	if err := os.WriteFile(srcFile, payload, 0644); err != nil {
		t.Fatalf("WriteFile src failed: %v", err)
	}

	sinks := map[string]*fakeFaultyRawSink{
		"/dev/dst1": {},
		"/dev/dst2": {failOnWrite: 2},
		"/dev/dst3": {failOnSync: true},
		"/dev/dst4": {},
	}
	var failMu sync.Mutex
	var failedList []string
	var copied atomic.Uint64

	// With expectedBytes = 4*1024*1024, chunk size is 4 MB so 8 MB payload exercises 2 writes + final Sync.
	err := multicastRawBlockWithOpener(
		context.Background(),
		srcFile,
		[]string{"/dev/dst1", "/dev/dst2", "/dev/dst3", "/dev/dst4"},
		4*1024*1024,
		&copied,
		func(string) {},
		func(dst string, _ error) {
			failMu.Lock()
			failedList = append(failedList, dst)
			failMu.Unlock()
		},
		func(dst string) (rawDestSink, error) {
			return sinks[dst], nil
		},
	)
	if err != nil {
		t.Fatalf("expected healthy sinks (/dev/dst1, /dev/dst4) to succeed, got: %v", err)
	}
	if !bytes.Equal(sinks["/dev/dst1"].buf.Bytes(), payload) || !bytes.Equal(sinks["/dev/dst4"].buf.Bytes(), payload) {
		t.Fatalf("healthy targets did not receive identical 8MB payload")
	}
	if sinks["/dev/dst2"].writeAfterFl.Load() {
		t.Fatalf("/dev/dst2 should have been removed/closed immediately after Write I/O error")
	}
	if !slices.Contains(failedList, "/dev/dst2") || !slices.Contains(failedList, "/dev/dst3") || len(failedList) != 2 {
		t.Fatalf("expected exact failed targets [/dev/dst2, /dev/dst3], got: %v", failedList)
	}
}

func TestSplitTargetBatches(t *testing.T) {
	mk := func(n int) []disks.DiskInfo {
		out := make([]disks.DiskInfo, n)
		for i := range out {
			out[i] = disks.DiskInfo{DevicePath: fmt.Sprintf("/dev/nvme%dn1", i+1)}
		}
		return out
	}

	// 4 disks with maxBatchSize=2 -> 2 consecutive batches of 2
	b4 := splitTargetBatches(mk(4), 2)
	if len(b4) != 2 || len(b4[0]) != 2 || len(b4[1]) != 2 {
		t.Fatalf("expected [2, 2] batches for 4 disks, got %d batches", len(b4))
	}
	// 3 disks with maxBatchSize=2 -> batches of [2, 1]
	b3 := splitTargetBatches(mk(3), 2)
	if len(b3) != 2 || len(b3[0]) != 2 || len(b3[1]) != 1 {
		t.Fatalf("expected [2, 1] batches for 3 disks, got %v", b3)
	}
	// maxBatchSize=0 -> single simultaneous batch of 4
	bAll := splitTargetBatches(mk(4), 0)
	if len(bAll) != 1 || len(bAll[0]) != 4 {
		t.Fatalf("expected 1 simultaneous batch of 4 for maxBatchSize=0, got %d", len(bAll))
	}
}

func TestSplitTargetBatches_SmartOrderingPrioritizesNativeM2OverX1(t *testing.T) {
	targets := []disks.DiskInfo{
		{Name: "nvme1n1", DevicePath: "/dev/nvme1n1", BusType: "NVME", PCIeAddress: "0000:01:00.0", PCIeLinkWidth: 4},
		{Name: "nvme2n1", DevicePath: "/dev/nvme2n1", BusType: "NVME", PCIeAddress: "0000:02:00.0", PCIeLinkWidth: 1}, // adattatore PCIe x1
		{Name: "nvme3n1", DevicePath: "/dev/nvme3n1", BusType: "NVME", PCIeAddress: "0000:03:00.0", PCIeLinkWidth: 4},
		{Name: "nvme4n1", DevicePath: "/dev/nvme4n1", BusType: "NVME", PCIeAddress: "0000:04:00.0", PCIeLinkWidth: 1}, // adattatore PCIe x1
	}

	batches := splitTargetBatches(targets, 2)
	if len(batches) != 2 || len(batches[0]) != 2 || len(batches[1]) != 2 {
		t.Fatalf("expected [2, 2] batches, got %+v", batches)
	}
	if batches[0][0].DevicePath != "/dev/nvme1n1" || batches[0][1].DevicePath != "/dev/nvme3n1" {
		t.Fatalf("expected batch 1 to pair native M.2 x4 slots [nvme1n1, nvme3n1], got [%s, %s]",
			batches[0][0].DevicePath, batches[0][1].DevicePath)
	}
	if batches[1][0].DevicePath != "/dev/nvme2n1" || batches[1][1].DevicePath != "/dev/nvme4n1" {
		t.Fatalf("expected batch 2 to pair PCIe x1 adapters [nvme2n1, nvme4n1], got [%s, %s]",
			batches[1][0].DevicePath, batches[1][1].DevicePath)
	}

	// Verify mixed SATA/USB/x1/native order + fallback when maxBatchSize=0 preserves original slice order
	mixed := []disks.DiskInfo{
		{Name: "sda", DevicePath: "/dev/sda", BusType: "USB"},
		{Name: "nvme2n1", DevicePath: "/dev/nvme2n1", BusType: "NVME", PCIeLinkWidth: 1},
		{Name: "sdb", DevicePath: "/dev/sdb", BusType: "SATA"},
		{Name: "nvme3n1", DevicePath: "/dev/nvme3n1", BusType: "NVME", PCIeLinkWidth: 2},
		{Name: "nvme1n1", DevicePath: "/dev/nvme1n1", BusType: "NVME", PCIeLinkWidth: 4},
	}
	mb := splitTargetBatches(mixed, 2)
	if len(mb) != 3 {
		t.Fatalf("expected 3 batches, got %d", len(mb))
	}
	if mb[0][0].DevicePath != "/dev/nvme1n1" || mb[0][1].DevicePath != "/dev/nvme3n1" {
		t.Fatalf("expected [nvme1n1(x4), nvme3n1(x2)] in batch 1, got [%s, %s]", mb[0][0].DevicePath, mb[0][1].DevicePath)
	}
	if mb[1][0].DevicePath != "/dev/nvme2n1" || mb[1][1].DevicePath != "/dev/sdb" {
		t.Fatalf("expected [nvme2n1(x1), sdb(SATA)] in batch 2, got [%s, %s]", mb[1][0].DevicePath, mb[1][1].DevicePath)
	}
	if mb[2][0].DevicePath != "/dev/sda" {
		t.Fatalf("expected [sda(USB)] in batch 3, got [%s]", mb[2][0].DevicePath)
	}
	single := splitTargetBatches(mixed, 0)
	if len(single) != 1 || single[0][0].DevicePath != "/dev/sda" {
		t.Fatalf("maxBatchSize=0 must preserve caller order without smart reordering")
	}

	// Verify maxBatchSize=1 (1 alla volta (Sicura)) yields 1 disk per batch prioritizing native M.2 first
	seq := splitTargetBatches(targets, 1)
	if len(seq) != 4 {
		t.Fatalf("expected 4 single-disk batches for maxBatchSize=1, got %d", len(seq))
	}
	wantSeq := []string{"/dev/nvme1n1", "/dev/nvme3n1", "/dev/nvme2n1", "/dev/nvme4n1"}
	for i, w := range wantSeq {
		if len(seq[i]) != 1 || seq[i][0].DevicePath != w {
			t.Fatalf("seq batch %d = %+v, want [%s]", i, seq[i], w)
		}
	}
}

func TestRunMulticastPipelineWithTimeout_ExpelsStalledTarget(t *testing.T) {
	t.Setenv("GO_WANT_HELPER_DISPATCH", "1")
	prodBin, prodArgs := runHelperArgs("prod-fast", 8*1024*1024)
	consArgsFor := func(dst string) []string {
		if dst == "/dev/dst2" {
			return []string{"-test.run=^TestHelperWimDispatch$", "--", "cons-hang-silent", "0"}
		}
		return []string{"-test.run=^TestHelperWimDispatch$", "--", "cons-slow-flush", "0"}
	}

	var failMu sync.Mutex
	failedErrs := make(map[string]error)
	var copied atomic.Uint64
	start := time.Now()
	err := runMulticastPipelineWithTimeout(
		context.Background(),
		prodBin, prodArgs,
		os.Args[0], consArgsFor,
		[]string{"/dev/dst1", "/dev/dst2", "/dev/dst3"},
		&copied,
		func(string) {},
		nil, nil,
		func(dst string, ferr error) {
			failMu.Lock()
			failedErrs[dst] = ferr
			failMu.Unlock()
		},
		450*time.Millisecond,
	)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("expected healthy multicast siblings to finish cleanly after stalled target expulsion, got: %v", err)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("stalled target should have been expelled quickly, took %v", elapsed)
	}
	failMu.Lock()
	defer failMu.Unlock()
	if len(failedErrs) != 1 || failedErrs["/dev/dst2"] == nil {
		t.Fatalf("expected only /dev/dst2 to time out, got: %+v", failedErrs)
	}
	if !errors.Is(failedErrs["/dev/dst2"], errTargetTimeoutNVMe) {
		t.Fatalf("expected errTargetTimeoutNVMe on /dev/dst2, got: %v", failedErrs["/dev/dst2"])
	}
	if got := formatTargetFailStatus(failedErrs["/dev/dst2"]); got != "ERRORE (Timeout NVMe)" {
		t.Fatalf("formatTargetFailStatus = %q, want ERRORE (Timeout NVMe)", got)
	}
}

type stallingMockRawSink struct {
	mu         sync.Mutex
	buf        bytes.Buffer
	writeDelay time.Duration
	syncDelay  time.Duration
	closeOnce  sync.Once
	closedCh   chan struct{}
}

func newStallingMockRawSink(writeDelay, syncDelay time.Duration) *stallingMockRawSink {
	return &stallingMockRawSink{
		writeDelay: writeDelay,
		syncDelay:  syncDelay,
		closedCh:   make(chan struct{}),
	}
}

func (s *stallingMockRawSink) Write(p []byte) (int, error) {
	if s.writeDelay > 0 {
		select {
		case <-time.After(s.writeDelay):
		case <-s.closedCh:
			return 0, syscall.EIO
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *stallingMockRawSink) Sync() error {
	if s.syncDelay > 0 {
		select {
		case <-time.After(s.syncDelay):
		case <-s.closedCh:
			return syscall.EIO
		}
	}
	return nil
}

func (s *stallingMockRawSink) Close() error {
	s.closeOnce.Do(func() { close(s.closedCh) })
	return nil
}

func TestMulticastRawBlockWithOptions_TimeoutOnStalledWriteAndSync(t *testing.T) {
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "src.bin")
	payload := bytes.Repeat([]byte{0x12, 0x34, 0x56, 0x78}, 2*1024*1024) // 8 MB -> 2 chunk da 4 MB
	if err := os.WriteFile(srcFile, payload, 0644); err != nil {
		t.Fatalf("WriteFile src failed: %v", err)
	}

	sinks := map[string]*stallingMockRawSink{
		"/dev/dst1": newStallingMockRawSink(0, 0),
		"/dev/dst2": newStallingMockRawSink(4*time.Second, 0),
		"/dev/dst3": newStallingMockRawSink(0, 4*time.Second),
		"/dev/dst4": newStallingMockRawSink(0, 0),
	}
	var failMu sync.Mutex
	failedErrs := make(map[string]error)
	var copied atomic.Uint64

	start := time.Now()
	err := multicastRawBlockWithOptions(
		context.Background(),
		srcFile,
		[]string{"/dev/dst1", "/dev/dst2", "/dev/dst3", "/dev/dst4"},
		4*1024*1024,
		&copied,
		func(string) {},
		func(dst string, ferr error) {
			failMu.Lock()
			failedErrs[dst] = ferr
			failMu.Unlock()
		},
		func(dst string) (rawDestSink, error) {
			return sinks[dst], nil
		},
		150*time.Millisecond,
	)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("expected healthy raw sinks (/dev/dst1, /dev/dst4) to succeed, got: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected stalled sinks expelled within timeout window, took %v", elapsed)
	}
	if !bytes.Equal(sinks["/dev/dst1"].buf.Bytes(), payload) || !bytes.Equal(sinks["/dev/dst4"].buf.Bytes(), payload) {
		t.Fatalf("healthy targets did not receive exact 8MB payload")
	}
	failMu.Lock()
	defer failMu.Unlock()
	if len(failedErrs) != 2 || failedErrs["/dev/dst2"] == nil || failedErrs["/dev/dst3"] == nil {
		t.Fatalf("expected exact timed out targets [/dev/dst2, /dev/dst3], got: %+v", failedErrs)
	}
	for dst, ferr := range failedErrs {
		if !errors.Is(ferr, errTargetTimeoutNVMe) || formatTargetFailStatus(ferr) != "ERRORE (Timeout NVMe)" {
			t.Fatalf("expected ERRORE (Timeout NVMe) on %s, got: %v", dst, ferr)
		}
	}
}
