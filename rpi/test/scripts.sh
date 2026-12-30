#!/bin/sh

# This file is part of Elpan software.
#
# (c) PT Elpan Solusi Digital <https://elpan.io>
#
# For the full copyright and license information, please view the LICENSE file
# that was distributed with this source code.

# The appliance's scripts in an x86_64 Alpine container (make test), without
# a central server: satellite.conf parsing, the LED codes on a fake LED,
# the card's read-only/read-write windows on a tmpfs standing in for the FAT
# partition, the identity written back and restored, a power cut's .new
# files, a malformed secret. Needs CAP_SYS_ADMIN (the remounts).
set -eu
SRC=/src
fail=0
ok() { printf '  ok    %s\n' "$*"; }
bad() { printf '  FAIL  %s\n' "$*"; fail=1; }
eq() { # eq DESCRIPTION WANT HAVE
	if [ "$2" = "$3" ]; then ok "$1"; else bad "$1: want '$2', have '$3'"; fi
}

cp -a "$SRC/overlay/usr/local/." /usr/local/
mkdir -p /etc/elpan
cat >/etc/elpan/build.conf <<'EOF'
ELPAN_IMAGE_ARCH='x86_64'
ELPAN_DEFAULT_ENDPOINT='https://obs.example.net'
ELPAN_BUILD_EPOCH='1700000000'
EOF
. /usr/local/libexec/elpan/lib.sh

# A fake card: a tmpfs, read-only like the real one.
CARD=/media/mmcblk0p1
mkdir -p "$CARD"
mount -t tmpfs -o size=64m card "$CARD"
mkdir -p "$CARD/elpan/state"
echo "image: test" >"$CARD/elpan/VERSION"
# A stand-in satellite binary: version, device-id, health (and nothing else).
cat >"$CARD/elpan/elpan-satellite" <<'EOF'
#!/bin/sh
case "$1" in
version) echo "elpan-satellite 0.0.0-test (fake)" ;;
device-id) echo "rpi-00000000c0ffee01-b827eb000001" ;;
health) exit 0 ;;
*) exit 1 ;;
esac
EOF
chmod 0755 "$CARD/elpan/elpan-satellite"
mount -o remount,ro "$CARD"
ro() { awk -v m="$CARD" '$2 == m { split($4, o, ","); print o[1] }' /proc/mounts; }

echo "== card_dir"
eq "finds the card by elpan/VERSION" "$CARD" "$(card_dir)"
eq "the card starts read-only" ro "$(ro)"

echo "== satellite.conf"
mount -o remount,rw "$CARD"
printf '\357\273\277# a comment\r\nELPAN_SATELLITE_ENDPOINT = "https://obs.lab.test/"\r\n\r\nWIFI_SSID=My "Home" Net\r\nWIFI_PSK='\''pass word#1'\''\r\nHOSTNAME=box-1\r\nTYPO=1\r\nHOSTNAME=box-2\r\nnoequals\r\n' >"$CARD/satellite.conf"
mount -o remount,ro "$CARD"
eq "BOM, CRLF, spaces and quotes" "https://obs.lab.test/" "$(conf_get ELPAN_SATELLITE_ENDPOINT)"
eq "quotes inside a value are kept" 'My "Home" Net' "$(conf_get WIFI_SSID)"
eq "single quotes, # inside the value" 'pass word#1' "$(conf_get WIFI_PSK)"
eq "the last occurrence wins" box-2 "$(conf_get HOSTNAME)"
if conf_get WIFI_COUNTRY >/dev/null; then bad "an absent key"; else ok "an absent key is absent"; fi
eq "the keys, for the typo warning" "ELPAN_SATELLITE_ENDPOINT WIFI_SSID WIFI_PSK HOSTNAME TYPO HOSTNAME (a line without =)" "$(conf_keys | tr '\n' ' ' | sed 's/ $//')"

echo "== setup (first boot: no identity on the card)"
ELPAN_SETUP_TEST=1 /usr/local/libexec/elpan/setup 2>/tmp/setup.log || { bad "setup failed"; cat /tmp/setup.log; }
grep -q 'ignoring unknown setting TYPO' /tmp/setup.log && ok "warns about TYPO" || bad "no warning about TYPO"
grep -q 'no identity on the card' /tmp/setup.log && ok "a new device" || bad "new device not reported"
eq "the binary is in RAM" "elpan-satellite 0.0.0-test (fake)" "$("$ELPAN_BIN" version)"
. "$ELPAN_RUN/satellite.env"
eq "endpoint from satellite.conf, trailing / removed" https://obs.lab.test "$ELPAN_SATELLITE_ENDPOINT"
eq "kind rpi" rpi "$ELPAN_SATELLITE_KIND"
eq "device id from device-id --rpi" rpi-00000000c0ffee01-b827eb000001 "$ELPAN_SATELLITE_DEVICE"
eq "state directory owned by the satellite's user" "elpan-satellite 700" "$(stat -c '%U %a' "$ELPAN_STATE")"
eq "the card is read-only after setup" ro "$(ro)"

echo "== the satellite makes its identity; the monitor writes it to the card"
secret=$(head -c 32 /dev/urandom | base64 | tr '+/' '-_' | tr -d '=\n' | cut -c1-43)
printf '%s\n' "$secret" >"$ELPAN_STATE/secret"
echo '$2a$10$fakehashfakehashfakehashfakehashfakehashfakehashfake' >"$ELPAN_STATE/credential_hash"
printf '{\n  "endpoint": "https://obs.lab.test",\n  "first_asked": "2026-10-24T00:00:00Z"\n}\n' >"$ELPAN_STATE/registration.json"
echo '{"targets":[]}' >"$ELPAN_STATE/config.json"
mkdir -p "$ELPAN_STATE/queue"
echo round >"$ELPAN_STATE/queue/1"
chown -R elpan-satellite:elpan-satellite "$ELPAN_STATE"
chmod 0600 "$ELPAN_STATE/secret" "$ELPAN_STATE/credential_hash" "$ELPAN_STATE/registration.json"
# shellcheck disable=SC2089,SC2090 # JSON, not words
HEALTH_JSON='{"device":"rpi-00000000c0ffee01-b827eb000001","pairing":"TEST-PAIR","state":"unregistered","offline":false,"queued":0,"version":"x"}'
# shellcheck disable=SC2090
export HEALTH_JSON
/usr/local/libexec/elpan/monitor --sync 2>/tmp/sync.log || { bad "sync failed"; cat /tmp/sync.log; }
grep -q 'identity written to the card: secret credential_hash registration.json' /tmp/sync.log && ok "secret, hash and registration written" || { bad "sync log"; cat /tmp/sync.log; }
eq "the card's secret" "$secret" "$(cat "$CARD/elpan/state/secret")"
for f in config.json queue; do
	[ -e "$CARD/elpan/state/$f" ] && bad "$f (churn) is on the card" || ok "$f stays in RAM"
done
ls "$CARD/elpan/state/"*.new >/dev/null 2>&1 && bad ".new files left" || ok "no .new left behind"
eq "the card is read-only again" ro "$(ro)"
grep -q 'pairing:  TEST-PAIR' "$CARD/elpan/identity.txt" && ok "identity.txt names the pairing code" || bad "identity.txt"
grep -q 'device:   rpi-00000000c0ffee01-b827eb000001' "$CARD/elpan/identity.txt" && ok "identity.txt names the device" || bad "identity.txt device"

echo "== nothing changed: no write"
/usr/local/libexec/elpan/monitor --sync 2>/tmp/sync2.log
[ -s /tmp/sync2.log ] && bad "wrote again: $(cat /tmp/sync2.log)" || ok "no card write when nothing changed"
touch "$ELPAN_STATE/registration.json"
/usr/local/libexec/elpan/monitor --sync 2>/tmp/sync2.log
[ -s /tmp/sync2.log ] && bad "a touch caused a write" || ok "a rewrite with the same content is no write"

echo "== approval: registration.json changes, only it is written"
printf '{\n  "endpoint": "https://obs.lab.test",\n  "state": "approved",\n  "id": "lab-pi-01"\n}\n' >"$ELPAN_STATE/registration.json"
/usr/local/libexec/elpan/monitor --sync 2>/tmp/sync3.log
grep -q 'identity written to the card: registration.json$' /tmp/sync3.log && ok "registration.json alone" || { bad "approval sync"; cat /tmp/sync3.log; }
grep -q lab-pi-01 "$CARD/elpan/state/registration.json" && ok "the approval is on the card" || bad "approval not on the card"

echo "== reboot: RAM is gone, the identity comes back from the card"
rm -rf "$ELPAN_STATE" "$ELPAN_RUN" "$ELPAN_BIN"
ELPAN_SETUP_TEST=1 /usr/local/libexec/elpan/setup 2>/tmp/setup2.log || { bad "setup failed"; cat /tmp/setup2.log; }
grep -q 'identity restored from the card: secret credential_hash registration.json' /tmp/setup2.log && ok "restored" || { bad "restore"; cat /tmp/setup2.log; }
eq "same secret" "$secret" "$(cat "$ELPAN_STATE/secret")"
eq "secret mode and owner" "elpan-satellite 600" "$(stat -c '%U %a' "$ELPAN_STATE/secret")"
grep -q lab-pi-01 "$ELPAN_STATE/registration.json" && ok "still approved" || bad "approval lost"
/usr/local/libexec/elpan/monitor --sync 2>/tmp/sync4.log
[ -s /tmp/sync4.log ] && bad "restored files were written back: $(cat /tmp/sync4.log)" || ok "a restored identity is not written back"

echo "== a power cut during a write: the .new is used"
mount -o remount,rw "$CARD"
mv "$CARD/elpan/state/secret" "$CARD/elpan/state/secret.new"
mount -o remount,ro "$CARD"
rm -rf "$ELPAN_STATE" "$ELPAN_RUN"
ELPAN_SETUP_TEST=1 /usr/local/libexec/elpan/setup 2>/dev/null
eq "secret from secret.new" "$secret" "$(cat "$ELPAN_STATE/secret" 2>/dev/null)"

echo "== a malformed secret on the card: a new device, not a satellite that cannot start"
mount -o remount,rw "$CARD"
echo garbage >"$CARD/elpan/state/secret.new"
mount -o remount,ro "$CARD"
rm -rf "$ELPAN_STATE" "$ELPAN_RUN"
ELPAN_SETUP_TEST=1 /usr/local/libexec/elpan/setup 2>/tmp/setup3.log
grep -q 'secret is malformed' /tmp/setup3.log && ok "warned" || bad "no warning"
[ -e "$ELPAN_STATE/secret" ] && bad "the malformed secret was restored" || ok "not restored"

echo "== the card cannot be remounted: the identity stays pending in RAM and is retried"
printf '%s\n' "$secret" >"$ELPAN_STATE/secret"
chown elpan-satellite "$ELPAN_STATE/secret"
umount "$CARD" # gone: the next sync fails
/usr/local/libexec/elpan/monitor --sync 2>/tmp/sync5.log && bad "a sync without a card succeeded" || ok "a sync without a card fails"
[ -e "$ELPAN_RUN/card-state/secret" ] && bad "card-state updated without a write" || ok "retried at the next pass"
mount -t tmpfs -o size=64m card "$CARD"
mkdir -p "$CARD/elpan/state"
echo "image: test" >"$CARD/elpan/VERSION"
mount -o remount,ro "$CARD"

echo "== the LED"
LEDD=/tmp/led
mkdir -p "$LEDD"
echo 1 >"$LEDD/max_brightness"
echo "none timer heartbeat [mmc0] pattern" >"$LEDD/trigger"
export ELPAN_LED_DIR="$LEDD"
for code in ok nolink noaddr notime unreachable pending attention unconfigured; do
	/usr/local/libexec/elpan/led set "$code" || bad "led set $code"
	printf '     %-12s %s\n' "$code" "$(cat "$LEDD/pattern")"
done
/usr/local/libexec/elpan/led set pending
eq "pending: 1 s on, 1 s off, as steps" "1 1000 1 0 0 1000 0 0" "$(cat "$LEDD/pattern")"
eq "the trigger" pattern "$(cat "$LEDD/trigger")"
/usr/local/libexec/elpan/led set noaddr
eq "noaddr: two blinks and a pause" "1 250 1 0 0 350 0 0 1 250 1 0 0 1750 0 0" "$(cat "$LEDD/pattern")"
echo "none timer heartbeat [mmc0]" >"$LEDD/trigger"
set +e
/usr/local/libexec/elpan/led set ok
rc=$?
set -e
eq "no pattern trigger: exit 3" 3 "$rc"
/usr/local/libexec/elpan/led blink attention &
pid=$!
sleep 1
kill "$pid"
v=$(cat "$LEDD/brightness")
case "$v" in 0 | 1) ok "the shell blinker drives brightness" ;; *) bad "brightness $v" ;; esac
eq "led codes lists eight" 8 "$(/usr/local/libexec/elpan/led codes | wc -l)"
echo "none timer heartbeat [mmc0] pattern" >"$LEDD/trigger"
/usr/local/libexec/elpan/led set unconfigured
eq "unconfigured: two long blinks and a pause" "1 800 1 0 0 300 0 0 1 800 1 0 0 1800 0 0" "$(cat "$LEDD/pattern")"

echo "== the monitor's code (no network link in this container counts as none)"
# The container has a link and an address; /healthz is down.
code=$(/usr/local/libexec/elpan/monitor --status)
case "$code" in attention | nolink | noaddr) ok "satellite not answering: $code" ;; *) bad "code $code" ;; esac

echo "== a generic image without an endpoint: not configured"
# No endpoint in build.conf, none in satellite.conf.
sed -i "s|^ELPAN_DEFAULT_ENDPOINT=.*|ELPAN_DEFAULT_ENDPOINT=''|" /etc/elpan/build.conf
mount -o remount,rw "$CARD"
rm -f "$CARD/satellite.conf"
cat >"$CARD/elpan/elpan-satellite" <<'EOF'
#!/bin/sh
case "$1" in
version) echo "elpan-satellite 0.0.0-test (fake)" ;;
device-id) echo "rpi-00000000c0ffee01-b827eb000001" ;;
*) exit 1 ;;
esac
EOF
chmod 0755 "$CARD/elpan/elpan-satellite"
mount -o remount,ro "$CARD"
ELPAN_SETUP_TEST=1 /usr/local/libexec/elpan/setup 2>/tmp/setup3.log || { bad "setup failed"; cat /tmp/setup3.log; }
grep -q "no endpoint" /tmp/setup3.log && ok "setup says the endpoint is missing" || bad "no warning: $(cat /tmp/setup3.log)"
eq "the environment has no endpoint" "ELPAN_SATELLITE_ENDPOINT=''" "$(grep '^ELPAN_SATELLITE_ENDPOINT=' "$ELPAN_RUN/satellite.env")"
[ -e "$ELPAN_RUN/unconfigured" ] && ok "the marker" || bad "no marker"
eq "the marker is the satellite's to write" "$ELPAN_USER" "$(stat -c %U "$ELPAN_RUN/unconfigured")"
eq "the LED: unconfigured" unconfigured "$(/usr/local/libexec/elpan/monitor --status)"
printf 'device:   rpi-00000000c0ffee01-b827eb000001\npairing:  ABCD-EFGH\nstate:    unregistered\nendpoint: (none)\n' >"$ELPAN_RUN/unconfigured"
mount -o remount,rw "$CARD"
rm -f "$CARD/elpan/state/registration.json"
mount -o remount,ro "$CARD"
echo '{"endpoint": "(none)"}' >"$ELPAN_STATE/registration.json"
/usr/local/libexec/elpan/monitor --sync 2>/tmp/sync6.log || { bad "sync failed"; cat /tmp/sync6.log; }
grep -q '^state:    not configured' "$CARD/elpan/identity.txt" && ok "identity.txt: not configured" || bad "identity.txt: $(cat "$CARD/elpan/identity.txt")"
grep -q '^endpoint: missing: set ELPAN_SATELLITE_ENDPOINT' "$CARD/elpan/identity.txt" && ok "identity.txt: the endpoint is missing" || bad "identity.txt endpoint"
grep -Eq '^pairing:  [A-Z0-9]{4}-[A-Z0-9]{4}$' "$CARD/elpan/identity.txt" && ok "identity.txt: a pairing code" || bad "identity.txt pairing: $(cat "$CARD/elpan/identity.txt")"
# satellite.conf names one: configured again.
mount -o remount,rw "$CARD"
printf 'ELPAN_SATELLITE_ENDPOINT=https://obs.example.net\n' >"$CARD/satellite.conf"
mount -o remount,ro "$CARD"
ELPAN_SETUP_TEST=1 /usr/local/libexec/elpan/setup 2>/tmp/setup4.log || { bad "setup failed"; cat /tmp/setup4.log; }
[ ! -e "$ELPAN_RUN/unconfigured" ] && ok "with an endpoint in satellite.conf: configured" || bad "still marked unconfigured"
eq "the endpoint from satellite.conf" "ELPAN_SATELLITE_ENDPOINT='https://obs.example.net'" "$(grep '^ELPAN_SATELLITE_ENDPOINT=' "$ELPAN_RUN/satellite.env")"

if [ "$fail" = 0 ]; then
	echo "== all script tests passed"
else
	echo "== some script tests FAILED"
	exit 1
fi
