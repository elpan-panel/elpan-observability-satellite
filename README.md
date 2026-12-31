# elpan-observability-satellite

The reachability satellite for Elpan: a small program, `elpan-satellite`,
that sits on a home line, a mobile network or any Linux box, measures every
Elpan server from there, and reports what it saw to the central
observability server
([elpan-observability](https://github.com/elpan-panel/elpan-observability)).
The central server turns the reports from many satellites into a server × ISP
matrix and alerts on what one data centre cannot see: an ISP whose route to a
server is broken, a resolver answering a block page, a middlebox resetting
TLS, an edge ban on a carrier's CGNAT address, IPv6 broken on one network.

The wire contract with the central server is elpan-observability's
`docs/satellite-protocol.md`.

This repository holds the program and its OCI image,
`ghcr.io/elpan-panel/elpan-satellite` (linux/amd64, linux/arm64,
linux/arm/v6), and the Raspberry Pi appliance images
([rpi/README.md](rpi/README.md)): Alpine Linux running from RAM, the card
read-only, the satellite as a native service with its identity kept on the
card and a status LED, and the Android app ([android/README.md](android/README.md)):
the same core bound with gomobile, measuring the phone's cellular network
(requested for each round, even on Wi-Fi) and its Wi-Fi, in the background
or as a dedicated foreground service. The Pi images and the Android APK
are published by whoever runs a central server (`scripts/publish.sh` makes
a download page); the container image is `ghcr.io/elpan-panel/elpan-satellite`.

## Running it

**To deploy one, follow [docs/deploy.md](docs/deploy.md)**: copy-and-paste
setups for a systemd quadlet, Docker, Docker Compose, a NAS, and the bare
binary under systemd, and how to get it approved. **On a Raspberry Pi**,
flash the appliance image instead: [rpi/README.md](rpi/README.md). What
follows is the reference.

It needs host networking (it measures the host's network as it is: its
IPv6, the resolver its router hands out) and a volume for its state.

```sh
podman run -d --name elpan-satellite --network host \
  -v elpan-satellite:/var/lib/elpan-satellite \
  -e ELPAN_SATELLITE_ENDPOINT=https://obs.example.net \
  ghcr.io/elpan-panel/elpan-satellite
podman exec elpan-satellite elpan-satellite id
```

`examples/elpan-satellite.container` is a quadlet for the same (with
`AutoUpdate=registry`, a health check, a read-only root and no
capabilities), and `examples/compose.yaml` the compose equivalent.

### The volume

`/var/lib/elpan-satellite` holds the satellite's identity (device id, secret,
credential hash), its approval, the last config, the prefix cache, the queue
of undelivered rounds and unreported offline spans. **The same volume is the
same satellite**: recreate the container on it and nothing changes. A new
volume is a new device that has to be approved again.

Without a writable state directory, or with only the anonymous volume a
runtime makes when no `-v` is given, it refuses to start and says why:
otherwise every recreation would register as a new device and fill the
operator's pending list with ghosts. `ELPAN_SATELLITE_EPHEMERAL=1` overrides
that for a one-off test.

Secrets are written with mode 0600, every file atomically.

## Registration

A satellite is configured with nothing but the endpoint. On first start it
makes its own identity:

- a **device id**, `oci-<26 base32>` (random, kept in the volume), or the
  one given in `ELPAN_SATELLITE_DEVICE` (a Raspberry Pi's
  `rpi-<serial>-<mac>`, which the Pi's host reads with
  `elpan-satellite device-id --rpi`);
- a **secret**, 32 random bytes that never leave the device except as its
  basic-auth password;
- the secret's **bcrypt hash**, which is all the central server ever gets;
- a **pairing code**, `XXXX-XXXX`, derived from the secret.

Then it asks to be let in (`POST /satellite/v1/register`) and waits. The
operator sees it in `./obsctl satellite pending` on the central server,
compares the pairing code with what `elpan-satellite id` prints here, and
approves it with a satellite id. The satellite's next poll comes back
approved; from then on it uses the id and the secret as basic auth. It
probes nothing while waiting, since the target list is behind the
authentication.

```
$ podman exec elpan-satellite elpan-satellite id
device:   oci-thd4uwc6xruzdj3i7mkjxf3fme
pairing:  S4QU-QXZA
state:    pending
endpoint: https://obs.example.net
```

While pending it asks again when the central server says (`poll`), or every
minute for the first hour and every five after that; rejected, much later;
with registration closed, in an hour. A 401 on any later call (a revoked
credential, a central server that lost its state) sends it back to
registering, with the same device id and secret.

## What it does

Every round (60 s by default, the central server's `interval`;
`interval_metered` when the network is mobile; jittered):

1. **The control**: the central server's own ping, once per address family.
   A round in which the control fails says the satellite's line is down, not
   the fleet.
2. **Every target**, with low concurrency (2, or 1 on a single core):
   - `dns`: the server's name through the vantage's own resolver, compared
     with the registry's addresses;
   - `https`: TLS to each registry address with the name as SNI, verified,
     then `GET /.well-known/elpan/ping?n=<fresh nonce>`; the answer must
     echo the nonce and name the address dialled;
   - `http`: the same on port 80 with `Host:` the name, no redirect followed;
   - `site`: the name end to end as the vantage resolves it, and each of the
     server's hosted `sites` (any HTTP answer is fine for those);
   - `h3`: the ping over HTTP/3 (QUIC on UDP 443) to each registry
     address, SNI the name, with the same checks as `https`. A network that
     blocks or drops UDP shows as `quic_timeout`;
   - `icmp`: one echo request to each registry address, over an
     unprivileged ping socket (see below);
   - `tcp:<port>` when configured.

   Every check is a new connection: no keep-alive, no TLS resumption, no
   QUIC 0-RTT. Timings come in phases (`dns`, `connect`, `tls`, `ttfb`,
   `total`; for `h3`, `connect` is the QUIC and TLS handshake together; for
   `icmp`, `total` only), and a failure is classified (`tcp_timeout`,
   `tls_reset`, `http_refused`, `http_body`, `quic_timeout`,
   `icmp_timeout`, …; the protocol lists them). A family the vantage has no
   route for is `no_family`, which is not a failure.
3. **ISP attribution**: every successful ping returns `you`, the public
   address it left from. The satellite looks those up
   (`POST /satellite/v1/network`, cached by prefix for 24 hours) and files
   each probe under the ISP that carried it, one OTLP resource per ISP. A
   failed probe goes under the ISP of the same round's successes in its
   address family, or `unattributed` when that family saw none or two (a
   failover mid-round). A `no_family` result (no IPv6 at this vantage) goes
   under the other family's ISP when that saw exactly one. If the lookup
   fails, it is retried once on a new connection within the round, and
   after a local network change or an offline span the pooled connections
   to the central server are dropped, so the first round on a new line is
   filed under the right ISP. So a router failing over to its LTE backup moves
   the satellite's results to the other ISP's column within one round, with
   nothing to configure.
4. **Report**: OTLP/HTTP JSON, gzipped, to `/satellite/v1/metrics`. When the
   central server cannot be reached but the servers can, the round is queued
   on disk (24 hours, oldest dropped) and sent, oldest first, when it
   answers again.

**Busy rounds**: when the satellite's own CPU is busy (the 1-minute load
average above 1.5 per core), its handshakes take longer than the network
does. Such a round reports every check's success and result, and the load,
but no durations.

**The clock**: no round runs until the clock is synchronised, since
certificate checks and timestamps depend on it. The kernel is asked first
(read-only `adjtimex`); where it says it is not synchronised, or a
container's seccomp filter refuses the question, the clock must agree with
the `Date` of the central server's answers within two minutes. Registering
and fetching the config go on meanwhile, and the log says once that it is
waiting and once when it is synchronised. A clock so far off that the
central server's certificate does not verify yet cannot be corrected this
way: that needs NTP.

**Metered networks**: when the network is metered (the platform says so,
or the round's ISP is a mobile one, or the config's network is), rounds
come every `interval_metered`, and the central server's
`metered_budget_bytes` caps a calendar month (UTC). The satellite counts
the bytes of all its own connections, the probes and the central server
alike, and spreads the targets over rounds to stay under the budget: the
control every round, the targets in turn, as many per round as the rest of
the month allows at that interval, each one's cost learnt from what it
moved. Once the month's budget is spent it checks only the control until
the month turns. The month's count is kept in the state directory.

**Offline**: when the control and every target fail, the satellite stops
running full rounds and checks only the control, backing off from 30 s to
2 min. The span is kept as one record (its reason from the local state: no
link, no address, no route, or the uplink beyond the router) and reported as
`elpan.satellite.offline` when it is back. The first full round runs only
once the control answers again, so a line still coming up does not produce a
burst of failures.

The config is fetched at start, hourly, and whenever the local network
changes (default routes, addresses). The last one is kept, so a satellite
powered on where the central server is unreachable still probes and queues.

## What it sends, and what it never sends

It sends the results of probing the Elpan servers in its config, as listed in
the protocol: per check success, result and timings, plus the satellite's
own round time, data used (its probes' and its traffic with the central
server), load average and (on a Pi) the under-voltage
flag, and its offline spans. Each report carries its satellite id, kind and
version, the ASN, ISP name and line type of the network the probes left
by, and whether the connection is wired, Wi-Fi or cellular.

It never sends:

- **its own public address** as a label or a value. The addresses its
  probes left from go to `/satellite/v1/network` to be looked up and are
  not kept there; the reports carry only the ASN and ISP;
- **anything about the household's or the phone's other traffic**. It
  makes its own connections to Elpan servers and the central server and
  looks at nothing else on the network;
- location, or any identifier of the people around it. The device id is
  random (or the Pi's serial and MAC), and the secret never leaves.

## Configuration

All by environment:

| Variable | Default | |
|---|---|---|
| `ELPAN_SATELLITE_ENDPOINT` | (required) | the central server, `https://obs.example.net` |
| `ELPAN_SATELLITE_CA_FILE` | | a PEM file of CAs to trust besides the system roots (a private CA such as a lab's), for the central server and the probes |
| `ELPAN_SATELLITE_STATE` | `/var/lib/elpan-satellite` | the state directory |
| `ELPAN_SATELLITE_DEVICE` | | a device id in place of a generated one (a Pi's `rpi-<serial>-<mac>`) |
| `ELPAN_SATELLITE_KIND` | `oci` | `rpi`, `oci`, `android`, or `center` for the central stack's own satellite |
| `ELPAN_SATELLITE_EPHEMERAL` | | `1`: run without a persistent state directory (a new device each start) |
| `ELPAN_SATELLITE_HEALTH` | `127.0.0.1:9469` | the `/healthz` listener; `off` to disable |
| `ELPAN_SATELLITE_LOG` | `info` | `debug`, `info` or `warn` |

It does not use `HTTP_PROXY`: the point is the network as it is.

**`icmp` needs ping sockets.** The satellite sends echoes over an
unprivileged datagram ICMP socket, which Linux allows only to groups inside
`net.ipv4.ping_group_range` (it covers IPv6 too). The container runs as
user and group 65532. Most distributions allow every group (systemd sets
`0 2147483647`), and Docker's own network namespaces do as well, but with
host networking it is the host's sysctl that counts. Where the range
leaves the satellite out, it logs that once and reports nothing for `icmp`
(no failure). To allow it:

```sh
sysctl -w net.ipv4.ping_group_range="0 2147483647"   # and persist it in /etc/sysctl.d/
```

## Commands

```
elpan-satellite run                 the daemon
elpan-satellite once [--send]       one round against the current config, as a table
elpan-satellite id                  device id, pairing code, registration state
elpan-satellite device-id --rpi     a Raspberry Pi's device id, from the device tree
elpan-satellite health              exit 0 when the daemon's /healthz answers
elpan-satellite version
```

`once` is what someone holding the box runs when asked "what does it see":
it fetches the config (or uses the stored one), runs a round and prints
every check with its result, timings, the address it left from and the ISP.
It sends nothing unless `--send`. `--json` prints the same as JSON.

Logs go to stderr, one line per event. In steady state that is one line an
hour; a round is logged when what fails changes.

`/healthz` (loopback by default) answers 200 with the satellite's state
while the daemon makes progress, and 503 when it is overdue.

## Building

Go 1.26 or later. The dependencies are `golang.org/x/crypto` (bcrypt),
`golang.org/x/net` and `golang.org/x/sys` (ICMP, `adjtimex`) and
`github.com/quic-go/quic-go` (HTTP/3).

```
make build    # ./elpan-satellite, static (CGO_ENABLED=0)
make test     # go vet, go test
make cross    # dist/: linux amd64, arm64, arm/v6 (GOARM=6, every 32-bit Pi)
make image    # the OCI image for this machine, with podman
make image-multiarch   # a manifest list for amd64, arm64 and arm/v6
```

The image is `FROM scratch`: the static binary, the CA roots and a non-root
user (65532), about 10 MB. The build stage cross-compiles on the build
machine, so the multi-arch build needs no emulation.

## License

Apache License 2.0: the [LICENSE](LICENSE) and [NOTICE](NOTICE) files. It covers
the code, not the Elpan name and logos, which are trademarks of PT Elpan
Solusi Digital.

The dependencies' licenses are in `third_party/licenses/`, and in the image
under `/usr/share/licenses/elpan-satellite/`. The Android app shows its own
under "Open-source licenses": the same texts, with those of what only the app
has (`third_party/android/`; [android/README.md](android/README.md)).
