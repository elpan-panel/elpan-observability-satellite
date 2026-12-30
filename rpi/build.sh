#!/bin/sh

# This file is part of Elpan software.
#
# (c) PT Elpan Solusi Digital <https://elpan.io>
#
# For the full copyright and license information, please view the LICENSE file
# that was distributed with this source code.

# Builds the Raspberry Pi appliance image. Runs inside the build container
# (rpi/Makefile starts it), as root there, with:
#
#   /src    rpi/ (read-only)
#   /cache  rpi/.cache: the Alpine downloads, kept between builds
#   /out    rpi/out: the results
#
# Environment: ARCH (armhf or aarch64), VERSION, ENDPOINT (optional: none
# makes a generic image, configured with satellite.conf); optionally
# SATELLITE_BIN (a binary under /src or /bin-in to use in place of the
# published image's), SATELLITE_VERSION, EXTRA_PACKAGES, FAT_MB.
set -eu

SRC=/src
CACHE=/cache
OUT=/out
W=/work
. "$SRC/alpine.conf"

: "${ARCH:?ARCH=armhf or aarch64}"
: "${ENDPOINT:=}"
: "${VERSION:?VERSION}"
EXTRA_PACKAGES=${EXTRA_PACKAGES:-}
FAT_MB=${FAT_MB:-}

case "$ARCH" in
armhf | aarch64) ;;
*) echo "ARCH must be armhf or aarch64, not $ARCH" >&2; exit 2 ;;
esac
case "$ENDPOINT" in
https://* | http://* | "") ;;
*) echo "ENDPOINT must be an http(s) URL (or empty, for a generic image), not $ENDPOINT" >&2; exit 2 ;;
esac

say() { printf '==> %s\n' "$*"; }

# The packages the RAM system installs at every boot (/etc/apk/world), and
# those it installs from the card only when satellite.conf asks for them.
WORLD=$(cat "$SRC/overlay/etc/apk/world")
OPTIONAL="wpa_supplicant wpa_supplicant-openrc openssh-server openssh-server-common-openrc"

say "build tools"
apk add --no-cache --quiet mtools dosfstools sfdisk xz gnupg zip file tar
export MTOOLS_SKIP_CHECK=1

# --- Alpine, verified --------------------------------------------------------
tarball="alpine-rpi-$ALPINE_VERSION-$ARCH.tar.gz"
url="$ALPINE_MIRROR/$ALPINE_BRANCH/releases/$ARCH/$tarball"
mkdir -p "$CACHE"
for f in "$tarball" "$tarball.asc"; do
	if [ ! -s "$CACHE/$f" ]; then
		say "download $f"
		wget -q -O "$CACHE/$f.part" "$ALPINE_MIRROR/$ALPINE_BRANCH/releases/$ARCH/$f"
		mv "$CACHE/$f.part" "$CACHE/$f"
	fi
done
want=$(eval "echo \$ALPINE_SHA256_$ARCH")
have=$(sha256sum "$CACHE/$tarball" | cut -d' ' -f1)
if [ "$have" != "$want" ]; then
	echo "$tarball: sha256 $have, pinned $want (alpine.conf); remove it from rpi/.cache to download again" >&2
	exit 1
fi
GNUPGHOME=$(mktemp -d)
export GNUPGHOME
gpg -q --import "$SRC/keys/ncopa.asc" 2>/dev/null
signer=$(gpg --status-fd 1 --verify "$CACHE/$tarball.asc" "$CACHE/$tarball" 2>/dev/null | awk '$2 == "VALIDSIG" { print $3 }')
if [ "$signer" != "$ALPINE_GPG_FINGERPRINT" ]; then
	echo "$tarball: no valid signature by $ALPINE_GPG_FINGERPRINT (got '${signer}')" >&2
	exit 1
fi
say "$tarball: sha256 and signature verified ($url)"

rm -rf "$W"
mkdir -p "$W/fat" "$W/ovl" "$OUT"
tar -xzf "$CACHE/$tarball" -C "$W/fat"

# --- the package cache on the card -------------------------------------------
# The release's apks/ already holds a signed index of the packages a RAM
# system needs. Anything EXTRA_PACKAGES adds is fetched (Alpine's signatures
# checked) and the index is re-signed with a key made for this build only;
# its public half goes into the apkovl's /etc/apk/keys.
KEYS="/usr/share/apk/keys/$ARCH"
if [ -n "$EXTRA_PACKAGES" ]; then
	say "fetch $EXTRA_PACKAGES for $ARCH"
	apk add --no-cache --quiet abuild
	mkdir -p "$W/fetched"
	# shellcheck disable=SC2086
	apk fetch --quiet --arch "$ARCH" --keys-dir "$KEYS" --repositories-file /dev/null \
		--repository "$ALPINE_MIRROR/$ALPINE_BRANCH/main" --repository "$ALPINE_MIRROR/$ALPINE_BRANCH/community" \
		--recursive --output "$W/fetched" $EXTRA_PACKAGES
	n=0
	for p in "$W"/fetched/*.apk; do
		[ -e "$W/fat/apks/$ARCH/${p##*/}" ] && continue
		cp "$p" "$W/fat/apks/$ARCH/"
		n=$((n + 1))
	done
	say "$n packages added to the card's cache; re-signing its index"
	mkdir -p "$W/key" "$W/ovl/etc/apk/keys"
	keyname="elpan-satellite-image-$(date +%Y%m%d%H%M%S)"
	openssl genrsa -out "$W/key/$keyname.rsa" 4096 2>/dev/null
	openssl rsa -in "$W/key/$keyname.rsa" -pubout -out "$W/key/$keyname.rsa.pub" 2>/dev/null
	(cd "$W/fat/apks/$ARCH" && apk index --quiet --allow-untrusted --no-warnings --rewrite-arch "$ARCH" \
		-d "alpine-rpi-$ALPINE_VERSION + elpan-satellite" -o APKINDEX.tar.gz ./*.apk)
	abuild-sign -k "$W/key/$keyname.rsa" -p "$keyname.rsa.pub" "$W/fat/apks/$ARCH/APKINDEX.tar.gz" >/dev/null
	cp "$W/key/$keyname.rsa.pub" "$W/ovl/etc/apk/keys/"
	KEYS="$W/keys-all"
	mkdir -p "$KEYS"
	cp /usr/share/apk/keys/"$ARCH"/* "$W/key/$keyname.rsa.pub" "$KEYS/"
	WORLD="$WORLD $EXTRA_PACKAGES"
fi

say "the package cache resolves the world and the optional packages"
# shellcheck disable=SC2086
apk add --quiet --root "$W/pkgroot" --initdb --arch "$ARCH" --no-network --no-scripts --no-cache \
	--repositories-file /dev/null --repository "$W/fat/apks" --keys-dir "$KEYS" $WORLD
ram_world=$(du -sk "$W/pkgroot" | cut -f1)
# shellcheck disable=SC2086
apk add --quiet --root "$W/pkgroot" --arch "$ARCH" --no-network --no-scripts --no-cache \
	--repositories-file /dev/null --repository "$W/fat/apks" --keys-dir "$KEYS" $OPTIONAL
ram_all=$(du -sk "$W/pkgroot" | cut -f1)
say "installed in RAM: ${ram_world} KB (world), ${ram_all} KB with Wi-Fi and SSH"

# --- the satellite binary -------------------------------------------------------
mkdir -p /usr/local
cp -a "$SRC/overlay/usr/local/." /usr/local/
mkdir -p "$W/fat/elpan/state"
if [ -n "${SATELLITE_BIN:-}" ]; then
	say "satellite binary: $SATELLITE_BIN"
	cp "$SATELLITE_BIN" "$W/fat/elpan/elpan-satellite"
	sat_version=${SATELLITE_VERSION:-local}
	sat_source="$SATELLITE_BIN"
else
	say "satellite binary: ghcr.io/elpan-panel/elpan-satellite:latest for $ARCH"
	ELPAN_BUILD_CONF=/dev/null /usr/local/sbin/elpan-update fetch "$ARCH" "$W/sat" >/dev/null
	cp "$W/sat/elpan-satellite" "$W/fat/elpan/elpan-satellite"
	sat_version=$(cat "$W/sat/version")
	sat_source="ghcr.io/elpan-panel/elpan-satellite@$(cat "$W/sat/manifest-digest")"
fi
chmod 0755 "$W/fat/elpan/elpan-satellite"
info=$(file -b "$W/fat/elpan/elpan-satellite")
case "$ARCH:$info" in
armhf:*"32-bit LSB executable, ARM, EABI5"*) ;;
aarch64:*"64-bit LSB executable, ARM aarch64"*) ;;
*) echo "the satellite binary is not for $ARCH: $info" >&2; exit 1 ;;
esac
say "satellite $sat_version: $info"

# --- the apkovl: the RAM system's /etc and the appliance's scripts --------------
say "apkovl"
build_epoch=$(date +%s)
cp -a "$SRC/overlay/." "$W/ovl/"
# shellcheck disable=SC2086
printf '%s\n' $WORLD >"$W/ovl/etc/apk/world"
mkdir -p "$W/ovl/etc/elpan"
cat >"$W/ovl/etc/elpan/build.conf" <<EOF
# The image this box booted (rpi/build.sh).
ELPAN_IMAGE_VERSION='$VERSION'
ELPAN_IMAGE_ARCH='$ARCH'
ELPAN_ALPINE_VERSION='$ALPINE_VERSION'
ELPAN_DEFAULT_ENDPOINT='$ENDPOINT'
ELPAN_BUILD_EPOCH='$build_epoch'
EOF
rl="$W/ovl/etc/runlevels"
mkdir -p "$rl/sysinit" "$rl/boot" "$rl/default" "$rl/shutdown" "$rl/nonetwork"
for s in devfs dmesg mdev hwdrivers modloop; do ln -sf "/etc/init.d/$s" "$rl/sysinit/$s"; done
for s in modules sysctl hostname bootmisc syslog swclock loopback watchdog elpan-setup; do ln -sf "/etc/init.d/$s" "$rl/boot/$s"; done
for s in dhcpcd chronyd elpan-satellite elpan-monitor; do ln -sf "/etc/init.d/$s" "$rl/default/$s"; done
for s in mount-ro killprocs; do ln -sf "/etc/init.d/$s" "$rl/shutdown/$s"; done
# Every runlevel entry must name a service of the ovl or of the packages.
for l in "$rl"/*/*; do
	s=${l##*/}
	[ -e "$W/ovl/etc/init.d/$s" ] || [ -e "$W/pkgroot/etc/init.d/$s" ] || { echo "runlevel $l: no service $s" >&2; exit 1; }
done
find "$W/ovl" -type d -exec chmod 0755 {} +
find "$W/ovl" -type f -exec chmod 0644 {} +
chmod 0755 "$W/ovl"/etc/init.d/* "$W/ovl"/usr/local/bin/* "$W/ovl"/usr/local/sbin/* "$W/ovl"/usr/local/libexec/elpan/*
chmod 0644 "$W/ovl/usr/local/libexec/elpan/lib.sh"
ovl="$W/fat/elpan-satellite.apkovl.tar.gz"
tar -c -C "$W/ovl" --owner=0 --group=0 --numeric-owner --sort=name --mtime="@$build_epoch" etc usr | gzip -9n >"$ovl"

# --- the card's own files ------------------------------------------------------------
crlf() { sed 's/$/\r/' "$1" >"$2"; }
crlf "$SRC/card/satellite.conf.example" "$W/fat/satellite.conf.example"
crlf "$SRC/card/README.txt" "$W/fat/README.txt"
cp "$SRC/card/usercfg.txt" "$W/fat/usercfg.txt"
printf '%s\n' "$sat_version" >"$W/fat/elpan/satellite-version"
cat >"$W/fat/elpan/VERSION" <<EOF
image:     elpan-satellite-rpi-$ARCH-$VERSION
alpine:    $ALPINE_VERSION ($tarball)
satellite: $sat_version ($sat_source)
endpoint:  ${ENDPOINT:-none built in (ELPAN_SATELLITE_ENDPOINT in satellite.conf)}
built:     $(date -u -d "@$build_epoch" '+%Y-%m-%d %H:%M:%S') UTC
EOF

# --- the disk image ---------------------------------------------------------------------
name="elpan-satellite-rpi-$ARCH-$VERSION"
content_mb=$(($(du -sk "$W/fat" | cut -f1) / 1024))
# Room for a newer binary written beside the current one, and the identity.
[ -n "$FAT_MB" ] || FAT_MB=$(((content_mb + 128 + 31) / 32 * 32))
[ "$FAT_MB" -ge 256 ] || FAT_MB=256
say "FAT32 partition: ${FAT_MB} MB (${content_mb} MB used)"
fat="$W/fat.img"
truncate -s "${FAT_MB}M" "$fat"
mkfs.vfat -F 32 -s 4 -n ELPANSAT "$fat" >/dev/null
# mcopy's glob skips the top level's dot files; .alpine-release is one.
(cd "$W/fat" && mcopy -s -p -m -i "$fat" ./* ./.alpine-release ::/)
img="$W/$name.img"
start=8192 # 4 MiB, the usual alignment
truncate -s $((start * 512 + FAT_MB * 1024 * 1024)) "$img"
printf 'label: dos\nlabel-id: 0x%08x\nunit: sectors\nstart=%d, size=%d, type=c, bootable\n' \
	"$(printf '%s' "$name" | cksum | cut -d' ' -f1)" "$start" $((FAT_MB * 2048)) | sfdisk -q "$img"
dd if="$fat" of="$img" bs=1M seek=4 conv=notrunc status=none

say "compress"
rm -f "$OUT/$name".img.xz "$OUT/$name".img.xz.sha256 "$OUT/$name"-files.zip "$OUT/$name"-files.zip.sha256
xz -T0 -9 -c "$img" >"$OUT/$name.img.xz"
(cd "$W/fat" && zip -q -r -X "$OUT/$name-files.zip" .)
(cd "$OUT" && sha256sum "$name.img.xz" >"$name.img.xz.sha256" && sha256sum "$name-files.zip" >"$name-files.zip.sha256")
cp "$W/fat/elpan/VERSION" "$OUT/$name.version"
echo "ram_world_kb=$ram_world ram_all_kb=$ram_all" >>"$OUT/$name.version"
chmod 0644 "$OUT/$name".*
say "$OUT/$name.img.xz ($(du -h "$OUT/$name.img.xz" | cut -f1); $(($(stat -c %s "$img") / 1048576)) MB uncompressed)"
say "$OUT/$name-files.zip ($(du -h "$OUT/$name-files.zip" | cut -f1)): the same files, for a card already formatted FAT32"
