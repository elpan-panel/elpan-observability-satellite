# Deploying a satellite

A satellite is a small program that checks every Elpan server from the
network it sits on and reports to the observability server. Put one on any
always-on Linux machine on the network you want to watch: a home server, a
NAS, a VPS at a local provider, an old laptop.

You need:

- a **Linux machine** with Podman (4.4 or later) or Docker. Docker Desktop on
  macOS or Windows is not suitable: its "host network" is a virtual
  machine's, not yours;
- the **observability server's address**, for example
  `https://obs.example.net`;
- someone with access to that server to **approve** the satellite (step 2).

For a Raspberry Pi there is a ready appliance image instead, with nothing
to install: see [On a Raspberry Pi](#on-a-raspberry-pi).

Every method below runs the same image, `ghcr.io/elpan-panel/elpan-satellite`
(amd64, arm64, and 32-bit ARM down to the first Raspberry Pi).

Two rules hold for all of them:

- **Host networking.** The satellite measures this machine's own network:
  its IPv6, the DNS resolver its router hands out. Inside a container
  network it would measure the container's.
- **A persistent volume** at `/var/lib/elpan-satellite`. It holds the
  satellite's identity. Keep the volume and the satellite stays the same
  across restarts, upgrades and re-creation; lose it and it comes back as a
  new device that has to be approved again. Without one it refuses to start.

## 1. Start it

Set the address once in your shell, then paste one of the blocks below as
root (or with `sudo -i`):

```sh
export ELPAN_SATELLITE_ENDPOINT=https://obs.example.net
```

### Podman with systemd (quadlet): recommended

Starts at boot, restarts when it stops, and updates itself daily.

```sh
mkdir -p /etc/containers/systemd
cat > /etc/containers/systemd/elpan-satellite.container <<EOF
[Unit]
Description=Elpan reachability satellite
Wants=network-online.target
After=network-online.target

[Container]
Image=ghcr.io/elpan-panel/elpan-satellite:latest
ContainerName=elpan-satellite
AutoUpdate=registry
Network=host
Volume=elpan-satellite:/var/lib/elpan-satellite
Environment=ELPAN_SATELLITE_ENDPOINT=$ELPAN_SATELLITE_ENDPOINT
ReadOnly=true
DropCapability=all
NoNewPrivileges=true
HealthCmd=/usr/bin/elpan-satellite health
HealthInterval=2m
HealthOnFailure=kill

[Service]
Restart=always
RestartSec=30

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl start elpan-satellite
systemctl enable --now podman-auto-update.timer
```

Day to day:

```sh
systemctl status elpan-satellite
journalctl -u elpan-satellite -f
podman exec elpan-satellite elpan-satellite id
```

### Docker, `--restart always`

```sh
docker run -d --name elpan-satellite --restart always \
  --network host \
  -v elpan-satellite:/var/lib/elpan-satellite \
  -e ELPAN_SATELLITE_ENDPOINT="$ELPAN_SATELLITE_ENDPOINT" \
  --read-only --cap-drop ALL --security-opt no-new-privileges \
  ghcr.io/elpan-panel/elpan-satellite:latest
```

Docker starts it again at boot as long as the Docker service is enabled
(`systemctl enable docker`). To update, pull and re-create it; the volume
keeps its identity:

```sh
docker pull ghcr.io/elpan-panel/elpan-satellite:latest
docker rm -f elpan-satellite
# then the same docker run as above
```

Podman takes the same command, with `podman` in place of `docker`. It does
not start containers at boot by itself, though: use the quadlet above.

### Docker Compose

For a machine that already keeps its services in a compose file:

```sh
mkdir -p /opt/elpan-satellite && cd /opt/elpan-satellite
cat > compose.yaml <<EOF
services:
  elpan-satellite:
    image: ghcr.io/elpan-panel/elpan-satellite:latest
    restart: always
    network_mode: host
    environment:
      ELPAN_SATELLITE_ENDPOINT: $ELPAN_SATELLITE_ENDPOINT
    volumes:
      - elpan-satellite:/var/lib/elpan-satellite
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
volumes:
  elpan-satellite:
EOF
docker compose up -d
```

Update with `docker compose pull && docker compose up -d`.

### On a NAS (Synology, QNAP, Unraid)

Use the NAS's container manager with the same settings as the Docker
command: image `ghcr.io/elpan-panel/elpan-satellite:latest`, network
**host**, a volume or folder mounted at `/var/lib/elpan-satellite`, the
environment variable `ELPAN_SATELLITE_ENDPOINT`, and restart **always**.
If the container manager has a compose ("project") screen, paste the compose
file above instead.

### On a Raspberry Pi

Any Pi with Ethernet, the first Model B included: download the appliance
image for your Pi from your operator's download page, flash it onto an SD
card (Raspberry Pi Imager, *Use custom*, or `xz -dc … | dd`), and put the
central server's address in `satellite.conf` at the card's top level:

```
ELPAN_SATELLITE_ENDPOINT=https://obs.example.net
```

(not needed when the operator built the address into the image:
`elpan/VERSION` on the card then names it). Plug the Pi into the router and
power it. It runs Alpine Linux from RAM with the satellite as a native
service, keeps its identity on the card, and shows its state with the green
LED: a slow blink is "waiting for approval", two long blinks "no endpoint
set". Other settings (Wi-Fi, SSH) go in the same file. Images, flashing,
the LED codes and building one: [rpi/README.md](../rpi/README.md).

It has no screen to show its pairing code, so it is approved by its device
id, `rpi-<serial>-<mac>`, which the box writes to `elpan/identity.txt` on
the card after its first boot (step 2 takes that in place of the pairing
code).

### On an Android phone

A phone measures its mobile network (even while it is on Wi-Fi, which it
measures too). On the phone, open your operator's download page, tap the
APK and allow the browser to install it, open **Elpan Satellite**, read the
notice and tap *OK*, enter the central server's address (or scan its QR
code, which `./obsctl satellite qr` prints on the central server), and tap
**Register**. The screen shows the pairing code for step 2. It then measures every 15 minutes in the background; a
spare phone on a charger can run in *dedicated mode* instead, at the
server's interval. It uses some mobile data on purpose, within the monthly
budget the central server sets. Details, and what it sends:
[android/README.md](../android/README.md).

### Without containers

For a machine with no container runtime (a small ARM board, a minimal
VPS), run the program directly under systemd. It is one static file.

Copy it out of the image on any machine that has Podman or Docker. Pick
the platform of the machine it will run on: `linux/amd64`, `linux/arm64`,
or `linux/arm/v6` for any 32-bit Raspberry Pi.

```sh
id=$(docker create --platform linux/arm64 ghcr.io/elpan-panel/elpan-satellite:latest)
docker cp "$id":/usr/bin/elpan-satellite ./elpan-satellite
docker rm "$id"
docker rmi ghcr.io/elpan-panel/elpan-satellite:latest   # the other platform's copy
```

The last line matters on a machine that runs the satellite itself:
`docker create` pulled the other platform's image under the same name.

Copy `elpan-satellite` to `/usr/local/bin/` on the target, then as root
there:

```sh
chmod 0755 /usr/local/bin/elpan-satellite
useradd --system --no-create-home --shell /usr/sbin/nologin elpan-satellite
cat > /etc/systemd/system/elpan-satellite.service <<EOF
[Unit]
Description=Elpan reachability satellite
Wants=network-online.target
After=network-online.target

[Service]
ExecStart=/usr/local/bin/elpan-satellite run
Environment=ELPAN_SATELLITE_ENDPOINT=$ELPAN_SATELLITE_ENDPOINT
User=elpan-satellite
StateDirectory=elpan-satellite
StateDirectoryMode=0700
Restart=always
RestartSec=30
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now elpan-satellite
```

To update, copy a newer binary over the old one and
`systemctl restart elpan-satellite`; the identity stays in
`/var/lib/elpan-satellite`.

Where a step below says `podman exec elpan-satellite elpan-satellite …`,
run it as the service's user instead, so the files it touches stay that
user's:

```sh
sudo -u elpan-satellite env ELPAN_SATELLITE_ENDPOINT="$ELPAN_SATELLITE_ENDPOINT" \
  /usr/local/bin/elpan-satellite id
```

## 2. Get it approved

On first start the satellite names itself and asks to be let in. Ask it
what it is called:

```sh
podman exec elpan-satellite elpan-satellite id     # or: docker exec ...
```

```
device:   oci-thd4uwc6xruzdj3i7mkjxf3fme
pairing:  S4QU-QXZA
state:    pending
endpoint: https://obs.example.net
```

Send the **pairing code** to whoever runs the observability server, with
where the satellite is and who looks after it. They approve it there:

```sh
./obsctl satellite pending
./obsctl satellite approve S4QU-QXZA --id sin-home-01 --site "Singapore" --host "Alice"
```

Within a minute `state:` says `approved as sin-home-01`, and the satellite
starts its rounds. Nothing else needs configuring on this side: which servers
to check, how often, and which ISP it is on all come from the observability
server.

## 3. Check it

One round, printed as a table (it sends nothing):

```sh
podman exec elpan-satellite elpan-satellite once     # or: docker exec ...
```

Every line should say `ok`, or `no_family` for IPv6 on a network that has
none (that is not a failure). Times are in milliseconds. On the observability server, the
**Reachability** dashboard shows the new satellite under **Satellites**,
and its ISP as a column in the matrix.

## When something is wrong

| You see | It means |
|---|---|
| it exits at once, complaining about the state directory | the volume is missing (`-v elpan-satellite:/var/lib/elpan-satellite`), or is not writable |
| `state: pending` for a long time | not approved yet: send the pairing code (step 2) |
| `state: rejected` or `state: closed` | the operator turned it down, or the server only accepts pre-approved devices: ask them |
| the log says "cannot register" with a certificate error | the endpoint is wrong, or uses a private CA: mount the CA and set `ELPAN_SATELLITE_CA_FILE` |
| the control fails in `once` | this machine cannot reach the observability server: its own line is down, or something blocks it |
| the log says "waiting for the clock to be synchronised" | the clock is off, and the satellite does not probe until it is right: start NTP (`timedatectl set-ntp true`, or chrony). Without NTP it accepts a clock within two minutes of the observability server's |
| the log says "icmp checks skipped" | this machine does not allow unprivileged ping: `sysctl -w net.ipv4.ping_group_range="0 2147483647"` (and persist it in `/etc/sysctl.d/`), then restart the satellite. Nothing else is affected |
| `h3` lines say `quic_timeout` everywhere | something on the way drops UDP 443 (HTTP/3): a firewall here, or the ISP. That is a finding, not a fault of the satellite |

To remove a satellite: stop and delete the container (or the service), then
delete the volume (`podman volume rm elpan-satellite`). Ask the operator to
`./obsctl satellite revoke` it so it disappears from the list.

The full reference (what it checks, what it sends, every setting) is in
the [README](../README.md).
