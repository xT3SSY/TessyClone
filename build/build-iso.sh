#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
OUT_ISO="$PROJECT_DIR/TessyClone_Linux_x64.iso"

WORK_DIR="$SCRIPT_DIR/work_linux"
ROOTFS="$WORK_DIR/rootfs"
ISO_DIR="$WORK_DIR/iso_root"
CACHE_DIR="$SCRIPT_DIR/.cache_linux"

ALPINE_BRANCH="v3.24"
ALPINE_MIRROR="https://dl-cdn.alpinelinux.org/alpine/$ALPINE_BRANCH"

echo "=========================================================="
echo "   TessyClone v2 (Linux UEFI Edition) - Build ISO Alpine  "
echo "=========================================================="

rm -rf "$WORK_DIR"
mkdir -p "$ROOTFS" "$ISO_DIR/boot/grub" "$ISO_DIR/efi/boot" "$CACHE_DIR"

# 1. Compila motore backend statico Go (x86_64 musl-compatible, CGO_ENABLED=0)
echo "[1/7] Compilazione statica tessyclone-engine (Go)..."
(
    cd "$PROJECT_DIR"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$WORK_DIR/tessyclone-engine" ./cmd/tessyclone-engine
)
echo "  -> Motore compilato: $(du -h "$WORK_DIR/tessyclone-engine" | cut -f1)"

# 2. Prepara apk.static o usa apk nativo su Alpine
echo "[2/7] Preparazione pacchetti Alpine Linux ($ALPINE_BRANCH x86_64)..."
APK_CMD="apk"
if ! command -v apk >/dev/null 2>&1; then
    APK_TOOLS_URL="$ALPINE_MIRROR/main/x86_64/"
    if [ ! -x "$CACHE_DIR/apk.static" ]; then
        APK_PKG="$(curl -fsSL "$APK_TOOLS_URL" | grep -oE 'apk-tools-static-[0-9][^"]+\.apk' | head -n1)"
        curl -fsSL "$APK_TOOLS_URL/$APK_PKG" -o "$CACHE_DIR/apk-tools-static.apk"
        tar -xzf "$CACHE_DIR/apk-tools-static.apk" -C "$CACHE_DIR" sbin/apk.static
        mv "$CACHE_DIR/sbin/apk.static" "$CACHE_DIR/apk.static"
        chmod +x "$CACHE_DIR/apk.static"
    fi
    APK_CMD="$CACHE_DIR/apk.static"
fi

# 3. Installa rootfs minimale + sdl2 + font TrueType DejaVuSans
echo "[3/7] Costruzione rootfs minimale in RAM (GUI SDL2 + Dear ImGui, zero Xorg/Mesa)..."
$APK_CMD \
    --arch x86_64 \
    -X "$ALPINE_MIRROR/main" \
    -X "$ALPINE_MIRROR/community" \
    -U --allow-untrusted \
    --root "$ROOTFS" \
    --initdb add \
    alpine-baselayout musl busybox kmod \
    sdl2 \
    partclone ntfs-3g ntfs-3g-progs wimlib sgdisk \
    wipefs lsblk blkid sfdisk partx findmnt util-linux-misc parted \
    dosfstools e2fsprogs e2fsprogs-extra ncurses-terminfo-base linux-lts

# Estrai solo i font DejaVuSans (Regular, Bold, Mono) senza tirare fontconfig/X11
FONT_TMP="$WORK_DIR/font_tmp"
mkdir -p "$FONT_TMP" "$ROOTFS/usr/share/fonts/dejavu"
FONT_APK_URL="$ALPINE_MIRROR/main/x86_64/"
if [ ! -f "$CACHE_DIR/font-dejavu.apk" ]; then
    FONT_PKG="$(curl -fsSL "$FONT_APK_URL" | grep -oE 'font-dejavu-[0-9][^"]+\.apk' | head -n1)"
    curl -fsSL "$FONT_APK_URL/$FONT_PKG" -o "$CACHE_DIR/font-dejavu.apk"
fi
tar -xzf "$CACHE_DIR/font-dejavu.apk" -C "$FONT_TMP" \
    usr/share/fonts/dejavu/DejaVuSans.ttf \
    usr/share/fonts/dejavu/DejaVuSans-Bold.ttf \
    usr/share/fonts/dejavu/DejaVuSansMono.ttf
cp -f "$FONT_TMP/usr/share/fonts/dejavu/"*.ttf "$ROOTFS/usr/share/fonts/dejavu/"

# 4. Compila GUI nativa C++ (SDL2 + Dear ImGui su DRM/Framebuffer)
echo "[4/7] Compilazione GUI nativa C++ (SDL2 + Dear ImGui)..."
GUI_SRCS=(
    "$PROJECT_DIR/gui/src/main.cpp"
    "$PROJECT_DIR/gui/src/framebuffer.cpp"
    "$PROJECT_DIR/gui/src/evdev_input.cpp"
    "$PROJECT_DIR/gui/src/engine_client.cpp"
    "$PROJECT_DIR/gui/src/app_ui.cpp"
    "$PROJECT_DIR/gui/third_party/imgui/imgui.cpp"
    "$PROJECT_DIR/gui/third_party/imgui/imgui_draw.cpp"
    "$PROJECT_DIR/gui/third_party/imgui/imgui_tables.cpp"
    "$PROJECT_DIR/gui/third_party/imgui/imgui_widgets.cpp"
    "$PROJECT_DIR/gui/third_party/imgui/backends/imgui_impl_sdlrenderer2.cpp"
)

g++ -O2 -std=c++17 -s -Wall -Wextra \
    -I"$PROJECT_DIR/gui/third_party/imgui" \
    -I"$PROJECT_DIR/gui/third_party/imgui/backends" \
    -I"$PROJECT_DIR/gui/third_party" \
    -I/usr/include/SDL2 \
    -I/usr/include/libdrm \
    "${GUI_SRCS[@]}" \
    -lSDL2 -lpthread \
    -o "$WORK_DIR/tessyclone"
echo "  -> GUI compilata: $(du -h "$WORK_DIR/tessyclone" | cut -f1)"

# Assicura che kmod gestisca modprobe/depmod/insmod (.ko.gz)
for tool in depmod insmod lsmod modinfo modprobe rmmod; do
    ln -sf /bin/kmod "$ROOTFS/sbin/$tool"
done

# Estrai vmlinuz-lts nella ISO e filtra solo i moduli kernel essenziali
cp -f "$ROOTFS/boot/vmlinuz-lts" "$ISO_DIR/boot/vmlinuz-lts"
KVER="$(ls "$ROOTFS/lib/modules" | head -n1)"
MOD_DIR="$ROOTFS/lib/modules/$KVER"
KEEP_DIR="$WORK_DIR/kept_modules"
mkdir -p "$KEEP_DIR"

while IFS= read -r relpath; do
    [ -f "$MOD_DIR/$relpath" ] && {
        mkdir -p "$KEEP_DIR/$(dirname "$relpath")"
        cp -a "$MOD_DIR/$relpath" "$KEEP_DIR/$relpath"
    }
done < <(
    awk -F: '{print $1}' "$MOD_DIR/modules.dep" | grep -E \
        '^(kernel/drivers/nvme/(host|common)/|kernel/drivers/pci/controller/vmd|kernel/drivers/ata/|kernel/drivers/scsi/(scsi_mod|sd_mod|sg)|kernel/drivers/usb/(common|core|host|storage|typec|roles)/|kernel/drivers/thunderbolt/|kernel/drivers/extcon/|kernel/drivers/platform/x86/intel/wmi/|kernel/drivers/hid/|kernel/drivers/input/(mouse|keyboard|serio|evdev|mousedev)|kernel/drivers/i2c/busses/|kernel/fs/(fuse|fat|exfat|ext4|jbd2|mbcache|nls)/)'
)

# Risolvi tutte le dipendenze transitive dei moduli da modules.dep
python3 - "$MOD_DIR/modules.dep" "$MOD_DIR" "$KEEP_DIR" <<'PYEOF'
import sys, os, shutil
dep_file, mod_dir, keep_dir = sys.argv[1], sys.argv[2], sys.argv[3]
deps = {}
for line in open(dep_file):
    if ":" in line:
        k, v = line.split(":", 1)
        deps[k.strip()] = v.strip().split()
queue = []
for root, _, files in os.walk(keep_dir):
    for f in files:
        queue.append(os.path.relpath(os.path.join(root, f), keep_dir).replace("\\", "/"))
seen = set()
while queue:
    cur = queue.pop()
    if cur in seen:
        continue
    seen.add(cur)
    for d in deps.get(cur, []):
        src = os.path.join(mod_dir, d)
        dst = os.path.join(keep_dir, d)
        if os.path.exists(src) and not os.path.exists(dst):
            os.makedirs(os.path.dirname(dst), exist_ok=True)
            shutil.copy2(src, dst)
        queue.append(d)
PYEOF

cp -a "$MOD_DIR/modules."* "$KEEP_DIR/" 2>/dev/null || true
rm -rf "$MOD_DIR/kernel"
mv "$KEEP_DIR/kernel" "$MOD_DIR/kernel"
depmod -b "$ROOTFS" "$KVER" 2>/dev/null || true

# Pulizia file non necessari per ridurre dimensione ISO
rm -rf "$ROOTFS/boot" "$ROOTFS/usr/share/doc" "$ROOTFS/usr/share/man" \
       "$ROOTFS/usr/include" "$ROOTFS/var/cache/apk" "$ROOTFS/usr/lib/firmware"

# Inserisci TessyClone GUI, Engine e /init
install -Dm755 "$WORK_DIR/tessyclone" "$ROOTFS/usr/bin/tessyclone"
install -Dm755 "$WORK_DIR/tessyclone-engine" "$ROOTFS/usr/bin/tessyclone-engine"
tr -d '\r' < "$PROJECT_DIR/rootfs/init" > "$ROOTFS/init"
chmod 755 "$ROOTFS/init"
mkdir -p "$ROOTFS/dev" "$ROOTFS/proc" "$ROOTFS/sys" "$ROOTFS/tmp" "$ROOTFS/run" "$ROOTFS/mnt"
[ -e "$ROOTFS/dev/console" ] || mknod -m 600 "$ROOTFS/dev/console" c 5 1 || true
[ -e "$ROOTFS/dev/null" ] || mknod -m 666 "$ROOTFS/dev/null" c 1 3 || true

# 5. Impacchetta initramfs compresso con zstd
echo "[5/7] Compressione initramfs con zstd -19..."
(
    cd "$ROOTFS"
    find . -print0 | cpio --null -ov --format=newc 2>/dev/null | zstd -19 -T0 > "$ISO_DIR/boot/initramfs.zst"
)
echo "  -> initramfs.zst: $(du -h "$ISO_DIR/boot/initramfs.zst" | cut -f1)"

# 6. Prepara GRUB2 solo UEFI x86_64
echo "[6/7] Generazione bootloader GRUB2 UEFI (solo x86_64)..."
cat > "$WORK_DIR/early.cfg" <<'EOF'
search --no-floppy --set=root --file /boot/grub/grub.cfg
set prefix=($root)/boot/grub
configfile ($root)/boot/grub/grub.cfg
EOF

GRUB_MODS="part_gpt part_msdos fat exfat ntfs iso9660 udf normal boot linux search search_fs_file search_label search_fs_uuid configfile all_video efi_gop efi_uga terminal gfxterm echo test cat ls"
grub-mkimage -O x86_64-efi -c "$WORK_DIR/early.cfg" -p /boot/grub -o "$ISO_DIR/efi/boot/bootx64.efi" $GRUB_MODS
tr -d '\r' < "$PROJECT_DIR/boot/grub/grub.cfg" > "$ISO_DIR/boot/grub/grub.cfg"

# Crea immagine FAT UEFI per El Torito
dd if=/dev/zero of="$ISO_DIR/boot/grub/efiboot.img" bs=1M count=4 status=none
mkfs.vfat -F 16 -n "TESSY_EFI" "$ISO_DIR/boot/grub/efiboot.img" >/dev/null
mmd -i "$ISO_DIR/boot/grub/efiboot.img" ::/EFI ::/EFI/BOOT
mcopy -i "$ISO_DIR/boot/grub/efiboot.img" "$ISO_DIR/efi/boot/bootx64.efi" ::/EFI/BOOT/BOOTX64.EFI

# 7. Genera ISO UEFI avviabile (Rufus / Ventoy)
echo "[7/7] Generazione $OUT_ISO (UEFI-only)..."
xorriso -as mkisofs \
    -R -J -joliet-long \
    -V "TESSYCLONE_V2" \
    -e boot/grub/efiboot.img \
    -no-emul-boot \
    -isohybrid-gpt-basdat \
    -o "$OUT_ISO" \
    "$ISO_DIR"

echo "=========================================================="
echo "[OK] ISO generata: $OUT_ISO ($(du -h "$OUT_ISO" | cut -f1))"
echo "=========================================================="
