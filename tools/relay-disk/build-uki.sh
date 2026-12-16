#!/bin/sh
# Builds the relay VM's kernel, initramfs and Unified Kernel Image (x86_64)
# from the inputs make-disk.sh put in .cache/. It downloads nothing: every
# input is a file inputs.lock names, already fetched and compared with its
# digest, plus the relay program `make relay` built:
#
#   alpine-minirootfs.tar.gz  linux-virt.apk
#   iptables.apk  iptables-legacy.apk  libxtables.apk
#   libip4tc.apk  libip6tc.apk  libmnl.apk  libnftnl.apk
#   warden-relay
#
# Output: output/vmlinuz, output/initramfs.cpio.gz and
# output/warden-relay-boot.efi (untracked). build-vhdx.sh makes the disk
# from the last.
#
# Usage: tools/relay-disk/make-disk.sh runs it; on Windows, inside WSL.

set -eu

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
CACHE_DIR="$SCRIPT_DIR/.cache"
OUTPUT_DIR="$SCRIPT_DIR/output"
# Assemble the rootfs in a native filesystem (not a Windows DrvFs mount under
# /mnt/c), so Linux symlinks and mode bits survive. Only final blobs are
# written back to OUTPUT_DIR.
WORK_DIR="$(mktemp -d)"
ROOTFS_DIR="$WORK_DIR/rootfs"

# The relay program's path is fixed, where `make relay` writes it, and a
# disk is never built without it.
RELAY_BIN="$CACHE_DIR/warden-relay"
if [ ! -f "$RELAY_BIN" ]; then
    echo "tools/relay-disk: no relay binary at tools/relay-disk/.cache/warden-relay" >&2
    echo "  fix: make relay" >&2
    rmdir "$WORK_DIR"
    exit 1
fi

mkdir -p "$OUTPUT_DIR"

for f in alpine-minirootfs.tar.gz linux-virt.apk iptables.apk \
         iptables-legacy.apk libxtables.apk libip4tc.apk libip6tc.apk \
         libmnl.apk libnftnl.apk; do
    if [ ! -f "$CACHE_DIR/$f" ]; then
        echo "ERROR: missing cache file $CACHE_DIR/$f" >&2
        echo "  fix: tools/relay-disk/make-disk.sh" >&2
        exit 1
    fi
done

echo "Assembling rootfs (offline)..."
rm -rf "$ROOTFS_DIR"
mkdir -p "$ROOTFS_DIR"
tar -xzf "$CACHE_DIR/alpine-minirootfs.tar.gz" -C "$ROOTFS_DIR"
mkdir -p "$ROOTFS_DIR/shared"

# Layer iptables + deps (libs first, binary last).
for pkg in libmnl libnftnl libxtables libip4tc libip6tc iptables iptables-legacy; do
    tar -xzf "$CACHE_DIR/${pkg}.apk" -C "$ROOTFS_DIR" 2>/dev/null || true
done
# apk metadata files are not needed in the initramfs.
rm -f "$ROOTFS_DIR/.PKGINFO" "$ROOTFS_DIR/.SIGN."* 2>/dev/null || true
# Force iptables -> legacy backend (not nft).
ln -sf xtables-legacy-multi "$ROOTFS_DIR/usr/sbin/iptables" 2>/dev/null || true

echo "Extracting kernel + modules..."
KX="$WORK_DIR/kx"; mkdir -p "$KX"
tar -xzf "$CACHE_DIR/linux-virt.apk" -C "$KX" 2>/dev/null || true
KVER=$(ls "$KX/lib/modules/" | head -1)
echo "  kernel: $KVER"
mkdir -p "$ROOTFS_DIR/lib/modules"

# Netfilter and relay-seed modules. hv_vmbus/hv_netvsc are built-in (=y), so
# they are intentionally NOT listed. The relay VM has no data disk (outputs
# stream to the host collector over HTTP); its one block device is the
# per-build relay seed, a read-only ISO 9660 CD on Hyper-V's SCSI controller,
# so the storage (hv_storvsc), SCSI CD-ROM (sr_mod) and ISO 9660 (isofs)
# modules ship, dependencies first, in the order init loads them. Missing
# modules (built in to this kernel, or absent) are skipped, not fatal.
# crc32c_generic is copied before libcrc32c so init can load them in that
# order (libcrc32c's init allocates the crc32c shash).
for mod in \
    drivers/scsi/scsi_common.ko.gz drivers/scsi/scsi_mod.ko.gz \
    drivers/scsi/scsi_transport_fc.ko.gz drivers/scsi/hv_storvsc.ko.gz \
    drivers/cdrom/cdrom.ko.gz drivers/scsi/sr_mod.ko.gz fs/isofs/isofs.ko.gz \
    net/packet/af_packet.ko.gz \
    crypto/crc32c_generic.ko.gz lib/libcrc32c.ko.gz \
    net/ipv4/netfilter/nf_defrag_ipv4.ko.gz \
    net/ipv6/netfilter/nf_defrag_ipv6.ko.gz \
    net/netfilter/x_tables.ko.gz net/netfilter/nf_conntrack.ko.gz \
    net/netfilter/nf_nat.ko.gz \
    net/ipv4/netfilter/ip_tables.ko.gz \
    net/ipv4/netfilter/iptable_filter.ko.gz \
    net/ipv4/netfilter/iptable_nat.ko.gz \
    net/netfilter/xt_tcpudp.ko.gz net/netfilter/xt_REDIRECT.ko.gz \
    net/netfilter/xt_MASQUERADE.ko.gz net/netfilter/xt_conntrack.ko.gz \
    net/netfilter/xt_state.ko.gz \
    net/netfilter/nf_tables.ko.gz net/netfilter/nfnetlink.ko.gz; do
    src="$KX/lib/modules/$KVER/kernel/$mod"
    if [ -f "$src" ]; then
        gzip -dc "$src" > "$ROOTFS_DIR/lib/modules/$(basename "$mod" .gz)"
    else
        echo "  (skip missing $mod)"
    fi
done

# Install init.
cp "$SCRIPT_DIR/init" "$ROOTFS_DIR/init"
chmod 755 "$ROOTFS_DIR/init"

# Pack the relay program into the initramfs at /sbin/relay (linux/amd64,
# static): the relay VM has no data disk.
mkdir -p "$ROOTFS_DIR/sbin"
cp "$RELAY_BIN" "$ROOTFS_DIR/sbin/relay"
chmod 755 "$ROOTFS_DIR/sbin/relay"
echo "  packed relay: /sbin/relay ($(ls -lh "$RELAY_BIN" | awk '{print $5}'))"

# Trim.
rm -rf "$ROOTFS_DIR/var/cache" "$ROOTFS_DIR/usr/share/man" \
       "$ROOTFS_DIR/usr/share/doc" "$ROOTFS_DIR/usr/include"

# Pack cpio. Prefer a system cpio; fall back to the rootfs's own (static musl)
# busybox cpio so no extra package is needed in the offline environment.
if command -v cpio >/dev/null 2>&1; then
    CPIO="cpio"
elif [ -x "$ROOTFS_DIR/bin/busybox" ]; then
    CPIO="$ROOTFS_DIR/bin/busybox cpio"
else
    echo "ERROR: no cpio available (system or busybox)" >&2
    exit 1
fi
echo "Packing initramfs with: $CPIO"
( cd "$ROOTFS_DIR" && find . | $CPIO -o -H newc 2>/dev/null | gzip -9 ) \
    > "$OUTPUT_DIR/initramfs.cpio.gz"

# Copy the kernel (bzImage). Hyper-V Gen2 direct boot loads it as-is; no
# decompression.
VMLINUZ=$(find "$KX" -name "vmlinuz-*" -type f | head -1)
cp "$VMLINUZ" "$OUTPUT_DIR/vmlinuz"

# Build the Unified Kernel Image (UKI) using the systemd-boot EFI stub as the
# entry point. The stub (installed as \EFI\BOOT\BOOTX64.EFI) reads the embedded
# .linux / .initrd / .cmdline PE sections and boots them with no bootloader.
# IMPORTANT: the Linux kernel's OWN EFI stub does NOT read a self-embedded
# .initrd/.cmdline section -- it takes the cmdline from EFI LoadOptions and the
# initrd via the initrd= option / LoadFile2. Embedding sections into the bare
# kernel therefore produces a non-booting image (Hyper-V Gen2 sits on a blank
# logo). The systemd-boot stub is the component that implements the UKI section
# convention, so it must be the objcopy base.
if ! command -v objcopy >/dev/null 2>&1; then
    echo "ERROR: objcopy (binutils) not found; needed to build the UKI" >&2
    rm -rf "$WORK_DIR"
    exit 1
fi
STUB="${UKI_STUB:-/usr/lib/systemd/boot/efi/linuxx64.efi.stub}"
if [ ! -f "$STUB" ]; then
    echo "ERROR: systemd-boot EFI stub not found: $STUB" >&2
    echo "  fix: install it where this script runs (Ubuntu: apt-get install systemd-boot-efi)" >&2
    rm -rf "$WORK_DIR"
    exit 1
fi
CMDLINE_FILE="$WORK_DIR/cmdline.txt"
printf 'console=ttyS0 console=tty0' > "$CMDLINE_FILE"
OSREL_FILE="$WORK_DIR/os-release"
printf 'ID=warden-relay\nNAME="Warden Relay"\nVERSION_ID=1\n' > "$OSREL_FILE"
# Section VMAs follow the systemd UKI convention; all sit above the stub's own
# sections and do not overlap (kernel ~12M placed at 32M, initrd ~4.5M at 48M).
objcopy \
    --add-section .osrel="$OSREL_FILE"      --change-section-vma .osrel=0x20000 \
    --add-section .cmdline="$CMDLINE_FILE"   --change-section-vma .cmdline=0x30000 \
    --add-section .linux="$OUTPUT_DIR/vmlinuz"            --change-section-vma .linux=0x2000000 \
    --add-section .initrd="$OUTPUT_DIR/initramfs.cpio.gz" --change-section-vma .initrd=0x3000000 \
    "$STUB" "$OUTPUT_DIR/warden-relay-boot.efi"

rm -rf "$WORK_DIR"

echo ""
echo "Hyper-V relay VM artifacts (x86_64, kernel $KVER):"
echo "  Kernel:    $OUTPUT_DIR/vmlinuz    ($(ls -lh "$OUTPUT_DIR/vmlinuz" | awk '{print $5}'))"
echo "  Initramfs: $OUTPUT_DIR/initramfs.cpio.gz  ($(ls -lh "$OUTPUT_DIR/initramfs.cpio.gz" | awk '{print $5}'))"
echo "  UKI (EFI): $OUTPUT_DIR/warden-relay-boot.efi  ($(ls -lh "$OUTPUT_DIR/warden-relay-boot.efi" | awk '{print $5}'))"
echo ""
echo "The UKI is the \\EFI\\BOOT\\BOOTX64.EFI payload for the relay boot VHDX."
echo "The command line carries no per-build value: the driver gives each relay its pre-claim"
echo "values on the relay seed (WARDENRELAY) and the rest of its configuration in the claim."
