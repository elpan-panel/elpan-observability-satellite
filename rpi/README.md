# The Raspberry Pi appliance

A Raspberry Pi, an SD card and a power supply, posted to someone who plugs
it into their router: the reachability satellite as an appliance nobody
logs in to (reachability plan §3.6). Every card is flashed from the same
image: a generic one, told its observability server by one line in
`satellite.conf` on the card, or one an operator built with the server
built in, for cards that work as they come out of the envelope. The Pi
names itself from its hardware, makes its own credential, asks to be let
in, and shows how it is with its green LED.

It is **Alpine Linux in diskless mode**: the system is unpacked into RAM at
every boot from the card's single FAT32 partition, and the card is mounted
read-only. It is written only at the few moments something must survive a
reboot (the satellite's identity on first start and on approval, a newer
satellite binary), so a power cut cannot corrupt it and a cheap card lasts.
The satellite runs natively, the same static `elpan-satellite` binary the
OCI image carries, under OpenRC.

## Images and boards

| Image | Boards |
|---|---|
| `elpan-satellite-rpi-armhf-<version>.img.xz` | ARMv6 and up, 32-bit: **Pi 1 Model B and B+**, A and A+, Zero and Zero W, also Pi 2 and 3 |
| `elpan-satellite-rpi-aarch64-<version>.img.xz` | 64-bit: Pi 3 and 3+, 4, 400, 5, Zero 2 W |

A board without Ethernet (Zero W, Zero 2 W) needs Wi-Fi in `satellite.conf`,
or a USB Ethernet adapter. Ethernet is better: the satellite measures the
line, and Wi-Fi adds its own losses.

**The Pi 1 Model B+** (one 700 MHz ARMv6 core, 512 MB RAM, 10/100 Ethernet
behind the USB hub, no Wi-Fi) is the board we have in quantity, and the
armhf image is made for it. What it uses (estimates; the first real boot
measures them, see the checklist below):

| | |
|---|---|
| RAM, the system in tmpfs | 10 MB of packages (alpine-base, chrony, dhcpcd, CA roots), 17 MB with Wi-Fi and SSH installed |
| RAM, the satellite binary | 9 MB (a copy in tmpfs) plus its resident set, about 15-25 MB |
| RAM, everything in use | about 60-80 MB of 448 MB (the GPU keeps 64), well under the 150 MB budget |
| Card | about 85 MB of a 256 MB partition (the rest is room for updates) |

Send each box with a known-good 5 V 2 A supply and a new card: on a B+ a weak
supply resets the USB bus, and with it the Ethernet. The satellite reports
the firmware's under-voltage flag, so a tired supply shows as such.

## Getting an image

Download the newest from your operator's download page (`scripts/publish.sh`
makes one), build one (below), or take one an operator built: the
`.img.xz`, its `.sha256`, and the same files as a `-files.zip`. A generic
image (`elpan/VERSION` on the card says `endpoint: none built in`) needs the
observability server's address in `satellite.conf` (below); one built with
`ENDPOINT=https://obs.example.net` reports there by itself. Check the
download:

```sh
sha256sum -c elpan-satellite-rpi-armhf-<version>.img.xz.sha256
```

## Flashing a card

Any card of 1 GB or more.

- **Raspberry Pi Imager**: *Choose OS* → *Use custom* → the `.img.xz`;
  choose the card; *Write*. Skip Imager's "OS customisation": it is for
  Raspberry Pi OS and does nothing here (settings go in `satellite.conf`).
- **dd**, on Linux (check the device name with `lsblk` first: everything on
  it is replaced):

  ```sh
  xz -dc elpan-satellite-rpi-armhf-<version>.img.xz | sudo dd of=/dev/sdX bs=4M conv=fsync status=progress
  ```

- **Without dd or Imager**: format the card as FAT32 (MBR partition table,
  one partition), then unzip `elpan-satellite-rpi-<arch>-<version>-files.zip`
  onto it so that `bootcode.bin`, `config.txt` and the `elpan` folder are at
  the top level. The hidden files must come along (`.alpine-release`,
  `apks/.boot_repository`): unzip, do not copy by hand.

Then add a `satellite.conf` with the observability server's address (next
section; not needed when the image has it built in), put the card in the
Pi, plug in Ethernet, then power.

## satellite.conf

A generic image needs one setting, the observability server your operator
gives you:

```
ELPAN_SATELLITE_ENDPOINT=https://obs.example.net
```

Until it is set the box does not register: its LED shows two long blinks,
and `elpan/identity.txt` says `state: not configured` and that the endpoint
is missing (with the device id and pairing code, so a box can still be
pre-approved before it is posted). An image built with an endpoint needs
nothing. The card carries `satellite.conf.example`; copy it to
`satellite.conf` at the card's top level, from any computer, and uncomment
what you need. It is read at boot. One `NAME=value` per line, `#` comments
on their own lines, quotes optional; Windows line ends and a BOM are fine.
Nothing in it is executed. It never holds the satellite's secret (that is
made on the box and kept in `elpan/state/`); a Wi-Fi password, if set, is in
it in plain text.

| Setting | |
|---|---|
| `ELPAN_SATELLITE_ENDPOINT` | the observability server: required on a generic image; on one built with an endpoint, in place of that one |
| `ELPAN_SATELLITE_CA_FILE` | a PEM file on the card (relative to its top level, e.g. `elpan/ca.pem`) of CAs to trust besides the system roots: a lab's private CA |
| `WIFI_SSID`, `WIFI_PSK`, `WIFI_COUNTRY` | Wi-Fi on boards that have it: the network, its password (8-63 characters, or 64 hex digits; leave it out for an open network), the two-letter country code. wpa_supplicant is installed from the card only then |
| `HOSTNAME` | the name on the local network (default `elpan-satellite`) |
| `SSH_AUTHORIZED_KEY` | one OpenSSH public key: SSH as root with that key only, no passwords. Off when not set; OpenSSH is installed from the card only then. The host key is made on first use and kept on the card, so it stays the same across reboots |
| `ELPAN_SATELLITE_LOG` | `debug`, `info` (default) or `warn` |
| `AUTO_UPDATE` | `no` turns off the daily update; the box then keeps the binary on the card |

Unknown settings are logged and ignored. A setting that does not parse
(an endpoint that is not a URL, a malformed host name) falls back to the
default and is logged.

## The status LED

The green activity LED (ACT). During boot it shows card activity as usual;
once the system is up it shows a code. A code repeats about every 2-5 s.

| The LED | Means | What to do |
|---|---|---|
| on, with a short dip every 5 s | all well: approved, probing, reporting | nothing |
| 1 blink, pause | no link: no Ethernet cable, or Wi-Fi not associated | plug the cable in; check the Wi-Fi settings |
| 2 blinks, pause | a link but no address from the router (no DHCP, no IPv6 router advertisement) | check the router |
| 3 blinks, pause | the clock is not synchronised yet (NTP), and no round has run | wait; if it stays, NTP (UDP 123) is blocked and the central server's `Date` is not reachable either |
| 4 blinks, pause | the central server cannot be reached: no answer to registration, or the satellite is offline (the control fails), or reports are queued | check the line beyond the router, the endpoint |
| slow blink, 1 s on, 1 s off | **waiting for approval** | ask the operator to approve it (below) |
| fast flicker | the satellite is not running, is stuck, or was rejected / registration is closed | ask the operator; power-cycle once |
| 2 long blinks, pause | **not configured**: no observability server, neither built into the image nor in `satellite.conf` | add `ELPAN_SATELLITE_ENDPOINT=…` to `satellite.conf` on the card, power-cycle |
| off, or on without dips | the system did not come up (no card, a bad image) | re-flash |

The codes come from the link and address checks, the kernel's clock state,
and the satellite's `/healthz` (127.0.0.1:9469), read every 5 s by the
`elpan-monitor` service, and are drawn by the kernel's LED pattern trigger
(no process toggles the LED). `/usr/local/libexec/elpan/led codes` prints
them on the box.

## Approval

The box registers on first boot and waits, probing nothing, until an
operator approves it on the central server:

```sh
./obsctl satellite pending
./obsctl satellite approve rpi-10000000a3b4c5d6-b827eb5a7e11 --id sin-home-01 --site "Singapore" --host "Alice"
```

A headless box cannot show its pairing code to the person next to it, so
the operator matches it by its **device id**, `rpi-<serial>-<mac>`: the
SoC's serial number and the onboard Ethernet's MAC address as the firmware
reports them. It is fixed for the board (the same after re-flashing), so it
can go on a label. The pending list also shows the ISP the request came
from, which often identifies a box on its own.

**Reading the device id for the label.** Boot the box once with the card
in it; after about a minute the box has written `elpan/identity.txt` to the
card:

```
Elpan reachability satellite
device:   rpi-10000000a3b4c5d6-b827eb5a7e11
pairing:  ABCD-EFGH
state:    pending
endpoint: https://obs.example.net
written:  2026-10-24 09:12:03 UTC
```

Power off, put the card in any computer, and read it. A screen on the HDMI
port shows the same above the login prompt. Without a network the box still
makes its identity and writes the file (the LED says "no link"), so this
works on a desk.

**Two ways to ship a box:**

1. *Approve at our end*: boot each box once on our network, approve it from
   the pending list by the device id in `identity.txt` (or its pairing
   code), power off, label, post. The card keeps the identity and the
   approval; at the destination it starts probing at once.
2. *Pre-approve*: boot each box once **without** Ethernet to get
   `identity.txt`, then
   `./obsctl satellite approve <device-id> --id … --preapprove`. The first
   registration from that device id is approved the moment it arrives
   (trust on first use). Re-flashing the card later means a new secret: the
   box comes back as pending with "new credential for …" (as designed).

Keep `elpan/state/` on the card: it is the satellite's secret and its
approval. A card without it is a new device to be approved again; moving
the card to another Pi is noted in the pending list as "card from …".

## What happens at boot

1. The Pi's firmware loads Alpine's kernel and initramfs from the card.
2. The initramfs finds `elpan-satellite.apkovl.tar.gz` (this appliance's
   `/etc` and scripts), installs the packages its `/etc/apk/world` names
   from the card's package cache (`apks/`) into a tmpfs, with no network,
   and boots it.
3. `elpan-setup` (boot runlevel): remounts the card read-only; sets the
   clock to the newest of the image's build time and the card's files until
   NTP answers; reads `satellite.conf`; locks root's password; copies the
   satellite binary from the card to RAM; reads the device id
   (`elpan-satellite device-id --rpi`); restores the identity files from
   `elpan/state/`; installs and enables Wi-Fi or SSH if configured; writes
   the satellite's environment (`/run/elpan/satellite.env`).
4. `dhcpcd` (DHCPv4, SLAAC, DHCPv6 when the router says so), `chronyd`
   (NTP, no wait), the hardware watchdog (`bcm2835_wdt`, 15 s).
5. `elpan-satellite` as its own user, with `ELPAN_SATELLITE_KIND=rpi`,
   `ELPAN_SATELLITE_DEVICE` from step 3, the endpoint, and its state in
   `/var/lib/elpan-satellite` (RAM). It waits for a synchronised clock before
   probing (the kernel's flag, which chrony sets, or the central server's
   `Date`).
6. `elpan-monitor`: the LED, the identity sync, the stuck check, the daily
   update.

On a board whose device id cannot be read (no serial or no firmware MAC in
the device tree), the satellite gets a generated id, which is kept on the
card with the rest of the identity.

### What is on the card

| Path | |
|---|---|
| `bootcode.bin`, `start*.elf`, `fixup*.dat`, `*.dtb`, `overlays/`, `config.txt`, `cmdline.txt` | the Pi firmware and Alpine's boot files (`config.txt` is Alpine's) |
| `usercfg.txt` | firmware settings of ours (`config.txt` includes it): none by default, a commented serial console |
| `boot/` | Alpine's kernel, initramfs, and the modules and firmware (`modloop-rpi`) |
| `apks/<arch>/` | the package cache, with Alpine's signed index |
| `elpan-satellite.apkovl.tar.gz` | the system's `/etc` and the appliance's scripts (`/usr/local`) |
| `elpan/elpan-satellite` | the satellite binary the box starts from; replaced by an update that ran well |
| `elpan/state/` | **the identity**: `secret`, `credential_hash`, `registration.json` (and `device` for a generated id). Written by the box |
| `elpan/identity.txt` | device id, pairing code, state, for people. Written by the box |
| `elpan/VERSION`, `elpan/satellite-version` | what the image was built from; the binary's version |
| `elpan/ssh/` | the SSH host key, when SSH is enabled |
| `satellite.conf.example`, `README.txt` | for whoever opens the card |
| `satellite.conf` | yours, when you need one |

**The identity versus the churn.** Of the satellite's state directory only
the identity goes to the card: the secret, its bcrypt hash and the
registration (the endpoint, pending or approved and the approved id). They
change on first start, on approval, and when the central server revokes
the credential, which is a handful of writes in the life of a card. The
monitor compares them every 10 s with the copy it last wrote (kept in RAM,
so this reads nothing from the card) and, when one differs, remounts the
card read-write, writes each changed file as `<name>.new`, syncs, renames
it over the old one, syncs, and remounts read-only. A write cut short by a
power cut leaves a `.new` that the next boot uses. Everything else (the
last config, the prefix cache, the queue of undelivered rounds, offline
spans, the metered budget's counters) stays in RAM and is lost at power-off:
a box powered on where the central server cannot be reached probes nothing
until it can fetch its config again, and rounds queued before a power cut
are not delivered.

## Updates

The monitor runs `elpan-update` 10-20 minutes after boot and then about
daily. It fetches the newest binary for the board from
`ghcr.io/elpan-panel/elpan-satellite:latest` (linux/arm/v6 or linux/arm64)
through the registry's anonymous API: a pull token, the manifest list, the
platform's manifest, its layers, each checked against the sha256 digest
that names it, over TLS with certificate checks, and the binary checked to
be an executable for this CPU. If it differs from the running one it is
installed in RAM and the satellite restarted; once the satellite answers
its health check (within 2 minutes) the binary is written to the card, so
the next boot starts from it. If it does not answer, the previous binary is
put back and the card is not touched. `elpan-update` on the box runs it by
hand; `AUTO_UPDATE=no` turns it off.

Only the satellite is updated. The Alpine system runs from RAM, is
installed afresh from the card at every boot, and has no packages to
upgrade in place: a newer Alpine (kernel, firmware, OpenSSL, CA roots) comes
with a newer image, flashed onto the card. Re-flashing replaces
`elpan/state/` too, so copy that folder off the card first and back after
(or approve the box again).

## On the box

There is no login by default: root's password is locked and SSH is off. With
`SSH_AUTHORIZED_KEY` set:

```sh
ssh root@<the box's address>
elpan-satellite id            # device id, pairing code, state (runs as the satellite's user)
elpan-satellite once          # one round, printed; sends nothing
rc-service elpan-satellite status
logread | tail -50            # the log, in RAM
/usr/local/libexec/elpan/monitor --status    # the LED code it shows
elpan-update                  # update now
cat /etc/elpan/build.conf /run/elpan/satellite.env
```

Changes made there are lost at reboot, by design.

## Building

On any Linux machine with podman (rootless is fine). The build runs in a
pinned Alpine container (`BUILD_IMAGE` in `alpine.conf`); nothing is
installed on the host, nothing runs as root there, and no emulation is
needed: the images are assembled, not built for the target CPU.

```sh
make -C rpi images                                          # both arches, generic
make -C rpi image ARCH=armhf                                # one, generic
make -C rpi images ENDPOINT=https://obs.example.net         # both, with the endpoint built in
```

Without `ENDPOINT` the image is generic: whoever flashes it sets
`ELPAN_SATELLITE_ENDPOINT` in `satellite.conf`. An operator who posts
ready-made cards builds with `ENDPOINT=` their observability server, and
the boxes register as they are plugged in (`satellite.conf` can still
override it). The update source is the project's image
(`ghcr.io/elpan-panel/elpan-satellite`) either way. The results are in
`rpi/out/`:

```
elpan-satellite-rpi-<arch>-<version>.img.xz            the disk image (MBR, one FAT32 partition, 260 MB)
elpan-satellite-rpi-<arch>-<version>.img.xz.sha256
elpan-satellite-rpi-<arch>-<version>-files.zip         the partition's files, for a card already formatted
elpan-satellite-rpi-<arch>-<version>-files.zip.sha256
elpan-satellite-rpi-<arch>-<version>.version           what went in
```

`<version>` is the repository's (`0.1.0-g<commit>`, `-dirty` with
uncommitted changes under `rpi/`). The build:

- downloads Alpine's Raspberry Pi release tarball for the arch into
  `rpi/.cache` (once), checks its sha256 against the one pinned in
  `alpine.conf` and its signature against Alpine's release key
  (`keys/ncopa.asc`, fingerprint pinned);
- checks that the release's package cache resolves the system's world and
  the optional Wi-Fi and SSH packages with no network, Alpine's signatures
  verified;
- takes the satellite binary from the published image, the same way the
  box's update does (or `SATELLITE_BIN=dist/elpan-satellite-linux-armv6`
  after `make cross`, with `SATELLITE_VERSION=…`), and checks its
  architecture;
- assembles the apkovl from `overlay/` and the card from `card/`, the disk
  image, the zip and the checksums;
- then `make check` inspects the result: the partition table, `fsck.vfat`,
  the FAT contents, the apkovl's files and runlevels, the package cache
  against the apkovl's world, the binary's architecture (and `GOARM=6` for
  armhf), `sh -n` and shellcheck on every script.

`EXTRA_PACKAGES="htop tcpdump"` adds packages to the card's cache and the
world (fetched with `apk fetch`, Alpine's signatures checked; the index is
then re-signed with a key made for that build, whose public half goes into
the apkovl).

To move to a newer Alpine: change `ALPINE_VERSION`, `ALPINE_BRANCH`, the
two checksums and `BUILD_IMAGE` in `alpine.conf` (the checksums are in the
release's `latest-releases.yaml`), build, check.

| Path | |
|---|---|
| `Makefile`, `build.sh`, `alpine.conf`, `keys/` | the build and its pinned inputs |
| `overlay/` | the RAM system's files: `etc/` (services, dhcpcd, chrony, watchdog, syslog, modules), `usr/local/` (the scripts) |
| `overlay/usr/local/libexec/elpan/` | `setup` (boot), `monitor` (LED, identity sync, updates), `led`, `satellite-run`, `lib.sh` |
| `overlay/usr/local/sbin/elpan-update` | the update; also the build's binary fetcher |
| `card/` | the files added to the card |
| `test/` | `inspect.sh` (make check), `scripts.sh` (make test), `lab.sh` (make test-lab) |

## Testing without a Pi

```sh
make -C rpi test       # the scripts in an x86_64 container: satellite.conf parsing, the
                       # card's read-only and read-write windows (a tmpfs), the identity
                       # written back and restored, a power cut's .new, a malformed secret,
                       # the LED codes on a fake LED
make -C rpi test-lab   # the real satellite (x86_64) against the lab's https://obs.lab.test:
                       # a fake card and device tree, registration, the identity on the card,
                       # a "reboot" that loses RAM with the same device id and pairing code
                       # after it, elpan-update from ghcr.io (up to date; outdated in RAM and
                       # on the card; a failed health check rolled back)
```

`test-lab` leaves a pending registration in the lab; its last line names the
device, to be rejected with `./obsctl satellite reject <device>` on obs.

What only a real board can confirm: that it boots (firmware, kernel and
initramfs from this card, the apkovl found and applied), the Ethernet
coming up on a B+ (a USB device that appears a few seconds after the
kernel) and dhcpcd taking it, the device id read from the firmware's device
tree, the LED patterns on the ACT LED, the watchdog resetting a hung board,
the `rpi_volt` hwmon and its flag, Wi-Fi on boards that have it, the RAM and
CPU actually used, and the boot time.

### First boot of a new image: a checklist

On a Pi 1 B+ (and once on a 64-bit board), with an HDMI screen or with
`SSH_AUTHORIZED_KEY` set:

1. Flash, add `satellite.conf` with `SSH_AUTHORIZED_KEY` (and the lab's
   endpoint and CA if testing against a lab), plug in Ethernet, then power.
   The LED shows card activity, then a code within about a minute.
2. The screen (or `ssh root@…`) shows the login prompt with the device id
   and pairing code above it. `rc-status` lists `elpan-setup`, `dhcpcd`,
   `chronyd`, `watchdog`, `elpan-satellite` and `elpan-monitor` started.
3. `elpan-satellite id`: `device: rpi-<16 hex>-<12 hex>`, the MAC part
   matching `cat /sys/class/net/eth0/address` without colons.
4. `ip addr`: an IPv4 address from DHCP, and an IPv6 one if the router
   offers it. `chronyc tracking`: "Leap status: Normal" within a minute or
   two; `adjtimex | tail -1` says "clock synchronized".
5. The LED blinks slowly (waiting for approval); `./obsctl satellite pending`
   lists the device with kind `rpi` and hardware "Raspberry Pi Model B Plus".
6. After about a minute, `elpan/identity.txt` on the card (read it later)
   and `mount | grep media` shows the card `ro` again.
7. Approve it. Within a minute the LED is on with a short dip every 5 s, and
   `elpan-satellite once` prints `ok` lines.
8. `grep . /sys/class/hwmon/*/name` lists `rpi_volt`; with a weak supply,
   `in0_lcrit_alarm` reads 1 and the dashboard shows the under-voltage flag.
9. `free -m` and `ps -o pid,rss,args`: note the RAM in use (expected 60-80 MB)
   and the satellite's resident set; `uptime` after a few hours: the load.
10. Power-cycle by pulling the plug: the same device id and pairing code,
    still approved, no new pending entry, the LED back to all well. Note the
    time from power to "all well".
11. Pull the Ethernet cable: one blink within 5 s; put it back: all well
    again.
12. The watchdog: `echo c > /proc/sysrq-trigger` (a kernel crash) with
    `kernel.panic=10` set reboots it; `kill -STOP` of the watchdog process
    resets the board within about 15 s.
