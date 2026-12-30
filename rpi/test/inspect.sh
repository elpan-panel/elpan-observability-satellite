#!/bin/sh

# This file is part of Elpan software.
#
# (c) PT Elpan Solusi Digital <https://elpan.io>
#
# For the full copyright and license information, please view the LICENSE file
# that was distributed with this source code.

# Inspects a built image (make check): the partition table, the FAT
# contents, the apkovl, the package cache against the apkovl's world, the
# binary's architecture, the scripts. Runs in the build container.
#
#   sh /src/test/inspect.sh /out/elpan-satellite-rpi-<arch>-<version>.img.xz
set -eu
img_xz=$1
: "${ARCH:?}"
SRC=/src
W=/inspect
fail=0
ok() { printf '  ok    %s\n' "$*"; }
bad() { printf '  FAIL  %s\n' "$*"; fail=1; }
check() { # check DESCRIPTION COMMAND...
	d=$1
	shift
	if "$@" >/dev/null 2>&1; then ok "$d"; else bad "$d"; fi
}

apk add --no-cache --quiet mtools dosfstools sfdisk xz file tar shellcheck
export MTOOLS_SKIP_CHECK=1
rm -rf "$W"
mkdir -p "$W/fat" "$W/ovl"

echo "== $img_xz"
(cd "${img_xz%/*}" && sha256sum -c "${img_xz##*/}.sha256" >/dev/null) && ok "sha256 file matches" || bad "sha256 file"
xz -dc "$img_xz" >"$W/disk.img"
echo "   $(du -h "$img_xz" | cut -f1) compressed, $(($(stat -c %s "$W/disk.img") / 1048576)) MB uncompressed"

echo "== partition table"
sfdisk -d "$W/disk.img" | sed 's/^/   /'
parts=$(sfdisk -d "$W/disk.img" | grep -c 'start=' || true)
[ "$parts" = 1 ] && ok "one partition" || bad "one partition (found $parts)"
line=$(sfdisk -d "$W/disk.img" | grep 'start=')
echo "$line" | grep -q 'start= *8192' && ok "starts at 4 MiB" || bad "start"
echo "$line" | grep -q 'type=c' && ok "type 0x0c (FAT32 LBA)" || bad "type"
echo "$line" | grep -q 'bootable' && ok "bootable flag" || bad "bootable"
sectors=$(echo "$line" | sed -n 's/.*size= *\([0-9]*\).*/\1/p')
dd if="$W/disk.img" of="$W/fat.img" bs=512 skip=8192 count="$sectors" status=none

echo "== FAT"
fsck.vfat -n "$W/fat.img" >"$W/fsck" 2>&1 && ok "fsck.vfat: clean" || { bad "fsck.vfat"; cat "$W/fsck"; }
minfo -i "$W/fat.img" :: | grep -E 'disk type|sectors per cluster' | sed 's/^/   /'
label=$(mlabel -s -i "$W/fat.img" :: | sed 's/.*is //; s/ *$//')
[ "$label" = ELPANSAT ] && ok "label ELPANSAT" || bad "label ($label)"
mcopy -s -p -m -i "$W/fat.img" '::*' '::.alpine-release' "$W/fat/"
echo "   $(du -sh "$W/fat" | cut -f1) used of $(($(stat -c %s "$W/fat.img") / 1048576)) MB"
for f in bootcode.bin start.elf start4.elf fixup.dat config.txt cmdline.txt usercfg.txt \
	boot/vmlinuz-rpi boot/initramfs-rpi boot/modloop-rpi apks/.boot_repository "apks/$ARCH/APKINDEX.tar.gz" \
	elpan-satellite.apkovl.tar.gz elpan/elpan-satellite elpan/VERSION elpan/satellite-version \
	satellite.conf.example README.txt .alpine-release; do
	if [ -s "$W/fat/$f" ] || { [ "$f" = apks/.boot_repository ] && [ -e "$W/fat/$f" ]; }; then ok "$f"; else bad "$f missing"; fi
done
[ -d "$W/fat/elpan/state" ] && ok "elpan/state/ (empty)" || bad "elpan/state/"
[ -z "$(ls -A "$W/fat/elpan/state" 2>/dev/null)" ] && ok "no identity in the image" || bad "elpan/state/ is not empty"
[ ! -e "$W/fat/satellite.conf" ] && ok "no satellite.conf (the user's or the operator's to write)" || bad "a satellite.conf is in the image"
n=$(ls "$W/fat"/*.apkovl.tar.gz | wc -l)
[ "$n" = 1 ] && ok "exactly one apkovl" || bad "$n apkovls"
grep -q 'include usercfg.txt' "$W/fat/config.txt" && ok "config.txt includes usercfg.txt" || bad "config.txt"
case "$ARCH" in
armhf) grep -q 'arm_64bit=0' "$W/fat/config.txt" && ok "config.txt: 32-bit kernel" || bad "config.txt arm_64bit" ;;
aarch64) grep -q 'arm_64bit=1' "$W/fat/config.txt" && ok "config.txt: 64-bit kernel" || bad "config.txt arm_64bit" ;;
esac
sed 's/^/   /' "$W/fat/elpan/VERSION"

echo "== the satellite binary"
info=$(file -b "$W/fat/elpan/elpan-satellite")
echo "   $info"
case "$ARCH:$info" in
armhf:*"32-bit LSB executable, ARM, EABI5"*"statically linked"*) ok "ARM 32-bit, static" ;;
aarch64:*"64-bit LSB executable, ARM aarch64"*"statically linked"*) ok "aarch64, static" ;;
*) bad "not a static $ARCH executable" ;;
esac
if [ "$ARCH" = armhf ]; then
	# GOARM=6: no ARMv7-only instructions; Go marks the build attribute.
	attr=$(strings "$W/fat/elpan/elpan-satellite" | grep -o 'GOARM=[0-9]' | head -1 || true)
	[ "$attr" = GOARM=6 ] && ok "built with GOARM=6 (runs on the ARMv6 Pi 1 and Zero)" || bad "GOARM ($attr)"
fi
echo "   $(du -h "$W/fat/elpan/elpan-satellite" | cut -f1), version $(cat "$W/fat/elpan/satellite-version")"

echo "== the apkovl"
tar -tzvf "$W/fat/elpan-satellite.apkovl.tar.gz" >"$W/ovl.list"
tar -xzf "$W/fat/elpan-satellite.apkovl.tar.gz" -C "$W/ovl"
sed 's/^/   /' "$W/ovl.list"
awk '$2 != "root/root" && $2 != "0/0" { bad = 1 } END { exit bad }' "$W/ovl.list" && ok "owned by root" || bad "ownership"
for f in etc/apk/world etc/hostname etc/elpan/build.conf etc/init.d/elpan-setup etc/init.d/elpan-satellite \
	etc/init.d/elpan-monitor etc/dhcpcd.conf etc/chrony/chrony.conf etc/conf.d/watchdog \
	etc/modules-load.d/elpan.conf usr/local/libexec/elpan/setup usr/local/libexec/elpan/monitor \
	usr/local/libexec/elpan/led usr/local/libexec/elpan/satellite-run usr/local/sbin/elpan-update \
	usr/local/bin/elpan-satellite; do
	[ -s "$W/ovl/$f" ] && ok "$f" || bad "$f missing"
done
for f in etc/init.d/elpan-setup etc/init.d/elpan-satellite etc/init.d/elpan-monitor usr/local/libexec/elpan/setup \
	usr/local/libexec/elpan/monitor usr/local/libexec/elpan/led usr/local/libexec/elpan/satellite-run \
	usr/local/sbin/elpan-update usr/local/bin/elpan-satellite; do
	[ -x "$W/ovl/$f" ] || bad "$f is not executable"
done
. "$W/ovl/etc/elpan/build.conf"
if [ "$ELPAN_DEFAULT_ENDPOINT" = "${ENDPOINT:-}" ]; then
	ok "built-in endpoint: ${ELPAN_DEFAULT_ENDPOINT:-none (a generic image)}"
else
	bad "built-in endpoint '$ELPAN_DEFAULT_ENDPOINT', wanted '${ENDPOINT:-}'"
fi
[ "$ELPAN_IMAGE_ARCH" = "$ARCH" ] && ok "build.conf arch $ARCH" || bad "build.conf arch"
echo "   runlevels:"
for l in sysinit boot default shutdown; do
	echo "     $l: $(ls "$W/ovl/etc/runlevels/$l" | tr '\n' ' ')"
done
grep -q 'elpan-satellite' "$W/ovl/etc/hostname" && ok "hostname elpan-satellite" || bad "hostname"

echo "== the package cache"
keys="/usr/share/apk/keys/$ARCH"
if [ -d "$W/ovl/etc/apk/keys" ]; then
	mkdir -p "$W/keys"
	cp "$keys"/* "$W/ovl/etc/apk/keys"/* "$W/keys/"
	keys="$W/keys"
fi
world=$(cat "$W/ovl/etc/apk/world")
echo "   world: $(echo $world)"
# shellcheck disable=SC2086
if apk add --quiet --root "$W/root" --initdb --arch "$ARCH" --no-network --no-scripts --no-cache \
	--repositories-file /dev/null --repository "$W/fat/apks" --keys-dir "$keys" alpine-base $world; then
	ok "the world resolves from the card alone, signatures verified ($(apk --root "$W/root" info 2>/dev/null | wc -l) packages, $(du -sh "$W/root" | cut -f1) in RAM)"
else
	bad "the world does not resolve from the card"
fi
for l in "$W"/ovl/etc/runlevels/*/*; do
	s=${l##*/}
	[ -e "$W/ovl/etc/init.d/$s" ] || [ -e "$W/root/etc/init.d/$s" ] || bad "runlevel ${l#"$W"/ovl/}: no such service"
done
ok "every runlevel entry is a service of the apkovl or the packages"
optional="wpa_supplicant wpa_supplicant-openrc openssh-server openssh-server-common-openrc"
# shellcheck disable=SC2086
if apk add --quiet --root "$W/root" --arch "$ARCH" --no-network --no-scripts --no-cache \
	--repositories-file /dev/null --repository "$W/fat/apks" --keys-dir "$keys" $optional ${EXTRA_PACKAGES:-}; then
	ok "Wi-Fi and SSH install from the card ($(du -sh "$W/root" | cut -f1) with them)"
else
	bad "the optional packages do not resolve from the card"
fi
for s in chronyd dhcpcd watchdog syslog wpa_supplicant sshd; do
	[ -e "$W/root/etc/init.d/$s" ] || bad "no service $s in the packages"
done

echo "== scripts"
for f in "$W"/ovl/usr/local/libexec/elpan/* "$W"/ovl/usr/local/sbin/* "$W"/ovl/usr/local/bin/* "$SRC/build.sh" "$SRC"/test/*.sh; do
	sh -n "$f" || bad "sh -n ${f##*/}"
done
ok "sh -n"
for f in "$W"/ovl/etc/init.d/elpan-*; do
	sh -n "$f" || bad "sh -n ${f##*/}"
done
# (OpenRC service scripts set variables that openrc-run reads: SC2034.)
if shellcheck -s busybox -S warning -e SC1091 "$W"/ovl/usr/local/libexec/elpan/* "$W"/ovl/usr/local/sbin/* "$W"/ovl/usr/local/bin/* "$SRC/build.sh" "$SRC"/test/*.sh >"$W/sc" 2>&1 &&
	shellcheck -s busybox -S warning -e SC2034 "$W"/ovl/etc/init.d/elpan-* >>"$W/sc" 2>&1; then
	ok "shellcheck (busybox sh)"
else
	bad "shellcheck"
	sed 's/^/   /' "$W/sc"
fi

if [ "$fail" = 0 ]; then
	echo "== all checks passed"
else
	echo "== some checks FAILED"
	exit 1
fi
