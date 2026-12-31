# The Android app

**To install it, see [Installing it](#installing-it-for-anyone)**: the APK
is on your operator's download page.

`id.elpan.satellite` ("Elpan Satellite"): the reachability satellite on a phone (elpan-panel's
reachability plan §3.7). A Kotlin app around the Go core, which gomobile
binds as an AAR: the checks, the failure classes, the reports, the queue,
the budget and the registration are the same code as in the OCI image and
on the Pi. Kotlin does only what only Android can: request and release the
cellular network, describe the networks, read the data SIM's carrier, keep
the secret's key in the Keystore, run the foreground service or the
WorkManager job, and show the screen.

## What it does

- **Says first what it sends**: a one-screen notice on first launch
  (reachability plan §5), with *OK* to continue, remembered. Nothing is sent
  until the user taps *Register*.
- **Registers itself** (§2.2) with the central server the user types in,
  or scans with a QR scanner app if one is installed (the QR code that
  `./obsctl satellite qr` prints on the central server). Nothing of a
  deployment is built into the app. The device id
  is `android-<26 base32>`, made on first launch; kind `android`. It shows
  "waiting for approval" with the pairing code until the operator approves
  it, then the satellite id. Registration goes over the phone's default
  network.
- **Measures each network as its own vantage** (§3.7, §3.8). Every round
  of the cellular network requests it (`requestNetwork`, `TRANSPORT_CELLULAR`
  + `NET_CAPABILITY_INTERNET`), waits for it to be validated, measures over
  it, and releases it, so a phone on Wi-Fi measures its carrier and moves no
  mobile data between rounds. When the phone is on Wi-Fi, the Wi-Fi network
  is measured too. Each network has its own agent: its own ISP attribution
  through `you`, config, prefix cache, queue, offline spans, and resource
  attributes (`network.connection.type` `cell` or `wifi`; on cellular
  `network.carrier.name`, `.mcc`, `.mnc` of the SIM that carries data).
  Both share the identity and the registration: one satellite, reporting
  from two networks. A change of data SIM changes the cellular network's
  fingerprint, so the config is fetched again.
- **DNS is the network's own.** Go's resolver sends plain DNS to the
  network's servers (`LinkProperties.getDnsServers()`) on sockets bound to
  the network: the carrier's resolver on cellular, the router's on Wi-Fi,
  whatever the phone's Private DNS setting says (the spike's finding).
- **Cellular is metered**: its rounds use the interval for metered networks
  and the monthly budget the central server sets (targets in rotation, the
  control only once spent). The central server itself is reached on the
  default network (Wi-Fi when there is one), so reporting costs the SIM
  nothing at home.
- **Two modes**, a switch on the screen:
  - *background* (the default): a WorkManager job every 15 minutes (the
    platform's minimum), no notification. Each run registers if not yet
    approved, else does one round on each network and stops. For personal
    phones.
  - *dedicated*: a foreground service (type `specialUse`, a persistent
    notification) running the satellite continuously, rounds at the
    config's intervals, with a partial wake lock so they keep time with the
    screen off. For a spare phone on a charger. On Android 13 and later it
    asks for the notification permission first; denied, it still runs with
    its notification hidden, and the screen says so. A button asks for the
    battery-optimisation exemption, in this mode only. It comes back after a
    reboot.
- **Shows** the registration, per network the current ISP, the last round
  (checks, failures, bytes, sent or queued, the address seen), each target's
  last result, the metered month against the budget, and the data used this
  month (cellular, Wi-Fi, central server).
- **Looks for updates** where the operator publishes them: the central
  server's config names the app's `latest.json` (`updates.android`, set by
  the operator's `SATELLITE_ANDROID_LATEST`; none, no check). Once a day at
  most, on unmetered networks only; it shows "Update available" with a
  button that opens the download in the browser. It never installs anything
  itself.
- **The secret** is sealed with AES-GCM under a key in the Android Keystore
  and kept in the app's no-backup files; backups are off. A copy of the
  app's data does not carry the identity to another phone. Uninstalling, or
  clearing the app's data, makes a new device that must be approved again.

Permissions: `INTERNET`, `ACCESS_NETWORK_STATE`, `CHANGE_NETWORK_STATE` (the
cellular request); for dedicated mode `FOREGROUND_SERVICE`,
`FOREGROUND_SERVICE_SPECIAL_USE`, `POST_NOTIFICATIONS`, `WAKE_LOCK`,
`RECEIVE_BOOT_COMPLETED`, `REQUEST_IGNORE_BATTERY_OPTIMIZATIONS`. No location,
no phone state: the radio generation (`network.connection.subtype`) is not
reported.

## What it sends

To the central server only (the endpoint), as the satellite protocol
(elpan-observability `docs/satellite-protocol.md`) defines:

- `POST /satellite/v1/register`: the device id, kind `android`, the bcrypt
  hash of the secret, the pairing code, the phone's manufacturer, model and
  Android version, the app's version;
- `GET /satellite/v1/config` hourly and on a network change;
  `POST /satellite/v1/network` with the public addresses the probes left
  from (`you`), to learn their ISP;
- `POST /satellite/v1/metrics`: per round and network, the checks' results
  and timings against the targets the config lists, the round's bytes, and
  the resource attributes above (carrier name and MCC/MNC on cellular).

The probes themselves go to the targets' servers (their ping endpoint, the
sites, the ports the config names) and to the networks' DNS servers. No
location, no phone number, no IMEI, no list of apps, nothing about other
traffic.

## Installing it (for anyone)

1. On the phone, open your operator's download page and tap the Android
   APK (`elpan-satellite-<version>.apk`).
2. Android asks whether your browser may install apps: allow it ("Install
   unknown apps" for the browser, once), then tap *Install*. Android may warn
   that the app is not from the Play Store; that is expected.
3. Open **Elpan Satellite**. Read the notice of what it sends, tap *OK*.
4. Enter the central server's address your operator gave you (for example
   `https://obs.example.net`), or tap *Scan QR* to scan the code they show
   you, and tap **Register**. The screen shows "Waiting for approval" and a
   pairing code: tell the operator, who approves it.
5. That is all. It measures in the background every 15 minutes. On a spare
   phone left on a charger, switch on *Dedicated mode* (it asks to show a
   notification: allow it) and tap *Exempt from battery optimisation*.

Updates: when your operator publishes them, the app checks once a day (on
Wi-Fi) and shows "Update available" with a button that opens the download
in the browser; install it over the old one, nothing is lost. To stop,
uninstall the app.

The project's release APKs are signed with the certificate whose SHA-256
fingerprint is

    53:3E:55:F8:46:5E:6A:73:43:CE:9A:3D:E7:E2:04:12:1B:FD:CB:92:41:A9:4B:B7:55:00:2D:E0:FB:9D:5A:AF

(`apksigner verify --print-certs elpan-satellite-<version>.apk`). An APK
built and signed by someone else carries their key, and cannot update one
signed with this key (or the other way round) without uninstalling.

## Build

```
make -C android apk       # the debug APK: android/out/elpan-satellite-<version>-debug.apk
make -C android release   # the release APK, signed with android/signing/: android/out/elpan-satellite-<version>.apk
make -C android test      # the Go side's host tests (platform/android, satellite, mobile)
make -C android clean
podman rmi localhost/elpan-satellite-android-build:2   # to rebuild the build image
```

Everything builds in podman (`Containerfile`: Temurin JDK 17 on Ubuntu
noble, Go 1.27.5, Android command-line tools 19.0 with the licences accepted
inside, platform android-35, build-tools 35.0.0, platform-tools 37.0.3, NDK
r27d, Gradle 8.11.1, gomobile/gobind at x/mobile
`v0.0.0-20261011034528-197770444867`; AGP 8.7.3, Kotlin 2.1.0 and
androidx.work 2.9.1 from the Gradle files). Every download is checked. The
caches are under `android/.cache/` (ignored), with the debug keystore, so a
debug APK built here keeps its signing key from build to build. The source
is mounted into the container at build time; nothing of the repository,
and never the release key, is copied into the image (`.containerignore`).

Nothing of a deployment is built in: the central server is entered on the
phone, and where updates are published comes from its config. R8 is off:
gomobile's classes are reached through JNI by name.

**Versions.** `versionName` is the satellite's version (`BASE_VERSION` of
the top Makefile and the commit, as the image's). `versionCode` must grow
with every release, or phones refuse the update: it is 100 and the number
of commits on the branch, which only grows on `main` as long as `main` is
never rewritten (releases older than this repository's history went up to
42). Releases are built from `main`, from a commit (`make
release` refuses uncommitted changes), and `scripts/publish.sh` refuses an
APK whose versionCode is not above the published one.

**Debug and release.** A debug APK accepts intent extras for testing over
adb (below) and is signed with the container's debug key; a release APK
ignores them. One cannot replace the other on a phone: uninstall first.

## The release key

The release key is in **`android/signing/`**: `release.jks` (PKCS#12, RSA
4096, alias `elpan-satellite`, valid until 2059) and `release.properties`
(`storePassword`, `keyPassword`, `keyAlias`), both mode 0600 in a 0700
directory. The directory is gitignored (`android/.gitignore`: `/signing/`),
and `make release` refuses to run if git tracks anything there or no longer
ignores it. It is not in any image layer: the build reaches it through the
source mount only.

**Back it up off this machine** (an encrypted backup, a password manager
with the two files and the passwords). Every release must be signed with
this key: a phone updates an installed app only from an APK signed by the
same key. **If the key is lost, no phone can ever be updated in place
again**: every user would have to uninstall the app (a new device, approved
again) and install one signed by a new key. If it leaks, anyone can publish
an "update" the phones accept.

To make a key on a new setup (only if none was ever published):

```
mkdir -m 700 android/signing
keytool -genkeypair -keystore android/signing/release.jks -storetype PKCS12 \
  -alias elpan-satellite -keyalg RSA -keysize 4096 -sigalg SHA256withRSA \
  -validity 12000 -dname "CN=Elpan Satellite, O=Elpan, C=ID"
printf 'storePassword=…\nkeyPassword=…\nkeyAlias=elpan-satellite\n' > android/signing/release.properties
chmod 600 android/signing/*
```

## Publishing

```
make -C android release
make -C rpi images
scripts/publish.sh user@host:/var/www/downloads/satellite https://downloads.example.net/satellite
```

uploads the newest Raspberry Pi images (`rpi/out/`) and the release APK with
their `.sha256` to a static web directory (Apache: it writes `.htaccess`
files for the APK's type and the directory listings), writes
`android/latest.json`, `index.html` (copy-and-paste instructions for each
way to run a satellite, and the downloads) and `guide.html` (this
repository's `docs/deploy.md`), and the two READMEs as pages. Older
versions stay; the index lists the newest. A local directory as the target
writes the same tree there, to look at first. The operator then sets
`SATELLITE_ANDROID_LATEST=https://downloads.example.net/satellite/android/latest.json`
on the central server, so the apps learn where updates are.

## Testing over adb

```
adb install -r --user 0 android/out/elpan-satellite-<version>-debug.apk
adb shell am start -n id.elpan.satellite/.MainActivity --ez accept_privacy true \
  --es endpoint https://obs.example.net --es mode background
adb shell am start -n id.elpan.satellite/.MainActivity --es mode dedicated
adb logcat -s ElpanSatellite      # the satellite's log
adb uninstall --user 0 id.elpan.satellite
```

The extras work in debug builds only: in a release build any app on the
phone could otherwise point the satellite at another server.

**`--user 0`**: without it, `adb install` installs the app for every user
profile on the phone, a Samsung Dual App or work profile included, and the
owner sees a second "Elpan Satellite" (a second device, if it is ever
opened). `adb shell pm list users` lists the profiles; a copy that went to
one by mistake is removed with `adb shell pm uninstall --user <id>
id.elpan.satellite`. Updating an installed app the same way
(`adb install -r --user 0 …`) keeps its identity.

## Code

| Path | What |
|---|---|
| `../platform/android/` | the `platform.Platform` of one Android network (in the core module; host-tested with a fake bind) |
| `../mobile/` | the gomobile binding (its own module, so `golang.org/x/mobile` stays out of the core's `go.mod`): registrar, the two agents, the modes, the sealed secret, the app's status |
| `app/src/main/java/id/elpan/satellite/` | `AndroidHost` (networks, the cellular request, Keystore, log), `Satellite` (settings, modes), `SatelliteService` (dedicated), `RoundWorker` (background), `BootReceiver`, `MainActivity`, `LicensesActivity` |

## The spike (2026-10-24)

Before the app, a spike answered whether the Go core could probe over
cellular while the phone is on Wi-Fi. On a Galaxy Z Fold5 (Android 17):

- a ping bound to the requested cellular network was seen from the carrier's
  address while the same ping unbound or bound to Wi-Fi left
  by the home ISP; about 8 KB a ping;
- the request was satisfied in 152 ms and its release tore the cellular
  network down at once (no lingering mobile data); without a request there
  is no internet-capable cellular network to bind to, and the always-up IMS
  network refuses binding (`EPERM`);
- with Private DNS set, `android_getaddrinfofornetwork()` goes to the DoT
  provider on every network, so the app asks the network's own DNS servers
  on port 53 instead; the first netd lookup on a fresh network took 4.7 s;
- the carrier's resolvers synthesise DNS64 answers (`64:ff9b::/96`) for
  IPv4-only names;
- Android 17 adds an `ACCESS_LOCAL_NETWORK` request by itself; at targetSdk
  34 the router's DNS works without it.
