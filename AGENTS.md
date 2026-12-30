# elpan-observability-satellite

The reachability satellite: one Go program, `elpan-satellite`, and its OCI
image `ghcr.io/elpan-panel/elpan-satellite`. README.md is its documentation
and must stay true.

The design is elpan-issues `plans/reachability.md` (§3). The
wire contract is elpan-observability's `docs/satellite-protocol.md`: paths,
JSON fields, identity forms, metric names, units, attributes and result
values come from there, and only from there. When the code and that
document disagree, find out which side is wrong and change both together;
do not invent a variant here.

## Layout

| Path | What |
|---|---|
| `cmd/elpan-satellite/` | the CLI (`run`, `once`, `id`, `device-id --rpi`, `health`, `version`); the only place that reads the environment or exits |
| `protocol/` | the wire types and constants of the protocol |
| `identity/` | device id, secret, bcrypt hash, pairing code; the Pi's `rpi-<serial>-<mac>` |
| `state/` | the state store (directory or memory), identity files, registration, config, prefix cache, queue, offline spans |
| `probe/` | the checks and the result classification |
| `round/` | a round (control, then the targets' checks) and ISP attribution |
| `budget/` | the metered monthly data budget: which targets each round checks |
| `report/`, `otlp/` | a round as an OTLP/HTTP JSON request; the hand-rolled OTLP types |
| `central/` | the client of `/satellite/v1/` |
| `satellite/` | the daemon: registration loop, config, rounds, offline spans, delivery, queue flush, `/healthz` |
| `platform/` | the seam for what differs per platform (device id, dialing, resolver, routes, UDP and ICMP sockets, the clock, network state, load, undervoltage); `platform/linux` is the Linux one |
| `platform/android/` | the Platform of one Android network (sockets bound to its handle, the network's own DNS servers on port 53) |
| `mobile/`, `android/` | the Android app: the gomobile binding (its own Go module, so `go vet`/`go test` there separately; `make -C android test`) and the Kotlin app; `android/README.md` |
| `Containerfile`, `examples/` | the image; a quadlet and a compose file |
| `rpi/` | the Raspberry Pi appliance images: Alpine diskless, the satellite native under OpenRC, shell scripts only (`rpi/README.md`; `make -C rpi image test test-lab`) |

Packages below `cmd/` keep no global state and never call `os.Exit`: a
gomobile binding (Android) or a Pi build drives `satellite.Agent` with its
own `platform.Platform`.

## Build and test

```
make build test cross     # binary; go vet + go test; amd64, arm64, arm/v6
make image                # podman build for this machine
```

`go vet ./...` and `go test ./...` must pass before a commit. Lab check
without a central server: `elpan-satellite once --config-file <config.json>`
(a hidden option: the config as `GET /satellite/v1/config` would answer it,
no registration, no lookups), with `ELPAN_SATELLITE_CA_FILE` set to the
lab CA and `ELPAN_SATELLITE_EPHEMERAL=1`.

## Rules

- Follow `docs/satellite-protocol.md` in elpan-observability exactly.
- No network calls in unit tests: servers are `httptest` on loopback, the
  resolver is a fake, a test dialer maps registry addresses to them.
- One test per `result` value that can be produced deterministically; a new
  failure class gets its test.
- The OTLP encoding has a golden file (`report/testdata/round.json`);
  `go test ./report -update` rewrites it, and the diff is reviewed.
- Dependencies stay minimal: the standard library, `golang.org/x/crypto`,
  `golang.org/x/net` and `golang.org/x/sys`, and `github.com/quic-go/quic-go`
  for `h3` only. Anything else needs a reason that none of these covers.
- Pushing and publishing the image (`make push`) leave this machine and need
  the user's go-ahead.
