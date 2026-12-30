# This file is part of Elpan software.
#
# (c) PT Elpan Solusi Digital <https://elpan.io>
#
# For the full copyright and license information, please view the LICENSE file
# that was distributed with this source code.

# shellcheck shell=busybox
# Shared by the appliance's scripts: where things are, satellite.conf, the
# card (read-only, written only inside card_begin/card_end), logging.
#
# The card is the FAT partition the Pi booted from, mounted read-only by
# the initramfs. Everything the box keeps across reboots is on it, under
# elpan/: the satellite binary it starts from, and the satellite's identity
# (elpan/state/). Everything else lives in RAM and is gone at power-off.

ELPAN_RUN=${ELPAN_RUN:-/run/elpan}
ELPAN_STATE=${ELPAN_STATE:-/var/lib/elpan-satellite}
ELPAN_BIN=${ELPAN_BIN:-/usr/local/lib/elpan/elpan-satellite}
ELPAN_USER=${ELPAN_USER:-elpan-satellite}
ELPAN_BUILD_CONF=${ELPAN_BUILD_CONF:-/etc/elpan/build.conf}
ELPAN_HEALTH=${ELPAN_HEALTH:-127.0.0.1:9469}

# The satellite's identity: what makes it the same device after a reboot
# (state/state.go). device exists only for a generated id (not on a Pi,
# whose id is read from the hardware at every boot). Everything else in the
# state directory (config, prefix cache, queue, offline spans, budget
# counters) is churn and stays in RAM.
# shellcheck disable=SC2034 # used by the scripts that source this file
ELPAN_IDENTITY_FILES="device secret credential_hash registration.json"

# shellcheck source=/dev/null
[ -r "$ELPAN_BUILD_CONF" ] && . "$ELPAN_BUILD_CONF"

log() {
	logger -t elpan -p daemon.notice -- "$*" 2>/dev/null
	echo "elpan: $*" >&2
}

warn() {
	logger -t elpan -p daemon.warn -- "$*" 2>/dev/null
	echo "elpan: warning: $*" >&2
}

# card_dir prints the card's mount point: the mounted filesystem with an
# elpan/VERSION file (ELPAN_CARD overrides, for tests).
card_dir() {
	if [ -n "${ELPAN_CARD:-}" ]; then
		echo "$ELPAN_CARD"
		return 0
	fi
	local d
	for d in /media/*; do
		if [ -f "$d/elpan/VERSION" ]; then
			echo "$d"
			return 0
		fi
	done
	return 1
}

# conf_get KEY prints KEY's value from satellite.conf on the card. The file
# is KEY=value lines, edited on any computer: a UTF-8 BOM and CRLF line ends
# are tolerated, blank lines and lines starting with # ignored, and one pair
# of quotes around the value removed. Nothing in it is executed. The last
# occurrence wins. Exit 1 when the key is absent.
conf_get() {
	local f
	f="${ELPAN_CONF:-$(card_dir)/satellite.conf}"
	[ -f "$f" ] || return 1
	awk -v k="$1" '
		BEGIN { bom = sprintf("%c%c%c", 239, 187, 191) }
		{ sub(/\r$/, "") }
		NR == 1 && substr($0, 1, 3) == bom { $0 = substr($0, 4) }
		/^[ \t]*(#|$)/ { next }
		{
			i = index($0, "=")
			if (!i) next
			key = substr($0, 1, i - 1); val = substr($0, i + 1)
			gsub(/^[ \t]+|[ \t]+$/, "", key); gsub(/^[ \t]+|[ \t]+$/, "", val)
			if (key != k) next
			if (length(val) >= 2 && (val ~ /^".*"$/ || val ~ /^\047.*\047$/))
				val = substr(val, 2, length(val) - 2)
			found = 1; v = val
		}
		END { if (found) { print v; exit 0 } exit 1 }' "$f"
}

# conf_keys prints every key set in satellite.conf (to warn about typos).
conf_keys() {
	local f
	f="${ELPAN_CONF:-$(card_dir)/satellite.conf}"
	[ -f "$f" ] || return 0
	awk 'BEGIN { bom = sprintf("%c%c%c", 239, 187, 191) }
		{ sub(/\r$/, "") }
		NR == 1 && substr($0, 1, 3) == bom { $0 = substr($0, 4) }
		/^[ \t]*(#|$)/ { next }
		{ i = index($0, "="); if (!i) { print "(a line without =)"; next }
		  key = substr($0, 1, i - 1); gsub(/^[ \t]+|[ \t]+$/, "", key); print key }' "$f"
}

# The card is remounted read-write only between card_begin and card_end,
# under a lock, so that the identity sync and the update never interleave.
# ELPAN_CARD_NOREMOUNT=1 skips the remounts (a test whose fake card is not a
# mount point).
card_lock_fd=9

card_begin() {
	CARD=$(card_dir) || { warn "no card found"; return 1; }
	mkdir -p "$ELPAN_RUN"
	eval "exec $card_lock_fd>\"$ELPAN_RUN/card.lock\""
	flock "$card_lock_fd" || { warn "cannot lock the card"; return 1; }
	if [ "${ELPAN_CARD_NOREMOUNT:-}" != 1 ]; then
		if ! mount -o remount,rw "$CARD"; then
			warn "cannot remount $CARD read-write"
			flock -u "$card_lock_fd"
			return 1
		fi
	fi
	return 0
}

card_end() {
	local rc=0
	sync
	if [ "${ELPAN_CARD_NOREMOUNT:-}" != 1 ]; then
		# A file still open for writing would keep the card writable: retry.
		local i=0
		until mount -o remount,ro "$CARD"; do
			i=$((i + 1))
			if [ "$i" -ge 10 ]; then
				warn "cannot remount $CARD read-only again"
				rc=1
				break
			fi
			sleep 1
		done
	fi
	flock -u "$card_lock_fd"
	eval "exec $card_lock_fd>&-"
	return "$rc"
}

# card_put SRC REL writes SRC to the card as REL (relative to the card),
# atomically as far as FAT allows: REL.new is written and synced, then
# renamed over REL. Inside card_begin/card_end only.
card_put() {
	local src="$1" dst="$CARD/$2"
	mkdir -p "${dst%/*}" || return 1
	cp "$src" "$dst.new" || { rm -f "$dst.new"; return 1; }
	sync
	mv -f "$dst.new" "$dst" || return 1
	sync
}

# A card file, or the .new left by a write a power cut interrupted.
card_file() {
	local p
	p="$(card_dir)/$1"
	if [ -s "$p" ]; then
		echo "$p"
	elif [ -s "$p.new" ]; then
		echo "$p.new"
	else
		return 1
	fi
}

# health prints the satellite's /healthz answer. Exit 0 with the JSON when
# it answers 200; 2 when it answers but is overdue (503); 1 when nothing
# answers.
health() {
	local out err
	err=$(mktemp)
	if out=$(wget -q -T 4 -O - "http://$ELPAN_HEALTH/healthz" 2>"$err"); then
		rm -f "$err"
		printf '%s\n' "$out"
		return 0
	fi
	if grep -q ' 503' "$err"; then
		rm -f "$err"
		return 2
	fi
	rm -f "$err"
	return 1
}

# json_field NAME prints a top-level string, number or boolean field of the
# flat JSON object on stdin (the /healthz status).
json_field() {
	tr -d '\n' | sed -nE "s/.*\"$1\":(\"[^\"]*\"|[^,}]*).*/\1/p" | sed 's/^"//; s/"$//'
}

# clock_synced: the kernel says the clock is synchronised (what chrony
# maintains, and what the satellite itself checks).
clock_synced() {
	# TIME_OK, or a leap second pending/in progress (1-4); TIME_ERROR (5) is
	# unsynchronised.
	adjtimex 2>/dev/null | grep -q 'return value: [0-4] '
}

# rand N prints a random number in [0, N).
rand() {
	echo $(($(od -An -N4 -tu4 /dev/urandom | tr -d ' ') % $1))
}
