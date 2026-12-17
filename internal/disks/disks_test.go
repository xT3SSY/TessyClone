package disks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSortDisksByPCIe(t *testing.T) {
	list := []DiskInfo{
		{Name: "sda", DevicePath: "/dev/sda", BusType: "SATA/AHCI", PCIeAddress: "0000:00:17.0"},
		{Name: "sdb", DevicePath: "/dev/sdb", BusType: "USB", PCIeAddress: "0000:00:14.0"},
		{Name: "nvme0n1", DevicePath: "/dev/nvme0n1", BusType: "NVMe", PCIeAddress: "0000:0a:00.0"},
		{Name: "nvme2n1", DevicePath: "/dev/nvme2n1", BusType: "NVMe", PCIeAddress: "0000:02:00.0"},
		{Name: "nvme1n1", DevicePath: "/dev/nvme1n1", BusType: "NVMe", PCIeAddress: "0000:01:00.0"},
	}

	sortDisksByPCIe(list)

	want := []string{"/dev/nvme1n1", "/dev/nvme2n1", "/dev/nvme0n1", "/dev/sda", "/dev/sdb"}
	for i, w := range want {
		if list[i].DevicePath != w {
			t.Fatalf("sorted[%d] = %s (%s), want %s", i, list[i].DevicePath, list[i].PCIeAddress, w)
		}
	}
}

func TestParseDumpe2fsUsedBytes(t *testing.T) {
	sample := `dumpe2fs 1.47.4 (12-Jan-2026)
Filesystem volume name:   LinuxRoot
Block count:              102400
Reserved block count:     5120
Free blocks:              76800
Block size:               4096
`
	got := parseDumpe2fsUsedBytes(sample, 500*1024*1024)
	want := uint64((102400 - 76800) * 4096)
	if got != want {
		t.Fatalf("parseDumpe2fsUsedBytes() = %d, want %d", got, want)
	}
}

func TestReadPCIeLinkWidthFromDir(t *testing.T) {
	dir := t.TempDir()
	// Emulate an x4 SSD sitting in an x1 slot: max_link_width=4, current_link_width=1 -> must return 1
	if err := os.WriteFile(filepath.Join(dir, "max_link_width"), []byte("4\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "current_link_width"), []byte("1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if w := readPCIeLinkWidthFromDir(dir); w != 1 {
		t.Fatalf("readPCIeLinkWidthFromDir() = %d, want 1", w)
	}

	// Emulate native x4 M.2 slot
	if err := os.WriteFile(filepath.Join(dir, "current_link_width"), []byte("4\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if w := readPCIeLinkWidthFromDir(dir); w != 4 {
		t.Fatalf("readPCIeLinkWidthFromDir() = %d, want 4", w)
	}
	if w := parsePCIeLinkWidth("255"); w != 0 {
		t.Fatalf("expected unknown width 255 -> 0, got %d", w)
	}
}

func TestHelperSleepProcess(t *testing.T) {
	role := os.Getenv("GO_WANT_DISKS_HELPER")
	switch role {
	case "sleep":
		time.Sleep(5 * time.Second)
		os.Exit(0)
	case "echo":
		_, _ = fmt.Fprintln(os.Stdout, "ok-probe")
		os.Exit(0)
	}
}

func TestRunCommandWithTimeout(t *testing.T) {
	t.Setenv("GO_WANT_DISKS_HELPER", "echo")
	out, err := RunCommandWithTimeout(2*time.Second, true, os.Args[0], "-test.run=^TestHelperSleepProcess$")
	if err != nil {
		t.Fatalf("expected fast helper to succeed, got: %v", err)
	}
	if !strings.Contains(string(out), "ok-probe") {
		t.Fatalf("expected output to contain ok-probe, got: %q", string(out))
	}

	t.Setenv("GO_WANT_DISKS_HELPER", "sleep")
	start := time.Now()
	_, err = RunCommandWithTimeout(120*time.Millisecond, true, os.Args[0], "-test.run=^TestHelperSleepProcess$")
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded on hung command, got: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected hung command killed quickly after 120ms timeout, took %v", elapsed)
	}
}
