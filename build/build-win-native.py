#!/usr/bin/env python3
"""
Costruttore nativo Windows 11 per TessyClone v2 (Linux UEFI Edition).
Permette di costruire l'initramfs Alpine compresso con zstd, il bootloader GRUB2 UEFI x86_64
e l'immagine avviabile TessyClone_Linux_x64.iso anche senza WSL2 o Docker installati.
"""

import io
import os
import re
import shutil
import struct
import subprocess
import tarfile
import urllib.request
import zipfile
from pathlib import Path

ALPINE_BRANCH = "v3.24"
ALPINE_MIRROR = f"https://dl-cdn.alpinelinux.org/alpine/{ALPINE_BRANCH}"
GRUB_WIN_URL = "https://ftp.gnu.org/gnu/grub/grub-2.12-for-windows.zip"
ZIG_VERSION = "0.15.2"
ZIG_WIN_URL = f"https://ziglang.org/download/{ZIG_VERSION}/zig-x86_64-windows-{ZIG_VERSION}.zip"

ROOT_PACKAGES = [
    "alpine-baselayout-data",
    "alpine-baselayout",
    "musl",
    "busybox",
    "kmod",
    "sdl2",
    "partclone",
    "ntfs-3g",
    "ntfs-3g-progs",
    "wimlib",
    "sgdisk",
    "wipefs",
    "lsblk",
    "blkid",
    "sfdisk",
    "partx",
    "findmnt",
    "util-linux-misc",
    "parted",
    "dosfstools",
    "e2fsprogs",
    "e2fsprogs-extra",
    "ncurses-terminfo-base",
]

KEEP_MODULE_PATTERNS = (
    "kernel/drivers/nvme/host/",
    "kernel/drivers/nvme/common/",
    "kernel/drivers/pci/controller/vmd",
    "kernel/drivers/ata/",
    "kernel/drivers/scsi/scsi_mod",
    "kernel/drivers/scsi/sd_mod",
    "kernel/drivers/scsi/sg",
    "kernel/drivers/usb/common/",
    "kernel/drivers/usb/core/",
    "kernel/drivers/usb/host/",
    "kernel/drivers/usb/storage/",
    "kernel/drivers/usb/typec/",
    "kernel/drivers/usb/roles/",
    "kernel/drivers/thunderbolt/",
    "kernel/drivers/extcon/",
    "kernel/drivers/platform/x86/intel/wmi/",
    "kernel/drivers/hid/",
    "kernel/drivers/input/mouse/",
    "kernel/drivers/input/keyboard/",
    "kernel/drivers/input/serio/",
    "kernel/drivers/input/evdev",
    "kernel/drivers/input/mousedev",
    "kernel/drivers/i2c/busses/",
    "kernel/fs/fuse/",
    "kernel/fs/fat/",
    "kernel/fs/exfat/",
    "kernel/fs/ext4/",
    "kernel/fs/jbd2/",
    "kernel/fs/mbcache",
    "kernel/fs/nls/",
)

EXCLUDE_PREFIXES = (
    ".PKGINFO",
    ".SIGN.",
    ".pre-install",
    ".post-install",
    ".pre-upgrade",
    ".post-upgrade",
    ".pre-deinstall",
    ".post-deinstall",
    ".trigger",
    "usr/share/doc/",
    "usr/share/man/",
    "usr/share/info/",
    "usr/include/",
    "var/cache/",
)


def download_cached(url: str, dst: Path) -> Path:
    dst.parent.mkdir(parents=True, exist_ok=True)
    if dst.exists() and dst.stat().st_size > 0:
        return dst
    print(f"  [Scaricamento] {url} ...")
    tmp = dst.with_suffix(dst.suffix + ".tmp")
    req = urllib.request.Request(url, headers={"User-Agent": "TessyClone-Builder/2.0"})
    with urllib.request.urlopen(req, timeout=120) as resp, open(tmp, "wb") as out:
        shutil.copyfileobj(resp, out)
    tmp.replace(dst)
    return dst


def ensure_zig(cache_dir: Path) -> Path:
    zig_exe_env = shutil.which("zig")
    if zig_exe_env:
        return Path(zig_exe_env)
    zig_root = cache_dir / f"zig-{ZIG_VERSION}"
    zig_exe = zig_root / f"zig-x86_64-windows-{ZIG_VERSION}" / "zig.exe"
    if zig_exe.exists():
        return zig_exe
    zig_zip = download_cached(ZIG_WIN_URL, cache_dir / f"zig-x86_64-windows-{ZIG_VERSION}.zip")
    print(f"  [Estrazione] Zig {ZIG_VERSION} ...")
    with zipfile.ZipFile(zig_zip, "r") as zf:
        zf.extractall(zig_root)
    if not zig_exe.exists():
        found = list(zig_root.rglob("zig.exe"))
        if not found:
            raise FileNotFoundError("zig.exe non trovato dopo estrazione")
        zig_exe = found[0]
    return zig_exe


def prepare_cpp_sysroot(pkgs: dict, apks_cache: Path, sysroot_dir: Path) -> Path:
    marker = sysroot_dir / ".ready_v2"
    if marker.exists():
        return sysroot_dir
    if sysroot_dir.exists():
        shutil.rmtree(sysroot_dir)
    sysroot_dir.mkdir(parents=True, exist_ok=True)

    dev_pkgs = ["linux-headers", "libdrm-dev", "sdl2", "sdl2-dev"]
    sdl2_real_so = None
    for pname in dev_pkgs:
        p = pkgs[pname]
        fname = f"{p['P']}-{p['V']}.apk"
        apk_path = download_cached(f"{ALPINE_MIRROR}/{p['_repo']}/x86_64/{fname}", apks_cache / fname)
        with tarfile.open(apk_path, "r:gz") as tf:
            for m in tf.getmembers():
                rel = m.name.lstrip("./")
                if not rel or not (rel.startswith("usr/include/") or rel.startswith("usr/lib/libSDL2")):
                    continue
                dst = sysroot_dir / rel
                if m.isdir():
                    dst.mkdir(parents=True, exist_ok=True)
                elif m.isreg():
                    dst.parent.mkdir(parents=True, exist_ok=True)
                    data = tf.extractfile(m).read()
                    dst.write_bytes(data)
                    if "libSDL2-2.0.so.0." in rel:
                        sdl2_real_so = data

    if sdl2_real_so:
        lib_dir = sysroot_dir / "usr" / "lib"
        lib_dir.mkdir(parents=True, exist_ok=True)
        (lib_dir / "libSDL2-2.0.so.0").write_bytes(sdl2_real_so)
        (lib_dir / "libSDL2.so").write_bytes(sdl2_real_so)

    marker.write_text("ok\n", encoding="utf-8")
    return sysroot_dir


def find_tool(candidates: list[str]) -> str:
    for c in candidates:
        p = shutil.which(c)
        if p:
            return p
        if Path(c).exists():
            return c
    raise FileNotFoundError(f"Strumento richiesto non trovato: {candidates}")


def parse_apk_index(index_gz: bytes, repo: str, pkgs: dict, provides: dict):
    with tarfile.open(fileobj=io.BytesIO(index_gz), mode="r:gz") as tf:
        raw = tf.extractfile("APKINDEX").read().decode("utf-8", errors="replace")
    for block in raw.split("\n\n"):
        d = {}
        for line in block.splitlines():
            if ":" in line:
                k, v = line.split(":", 1)
                d[k] = v
        name = d.get("P")
        if not name:
            continue
        d["_repo"] = repo
        pkgs[name] = d
        provides.setdefault(name, name)
        for prov in d.get("p", "").split():
            base = re.split(r"[=<>~]", prov)[0]
            # Preferisci busybox per /bin/sh rispetto a dash
            if base not in provides or name == "busybox":
                provides[base] = name


def resolve_packages(roots: list[str], pkgs: dict, provides: dict) -> list[dict]:
    selected_names: list[str] = []
    visited = set()
    queue = list(roots)
    while queue:
        req = queue.pop(0)
        base = re.split(r"[=<>~]", req.lstrip("!"))[0]
        if req.startswith("!") or base in ("cmd:scanelf",):
            continue
        pkg_name = base if base in pkgs else provides.get(base)
        if not pkg_name or pkg_name not in pkgs:
            continue
        if pkg_name.endswith(("-doc", "-dev")) or pkg_name in ("tzdata",):
            continue
        if pkg_name in visited:
            continue
        visited.add(pkg_name)
        selected_names.append(pkg_name)
        for dep in pkgs[pkg_name].get("D", "").split():
            if not dep.startswith("!"):
                queue.append(dep)

    # Estrai busybox per primo e kmod/partclone dopo cosi' /sbin/modprobe punta a kmod
    ordered = []
    for priority in ("alpine-baselayout-data", "alpine-baselayout", "musl", "busybox"):
        if priority in visited:
            ordered.append(pkgs[priority])
    for n in selected_names:
        if n not in ("alpine-baselayout-data", "alpine-baselayout", "musl", "busybox"):
            ordered.append(pkgs[n])
    return ordered


class CpioBuilder:
    def __init__(self):
        self.entries: dict[str, dict] = {}

    def ensure_parent_dirs(self, norm_path: str):
        parts = norm_path.split("/")
        for i in range(1, len(parts)):
            d = "/".join(parts[:i])
            if d and d not in self.entries:
                self.add_dir(d, 0o755)

    def add_dir(self, path: str, mode: int = 0o755):
        p = path.strip("/")
        if not p or p == ".":
            return
        self.ensure_parent_dirs(p)
        if p not in self.entries:
            self.entries[p] = {"mode": 0o040000 | (mode & 0o7777), "data": b"", "rdev": (0, 0), "nlink": 2}

    def add_file(self, path: str, data: bytes, mode: int = 0o644):
        p = path.strip("/")
        if not p:
            return
        self.ensure_parent_dirs(p)
        self.entries[p] = {"mode": 0o100000 | (mode & 0o7777), "data": data, "rdev": (0, 0), "nlink": 1}

    def add_symlink(self, path: str, target: str):
        p = path.strip("/")
        if not p:
            return
        self.ensure_parent_dirs(p)
        self.entries[p] = {"mode": 0o120000 | 0o777, "data": target.encode("utf-8"), "rdev": (0, 0), "nlink": 1}

    def add_chrdev(self, path: str, mode: int, major: int, minor: int):
        p = path.strip("/")
        self.ensure_parent_dirs(p)
        self.entries[p] = {"mode": 0o020000 | (mode & 0o7777), "data": b"", "rdev": (major, minor), "nlink": 1}

    def write_cpio(self, out_path: Path):
        ino = 1
        with open(out_path, "wb") as out:
            for name in sorted(self.entries.keys()):
                ent = self.entries[name]
                self._write_entry(out, ino, name, ent["mode"], ent["nlink"], ent["rdev"][0], ent["rdev"][1], ent["data"])
                ino += 1
            self._write_entry(out, 0, "TRAILER!!!", 0, 1, 0, 0, b"")
            pos = out.tell()
            rem = pos % 512
            if rem != 0:
                out.write(b"\x00" * (512 - rem))

    @staticmethod
    def _write_entry(out, ino: int, name: str, mode: int, nlink: int, rmaj: int, rmin: int, data: bytes):
        name_bytes = name.encode("utf-8") + b"\x00"
        header = (
            f"070701"
            f"{ino:08X}"
            f"{mode:08X}"
            f"{0:08X}"
            f"{0:08X}"
            f"{nlink:08X}"
            f"{0:08X}"
            f"{len(data):08X}"
            f"{0:08X}"
            f"{0:08X}"
            f"{rmaj:08X}"
            f"{rmin:08X}"
            f"{len(name_bytes):08X}"
            f"{0:08X}"
        ).encode("ascii")
        out.write(header)
        out.write(name_bytes)
        hdr_pad = (4 - ((len(header) + len(name_bytes)) % 4)) % 4
        if hdr_pad:
            out.write(b"\x00" * hdr_pad)
        if data:
            out.write(data)
            data_pad = (4 - (len(data) % 4)) % 4
            if data_pad:
                out.write(b"\x00" * data_pad)


def build_fat16_efiboot_img(bootx64_bytes: bytes, out_img: Path):
    """Genera un'immagine FAT16 valida da 4 MB (8192 settori, >4085 cluster) contenente /EFI/BOOT/BOOTX64.EFI."""
    total_sectors = 8192  # 4 MB -> 8095 cluster dati (FAT16 valido secondo specifica Microsoft >= 4085)
    bytes_per_sector = 512
    spc = 1
    reserved = 1
    num_fats = 2
    root_entries = 512
    root_dir_sectors = (root_entries * 32) // bytes_per_sector  # 32
    sectors_per_fat = 32
    data_start_sector = reserved + num_fats * sectors_per_fat + root_dir_sectors  # 97

    img = bytearray(total_sectors * bytes_per_sector)

    # Boot Sector (BPB FAT16)
    boot = bytearray(512)
    boot[0:3] = b"\xEB\x3C\x90"
    boot[3:11] = b"TESSYOS "
    struct.pack_into("<HBHBHHBHHHII", boot, 11,
                     bytes_per_sector, spc, reserved, num_fats, root_entries,
                     total_sectors, 0xF8, sectors_per_fat, 63, 255, 0, 0)
    boot[36] = 0x80
    boot[38] = 0x29
    struct.pack_into("<I", boot, 39, 0x20261203)
    boot[43:54] = b"TESSY_EFI  "
    boot[54:62] = b"FAT16   "
    boot[510:512] = b"\x55\xAA"
    img[0:512] = boot

    fat = bytearray(sectors_per_fat * bytes_per_sector)
    struct.pack_into("<HH", fat, 0, 0xFFF8, 0xFFFF)

    next_cluster = 2

    def alloc_chain(data: bytes) -> int:
        nonlocal next_cluster
        if len(data) == 0:
            return 0
        clusters_needed = (len(data) + bytes_per_sector - 1) // bytes_per_sector
        first = next_cluster
        for i in range(clusters_needed):
            c = next_cluster
            next_cluster += 1
            sec = data_start_sector + (c - 2) * spc
            chunk = data[i * bytes_per_sector:(i + 1) * bytes_per_sector]
            img[sec * bytes_per_sector:sec * bytes_per_sector + len(chunk)] = chunk
            next_val = 0xFFFF if i == clusters_needed - 1 else (c + 1)
            struct.pack_into("<H", fat, c * 2, next_val)
        return first

    def make_dirent(name11: bytes, attr: int, start_cluster: int, size: int) -> bytes:
        ent = bytearray(32)
        ent[0:11] = name11
        ent[11] = attr
        struct.pack_into("<HI", ent, 26, start_cluster, size)
        return bytes(ent)

    file_cluster = alloc_chain(bootx64_bytes)

    # /EFI/BOOT directory cluster (2)
    boot_dir_cluster = next_cluster
    next_cluster += 1
    struct.pack_into("<H", fat, boot_dir_cluster * 2, 0xFFFF)

    # /EFI directory cluster
    efi_dir_cluster = next_cluster
    next_cluster += 1
    struct.pack_into("<H", fat, efi_dir_cluster * 2, 0xFFFF)

    # Contenuto directory /EFI/BOOT
    boot_dir_data = bytearray(bytes_per_sector)
    boot_dir_data[0:32] = make_dirent(b".          ", 0x10, boot_dir_cluster, 0)
    boot_dir_data[32:64] = make_dirent(b"..         ", 0x10, efi_dir_cluster, 0)
    boot_dir_data[64:96] = make_dirent(b"BOOTX64 EFI", 0x20, file_cluster, len(bootx64_bytes))
    sec_boot_dir = data_start_sector + (boot_dir_cluster - 2) * spc
    img[sec_boot_dir * bytes_per_sector:(sec_boot_dir + 1) * bytes_per_sector] = boot_dir_data

    # Contenuto directory /EFI
    efi_dir_data = bytearray(bytes_per_sector)
    efi_dir_data[0:32] = make_dirent(b".          ", 0x10, efi_dir_cluster, 0)
    efi_dir_data[32:64] = make_dirent(b"..         ", 0x10, 0, 0)
    efi_dir_data[64:96] = make_dirent(b"BOOT       ", 0x10, boot_dir_cluster, 0)
    sec_efi_dir = data_start_sector + (efi_dir_cluster - 2) * spc
    img[sec_efi_dir * bytes_per_sector:(sec_efi_dir + 1) * bytes_per_sector] = efi_dir_data

    # Root directory (/EFI)
    root_offset = (reserved + num_fats * sectors_per_fat) * bytes_per_sector
    img[root_offset:root_offset + 32] = make_dirent(b"TESSY_EFI  ", 0x08, 0, 0)
    img[root_offset + 32:root_offset + 64] = make_dirent(b"EFI        ", 0x10, efi_dir_cluster, 0)

    # Scrivi entrambe le tabelle FAT16
    fat1_off = reserved * bytes_per_sector
    fat2_off = (reserved + sectors_per_fat) * bytes_per_sector
    img[fat1_off:fat1_off + len(fat)] = fat
    img[fat2_off:fat2_off + len(fat)] = fat

    out_img.write_bytes(img)


def main():
    script_dir = Path(__file__).resolve().parent
    project_dir = script_dir.parent
    out_iso = project_dir / "TessyClone_Linux_x64.iso"

    work_dir = script_dir / "work_win"
    iso_dir = work_dir / "iso_root"
    cache_dir = script_dir / ".cache_win"
    apks_cache = cache_dir / "apks"

    if work_dir.exists():
        shutil.rmtree(work_dir)
    (iso_dir / "boot" / "grub").mkdir(parents=True, exist_ok=True)
    (iso_dir / "efi" / "boot").mkdir(parents=True, exist_ok=True)

    home = Path.home()
    go_exe = find_tool(["go", str(home / "scoop" / "apps" / "go" / "current" / "bin" / "go.exe")])
    zstd_exe = find_tool(["zstd", str(home / "scoop" / "apps" / "zstd" / "current" / "zstd.exe")])
    oscdimg_exe = find_tool([
        "oscdimg.exe",
        str(home / "AppData" / "Local" / "Microsoft" / "WinGet" / "Links" / "oscdimg.exe"),
        r"C:\Program Files (x86)\Windows Kits\10\Assessment and Deployment Kit\Deployment Tools\amd64\Oscdimg\oscdimg.exe",
    ])

    print("==========================================================")
    print("  TessyClone v2 (Linux UEFI) - Build Nativa Windows 11    ")
    print("==========================================================")

    # 1. Cross-compilazione Go statica linux/amd64 (motore backend)
    print("[1/7] Cross-compilazione statica tessyclone-engine (Go linux/amd64)...")
    env = os.environ.copy()
    env["GOOS"] = "linux"
    env["GOARCH"] = "amd64"
    env["CGO_ENABLED"] = "0"
    engine_bin = work_dir / "tessyclone-engine"
    subprocess.run(
        [go_exe, "build", "-trimpath", "-ldflags=-s -w", "-o", str(engine_bin), "./cmd/tessyclone-engine"],
        cwd=str(project_dir),
        env=env,
        check=True,
    )
    print(f"  -> Motore compilato: {engine_bin.stat().st_size / (1024*1024):.2f} MB")

    # 2. Scarica indici APK Alpine e risolvi dipendenze
    print(f"[2/7] Risoluzione pacchetti Alpine Linux ({ALPINE_BRANCH} x86_64)...")
    pkgs: dict = {}
    provides: dict = {}
    for repo in ("main", "community"):
        idx_path = download_cached(
            f"{ALPINE_MIRROR}/{repo}/x86_64/APKINDEX.tar.gz",
            cache_dir / f"APKINDEX_{repo}.tar.gz",
        )
        parse_apk_index(idx_path.read_bytes(), repo, pkgs, provides)

    resolved_pkgs = resolve_packages(ROOT_PACKAGES, pkgs, provides)
    lts_pkg = pkgs["linux-lts"]
    print(f"  -> Pacchetti userspace risolti: {len(resolved_pkgs)}, kernel: linux-lts {lts_pkg['V']}")

    # 3. Cross-compilazione GUI nativa C++ (SDL2 + Dear ImGui) via Zig x86_64-linux-musl
    print("[3/7] Compilazione GUI nativa C++ (SDL2 + Dear ImGui, target x86_64-linux-musl)...")
    zig_exe = ensure_zig(cache_dir)
    sysroot_dir = prepare_cpp_sysroot(pkgs, apks_cache, cache_dir / "sysroot")
    gui_bin = work_dir / "tessyclone"
    gui_srcs = [
        project_dir / "gui" / "src" / "main.cpp",
        project_dir / "gui" / "src" / "framebuffer.cpp",
        project_dir / "gui" / "src" / "evdev_input.cpp",
        project_dir / "gui" / "src" / "engine_client.cpp",
        project_dir / "gui" / "src" / "app_ui.cpp",
        project_dir / "gui" / "third_party" / "imgui" / "imgui.cpp",
        project_dir / "gui" / "third_party" / "imgui" / "imgui_draw.cpp",
        project_dir / "gui" / "third_party" / "imgui" / "imgui_tables.cpp",
        project_dir / "gui" / "third_party" / "imgui" / "imgui_widgets.cpp",
        project_dir / "gui" / "third_party" / "imgui" / "backends" / "imgui_impl_sdlrenderer2.cpp",
    ]
    zig_cmd = [
        str(zig_exe), "c++",
        "-target", "x86_64-linux-musl",
        "-O2", "-std=c++17", "-s",
        "-Wall", "-Wextra", "-Wno-unused-command-line-argument",
        f"-I{project_dir / 'gui' / 'third_party' / 'imgui'}",
        f"-I{project_dir / 'gui' / 'third_party' / 'imgui' / 'backends'}",
        f"-I{project_dir / 'gui' / 'third_party'}",
        "-idirafter", str(sysroot_dir / "usr" / "include"),
        "-idirafter", str(sysroot_dir / "usr" / "include" / "SDL2"),
        "-idirafter", str(sysroot_dir / "usr" / "include" / "libdrm"),
        *[str(s) for s in gui_srcs],
        f"-L{sysroot_dir / 'usr' / 'lib'}",
        "-lSDL2", "-lpthread",
        "-o", str(gui_bin),
    ]
    subprocess.run(zig_cmd, cwd=str(project_dir), check=True)
    print(f"  -> GUI compilata: {gui_bin.stat().st_size / (1024*1024):.2f} MB")

    # 4. Assembla rootfs in memoria -> CPIO newc
    print("[4/7] Estrazione rootfs Alpine e assemblaggio initramfs...")
    cpio = CpioBuilder()
    hardlink_data: dict[str, tuple[bytes, int]] = {}

    for pkg in resolved_pkgs:
        repo = pkg["_repo"]
        filename = f"{pkg['P']}-{pkg['V']}.apk"
        apk_path = download_cached(f"{ALPINE_MIRROR}/{repo}/x86_64/{filename}", apks_cache / filename)

        with tarfile.open(apk_path, "r:gz") as tf:
            for m in tf.getmembers():
                name = m.name.lstrip("./")
                if not name or any(name.startswith(p) for p in EXCLUDE_PREFIXES):
                    continue
                if m.isdir():
                    cpio.add_dir(name, m.mode & 0o7777)
                elif m.issym():
                    cpio.add_symlink(name, m.linkname)
                elif m.islnk():
                    target = m.linkname.lstrip("./")
                    if target in cpio.entries:
                        cpio.add_file(name, cpio.entries[target]["data"], cpio.entries[target]["mode"] & 0o7777)
                    elif target in hardlink_data:
                        d, mode = hardlink_data[target]
                        cpio.add_file(name, d, mode)
                elif m.isreg():
                    data = tf.extractfile(m).read()
                    mode = m.mode & 0o7777
                    cpio.add_file(name, data, mode)
                    hardlink_data[name] = (data, mode)

    # Garantisci che kmod gestisca modprobe/depmod/insmod (.ko.gz) al posto di busybox
    for tool in ("depmod", "insmod", "lsmod", "modinfo", "modprobe", "rmmod"):
        cpio.add_symlink(f"sbin/{tool}", "/bin/kmod")

    # Crea i symlink per tutti gli applet BusyBox (mount, mkdir, grep, sleep, mdev, dmesg, uname, ecc.)
    # preservando eventuali tool dedicati gia' estratti (kmod, blkid, wipefs, blkdiscard, sgdisk, ecc.) e /sbin/init
    bb_paths_ent = cpio.entries.get("etc/busybox-paths.d/busybox")
    if bb_paths_ent:
        bb_count = 0
        for raw_line in bb_paths_ent["data"].decode("utf-8", errors="replace").splitlines():
            rel_p = raw_line.strip().lstrip("/")
            if not rel_p or rel_p == "sbin/init":
                continue
            if rel_p not in cpio.entries:
                cpio.add_symlink(rel_p, "/bin/busybox")
                bb_count += 1
        print(f"  -> Symlink BusyBox creati: {bb_count}")

    # Estrai vmlinuz-lts e moduli essenziali da linux-lts.apk
    lts_file = f"linux-lts-{lts_pkg['V']}.apk"
    lts_path = download_cached(f"{ALPINE_MIRROR}/main/x86_64/{lts_file}", apks_cache / lts_file)
    with tarfile.open(lts_path, "r:gz") as tf:
        members = tf.getmembers()
        vmlinuz_m = next(m for m in members if m.name.endswith("boot/vmlinuz-lts"))
        (iso_dir / "boot" / "vmlinuz-lts").write_bytes(tf.extractfile(vmlinuz_m).read())

        dep_m = next(m for m in members if m.name.endswith("modules.dep"))
        mod_prefix = dep_m.name[:-len("modules.dep")]
        dep_lines = tf.extractfile(dep_m).read().decode("utf-8", errors="replace").splitlines()
        dep_map: dict[str, list[str]] = {}
        dep_line_map: dict[str, str] = {}
        for line in dep_lines:
            if ":" in line:
                k, v = line.split(":", 1)
                ks = k.strip()
                dep_map[ks] = v.strip().split()
                dep_line_map[ks] = line

        needed_mods = set()
        stack = [k for k in dep_map if any(k.startswith(pat) for pat in KEEP_MODULE_PATTERNS)]
        while stack:
            cur = stack.pop()
            if cur in needed_mods:
                continue
            needed_mods.add(cur)
            for d in dep_map.get(cur, []):
                if d not in needed_mods:
                    stack.append(d)

        kept_dep_lines = []
        for m in members:
            if not m.name.startswith(mod_prefix):
                continue
            rel = m.name[len(mod_prefix):]
            if rel in needed_mods or rel in ("modules.order", "modules.builtin", "modules.builtin.modinfo"):
                if m.isreg():
                    cpio.add_file(m.name, tf.extractfile(m).read(), 0o644)
                    if rel in dep_line_map:
                        kept_dep_lines.append(dep_line_map[rel])

        cpio.add_file(mod_prefix + "modules.dep", ("\n".join(kept_dep_lines) + "\n").encode("utf-8"), 0o644)
        print(f"  -> Kernel vmlinuz-lts + {len(needed_mods)} moduli storage/USB/HID/FUSE inclusi")

    # Estrai solo i 3 font TrueType DejaVuSans (Regular, Bold, Mono) senza tirare fontconfig/X11
    dejavu_pkg = pkgs["font-dejavu"]
    dejavu_file = f"{dejavu_pkg['P']}-{dejavu_pkg['V']}.apk"
    dejavu_apk = download_cached(
        f"{ALPINE_MIRROR}/{dejavu_pkg['_repo']}/x86_64/{dejavu_file}",
        apks_cache / dejavu_file,
    )
    keep_fonts = {
        "usr/share/fonts/dejavu/DejaVuSans.ttf",
        "usr/share/fonts/dejavu/DejaVuSans-Bold.ttf",
        "usr/share/fonts/dejavu/DejaVuSansMono.ttf",
    }
    with tarfile.open(dejavu_apk, "r:gz") as tf:
        for m in tf.getmembers():
            rel = m.name.lstrip("./")
            if rel in keep_fonts and m.isreg():
                cpio.add_file(rel, tf.extractfile(m).read(), 0o644)
    print("  -> Font TrueType DejaVuSans (Regular/Bold/Mono) inclusi")

    # File essenziali runtime, /usr/bin/tessyclone (GUI), /usr/bin/tessyclone-engine e /init
    cpio.add_file("usr/bin/tessyclone", gui_bin.read_bytes(), 0o755)
    cpio.add_file("usr/bin/tessyclone-engine", engine_bin.read_bytes(), 0o755)
    init_bytes = (project_dir / "rootfs" / "init").read_bytes().replace(b"\r\n", b"\n")
    cpio.add_file("init", init_bytes, 0o755)
    cpio.add_symlink("sbin/init", "/init")

    if "etc/passwd" not in cpio.entries:
        cpio.add_file("etc/passwd", b"root:x:0:0:root:/root:/bin/sh\n", 0o644)
    if "etc/group" not in cpio.entries:
        cpio.add_file("etc/group", b"root:x:0:\n", 0o644)

    for d in ("dev", "proc", "sys", "run", "mnt", "root", "var/lock"):
        cpio.add_dir(d, 0o755)
    cpio.add_dir("tmp", 0o1777)
    cpio.add_chrdev("dev/console", 0o600, 5, 1)
    cpio.add_chrdev("dev/null", 0o666, 1, 3)
    cpio.add_chrdev("dev/tty", 0o666, 5, 0)
    cpio.add_chrdev("dev/tty1", 0o620, 4, 1)

    # 5. Scrivi CPIO e comprimi con zstd -19
    print("[5/7] Scrittura CPIO e compressione initramfs con zstd...")
    cpio_path = work_dir / "initramfs.cpio"
    cpio.write_cpio(cpio_path)
    initramfs_zst = iso_dir / "boot" / "initramfs.zst"
    subprocess.run([zstd_exe, "-19", "-T0", "-f", "-o", str(initramfs_zst), str(cpio_path)], check=True)
    print(f"  -> initramfs.zst: {initramfs_zst.stat().st_size / (1024*1024):.2f} MB")

    # 6. Prepara GRUB2 solo UEFI x86_64 (tool mkimage + moduli Alpine grub-efi privi di _stack_chk_guard)
    print("[6/7] Generazione bootloader GRUB2 UEFI (bootx64.efi + efiboot.img)...")
    grub_zip = download_cached(GRUB_WIN_URL, cache_dir / "grub-2.12-for-windows.zip")
    grub_dir = cache_dir / "grub-2.12"
    if not (grub_dir / "grub-2.12-for-windows" / "grub-mkimage.exe").exists():
        with zipfile.ZipFile(grub_zip, "r") as zf:
            zf.extractall(grub_dir)

    grub_root = grub_dir / "grub-2.12-for-windows"
    grub_mkimage = grub_root / "grub-mkimage.exe"

    grub_efi_pkg = pkgs["grub-efi"]
    grub_efi_file = f"{grub_efi_pkg['P']}-{grub_efi_pkg['V']}.apk"
    grub_efi_apk = download_cached(
        f"{ALPINE_MIRROR}/{grub_efi_pkg['_repo']}/x86_64/{grub_efi_file}",
        apks_cache / grub_efi_file,
    )
    grub_mod_dir = work_dir / "alpine_x86_64_efi"
    grub_mod_dir.mkdir(parents=True, exist_ok=True)
    mod_tar_prefix = "usr/lib/grub/x86_64-efi/"
    with tarfile.open(grub_efi_apk, "r:gz") as tf:
        for m in tf.getmembers():
            rel_name = m.name.lstrip("./")
            if rel_name.startswith(mod_tar_prefix) and m.isreg():
                sub = rel_name[len(mod_tar_prefix):]
                out_mod = grub_mod_dir / sub
                out_mod.parent.mkdir(parents=True, exist_ok=True)
                out_mod.write_bytes(tf.extractfile(m).read())

    early_cfg = work_dir / "early.cfg"
    early_cfg.write_text(
        "search --no-floppy --set=root --file /boot/grub/grub.cfg\n"
        "set prefix=($root)/boot/grub\n"
        "configfile ($root)/boot/grub/grub.cfg\n",
        encoding="utf-8",
        newline="\n",
    )

    bootx64 = iso_dir / "efi" / "boot" / "bootx64.efi"
    grub_mods = [
        "part_gpt", "part_msdos", "fat", "exfat", "ntfs", "iso9660", "udf",
        "normal", "boot", "linux", "search", "search_fs_file", "search_label",
        "search_fs_uuid", "configfile", "all_video", "efi_gop", "efi_uga",
        "terminal", "gfxterm", "echo", "test", "cat", "ls",
    ]
    subprocess.run(
        [str(grub_mkimage), "-O", "x86_64-efi", "-d", str(grub_mod_dir),
         "-c", str(early_cfg), "-p", "/boot/grub", "-o", str(bootx64)] + grub_mods,
        check=True,
    )

    grub_cfg_bytes = (project_dir / "boot" / "grub" / "grub.cfg").read_bytes().replace(b"\r\n", b"\n")
    (iso_dir / "boot" / "grub" / "grub.cfg").write_bytes(grub_cfg_bytes)

    efiboot_img = iso_dir / "boot" / "grub" / "efiboot.img"
    build_fat16_efiboot_img(bootx64.read_bytes(), efiboot_img)

    # 7. Genera ISO avviabile solo UEFI con oscdimg (ISO9660 + Joliet compatibile Rufus/Ventoy/GRUB)
    print(f"[7/7] Generazione {out_iso} (UEFI-only x86_64)...")
    if out_iso.exists():
        out_iso.unlink()
    subprocess.run(
        [
            oscdimg_exe,
            "-m", "-o", "-j1",
            "-lTESSYCLONE_V2",
            f"-bootdata:1#pEF,e,b{efiboot_img}",
            str(iso_dir),
            str(out_iso),
        ],
        check=True,
    )

    size_mb = out_iso.stat().st_size / (1024 * 1024)
    print("==========================================================")
    print(f"[OK] ISO generata con successo: {out_iso} ({size_mb:.2f} MB)")
    print("==========================================================")


if __name__ == "__main__":
    main()
