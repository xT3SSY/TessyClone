package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tessyclone/internal/disks"
)

func TestBuildReportText_ContainsAllRequiredSections(t *testing.T) {
	start := time.Date(2026, 12, 3, 17, 45, 0, 0, time.UTC)
	end := start.Add(42 * time.Second)

	data := CloneReportData{
		StartTime:   start,
		EndTime:     end,
		Outcome:     "ERRORE",
		ErrorDetail: "ntfsresize su /dev/nvme1n1p3 fallito: exit status 1",
		BytesCopied: 64 * 1024 * 1024 * 1024,
		AvgSpeedMBs: 1560.4,
		Source: disks.DiskInfo{
			DevicePath:  "/dev/nvme0n1",
			Model:       "Samsung SSD 980 PRO 500GB",
			PCIeAddress: "0000:01:00.0",
			BusType:     "NVMe",
			TableType:   "GPT",
			TotalBytes:  500 * 1024 * 1024 * 1024,
		},
		Targets: []disks.DiskInfo{
			{
				DevicePath:  "/dev/nvme1n1",
				Model:       "WD Blue SN580 1TB",
				PCIeAddress: "0000:02:00.0",
				BusType:     "NVMe",
				TotalBytes:  1000 * 1024 * 1024 * 1024,
			},
			{
				DevicePath:  "/dev/sda",
				Model:       "Crucial BX500",
				PCIeAddress: "0000:00:17.0",
				BusType:     "SATA/AHCI",
				TotalBytes:  500 * 1024 * 1024 * 1024,
			},
		},
		TargetStatuses: map[string]string{
			"/dev/nvme1n1": "ERRORE (ntfsresize)",
			"/dev/sda":     "Completato (OK)",
		},
		ConsoleLogs: []string{
			"[17:45:01] [DIRECT NTFS -b] /dev/nvme0n1p3 -> /dev/nvme1n1p3",
			"[17:45:41] [ERRORE] ntfsresize su /dev/nvme1n1p3 fallito: exit status 1",
		},
	}

	txt := BuildReportText(data, "NAME MODEL SIZE PTTYPE FSTYPE MOUNTPOINT\nnvme0n1 Samsung 465.8G gpt", "[    1.234] nvme nvme0: pci function 0000:01:00.0")

	required := []string{
		"TessyClone v2 (Linux UEFI Edition)",
		"Parametri Kernel:",
		"Velocita' Media : 1560.4 MB/s",
		"0000:01:00.0",
		"0000:02:00.0",
		"Esito: ERRORE (ERRORE (ntfsresize))",
		"Esito: OK (Completato (OK))",
		"LOG COMPLETO CONSOLE",
		"[ERRORE] ntfsresize su /dev/nvme1n1p3 fallito",
		"DIAGNOSTICA DI SISTEMA: lsblk -o NAME,MODEL,SIZE,PTTYPE,FSTYPE,MOUNTPOINT",
		"DIAGNOSTICA DI SISTEMA: dmesg (nvme|blk|I/O error|pcie|reset)",
		"nvme nvme0: pci function 0000:01:00.0",
	}
	for _, needle := range required {
		if !strings.Contains(txt, needle) {
			t.Fatalf("report text missing %q\n---\n%s", needle, txt)
		}
	}
}

func TestPartcloneToolForFS(t *testing.T) {
	cases := []struct {
		fs        string
		wantTool  string
		wantLabel string
		wantOK    bool
	}{
		{"ntfs", "partclone.ntfs", "NTFS", true},
		{"ext4", "partclone.ext4", "EXT4", true},
		{"ext3", "partclone.ext4", "EXT3", true},
		{"ext2", "partclone.ext4", "EXT2", true},
		{"EXT4", "partclone.ext4", "EXT4", true},
		{"vfat", "", "", false},
		{"", "", "", false},
	}
	for _, tc := range cases {
		tool, lbl, ok := partcloneToolForFS(tc.fs)
		if tool != tc.wantTool || lbl != tc.wantLabel || ok != tc.wantOK {
			t.Fatalf("partcloneToolForFS(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.fs, tool, lbl, ok, tc.wantTool, tc.wantLabel, tc.wantOK)
		}
	}
}

func TestParseWimProgressLine(t *testing.T) {
	u, ok := parseWimProgressLine("42 MiB scanned (120 files, 18 directories)")
	if !ok || u.kind != "scan" || u.curBytes != 42*1024*1024 {
		t.Fatalf("unexpected scan parse: %+v, ok=%v", u, ok)
	}

	u, ok = parseWimProgressLine("Archiving file data: 12 MiB of 20 MiB (60%) done")
	if !ok || u.kind != "archive" || u.pct != 60 || u.curBytes != 12*1024*1024 || u.totalBytes != 20*1024*1024 {
		t.Fatalf("unexpected archive parse: %+v, ok=%v", u, ok)
	}

	u, ok = parseWimProgressLine("Extracting file data: 15 GiB of 30 GiB (50%) done")
	if !ok || u.kind != "extract" || u.pct != 50 || u.curBytes != 15*1024*1024*1024 || u.totalBytes != 30*1024*1024*1024 {
		t.Fatalf("unexpected extract parse: %+v, ok=%v", u, ok)
	}
}

func TestEnsureWimCaptureConfig(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "wimcapture.cfg")
	if err := ensureWimCaptureConfig(cfgPath); err != nil {
		t.Fatalf("ensureWimCaptureConfig failed: %v", err)
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	got := string(data)
	wantLines := []string{
		"[ExclusionList]",
		`\hiberfil.sys`,
		`\pagefile.sys`,
		`\swapfile.sys`,
		`\$ntfs.log`,
		`\System Volume Information`,
		`\$Recycle.Bin`,
		`\Windows\CSC`,
		`\Windows\ServiceProfiles\LocalService\AppData\Local\Intel\ipfsrv\*`,
		`*.dptf`,
	}
	for _, want := range wantLines {
		if !strings.Contains(got, want) {
			t.Fatalf("config missing %q:\n%s", want, got)
		}
	}
}

func TestFilterDmesgDiagnostics_ExcludesLostAsyncPageWritePreservesCritical(t *testing.T) {
	var b strings.Builder
	b.WriteString("[    0.000000] DMAR: IOMMU disabled\n")
	b.WriteString("[   12.345678] nvme nvme1: controller is down; will reset: CSTS=0xffffffff, PCI_STATUS=0x10\n")
	b.WriteString("[   12.346000] pcieport 0000:00:1c.0: AER: Uncorrected (Fatal) error received\n")
	b.WriteString("[   12.350000] nvme 0000:02:00.0: Disabling device\n")
	for i := 0; i < 200; i++ {
		b.WriteString("[   12.400000] blk_update_request: I/O error, dev nvme1n1, sector 1024\n")
		b.WriteString("[   12.400001] Buffer I/O error on dev nvme1n1, logical block 128, lost async page write\n")
	}
	b.WriteString("[   15.000000] nvme nvme1: I/O tag 12 timeout\n")

	out := filterDmesgDiagnostics(b.String())
	if strings.Contains(strings.ToLower(out), "lost async page write") {
		t.Fatalf("expected 'lost async page write' lines to be excluded, got:\n%s", out)
	}
	for _, critical := range []string{
		"DMAR: IOMMU disabled",
		"controller is down",
		"CSTS=0xffffffff",
		"AER: Uncorrected",
		"Disabling device",
		"I/O tag 12 timeout",
	} {
		if !strings.Contains(out, critical) {
			t.Fatalf("expected critical line %q preserved in dmesg report, got:\n%s", critical, out)
		}
	}
}

func TestWriteReportFile_ReplacesAndKeepsSingleReport(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "Report_2026-12-01_10-00-00.txt")
	if err := os.WriteFile(old, []byte("vecchio"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeReportFile(dir, reportFileName, []byte("primo")); err != nil {
		t.Fatal(err)
	}
	if err := writeReportFile(dir, reportFileName, []byte("ultimo")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != reportFileName {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("attesi solo %s, trovati %v", reportFileName, names)
	}
	data, _ := os.ReadFile(filepath.Join(dir, reportFileName))
	if string(data) != "ultimo" {
		t.Fatalf("contenuto = %q, atteso l'ultimo report", data)
	}
}
