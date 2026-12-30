#!/bin/sh

# This file is part of Elpan software.
#
# (c) PT Elpan Solusi Digital <https://elpan.io>
#
# For the full copyright and license information, please view the LICENSE file
# that was distributed with this source code.

# The identity's persistence and the update with the real satellite (x86_64)
# against the lab's central server (make test-lab): a fake card on a tmpfs,
# a fake device tree for the Pi's device id, the satellite registering, its
# identity written to the card, a "reboot" that loses RAM, the same device
# id and pairing code after it, then elpan-update against ghcr.io (up to
# date; an outdated binary in RAM and on the card; a binary that fails its
# health check, rolled back).
#
# Needs --network host (the lab's obs), CAP_SYS_ADMIN (the remounts), the
# lab CA at /lab-ca.pem and LAB_ENDPOINT. It leaves a pending registration
# at the central server: the last line names the device to reject.
set -eu
SRC=/src
: "${LAB_ENDPOINT:?}"
fail=0
ok() { printf '  ok    %s\n' "$*"; }
bad() { printf '  FAIL  %s\n' "$*"; fail=1; }
eq() { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1: want '$2', have '$3'"; fi; }

cp -a "$SRC/overlay/usr/local/." /usr/local/
mkdir -p /etc/elpan
cat >/etc/elpan/build.conf <<EOF
ELPAN_IMAGE_ARCH='x86_64'
ELPAN_DEFAULT_ENDPOINT='https://obs.example.invalid'
ELPAN_BUILD_EPOCH='$(date +%s)'
EOF
. /usr/local/libexec/elpan/lib.sh

echo "== the binary from ghcr.io (elpan-update fetch)"
/usr/local/sbin/elpan-update fetch x86_64 /tmp/sat >/dev/null
latest=$(cat /tmp/sat/version)
ok "fetched $latest ($(cat /tmp/sat/manifest-digest))"

echo "== a fake card and a fake device tree"
CARD=/media/mmcblk0p1
mkdir -p "$CARD"
mount -t tmpfs -o size=64m card "$CARD"
mkdir -p "$CARD/elpan/state"
echo "image: lab test" >"$CARD/elpan/VERSION"
cp /tmp/sat/elpan-satellite "$CARD/elpan/elpan-satellite"
cp /lab-ca.pem "$CARD/elpan/ca.pem"
cat >"$CARD/satellite.conf" <<EOF
ELPAN_SATELLITE_ENDPOINT=$LAB_ENDPOINT
ELPAN_SATELLITE_CA_FILE=elpan/ca.pem
AUTO_UPDATE=no
EOF
mount -o remount,ro "$CARD"
serial=00000000$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
DT=/tmp/dt
base=$DT/sys/firmware/devicetree/base
mkdir -p "$base/aliases" "$base/soc/usb/ethernet@1"
printf '%s\0' "$serial" >"$base/serial-number"
printf 'Raspberry Pi Model B Plus Rev 1.2 (lab test)\0' >"$base/model"
printf '/soc/usb/ethernet@1\0' >"$base/aliases/ethernet0"
printf '\270\047\353\132\176\021' >"$base/soc/usb/ethernet@1/local-mac-address"
want_device="rpi-$serial-b827eb5a7e11"
export ELPAN_DT_ROOT=$DT ELPAN_SETUP_TEST=1
# Not the default port: with host networking, a satellite of the host's own
# may hold 127.0.0.1:9469.
export ELPAN_HEALTH=127.0.0.1:19469

start_sat() {
	su -s /bin/sh "$ELPAN_USER" -c 'exec /usr/local/libexec/elpan/satellite-run' >>/tmp/sat.log 2>&1 &
	echo $! >/tmp/sat.pid
}
stop_sat() {
	local pid
	pid=$(cat /tmp/sat.pid 2>/dev/null) || return 0
	kill "$pid" 2>/dev/null || true
	while kill -0 "$pid" 2>/dev/null; do sleep 0.2; done
	rm -f /tmp/sat.pid
}
# wait_state STATE: /healthz says STATE within 90 s.
wait_state() {
	local i=0 s
	while [ "$i" -lt 90 ]; do
		s=$(health 2>/dev/null | json_field state) || s=
		[ "$s" = "$1" ] && return 0
		sleep 1
		i=$((i + 1))
	done
	return 1
}
cat >/tmp/restart.sh <<'EOF'
#!/bin/sh
pid=$(cat /tmp/sat.pid 2>/dev/null) && { kill "$pid" 2>/dev/null; while kill -0 "$pid" 2>/dev/null; do sleep 0.2; done; }
[ "${NO_START:-}" = 1 ] && exit 0
su -s /bin/sh elpan-satellite -c 'exec /usr/local/libexec/elpan/satellite-run' >>/tmp/sat.log 2>&1 &
echo $! >/tmp/sat.pid
EOF
chmod 0755 /tmp/restart.sh

echo "== first boot"
/usr/local/libexec/elpan/setup 2>/tmp/setup1.log || { bad "setup"; cat /tmp/setup1.log; }
. "$ELPAN_RUN/satellite.env"
eq "device id from the (fake) device tree" "$want_device" "$ELPAN_SATELLITE_DEVICE"
eq "endpoint from satellite.conf" "$LAB_ENDPOINT" "$ELPAN_SATELLITE_ENDPOINT"
start_sat
if wait_state pending; then ok "registered, pending at $LAB_ENDPOINT"; else bad "not pending: $(tail -5 /tmp/sat.log)"; fi
id1=$(/usr/local/bin/elpan-satellite id)
echo "$id1" | sed 's/^/     /'
pairing1=$(echo "$id1" | sed -n 's/^pairing: *//p')
eq "elpan-satellite id (the shell wrapper) names the device" "$want_device" "$(echo "$id1" | sed -n 's/^device: *//p')"
# The monitor's loop, as the service runs it, with a fake LED.
mkdir -p /tmp/led
echo 1 >/tmp/led/max_brightness
echo "none [mmc0] pattern" >/tmp/led/trigger
ELPAN_LED_DIR=/tmp/led /usr/local/libexec/elpan/monitor 2>/tmp/sync1.log &
mon=$!
i=0
until [ -s "$CARD/elpan/state/registration.json" ] || [ "$i" -ge 30 ]; do sleep 1; i=$((i + 1)); done
sleep 6
kill "$mon"
wait "$mon" 2>/dev/null || true
sed 's/^/     /' /tmp/sync1.log
eq "the LED says waiting for approval" "1 1000 1 0 0 1000 0 0" "$(cat /tmp/led/pattern 2>/dev/null)"
grep -q "pairing:  $pairing1" /etc/issue && ok "/etc/issue names the pairing code" || bad "/etc/issue"
for f in secret credential_hash registration.json; do
	cmp -s "$ELPAN_STATE/$f" "$CARD/elpan/state/$f" && ok "$f on the card" || bad "$f not on the card"
done
[ -e "$CARD/elpan/state/device" ] && bad "a device file on the card (the Pi's id is from the hardware)" || ok "no device file (the id is from the hardware)"
grep -q "pairing:  $pairing1" "$CARD/elpan/identity.txt" && ok "identity.txt: $pairing1" || bad "identity.txt"
grep -q 'state:    pending' "$CARD/elpan/identity.txt" && ok "identity.txt: pending" || bad "identity.txt state"
awk -v m="$CARD" '$2 == m { exit !($4 ~ /^ro/) }' /proc/mounts && ok "the card is read-only" || bad "the card is not read-only"
ls "$CARD/elpan/state/"

echo "== reboot: RAM lost, identity from the card"
stop_sat
hash1=$(cat "$ELPAN_STATE/credential_hash")
rm -rf "$ELPAN_STATE" "$ELPAN_RUN" "$ELPAN_BIN"
/usr/local/libexec/elpan/setup 2>/tmp/setup2.log || { bad "setup"; cat /tmp/setup2.log; }
grep 'identity restored' /tmp/setup2.log | sed 's/^/     /'
start_sat
if wait_state pending; then ok "pending again"; else bad "not pending: $(tail -5 /tmp/sat.log)"; fi
id2=$(/usr/local/bin/elpan-satellite id)
eq "same device id" "$want_device" "$(echo "$id2" | sed -n 's/^device: *//p')"
eq "same pairing code" "$pairing1" "$(echo "$id2" | sed -n 's/^pairing: *//p')"
eq "same credential hash" "$hash1" "$(cat "$ELPAN_STATE/credential_hash")"
/usr/local/libexec/elpan/monitor --sync 2>/tmp/sync2.log
[ -s /tmp/sync2.log ] && bad "wrote to the card after a reboot: $(cat /tmp/sync2.log)" || ok "nothing to write after the reboot"
grep -c 'registration pending' /tmp/sat.log | sed 's/^/     "registration pending" log lines: /'

echo "== elpan-update: up to date"
export ELPAN_RESTART_CMD=/tmp/restart.sh
card_sum() { sha256sum "$CARD/elpan/elpan-satellite" | cut -d' ' -f1; }
before=$(card_sum)
/usr/local/sbin/elpan-update 2>/tmp/up1.log || bad "update: $(cat /tmp/up1.log)"
grep -q 'up to date' /tmp/up1.log && ok "up to date ($latest)" || bad "not up to date: $(cat /tmp/up1.log)"
eq "card binary unchanged" "$before" "$(card_sum)"

echo "== elpan-update: an older binary in RAM and on the card"
outdate() { cp "$ELPAN_BIN" /tmp/b && printf 'older' >>/tmp/b && mv -f /tmp/b "$ELPAN_BIN"; } # the binary is running
outdate
mount -o remount,rw "$CARD"
printf 'older' >>"$CARD/elpan/elpan-satellite"
mount -o remount,ro "$CARD"
/usr/local/sbin/elpan-update 2>/tmp/up2.log || bad "update: $(cat /tmp/up2.log)"
sed 's/^/     /' /tmp/up2.log
cmp -s "$ELPAN_BIN" /tmp/sat/elpan-satellite && ok "RAM binary replaced" || bad "RAM binary"
eq "card binary replaced" "$(sha256sum /tmp/sat/elpan-satellite | cut -d' ' -f1)" "$(card_sum)"
awk -v m="$CARD" '$2 == m { exit !($4 ~ /^ro/) }' /proc/mounts && ok "the card is read-only again" || bad "the card is not read-only"
wait_state pending && ok "the restarted satellite is pending, same identity" || bad "after the update"
eq "same pairing code after the update" "$pairing1" "$(/usr/local/bin/elpan-satellite id | sed -n 's/^pairing: *//p')"

echo "== elpan-update: a new binary that does not come up is rolled back"
outdate
cp "$ELPAN_BIN" /tmp/old-bin
NO_START=1 ELPAN_UPDATE_HEALTH_WAIT=10 /usr/local/sbin/elpan-update 2>/tmp/up3.log && bad "a failed update succeeded" || ok "the update fails"
grep -q 'going back' /tmp/up3.log && ok "rolled back" || bad "no rollback: $(cat /tmp/up3.log)"
cmp -s "$ELPAN_BIN" /tmp/old-bin && ok "the previous binary is back in RAM" || bad "RAM binary after rollback"
eq "the card is not touched by a failed update" "$(sha256sum /tmp/sat/elpan-satellite | cut -d' ' -f1)" "$(card_sum)"

rss=$(awk '/^VmRSS/ { print $2 " " $3 }' "/proc/$(cat /tmp/sat.pid 2>/dev/null)/status" 2>/dev/null) || rss=
[ -n "$rss" ] || { /tmp/restart.sh; wait_state pending; sleep 5; rss=$(awk '/^VmRSS/ { print $2 " " $3 }' "/proc/$(cat /tmp/sat.pid)/status"); }
echo "     the satellite's resident set (x86_64, pending): $rss"
stop_sat
echo "== satellite log"
sed 's/^/     /' /tmp/sat.log | tail -20
if [ "$fail" = 0 ]; then
	echo "== all lab tests passed"
else
	echo "== some lab tests FAILED"
fi
echo "DEVICE=$want_device PAIRING=$pairing1"
[ "$fail" = 0 ]
