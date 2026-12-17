package engine

import (
	"testing"

	"tessyclone/internal/disks"
)

func TestIsDiskOrPartitionOf(t *testing.T) {
	cases := []struct {
		dev, disk string
		want      bool
	}{
		{"/dev/sda", "/dev/sda", true},
		{"/dev/sda1", "/dev/sda", true},
		{"/dev/sda12", "/dev/sda", true},
		{"/dev/sdaa1", "/dev/sda", false},
		{"/dev/nvme0n1p3", "/dev/nvme0n1", true},
		{"/dev/nvme0n10", "/dev/nvme0n1", false},
		{"/dev/nvme0n10p1", "/dev/nvme0n1", false},
		{"/dev/nvme0n1p", "/dev/nvme0n1", false},
		{"/dev/mmcblk0p1", "/dev/mmcblk0", true},
	}
	for _, c := range cases {
		if got := isDiskOrPartitionOf(c.dev, c.disk); got != c.want {
			t.Errorf("isDiskOrPartitionOf(%q, %q) = %v, want %v", c.dev, c.disk, got, c.want)
		}
	}
}

func TestBytesToSectorsCeilAndSameSectorSize(t *testing.T) {
	if got := bytesToSectorsCeil(100*1024*1024, 4096); got != 25600 {
		t.Fatalf("100 MiB su 4Kn = %d settori, want 25600", got)
	}
	if got := bytesToSectorsCeil(100*1024*1024, 512); got != 204800 {
		t.Fatalf("100 MiB su 512 = %d settori, want 204800", got)
	}
	if got := bytesToSectorsCeil(4097, 4096); got != 2 {
		t.Fatalf("arrotondamento per eccesso errato: %d", got)
	}
	if !sameSectorSize(disks.DiskInfo{SectorSize: 0}, disks.DiskInfo{SectorSize: 512}) {
		t.Fatal("0 deve valere come 512")
	}
	if sameSectorSize(disks.DiskInfo{SectorSize: 512}, disks.DiskInfo{SectorSize: 4096}) {
		t.Fatal("512 e 4096 non sono uguali")
	}
}
